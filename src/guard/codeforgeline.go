package guard

import (
	"regexp"
	"slices"
	"strings"
)

// filterFlags are the programs that only trim what is piped into them, each with the short flags it may take: none of
// them names a file (grep's -r, -f and -d, for one, are left out). A filter given anything else, a long flag
// included, could read a file.
var filterFlags = map[string]string{"tail": "nc", "head": "nc", "wc": "lwcm", "grep": "vicnwxEFoHhs"}

var count = regexp.MustCompile(`^[+-]?\d+$`)

// fileFeed matches what makes the shell itself read a file or run a command inside a segment: an input redirect, a
// heredoc or here-string, process substitution, or command substitution.
var fileFeed = regexp.MustCompile("<|\\$\\(|`")

// processViewers list processes and read no files. They are setuid on macOS, and a sandboxed process cannot start a
// setuid program, so a line of nothing else runs outside the sandbox.
var processViewers = []string{"ps", "top"}

// SandboxLine is what a shell command line runs, as the work sandbox sees it.
type SandboxLine struct {
	// Codeforge: the line runs codeforge, which starts sandboxes of its own; macOS cannot start one inside another.
	Codeforge bool
	// Job: what it runs is codeforge job.
	Job bool
	// Viewer: the line runs ps or top, which cannot run in the sandbox.
	Viewer bool
	// Others: the line also runs something that could read a file: anything but those and the filters in filterFlags,
	// or its shell reads a file or runs a substituted command itself.
	Others bool
}

// ReadSandboxLine reads a shell command line for the work sandbox. A line whose shell would read a file or run a
// substituted command anywhere in it counts as running others, whatever its programs are.
func ReadSandboxLine(command string) SandboxLine {
	command = strings.ReplaceAll(command, "\\\n", "")
	l := SandboxLine{Others: fileFeed.MatchString(command)}
	for _, seg := range segments(command) {
		w := commandWords(seg)
		switch {
		case len(w) == 0:
		case !trustedProgram(seg):
			// ./ps, a script named tail or a PATH set on the line runs a program of the agent's under a trusted name.
			l.Others = true
		case w[0] == "codeforge":
			l.Codeforge = true
			l.Job = l.Job || len(w) > 1 && w[1] == "job"
		case slices.Contains(processViewers, w[0]):
			l.Viewer = true
		case stdinFilter(w[0], w[1:]):
		default:
			l.Others = true
		}
	}
	return l
}

// stdinFilter reports a filter that reads only what is piped into it: its allowed short flags and counts, and for grep
// exactly one pattern.
func stdinFilter(name string, args []string) bool {
	allowed, ok := filterFlags[name]
	if !ok {
		return false
	}
	patterns := 0
	for _, a := range args {
		switch {
		case count.MatchString(a):
		case len(a) > 1 && a[0] == '-' && a[1] != '-' && strings.Trim(a[1:], allowed+"0123456789") == "":
		case name == "grep" && a != "" && a[0] != '-' && patterns == 0:
			patterns++
		default:
			return false
		}
	}
	return name != "grep" || patterns == 1
}

// systemDirs hold the programs a trusted name may be spelled out from; anything else with a slash is the agent's.
var systemDirs = []string{"/bin/", "/usr/bin/", "/usr/local/bin/", "/opt/homebrew/bin/"}

// trustedProgram reports whether a segment runs its program by bare name from an unchanged PATH, or from a system
// directory: never ./x, a path into the project, or a PATH assignment on the line.
func trustedProgram(seg string) bool {
	if strings.Contains(seg, "PATH=") {
		return false
	}
	words, _ := unwrap(withoutRedirects(shellTokens(seg)))
	if len(words) == 0 {
		return false
	}
	name := words[0]
	return !strings.Contains(name, "/") || slices.ContainsFunc(systemDirs, func(d string) bool {
		return strings.HasPrefix(name, d) && !strings.Contains(name[len(d):], "/")
	})
}
