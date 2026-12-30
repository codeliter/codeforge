package guard

import (
	"bufio"
	"cmp"
	"encoding/json"
	"os"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
)

// The walk-through gate: in chat, work and ticket sessions the agent commits or pushes only after the user picked
// "Commit and push" or "Commit only" from an ask_user question, after the agent's last edit. A "commit" typed in the
// chat is a request to be asked, never the answer; the session's transcript says which questions were answered how.

// GitWrites reports whether a tool call commits or pushes with git, through a shell, Empryo's git tool, a shell run
// through run_tool, or a script. gh stack submit pushes too.
func GitWrites(in Input) (commit, push bool) {
	for _, w := range shellCommands(in) {
		switch {
		case len(w) >= 2 && w[0] == "git" && slices.Contains([]string{"commit", "merge", "cherry-pick", "revert", "am", "rebase"}, w[1]):
			commit = true
		case len(w) >= 2 && w[0] == "git" && w[1] == "push", len(w) >= 3 && w[0] == "gh" && w[1] == "stack" && w[2] == "submit":
			push = true
		}
	}
	return commit, push
}

// OnlyCommits reports whether every history-changing git command in a tool call is a plain git commit: what respond's
// unattended first pass may run. Anything else that moves a branch, a tag or HEAD's history is refused: merges, rebases,
// resets, forced tags and branches, amended commits and pushes.
func OnlyCommits(in Input) bool {
	for _, w := range shellCommands(in) {
		if len(w) == 0 || w[0][strings.LastIndex(w[0], "/")+1:] != "git" {
			continue
		}
		args := w[1+len(gitGlobals(w)):]
		if len(args) > 0 && rewritesHistory(args[0], args[1:]) {
			return false
		}
	}
	return true
}

// rewritesHistory reports a git subcommand that changes history or refs in a way a plain commit does not.
func rewritesHistory(sub string, args []string) bool {
	flag := func(fs ...string) bool {
		return slices.ContainsFunc(args, func(a string) bool {
			return slices.ContainsFunc(fs, func(f string) bool { return a == f || strings.HasPrefix(a, f+"=") })
		})
	}
	switch sub {
	case "merge", "cherry-pick", "revert", "am", "rebase", "push", "reset", "update-ref", "filter-branch", "filter-repo", "replace", "pull":
		return true
	case "commit":
		return flag("--amend", "--fixup", "--squash")
	case "tag":
		// A write flag anywhere decides, whatever listing flag is beside it; without one, a name creates a tag unless
		// the call lists.
		if flag("--force", "--delete", "--annotate", "--sign", "--message", "--file", "--local-user") || shortFlags(args, "fdasmuFe") {
			return true
		}
		names := slices.ContainsFunc(args, func(a string) bool { return !strings.HasPrefix(a, "-") })
		// --sort and --format, like the filters, put git tag in list mode, and the word after them is their value.
		return names && !flag("--list", "--contains", "--no-contains", "--points-at", "--merged", "--no-merged", "--sort", "--format") &&
			!shortFlags(args, "ln")
	case "branch":
		return flag("--force", "--delete", "--move", "--copy", "--set-upstream-to", "--unset-upstream", "--edit-description") ||
			shortFlags(args, "fdDmMcCu")
	case "checkout", "switch":
		return flag("--orphan", "--force-create") || shortFlags(args, "BC")
	}
	return false
}

// shortFlags reports a short-option word (-D, -vD, -fu) holding any of letters. Only words before "--" count.
func shortFlags(args []string, letters string) bool {
	for _, a := range args {
		if a == "--" {
			return false
		}
		if len(a) > 1 && a[0] == '-' && a[1] != '-' && strings.ContainsAny(a[1:], letters) {
			return true
		}
	}
	return false
}

// OpensPR reports whether a tool call opens a pull request: gh pr create, or gh stack submit for a stack.
func OpensPR(in Input) bool {
	for _, w := range shellCommands(in) {
		if len(w) >= 3 && w[0] == "gh" && (w[1] == "pr" && w[2] == "create" || w[1] == "stack" && w[2] == "submit") {
			return true
		}
	}
	return false
}

// PostsReply reports whether a tool call posts on a pull request.
func PostsReply(in Input) bool { return Posts(in) > 0 }

// Posts counts the commands in a tool call that post on a pull request: a PR comment or review, a REST call that
// sends a body to a comments, replies or reviews endpoint, or a GraphQL call that is a mutation or reads its query
// from a file (which cannot be seen, so it counts).
func Posts(in Input) int {
	n := 0
	for _, w := range shellCommands(in) {
		switch {
		case len(w) >= 3 && w[0] == "gh" && w[1] == "pr" && (w[2] == "comment" || w[2] == "review"):
			n++
		case len(w) >= 3 && w[0] == "gh" && w[1] == "api" && w[2] == "graphql":
			if slices.ContainsFunc(w, func(a string) bool { return strings.Contains(strings.ToLower(a), "mutation") }) || readsFile(w) {
				n++
			}
		case len(w) >= 2 && w[0] == "gh" && w[1] == "api":
			endpoint := slices.ContainsFunc(w[2:], func(a string) bool {
				return strings.Contains(a, "/replies") || strings.Contains(a, "/comments") || strings.HasSuffix(strings.TrimRight(a, "/"), "/reviews")
			})
			if endpoint && (slices.ContainsFunc(w, isBodyFlag) || sendsWrite(w)) {
				n++
			}
		}
	}
	return n
}

// isBodyFlag reports a gh api flag that sends a request body, in any of gh's spellings.
func isBodyFlag(a string) bool {
	for _, f := range []string{"--field", "--raw-field", "--input"} {
		if a == f || strings.HasPrefix(a, f+"=") {
			return true
		}
	}
	return a == "-f" || a == "-F" || strings.HasPrefix(a, "-f") || strings.HasPrefix(a, "-F")
}

// isFileInput reports a gh api flag that reads the body or a field from a file, whose contents the hook cannot see.
func isFileInput(a string) bool {
	return a == "--input" || strings.HasPrefix(a, "--input=")
}

// readsFile reports a gh api call that takes its body or a field from a file, whose contents the hook cannot see:
// --input, or a typed field whose value is @file (-F query=@q.graphql). A typed field with a plain value
// (-F owner=x) reads nothing.
func readsFile(w []string) bool {
	for i, a := range w {
		v, ok := "", false
		switch {
		case isFileInput(a):
			return true
		case (a == "-F" || a == "--field") && i+1 < len(w):
			v, ok = w[i+1], true
		case strings.HasPrefix(a, "--field="):
			v, ok = strings.TrimPrefix(a, "--field="), true
		case strings.HasPrefix(a, "-F") && len(a) > 2:
			v, ok = a[2:], true
		}
		if _, val, found := strings.Cut(v, "="); ok && found && strings.HasPrefix(val, "@") {
			return true
		}
	}
	return false
}

// sendsWrite reports a gh api call whose method writes.
func sendsWrite(w []string) bool {
	for i, a := range w {
		m := ""
		switch {
		case (a == "-X" || a == "--method") && i+1 < len(w):
			m = w[i+1]
		case strings.HasPrefix(a, "--method="):
			m = strings.TrimPrefix(a, "--method=")
		case strings.HasPrefix(a, "-X") && len(a) > 2:
			m = a[2:]
		}
		if m != "" && !strings.EqualFold(m, "GET") {
			return true
		}
	}
	return false
}

// WritesFiles reports whether a shell command writes files the way an edit does: a redirect into a file, a command
// that exists to change files, a formatter told to write, or code an interpreter runs from the command line. Builds,
// tests and linters are verification, not edits, even when they leave files behind; git and gh have their own checks.
func WritesFiles(in Input) bool {
	var args map[string]any
	if json.Unmarshal(in.Args, &args) != nil {
		return false
	}
	command := ""
	switch {
	case slices.Contains(shellTools, in.Tool):
		command = str(args["command"])
	case in.Tool == "run_tool" && slices.Contains(shellTools, str(args["name"])):
		if nested, ok := args["args"].(map[string]any); ok {
			command = str(nested["command"])
		}
	default:
		return false
	}
	for _, seg := range segments(strings.ReplaceAll(command, "\\\n", "")) {
		tokens, redirect := shellTokens(seg)
		if writesFile(tokens, redirect) {
			return true
		}
		if w := commandWords(seg); len(w) > 0 && editsByCommand(w) {
			return true
		}
	}
	return false
}

// fileCommands change files whatever their arguments.
var fileCommands = set("rm", "mv", "cp", "tee", "touch", "mkdir", "rmdir", "truncate", "dd", "install", "ln", "patch")

// editsByCommand reports a command that writes files: one of fileCommands, an archive tool that extracts or builds, an
// in-place sed or perl, a formatter told to write, or an interpreter running code given on the command line.
func editsByCommand(w []string) bool {
	has := func(flags ...string) bool {
		return slices.ContainsFunc(w[1:], func(a string) bool {
			return slices.ContainsFunc(flags, func(f string) bool { return a == f || strings.HasPrefix(a, f+"=") })
		})
	}
	switch name := w[0]; {
	case fileCommands[name]:
		return true
	case name == "tar":
		return !tarOnlyLists(w[1:])
	case name == "unzip":
		return !unzipOnlyReads(w[1:])
	case name == "sed":
		return has("--in-place") || inPlaceFlag(w[1:], "efl")
	case name == "perl":
		return inPlaceFlag(w[1:], "MmIeExCdD")
	case name == "gofmt" || name == "goimports" || name == "gofumpt":
		return has("-w")
	case name == "prettier" || name == "eslint":
		return has("--write", "--fix")
	case name == "black" || name == "ruff" && slices.Contains(w, "format"):
		// A formatter writes unless told only to check or show the diff.
		return !has("--check", "--diff", "--version", "--help", "-h")
	case name == "ruff":
		return has("--fix")
	case strings.HasPrefix(name, "python") || name == "node" || name == "ruby" || name == "deno" || name == "bun":
		return has("-c", "-e", "--eval")
	}
	return false
}

// inPlaceFlag reports an -i among clustered short flags (-i, -i.bak, -pi, -ni, -0777pi, -lpi): the letters are read up
// to the first one in stop, which takes a value of its own (perl -MList::Util has no -i). Digits are read past, since
// perl's -0 and -l take an optional number and the cluster goes on after it.
func inPlaceFlag(args []string, stop string) bool {
	for _, a := range args {
		if len(a) < 2 || a[0] != '-' || a[1] == '-' {
			continue
		}
		for _, c := range a[1:] {
			if c == 'i' {
				return true
			}
			if strings.ContainsRune(stop, c) || !unicode.IsLetter(c) && !unicode.IsDigit(c) {
				break
			}
		}
	}
	return false
}

// tarOnlyLists reports a tar call that only lists an archive: t (or --list) and none of the modes that write.
func tarOnlyLists(args []string) bool {
	lists := false
	for i, a := range args {
		switch {
		case a == "--list":
			lists = true
		case strings.HasPrefix(a, "--"):
			if slices.Contains([]string{"--extract", "--get", "--create", "--append", "--update", "--delete", "--concatenate"}, strings.Split(a, "=")[0]) {
				return false
			}
		case strings.HasPrefix(a, "-") || i == 0:
			// The first word may be the old-style bundle without a dash: tar tf a.tar.
			letters := strings.TrimPrefix(a, "-")
			if strings.ContainsAny(letters, "xcruA") {
				return false
			}
			lists = lists || strings.ContainsRune(letters, 't')
		}
	}
	return lists
}

// unzipOnlyReads reports an unzip call that lists, tests, prints or shows the comment of an archive instead of
// extracting it. Only option words count: the directory of -d (attached or not) and the patterns after -x are paths,
// whatever letters they hold.
func unzipOnlyReads(args []string) bool {
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "-x":
			return false
		case a == "-d":
			i++
		case strings.HasPrefix(a, "-d"):
		case a == "-v" || len(a) > 1 && a[0] == '-' && a[1] != '-' && strings.ContainsAny(a[1:], "ltZpz"):
			return true
		}
	}
	return false
}

// shellCommands are the words of each command a tool call runs, through a shell, Empryo's git tool, a shell run
// through run_tool, or a script's literal api.run and api.tool calls; none for any other tool.
func shellCommands(in Input) [][]string {
	var args map[string]any
	if json.Unmarshal(in.Args, &args) != nil {
		return nil
	}
	var commands []string
	switch {
	case slices.Contains(shellTools, in.Tool):
		commands = []string{str(args["command"])}
	case in.Tool == "Git" || in.Tool == "git":
		commands = []string{gitCommand(args)}
	case in.Tool == "run_tool" && slices.Contains(shellTools, str(args["name"])):
		if nested, ok := args["args"].(map[string]any); ok {
			commands = []string{str(nested["command"])}
		}
	case nestedName(in.Tool, in.Args) == "code_script":
		commands = ScriptCommands(scriptCode(in))
	default:
		return nil
	}
	var out [][]string
	for _, command := range commands {
		for _, seg := range segments(strings.ReplaceAll(command, "\\\n", "")) {
			out = append(out, commandWords(seg))
		}
	}
	return out
}

// ScriptCommands are the shell commands a script runs through literal api.run and api.tool calls. A script whose
// commands cannot be read is refused by the guard outside review mode (checkScript), so the literal ones are all.
func ScriptCommands(code string) []string {
	plain := blankJS(code)
	nocomments := stripComments(code)
	var out []string
	for _, c := range scriptCall.FindAllStringSubmatchIndex(plain, -1) {
		if cmd, ok := scriptCommand(nocomments, plain[c[2]:c[3]], c[1]); ok && cmd != "" {
			out = append(out, cmd)
		}
	}
	return out
}

// The answers that let the agent go on: "commit" commits, "push" commits and pushes.
const (
	AnswerCommit = "commit"
	AnswerPush   = "push"
	AnswerPR     = "pr"          // open the drafted pull request
	AnswerPost   = "post"        // post the reply just shown
	posted       = "\x00posted"  // a reply went up since: never a pick, so it never matches one
	skipped      = "\x00skipped" // the user skipped a question
)

// CommitAllowed reports whether the answers let the agent commit, and push.
func CommitAllowed(answers []string) (commit, push bool) {
	push = slices.Contains(answers, AnswerPush)
	return push || slices.Contains(answers, AnswerCommit), push
}

// PRAllowed reports whether the answers let the agent open the pull request.
func PRAllowed(answers []string) bool { return slices.Contains(answers, AnswerPR) }

// PostAllowed reports whether the user's latest answer was to post: each reply is asked about on its own.
func PostAllowed(answers []string) bool {
	return len(answers) > 0 && answers[len(answers)-1] == AnswerPost
}

// SessionFacts is what a session's transcript says about the agent's work so far. Only calls that finished count:
// Empryo writes a call's start before the hook runs, so the call being decided, and any running beside it, are not
// yet part of what happened.
type SessionFacts struct {
	// Answers are the picks since the agent's last edit, with a marker for each reply posted since.
	Answers []string
	// Held are the earlier picks, each with the calls since that could have changed files. A call is judged by its text,
	// which cannot tell a script that only reads from one that writes, so whether the pick still stands is for the file
	// system to say (see Standing).
	Held   []HeldPick
	Edited bool // the agent has edited a file
	// Unwalked are the edits since the user last answered the walk-through question. They say what a call could have
	// changed, not what it did: a script or a shell command writes where only the file system can tell.
	Unwalked []FileEdit
	// PlanAnswer is the latest pick from a plan question: go, correct or stop.
	PlanAnswer string
	// ExpertGranted is an "expert" pick since the last hand-off to the expert: each pick covers one.
	ExpertGranted bool
	// WalkthroughRefusals counts the ends of reply refused since the last edit for want of the walk-through question.
	WalkthroughRefusals int
	// LastQuestion and LastAnswer are the latest ask_user question the user answered, and the pick.
	LastQuestion, LastAnswer string
	prOpened                 bool // the "pr" pick opened its pull request
}

// HeldPick is a pick made before calls that could have changed files.
type HeldPick struct {
	Answer string
	Since  []FileEdit
}

// Standing are the picks that count now: those since the last edit, and the earlier ones whose later edits changed
// nothing, as changed tells.
func (f SessionFacts) Standing(changed func([]FileEdit) bool) []string {
	var out []string
	last, stands := -1, false
	for _, h := range f.Held {
		// Every held pick gets each later edit (hold), so as many edits means the same ones: one look at the files does.
		if len(h.Since) != last {
			last, stands = len(h.Since), !changed(h.Since)
		}
		if stands {
			out = append(out, h.Answer)
		}
	}
	return append(out, f.Answers...)
}

// FileEdit is one call that could have changed files: the file an edit tool names, or "" when only the time it ran can
// tell, From its start To its end. A zero From is an unknown time; a zero To, a call still running.
type FileEdit struct {
	Path     string
	From, To time.Time
}

// EditedPath is the file an edit tool's call names, "" for any other call or when it names none.
func EditedPath(in Input) string {
	if !slices.Contains(editTools, nestedName(in.Tool, in.Args)) {
		return ""
	}
	var args map[string]any
	if json.Unmarshal(nestedArgs(in.Tool, in.Args), &args) != nil {
		return ""
	}
	return cmp.Or(str(args["path"]), str(args["file_path"]), str(args["file"]))
}

// walkthroughRefusal marks the guard's refusal of an end of reply that skipped the walk-through question.
const walkthroughRefusal = "have not asked the user to walk through them"

// ReadSessionFacts reads the transcript at path; ok is false when it cannot be read. current is the call being
// decided: its own start, when Empryo wrote it already, is no earlier work. Every other call still running counts as
// done, so two calls side by side never share one answer.
func ReadSessionFacts(path string, current ...Input) (facts SessionFacts, ok bool) {
	if path == "" {
		return SessionFacts{}, false
	}
	f, err := os.Open(path) //nolint:gosec // the session's own transcript, named by Empryo
	if err != nil {
		return SessionFacts{}, false
	}
	defer f.Close() //nolint:errcheck // read only
	started := map[string]Input{}
	since := map[string]time.Time{}
	turnOf := map[string][2]string{}
	var order []string
	// A call cut off with its turn never logs an end. It is over when its tab's next turn begins: left running, it would
	// undo every answer the user gives from then on.
	settle := func(tab, turn string, at time.Time) {
		order = slices.DeleteFunc(order, func(id string) bool {
			in, running := started[id]
			if !running {
				return true
			}
			if turn == "" || turnOf[id][0] != tab || turnOf[id][1] == turn {
				return false
			}
			delete(started, id)
			facts.took(in, "", since[id], at)
			facts.edited(in, since[id], at)
			return true
		})
	}
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 64<<20) //nolint:mnd // a line holds a whole turn
	for sc.Scan() {
		var r struct {
			K      string          `json:"k"`
			TS     int64           `json:"ts"`
			Tab    string          `json:"tabId"`      //nolint:tagliatelle // Empryo's transcript keys
			Turn   string          `json:"turnId"`     //nolint:tagliatelle // Empryo's transcript keys
			ID     string          `json:"toolCallId"` //nolint:tagliatelle // Empryo's transcript keys
			Name   string          `json:"name"`
			Args   json.RawMessage `json:"args"`
			Output struct {
				Type  string `json:"type"`
				Value string `json:"value"`
			} `json:"output"`
		}
		if json.Unmarshal(sc.Bytes(), &r) != nil {
			continue
		}
		switch r.K {
		case "tool-start":
			settle(r.Tab, r.Turn, stamp(r.TS))
			turnOf[r.ID] = [2]string{r.Tab, r.Turn}
			started[r.ID] = Input{Tool: r.Name, Args: r.Args}
			since[r.ID] = stamp(r.TS)
			order = append(order, r.ID)
		case "tool-end":
			in, found := started[r.ID]
			if !found {
				continue
			}
			delete(started, r.ID)
			if r.Output.Type == "error-text" {
				if EndsReply(in) && strings.Contains(r.Output.Value, walkthroughRefusal) {
					facts.WalkthroughRefusals++
				}
				continue // refused by a hook, or failed: it edited, posted and handed off nothing
			}
			end := stamp(r.TS)
			if strings.Contains(r.Output.Value, "Background job job-") {
				end = time.Time{} // it went on in the background: when it ends is not known here
			}
			facts.took(in, r.Output.Value, since[r.ID], end)
			facts.edited(in, since[r.ID], end)
		}
	}
	// Calls still running: the one being decided is skipped once, the others count as done.
	skipped := len(current) == 0
	for _, id := range order {
		in, running := started[id]
		if !running {
			continue
		}
		// Matched by its arguments: the hook names some tools as Claude Code does (dispatch arrives as Agent).
		if !skipped && loggedAs(nestedArgs(in.Tool, in.Args), nestedArgs(current[0].Tool, current[0].Args)) {
			skipped = true
			continue
		}
		facts.took(in, "", since[id], time.Time{})
		facts.edited(in, since[id], time.Time{})
	}
	return facts, sc.Err() == nil
}

// stamp is a transcript's time in milliseconds, zero when it has none.
func stamp(ms int64) time.Time {
	if ms <= 0 {
		return time.Time{}
	}
	return time.UnixMilli(ms)
}

// edited keeps the edits the user has not been asked about; the answer to the walk-through question clears them.
func (f *SessionFacts) edited(in Input, from, to time.Time) {
	switch {
	case Edits(in):
		f.Unwalked = append(f.Unwalked, FileEdit{Path: EditedPath(in), From: from, To: to})
	case !f.WalkthroughDue():
		f.Unwalked = nil
	}
}

// loggedAs reports whether logged is how the transcript shows the arguments args, whatever the order of their keys.
// Empryo cuts a long text there and says how much is missing.
func loggedAs(logged, args json.RawMessage) bool {
	var x, y any
	if json.Unmarshal(logged, &x) != nil || json.Unmarshal(args, &y) != nil {
		return string(logged) == string(args)
	}
	return sameLogged(x, y)
}

// cutText is the end of a text the transcript cut short: "… (+558 chars)".
var cutText = regexp.MustCompile(`… \(\+\d+ chars\)$`)

func sameLogged(logged, full any) bool {
	switch l := logged.(type) {
	case string:
		f, ok := full.(string)
		if !ok {
			return false
		}
		cut := cutText.FindStringIndex(l)
		return l == f || cut != nil && len(f) > cut[0] && strings.HasPrefix(f, l[:cut[0]])
	case map[string]any:
		f, ok := full.(map[string]any)
		if !ok || len(l) != len(f) {
			return false
		}
		for k, v := range l {
			if w, found := f[k]; !found || !sameLogged(v, w) {
				return false
			}
		}
		return true
	case []any:
		f, ok := full.([]any)
		return ok && slices.EqualFunc(l, f, sameLogged)
	}
	return reflect.DeepEqual(logged, full)
}

// pickOf is what the user picked in an ask_user call, by its value. An option worded as codeforge asks for it counts as
// that pick whatever value the agent gave it.
func pickOf(in Input, value string) string {
	var a struct {
		Options []struct {
			Label string `json:"label"`
			Value string `json:"value"`
		} `json:"options"`
	}
	_ = json.Unmarshal(nestedArgs(in.Tool, in.Args), &a) //nolint:errcheck // a question without options has no labels
	for _, o := range a.Options {
		if o.Value != value {
			continue
		}
		switch strings.ToLower(strings.TrimSpace(o.Label)) {
		case "commit and push":
			return AnswerPush
		case "commit only":
			return AnswerCommit
		case "open the draft pr":
			return AnswerPR
		case "post it":
			return AnswerPost
		}
	}
	return value
}

// askLabels are the option labels of an ask_user call, lower case.
func askLabels(in Input) []string {
	var a struct {
		Options []struct {
			Label string `json:"label"`
		} `json:"options"`
	}
	_ = json.Unmarshal(nestedArgs(in.Tool, in.Args), &a) //nolint:errcheck // a question without options has no labels
	out := make([]string, len(a.Options))
	for i, o := range a.Options {
		out[i] = strings.ToLower(o.Label)
	}
	return out
}

// runToolNote is the line Empryo adds to the answer of a question asked through run_tool.
const runToolNote = "\n[ask_user is in your tool list"

// took records one call: an answer, or what an edit, a post or a hand-off used up. A call can do several at once.
func (f *SessionFacts) took(in Input, output string, from, to time.Time) {
	if nestedName(in.Tool, in.Args) == "ask_user" {
		v, picked := strings.CutPrefix(output, "User selected: ")
		if !picked {
			if strings.Contains(output, "skipped") {
				f.Answers = append(f.Answers, skipped) // the user saw the question and put it aside
			}
			return
		}
		v, _, _ = strings.Cut(v, runToolNote)
		v = pickOf(in, strings.TrimSpace(v))
		f.Answers = append(f.Answers, v)
		switch v {
		case AnswerPR:
			f.prOpened = false
		case AnswerPush, AnswerCommit:
			// The new pick is about the change as it is now, and decides alone: an older "push" never widens a "commit".
			f.Held = slices.DeleteFunc(f.Held, func(h HeldPick) bool { return h.Answer == AnswerPush || h.Answer == AnswerCommit })
		}
		var q struct {
			Question string `json:"question"`
		}
		_ = json.Unmarshal(nestedArgs(in.Tool, in.Args), &q) //nolint:errcheck // a question without text names nothing
		f.LastQuestion, f.LastAnswer = q.Question, v
		// The plan and hand-off answers count only from their own questions, told by their options.
		labels := askLabels(in)
		switch {
		case (v == "go" || v == "correct" || v == "stop") && slices.Contains(labels, "go ahead"):
			f.PlanAnswer = v
		case v == "expert" && slices.Contains(labels, "hand it over"):
			f.ExpertGranted = true
		}
		return
	}
	if isGateDecision(in) {
		f.LastAnswer = "" // one pick covers one run of the command
	}
	if Edits(in) {
		f.Edited = true
		f.hold(FileEdit{Path: EditedPath(in), From: from, To: to})
		f.WalkthroughRefusals = 0
	} else if writesOnlyScratch(in) {
		// The text of a reply can come from a scratch file, and it goes up at once: a pick covers the text shown with it.
		f.Answers = slices.DeleteFunc(f.Answers, func(a string) bool { return a == AnswerPost })
		f.Held = slices.DeleteFunc(f.Held, func(h HeldPick) bool { return h.Answer == AnswerPost })
	}
	if OpensPR(in) {
		f.prOpened = true
	}
	for range Posts(in) {
		f.Answers = append(f.Answers, posted) // a "post" answer covers one reply, the one that went up
	}
	if ExpertHandOffs(in) > 0 {
		f.ExpertGranted = false
	}
}

// hold sets the answers so far aside: they were about the change before edit, if edit changed it.
func (f *SessionFacts) hold(edit FileEdit) {
	for _, a := range f.Answers {
		if a != AnswerPR || !f.prOpened { // a pick that opened its pull request does not open the next change's
			f.Held = append(f.Held, HeldPick{Answer: a})
		}
	}
	f.Answers = nil
	for i := range f.Held {
		f.Held[i].Since = append(f.Held[i].Since, edit)
	}
}

// nestedName is the tool a call runs: itself, or the one it names through run_tool.
func nestedName(name string, args json.RawMessage) string {
	if name != "run_tool" {
		return name
	}
	var nested struct {
		Name string `json:"name"`
	}
	_ = json.Unmarshal(args, &nested) //nolint:errcheck // an unreadable call names nothing
	return nested.Name
}

// nestedArgs are the arguments of the tool a call runs, through run_tool or not.
func nestedArgs(name string, args json.RawMessage) json.RawMessage {
	if name != "run_tool" {
		return args
	}
	var nested struct {
		Args json.RawMessage `json:"args"`
	}
	_ = json.Unmarshal(args, &nested) //nolint:errcheck // an unreadable call has no arguments
	return nested.Args
}

// scriptCode is the code of a code_script call, "" for any other tool.
func scriptCode(in Input) string {
	if nestedName(in.Tool, in.Args) != "code_script" {
		return ""
	}
	var a struct {
		Code string `json:"code"`
	}
	_ = json.Unmarshal(nestedArgs(in.Tool, in.Args), &a) //nolint:errcheck // an unreadable script has no code
	return a.Code
}

// Edits reports whether a tool call edits a file: an edit tool, directly or through run_tool, a shell command that
// writes files, or a script that could.
// A script is not parsed: JavaScript reaches the same call in too many spellings (api?.edit, api['edit'], an alias, a
// template). Any script that names edit, or an edit tool, counts as one; the cost of a wrong guess is a question.
//
// A call that writes only Empryo's scratch folder is no edit: nothing there is part of the change.
func Edits(in Input) bool {
	if writesOnlyScratch(in) {
		return false
	}
	if slices.Contains(editTools, nestedName(in.Tool, in.Args)) || WritesFiles(in) {
		return true
	}
	code := scriptCode(in)
	if code == "" {
		return false
	}
	if scriptEdit.MatchString(code) {
		return true
	}
	return slices.ContainsFunc(editTools, func(t string) bool { return strings.Contains(code, t) })
}

var scriptEdit = regexp.MustCompile(`\bedit\b`)

// DispatchesExpert reports whether a tool call hands work to the codeforge-expert agent.
func DispatchesExpert(in Input) bool { return ExpertHandOffs(in) > 0 }

// ExpertHandOffs counts the hand-offs to codeforge-expert in a tool call: each agent, profile or subagent_type field
// naming it, and a switch of the tab to it (profiles select), directly, through run_tool, or from a script. A task that
// only mentions it hands nothing over.
func ExpertHandOffs(in Input) int {
	name := nestedName(in.Tool, in.Args)
	if name == "code_script" {
		return expertInScript(scriptCode(in))
	}
	var v any
	if json.Unmarshal(nestedArgs(in.Tool, in.Args), &v) != nil {
		return 0
	}
	n := countExpert(v)
	if m, ok := v.(map[string]any); ok && name == "profiles" && m["action"] == "select" && m["name"] == "codeforge-expert" {
		n++
	}
	return n
}

// countExpert counts agent, profile or subagent_type fields naming codeforge-expert anywhere in v.
func countExpert(v any) int {
	n := 0
	switch x := v.(type) {
	case map[string]any:
		for k, e := range x {
			if s, ok := e.(string); ok && s == "codeforge-expert" && (k == "agent" || k == "profile" || k == "subagent_type") {
				n++
			}
			n += countExpert(e)
		}
	case []any:
		for _, e := range x {
			n += countExpert(e)
		}
	}
	return n
}

// expertInScript counts the hand-offs to codeforge-expert a script could make: every place it names the agent. A
// script is not parsed (see Edits), so the name anywhere counts, a mention in text too; such a script asks first.
func expertInScript(code string) int { return strings.Count(code, "codeforge-expert") }

// walkthroughPicks are the answers to the walk-through question.
var walkthroughPicks = []string{"open", AnswerPush, AnswerCommit, "wait", skipped}

// WalkthroughDue reports whether the agent edited files since the user last answered the walk-through question (or
// skipped a question), so the reply must not end before it is asked.
func (f SessionFacts) WalkthroughDue() bool {
	return f.Edited && !slices.ContainsFunc(f.Answers, func(a string) bool { return slices.Contains(walkthroughPicks, a) })
}

// EndsReply reports whether a tool call ends the agent's reply.
func EndsReply(in Input) bool { return nestedName(in.Tool, in.Args) == "final_response" }

// GateCommandApproved reports whether a tool call runs only "codeforge gate accept …" or "codeforge gate reset", and
// the user's latest answer picked it from a question that showed that exact command: the user's own decision, made in
// the session instead of their terminal.
func GateCommandApproved(in Input, f SessionFacts) bool {
	cmds := shellCommands(in)
	if len(cmds) != 1 || len(cmds[0]) < 3 || cmds[0][0] != "codeforge" {
		return false
	}
	w := cmds[0]
	if expandsArgs(w) || slices.ContainsFunc(w, func(a string) bool { return strings.ContainsAny(a, "$`*?[{~") }) {
		return false // what runs would not be what the question showed
	}
	want := userDecision(w)
	if want == "set" {
		// A role and its models, no flag: the picker needs a person, and a flag is refused when it runs anyway.
		if len(w) < 5 || slices.ContainsFunc(w[3:], func(a string) bool { return strings.HasPrefix(a, "-") }) {
			return false
		}
		// Several fixes may be offered in one question, so the pick itself names the command: its value is it.
		want = strings.Join(w, " ")
	}
	cmd := strings.Join(w, " ")
	answer := strings.Join(strings.Fields(f.LastAnswer), " ")
	if want != "" && answer == cmd {
		// The pick's own value is the whole command: what runs is exactly what the user picked, however long the
		// question was (Empryo keeps only its first 400 characters, so a command further down can not be found there).
		return true
	}
	if want == "" || want == "cmd" || answer != want {
		return false
	}
	// The whole command, not a shorter one inside it: what follows it in the question ends it.
	q := strings.Join(strings.Fields(f.LastQuestion), " ")
	for i := strings.Index(q, cmd); i >= 0; {
		rest := q[i+len(cmd):]
		if rest == "" || strings.ContainsRune(".\"'`)?", rune(rest[0])) {
			return true
		}
		next := strings.Index(q[i+1:], cmd)
		if next < 0 {
			break
		}
		i += next + 1
	}
	return false
}

// userDecision names a codeforge command that is the user's decision, which the agent runs once the user picked it
// from a question: "accept" and "reset" for the gate (whose older questions answered with that word), "set" for models
// set (model set too), "cmd" for the rest, whose pick must be the exact command. "" for any other command. A learn
// command naming a session is never one: codeforge names the session itself.
func userDecision(w []string) string {
	if len(w) < 3 || w[0] != "codeforge" {
		return ""
	}
	switch {
	case w[1] == "gate" && (w[2] == "accept" || w[2] == "reset"):
		return w[2]
	case (w[1] == "models" || w[1] == "model") && w[2] == "set": // the picker too, which only a person can work
		return "set"
	case w[1] == "gate" && w[2] == "unaccept",
		w[1] == "review" && (w[2] == "accept" || w[2] == "unaccept"),
		w[1] == "learn" && slices.Contains([]string{"accept", "dismiss", "forget", "revert"}, w[2]) &&
			!slices.ContainsFunc(w, func(a string) bool { return strings.HasPrefix(a, "--session") || a == "-s" }):
		return "cmd"
	}
	return ""
}

// isGateDecision reports a call that ran one of the user's decisions picked from a question.
func isGateDecision(in Input) bool {
	for _, w := range shellCommands(in) {
		if userDecision(w) != "" {
			return true
		}
	}
	return false
}

// SetsModels reports whether a tool call changes which model does what: codeforge models set, in any form.
func SetsModels(in Input) bool {
	for _, w := range shellCommands(in) {
		if userDecision(w) == "set" {
			return true
		}
	}
	return false
}

// UserPicked reports a call a pick could approve: one codeforge command that is the user's decision (see userDecision),
// alone on the line and with nothing the shell would expand.
func UserPicked(in Input) bool {
	cmds := shellCommands(in)
	if len(cmds) != 1 || userDecision(cmds[0]) == "" || expandsArgs(cmds[0]) {
		return false
	}
	return !slices.ContainsFunc(cmds[0], func(a string) bool { return strings.ContainsAny(a, "$`*?[{~") })
}
