package guard

import (
	"encoding/json"
	"path"
	"slices"
	"strings"
)

// writesOnlyScratch reports a call that writes files, all of them in Empryo's scratch folder: an edit tool naming one
// there, or a shell command whose every write goes there. It is false whenever a target cannot be read for certain; the
// cost of that is one more question.
func writesOnlyScratch(in Input) bool {
	if p := EditedPath(in); p != "" {
		return scratchPath(p) || strings.HasPrefix(path.Clean(p), ".empryo/tmp/")
	}
	if !WritesFiles(in) {
		return false
	}
	var args map[string]any
	if json.Unmarshal(nestedArgs(in.Tool, in.Args), &args) != nil {
		return false
	}
	command := strings.ReplaceAll(str(args["command"]), "\\\n", "")
	// A substitution can end up in a target, and a new EMPRYO_TMP points it anywhere.
	if strings.Contains(command, "$(") || strings.Contains(command, "`") || strings.Contains(command, "EMPRYO_TMP=") {
		return false
	}
	for _, seg := range segments(command) {
		tokens, redirect := shellTokens(seg)
		for i := range tokens {
			if i+1 < len(tokens) && writesFile(tokens[i:i+2], redirect[i:i+2]) && !scratchPath(tokens[i+1]) {
				return false
			}
		}
		if w := commandWords(seg); len(w) > 0 && editsByCommand(w) && !commandWritesScratch(w) {
			return false
		}
	}
	return true
}

// commandWritesScratch reports a file command that writes only the scratch folder. cp writes its last operand; the others
// change every one they name. Any other command, or one that names its target with a flag, is not read.
func commandWritesScratch(w []string) bool {
	flag := func(a string) bool { return strings.HasPrefix(a, "-") }
	files := slices.DeleteFunc(slices.Clone(w[1:]), flag)
	switch w[0] {
	case "cp", "mv":
		if len(files) == 0 || slices.ContainsFunc(w[1:], func(a string) bool { return flag(a) && strings.Contains(a, "t") }) {
			return false
		}
		if w[0] == "cp" {
			files = files[len(files)-1:]
		}
	case "rm", "rmdir", "touch", "mkdir", "tee":
	default:
		return false
	}
	return len(files) > 0 && !slices.ContainsFunc(files, func(p string) bool { return !scratchPath(p) })
}

// scratchPath reports a path written out in full inside the scratch folder: under $EMPRYO_TMP, or under a project's
// .empryo/tmp from the root. A variable or .. further on could lead out of it.
func scratchPath(p string) bool {
	for _, prefix := range []string{"$EMPRYO_TMP/", "${EMPRYO_TMP}/"} {
		if rest, ok := strings.CutPrefix(p, prefix); ok {
			return !leadsOut(rest)
		}
	}
	return strings.HasPrefix(p, "/") && strings.Contains(p, "/.empryo/tmp/") && !leadsOut(p)
}

func leadsOut(p string) bool {
	return strings.ContainsAny(p, "$`{") || slices.Contains(strings.Split(p, "/"), "..")
}
