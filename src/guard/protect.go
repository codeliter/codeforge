package guard

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// readTools never write, so they may look at protected files.
var readTools = []string{"read", "Read", "grep", "Grep", "Glob", "find", "navigate", "list_dir", "LS"}

var (
	hookConfigDirs  = []string{".empryo", ".claude", ".codex", ".copilot"}
	hookConfigFiles = []string{"hooks.json", "config.json", "settings.json", "settings.local.json", "config.toml"}
)

// protectedPath reports files that would let the agent approve itself or switch the guard off:
// codeforge's own state and any agent config that can disable hooks.
func protectedPath(p, cwd, home string) bool {
	p = expand(p, home)
	if !filepath.IsAbs(p) {
		p = filepath.Join(cwd, p)
	}
	p = filepath.Clean(p)

	if home != "" {
		cf := filepath.Join(home, ".codeforge")
		if p == cf || strings.HasPrefix(p, cf+string(filepath.Separator)) {
			return true
		}
	}

	if home != "" && p == filepath.Join(home, ".empryo", "bin", "gh") {
		return true
	}
	// Git hooks and repository config run code outside the agent's tool calls, so the agent may not write them.
	if filepath.Base(p) == "config" && filepath.Base(filepath.Dir(p)) == ".git" || strings.Contains(filepath.ToSlash(p), "/.git/hooks/") {
		return true
	}

	dir := filepath.Base(filepath.Dir(p))
	if dir == ".codeforge" && slices.Contains([]string{"config.yaml", "config.yml", "config.json"}, filepath.Base(p)) {
		return true
	}
	return slices.Contains(hookConfigDirs, dir) && slices.Contains(hookConfigFiles, filepath.Base(p)) ||
		slices.Contains(hookConfigDirs, dir) && strings.HasPrefix(filepath.Base(filepath.Dir(filepath.Dir(p))), ".") && filepath.Base(p) == "hooks.json" ||
		strings.Contains(filepath.ToSlash(p), "/.empryo/hooks/") ||
		strings.Contains(filepath.ToSlash(p), "/.copilot/hooks/") || strings.Contains(filepath.ToSlash(p), "/.github/hooks/")
}

func expand(p, home string) string {
	switch {
	case p == "~" || p == "$HOME" || p == "${HOME}":
		return home
	case strings.HasPrefix(p, "~/"):
		return filepath.Join(home, p[2:])
	case strings.HasPrefix(p, "$HOME/"):
		return filepath.Join(home, p[len("$HOME/"):])
	case strings.HasPrefix(p, "${HOME}/"):
		return filepath.Join(home, p[len("${HOME}/"):])
	}
	return p
}

// checkProtected blocks any non-read tool that touches a protected path, in every mode.
func checkProtected(in Input) []Finding {
	if slices.Contains(readTools, in.Tool) {
		return nil
	}

	home, err := os.UserHomeDir()
	if err != nil {
		home = ""
	}

	for _, p := range in.Paths {
		if protectedPath(p, in.Cwd, home) || protectedAncestor(p, in.Cwd, home) {
			return []Finding{{RuleSelf, "touches " + p + ", which controls codeforge's settings or the guard itself"}}
		}
		// Moving .git away would leave its config and hooks unprotected, so file-level commands may not move,
		// copy over or remove it. Git commands themselves are unaffected.
		if filepath.Base(filepath.Clean(p)) == ".git" && movesFiles(in) {
			return []Finding{{RuleSelf, "moving or removing " + p + " would expose its hooks and config"}}
		}
	}
	return nil
}

func movesFiles(in Input) bool {
	if !slices.Contains(shellTools, in.Tool) {
		return false
	}
	var args map[string]any
	if json.Unmarshal(in.Args, &args) != nil {
		return true
	}
	for _, seg := range segments(str(args["command"])) {
		if w := commandWords(seg); len(w) > 0 && slices.Contains([]string{"mv", "cp", "rm", "ln", "rsync", "rmdir", "install", "ditto"}, w[0]) {
			return true
		}
	}
	return false
}

// protectedAncestor catches moving or deleting a folder that holds enforcement files, such as ~/.empryo/bin.
func protectedAncestor(p, cwd, home string) bool {
	p = expand(p, home)
	if !filepath.IsAbs(p) {
		p = filepath.Join(cwd, p)
	}
	p = filepath.Clean(p)

	// Project-local folders that hold hook config or git hooks, wherever the repository is.
	switch filepath.Base(p) {
	case ".empryo", ".claude", ".codex", ".copilot", ".github":
		return true
	case "hooks":
		parent := filepath.Base(filepath.Dir(p))
		return parent == ".git" || parent == ".github" || parent == ".copilot" || parent == ".empryo"
	}

	if home == "" {
		return false
	}
	for _, f := range []string{
		filepath.Join(home, ".empryo", "bin", "gh"),
		filepath.Join(home, ".empryo", "hooks.json"),
		filepath.Join(home, ".empryo", "config.json"),
		filepath.Join(home, ".codeforge", "state.json"),
	} {
		if p != f && strings.HasPrefix(f, p+string(filepath.Separator)) {
			return true
		}
	}
	return false
}

// sessionLog reports a session's event log: Empryo's record of the user's answers, which the hooks trust.
func sessionLog(p string) bool {
	return strings.Contains(filepath.ToSlash(p), "/.empryo/sessions/")
}

// ProtectedWrite reports a call, in any mode, that would write what the guard trusts: a session's log, where the user's
// answers are (transcript true), or codeforge's own state and the hook settings that keep the guard on. A shell or git
// call that only reads them is not one; any other tool that names them is, so the check fails closed.
func ProtectedWrite(in Input) (reason string, transcript bool) {
	if slices.Contains(readTools, in.Tool) {
		return "", false
	}
	home, err := os.UserHomeDir()
	if err != nil {
		home = ""
	}
	var hit string
	for _, p := range in.Paths {
		abs := expand(p, home)
		if !filepath.IsAbs(abs) {
			abs = filepath.Join(in.Cwd, abs)
		}
		switch {
		case sessionLog(filepath.Clean(abs)):
			hit, transcript = p, true
		case hit == "" && (protectedPath(p, in.Cwd, home) || protectedAncestor(p, in.Cwd, home)):
			hit = p
		}
		if transcript {
			break
		}
	}
	// A path built at run time, or a call whose paths Empryo does not list (run_tool, a script), is judged by the places its text
	// spells out.
	if hit == "" && (in.Tool == "run_tool" || in.Tool == "code_script" || slices.ContainsFunc(in.Paths, builtAtRunTime) || hidesPaths(in)) {
		hit, transcript = namedInCommand(in)
	}
	if hit == "" || onlyReads(in) {
		return "", false
	}
	if transcript {
		return "writes " + hit + ", the session's log of the user's answers", true
	}
	return "writes " + hit + ", which controls codeforge's settings or the guard itself", false
}

// MayWriteUnlisted reports a call that can write files Empryo does not list in tool_paths: a shell or git command, a
// script, or a tool run through run_tool.
func MayWriteUnlisted(in Input) bool {
	return slices.Contains(shellTools, in.Tool) || in.Tool == "Git" || in.Tool == "git" || in.Tool == "code_script" || in.Tool == "run_tool"
}

// pathWord is a word of a command or script that could name a file.
var pathWord = regexp.MustCompile(`[\p{L}\p{N}_./@+~-]+`)

// CheckWrite reports the first file of the call, relative to the repository root, that isCheck calls a check file: one
// that decides whether a change passes, such as CI or an acceptance test. The listed paths count, and for a call that
// may write unlisted files, every word of its command, script or nested arguments that could be a path, so an
// `echo x > .github/workflows/ci.yml` or a script's edit is caught when Empryo lists nothing. A read, or a shell or git
// call that only reads, writes none. Paths outside root are not the repository's checks.
func CheckWrite(in Input, root string, isCheck func(rel string) bool) string {
	if slices.Contains(readTools, in.Tool) || root == "" {
		return ""
	}
	home, err := os.UserHomeDir()
	if err != nil {
		home = ""
	}
	candidates := slices.Clone(in.Paths)
	if MayWriteUnlisted(in) {
		candidates = append(candidates, callWords(in)...)
	}
	hit := ""
	for _, p := range candidates {
		rel, ok := repoRelative(p, in.Cwd, root, home)
		if !ok {
			continue
		}
		// A bare directory (rm -r tests/acceptance) holds the files a "dir/" pattern names.
		if isCheck(rel) || isCheck(strings.TrimSuffix(rel, "/")+"/x") {
			hit = rel
			break
		}
	}
	if hit == "" || onlyReads(in) {
		return ""
	}
	return hit
}

// messageFlagsFor are the flags that take prose, not a file, in the command words w: the message of git commit, tag and
// merge, and the title, body and notes of gh's PRs, issues and releases. Elsewhere the same letters mean other things
// (git checkout -m is --merge), so no other command has any.
func messageFlagsFor(w []string) []string {
	switch {
	case len(w) > 1 && w[0] == "git" && slices.Contains([]string{"commit", "tag", "merge"}, w[1]):
		return []string{"-m", "--message"}
	case len(w) > 2 && w[0] == "gh" && slices.Contains([]string{"pr", "issue", "release"}, w[1]) &&
		slices.Contains([]string{"create", "edit", "comment", "review", "close"}, w[2]):
		return []string{"-t", "--title", "-b", "--body", "-n", "--notes", "-c", "--comment"}
	}
	return nil
}

// callWords are the words of a call that could name files it does not list: every such word of a script, of
// run_tool's nested arguments, and of a shell or git command, quoted or not (a quoted `sh -c "echo x > f"` writes f),
// except the value of a git or gh message flag. A commit message or PR body that names a check file is prose.
func callWords(in Input) []string {
	var args map[string]any
	if json.Unmarshal(in.Args, &args) != nil {
		return pathWord.FindAllString(string(in.Args), -1)
	}
	words := pathWord.FindAllString(str(args["code"]), -1)
	if in.Tool == "run_tool" {
		words = append(words, pathWord.FindAllString(string(in.Args), -1)...)
	}
	command := str(args["command"])
	if in.Tool == "Git" || in.Tool == "git" {
		command = gitCommand(args)
	}
	for _, seg := range segments(command) {
		tokens, _ := shellTokens(seg)
		if len(tokens) == 0 {
			// Quoting the tokenizer cannot follow leaves the raw text to read, so the check never fails open.
			words = append(words, pathWord.FindAllString(seg, -1)...)
			continue
		}
		flags := messageFlagsFor(commandWords(seg))
		for i := 0; i < len(tokens); i++ {
			if slices.Contains(flags, tokens[i]) {
				i++ // the message after the flag
				continue
			}
			if name, _, ok := strings.Cut(tokens[i], "="); ok && slices.Contains(flags, name) {
				continue
			}
			words = append(words, pathWord.FindAllString(tokens[i], -1)...)
		}
	}
	return words
}

// repoRelative is p relative to root, slash-separated, following symlinks of the file or its directory; false for a
// path outside root or root itself.
func repoRelative(p, cwd, root, home string) (string, bool) {
	abs := expand(p, home)
	if !filepath.IsAbs(abs) {
		abs = filepath.Join(cwd, abs)
	}
	abs = filepath.Clean(abs)
	if r, err := filepath.EvalSymlinks(abs); err == nil {
		abs = r
	} else if r, err := filepath.EvalSymlinks(filepath.Dir(abs)); err == nil {
		abs = filepath.Join(r, filepath.Base(abs))
	}
	rel, err := filepath.Rel(root, abs)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", false
	}
	return filepath.ToSlash(rel), true
}

// onlyReads reports a shell or git call that changes nothing, by the same reading review mode applies.
func onlyReads(in Input) bool {
	var args map[string]any
	if json.Unmarshal(in.Args, &args) != nil {
		return false
	}
	bare := in
	bare.Paths = nil
	switch {
	case slices.Contains(shellTools, in.Tool), in.Tool == "Git" || in.Tool == "git":
		return len(CheckTool(bare, true).Blocked) == 0
	case in.Tool == "run_tool" && slices.Contains(shellTools, str(args["name"])):
		return len(CheckTool(bare, true).Blocked) == 0
	case in.Tool == "code_script":
		// A script that only reads: no edit, no command, no tool call.
		// Strings blanked, so no spelling of an edit (api . edit, a name built from strings) passes for a read: the word
		// itself anywhere in the code makes it a write.
		code := blankJS(str(args["code"]))
		return len(CheckTool(bare, true).Blocked) == 0 && !scriptCall.MatchString(code) && !editWord.MatchString(code)
	}
	return false
}

var editWord = regexp.MustCompile(`\bedit\b`)

// protectedMarkers are the places protectedPath guards, as a command spells them: codeforge's state, and the hook and
// config files of every agent whose hooks could switch the guard off.
var protectedMarkers = []string{".codeforge", "hooks.json", ".empryo/config.json", ".empryo/hooks", ".git/hooks", ".git/config",
	".claude/", ".codex/", ".copilot/", ".github/hooks", "empryo/bin/gh"}

// hiddenPathCommand matches a shell command whose files Empryo cannot list: an interpreter's code, a wrapped shell,
// a substitution, or git told to work in another directory.
var hiddenPathCommand = regexp.MustCompile(`\$\(|\x60|\b(sh|bash|zsh|dash|python3?|node|perl|ruby|deno|bun|osascript)\b|\beval\b|\s-C\s`)

// hidesPaths reports a shell call whose destination may not be in tool_paths, so its text is read for protected places.
func hidesPaths(in Input) bool {
	if !slices.Contains(shellTools, in.Tool) {
		return false
	}
	var args map[string]any
	if json.Unmarshal(in.Args, &args) != nil {
		return true
	}
	return hiddenPathCommand.MatchString(str(args["command"]))
}

// builtAtRunTime reports a path the shell fills in when the command runs: a substitution, a variable or a glob. A
// file whose own name holds ? or [ counts too; the check then fails closed only when the command names a protected place.
func builtAtRunTime(p string) bool {
	return strings.ContainsAny(p, "$`*?[")
}

// namedInCommand finds a protected place spelled out in a shell command or a script, for paths the command builds.
func namedInCommand(in Input) (hit string, transcript bool) {
	var args map[string]any
	if json.Unmarshal(in.Args, &args) != nil {
		return "", false
	}
	text := str(args["command"]) + str(args["code"])
	if in.Tool == "run_tool" {
		text += string(in.Args) // the nested tool's own arguments: a command, a path, a script
	}
	if strings.Contains(text, ".empryo/sessions") || strings.Contains(text, "session.jsonl") {
		return ".empryo/sessions", true
	}
	for _, m := range protectedMarkers {
		if strings.Contains(text, m) {
			return m, false
		}
	}
	return "", false
}
