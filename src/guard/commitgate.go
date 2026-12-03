package guard

import (
	"bufio"
	"encoding/json"
	"os"
	"slices"
	"strings"
)

// The walk-through gate: in chat, work and ticket sessions the agent commits or pushes only after the user picked
// "Commit and push" or "Commit only" from an ask_user question, after the agent's last edit. A "commit" typed in the
// chat is a request to be asked, never the answer; the session's transcript says which questions were answered how.

// GitWrites reports whether a tool call commits or pushes with git, through a shell, Empryo's git tool, or a shell
// run through run_tool.
func GitWrites(in Input) (commit, push bool) {
	for _, w := range shellCommands(in) {
		if len(w) < 2 || w[0] != "git" {
			continue
		}
		switch w[1] {
		case "commit", "merge", "cherry-pick", "revert", "am":
			commit = true
		case "push":
			push = true
		}
	}
	return commit, push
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

// PostsReply reports whether a tool call posts on a pull request: a reply in a review thread through gh api, or a PR
// comment.
func PostsReply(in Input) bool {
	for _, w := range shellCommands(in) {
		switch {
		case len(w) >= 3 && w[0] == "gh" && w[1] == "pr" && (w[2] == "comment" || w[2] == "review"):
			return true
		case len(w) >= 3 && w[0] == "gh" && w[1] == "api" && w[2] == "graphql":
			if slices.ContainsFunc(w, func(a string) bool { return strings.Contains(strings.ToLower(a), "mutation") }) {
				return true // a reply or comment can be posted through any mutation
			}
		case len(w) >= 2 && w[0] == "gh" && w[1] == "api":
			for _, a := range w[2:] {
				if strings.Contains(a, "/replies") || strings.Contains(a, "/comments") && slices.ContainsFunc(w, isBodyFlag) {
					return true
				}
			}
		}
	}
	return false
}

func isBodyFlag(a string) bool {
	return slices.Contains([]string{"-f", "-F", "--field", "--raw-field", "--input"}, a) || strings.HasPrefix(a, "-f") || strings.HasPrefix(a, "-F")
}

// shellCommands are the words of each command a tool call runs, through a shell, Empryo's git tool, or a shell run
// through run_tool; none for any other tool.
func shellCommands(in Input) [][]string {
	var args map[string]any
	if json.Unmarshal(in.Args, &args) != nil {
		return nil
	}
	var command string
	switch {
	case slices.Contains(shellTools, in.Tool):
		command = str(args["command"])
	case in.Tool == "Git" || in.Tool == "git":
		command = gitCommand(args)
	case in.Tool == "run_tool" && slices.Contains(shellTools, str(args["name"])):
		if nested, ok := args["args"].(map[string]any); ok {
			command = str(nested["command"])
		}
	default:
		return nil
	}
	command = strings.ReplaceAll(command, "\\\n", "")
	var out [][]string
	for _, seg := range segments(command) {
		out = append(out, commandWords(seg))
	}
	return out
}

// The answers that let the agent go on: "commit" commits, "push" commits and pushes.
const (
	AnswerCommit = "commit"
	AnswerPush   = "push"
	AnswerPR     = "pr"         // open the drafted pull request
	AnswerPost   = "post"       // post the reply just shown
	posted       = "\x00posted" // a reply went up since: never a pick, so it never matches one
)

// WalkthroughAnswers are the user's picks from ask_user questions since the agent's last edit in the transcript at
// path: when the change was last touched, every earlier answer is about another change. ok is false when the
// transcript cannot be read.
func WalkthroughAnswers(path string) (answers []string, ok bool) {
	f, err := os.Open(path) //nolint:gosec // the session's own transcript, named by Empryo
	if err != nil {
		return nil, false
	}
	defer f.Close() //nolint:errcheck // read only
	type record struct {
		K      string          `json:"k"`
		ID     string          `json:"toolCallId"` //nolint:tagliatelle // Empryo's transcript keys
		Name   string          `json:"name"`
		Args   json.RawMessage `json:"args"`
		Output struct {
			Value string `json:"value"`
		} `json:"output"`
	}
	asks := map[string]bool{}
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 64<<20) //nolint:mnd // a line holds a whole turn
	for sc.Scan() {
		var r record
		if json.Unmarshal(sc.Bytes(), &r) != nil {
			continue
		}
		switch r.K {
		case "tool-start":
			name := r.Name
			if name == "run_tool" {
				var nested struct {
					Name string `json:"name"`
				}
				_ = json.Unmarshal(r.Args, &nested) //nolint:errcheck // an unreadable call names nothing
				name = nested.Name
			}
			switch {
			case name == "ask_user":
				asks[r.ID] = true
			case slices.Contains(editTools, name):
				answers = nil // the change moved on: earlier answers were about what it was
			case PostsReply(Input{Tool: r.Name, Args: r.Args}):
				answers = append(answers, posted) // a "post" answer covers one reply, the one that went up
			}
		case "tool-end":
			if asks[r.ID] {
				if v, found := strings.CutPrefix(r.Output.Value, "User selected: "); found {
					answers = append(answers, strings.TrimSpace(v))
				}
			}
		}
	}
	return answers, sc.Err() == nil
}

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
