package guard

import (
	"regexp"
	"slices"
	"strings"
)

// outputFilters only trim what a command before them prints, when given nothing but flags and counts.
var outputFilters = []string{"tail", "head", "wc"}

var flagOrCount = regexp.MustCompile(`^(-[A-Za-z-]+(=\d+)?|[+-]?\d+)$`)

// processViewers list processes and read no files. They are setuid on macOS, and a sandboxed process cannot start a
// setuid program, so a line of nothing else runs outside the sandbox.
var processViewers = []string{"ps", "top"}

// SandboxLine is what a shell command line runs, as the work sandbox sees it.
type SandboxLine struct {
	// Codeforge: the line runs codeforge, which starts sandboxes of its own; macOS cannot start one inside another.
	Codeforge bool
	// Viewer: the line runs ps or top, which cannot run in the sandbox.
	Viewer bool
	// Others: the line also runs something that could read a file: anything but those, and tail, head or wc given only
	// flags and counts.
	Others bool
}

// ReadSandboxLine reads a shell command line for the work sandbox.
func ReadSandboxLine(command string) SandboxLine {
	var l SandboxLine
	for _, seg := range segments(strings.ReplaceAll(command, "\\\n", "")) {
		w := commandWords(seg)
		switch {
		case len(w) == 0:
		case w[0] == "codeforge":
			l.Codeforge = true
		case slices.Contains(processViewers, w[0]):
			l.Viewer = true
		case slices.Contains(outputFilters, w[0]) && !slices.ContainsFunc(w[1:], func(a string) bool { return !flagOrCount.MatchString(a) }):
		default:
			l.Others = true
		}
	}
	return l
}
