package guard

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// RunsIn are the folders a tool call's commands work in: the session's, the call's own cwd, and each one a cd or git -C
// names. ok is false when one of them cannot be read from the call.
func RunsIn(in Input) (dirs []string, ok bool) {
	at := in.Cwd
	dirs = []string{at}
	var args map[string]any
	if json.Unmarshal(nestedArgs(in.Tool, in.Args), &args) != nil {
		return dirs, false
	}
	if cwd := str(args["cwd"]); cwd != "" {
		if at, ok = intoDir(at, cwd); !ok {
			return dirs, false
		}
		dirs = append(dirs, at)
	}
	commands := []string{str(args["command"])}
	if name := nestedName(in.Tool, in.Args); name == "git" || name == "Git" {
		commands = []string{gitCommand(args)}
	}
	if code := scriptCode(in); code != "" {
		if strings.Contains(code, "cwd") {
			return dirs, false
		}
		commands = ScriptCommands(code)
	}
	for _, c := range commands {
		more, read := commandDirs(c, at)
		if !read {
			return dirs, false
		}
		dirs = append(dirs, more...)
	}
	return dirs, true
}

// commandDirs are the folders a command line started in at moves to or points git at.
func commandDirs(command, at string) (dirs []string, ok bool) {
	for _, seg := range segments(strings.ReplaceAll(command, "\\\n", "")) {
		if w := commandWords(seg); len(w) > 0 {
			if inner, script := shellScript(w); script {
				more, read := commandDirs(inner, at)
				if !read {
					return nil, false
				}
				dirs = append(dirs, more...)
			}
		}
		// Every word is looked at, not only the first: a cd can follow then, do or a bracket.
		words := withoutRedirects(shellTokens(seg))
		for i, w := range words {
			switch {
			case w == "popd" || isAssignment(w) && gitEnv(w):
				return nil, false
			case w == "cd" || w == "pushd":
				to := "~"
				if i+1 < len(words) {
					to = words[i+1]
				}
				if at, ok = intoDir(at, to); !ok {
					return nil, false
				}
				dirs = append(dirs, at)
			case w == "git" || strings.HasSuffix(w, "/git"):
				dir, read := gitDir(words[i+1:], at)
				if !read {
					return nil, false
				}
				dirs = append(dirs, dir)
			}
		}
	}
	return dirs, true
}

// gitDir is the folder git works in, from the options before its subcommand.
func gitDir(options []string, at string) (dir string, ok bool) {
	for len(options) > 0 && strings.HasPrefix(options[0], "-") {
		o := options[0]
		switch {
		case strings.HasPrefix(o, "--git-dir") || strings.HasPrefix(o, "--work-tree"):
			return "", false
		case o == "-C" && len(options) > 1:
			if at, ok = intoDir(at, options[1]); !ok {
				return "", false
			}
		}
		options = options[1:]
		if gitValueOptions[o] && len(options) > 0 {
			options = options[1:]
		}
	}
	return at, true
}

// intoDir is where a cd to dir from at leads; ok is false for one only the shell knows, or that is not there.
func intoDir(at, dir string) (string, bool) {
	if dir == "~" || strings.HasPrefix(dir, "~/") {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", false
		}
		dir = filepath.Join(home, dir[1:])
	}
	if strings.ContainsAny(dir, "$`*?[{~") || slices.Contains([]string{"", "-", "--"}, dir) {
		return "", false
	}
	if !filepath.IsAbs(dir) {
		dir = filepath.Join(at, dir)
	}
	info, err := os.Stat(dir)
	return dir, err == nil && info.IsDir()
}
