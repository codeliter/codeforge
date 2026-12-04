package src

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"

	"github.com/codeliter/codeforge/src/config"
	"github.com/codeliter/codeforge/src/fsutil"
)

// codeforge open puts files in the user's IDE at a line, so they can walk through a change before it is committed.
// It finds the IDEs on the machine, ranks them by what fits the project (its .idea or .vscode folder, its language,
// which one is running), and remembers the one the user picks.

var (
	errOpenUsage = errors.New("usage: codeforge open [--list] [--ide ID] [--changes [--print] | PATH[:LINE]...]")
	errNoIDE     = errors.New("no IDE found on this machine")
	errPickIDE   = errors.New("more than one IDE fits; pick one with --ide ID, which is remembered")
)

// ideKind is how an IDE's launcher takes a file at a line.
type ideKind int

const (
	ideGoto      ideKind = iota // code -g file:line
	ideColon                    // zed file:line
	ideJetBrains                // goland --line N file
)

// ideSpec is an IDE codeforge knows: its launcher on PATH, where it installs on macOS, Linux and Windows, the names
// its process runs under, and what in a project says it is the one in use there.
type ideSpec struct {
	ID, Name string
	CLI      string
	App, Bin string   // the macOS app and its launcher inside it
	Linux    []string // launchers outside PATH on Linux, ~ for the home folder
	Windows  []string // launchers outside PATH on Windows, under %LOCALAPPDATA% (L) or %ProgramFiles% (P)
	Procs    []string // process names, lower case, without .exe
	Kind     ideKind
	Markers  []string // folders an IDE leaves in a project it opened
	Files    []string // project files of the language a JetBrains IDE is made for
}

// How much each sign that an IDE is the one in use here counts.
const (
	scoreChosen  = 100 // the user picked it before
	scoreMarker  = 8   // it left its folder in the project
	scoreRunning = 5
	scoreLang    = 3 // a JetBrains IDE made for the project's language
	scoreEditor  = 2 // $VISUAL or $EDITOR names it
	idePerm      = 0o600
)

var ideSpecs = append([]ideSpec{
	{ID: "vscode", Name: "Visual Studio Code", CLI: "code", App: "Visual Studio Code.app", Bin: "Contents/Resources/app/bin/code",
		Linux: []string{"/snap/bin/code", "/usr/share/code/bin/code"}, Windows: []string{"L/Programs/Microsoft VS Code/bin/code.cmd", "P/Microsoft VS Code/bin/code.cmd"},
		Procs: []string{"code"}, Kind: ideGoto, Markers: []string{".vscode"}},
	{ID: "cursor", Name: "Cursor", CLI: "cursor", App: "Cursor.app", Bin: "Contents/Resources/app/bin/cursor",
		Linux: []string{"~/.local/bin/cursor", "/opt/cursor/resources/app/bin/cursor"}, Windows: []string{"L/Programs/cursor/resources/app/bin/cursor.cmd"},
		Procs: []string{"cursor"}, Kind: ideGoto, Markers: []string{".cursor"}},
	{ID: "windsurf", Name: "Windsurf", CLI: "windsurf", App: "Windsurf.app", Bin: "Contents/Resources/app/bin/windsurf",
		Linux: []string{"/usr/share/windsurf/bin/windsurf"}, Windows: []string{"L/Programs/Windsurf/bin/windsurf.cmd"},
		Procs: []string{"windsurf"}, Kind: ideGoto, Markers: []string{".windsurf"}},
	{ID: "zed", Name: "Zed", CLI: "zed", App: "Zed.app", Bin: "Contents/MacOS/cli",
		Linux: []string{"~/.local/bin/zed", "~/.local/zed.app/bin/zed"}, Windows: []string{"L/Programs/Zed/bin/zed.exe"},
		Procs: []string{"zed", "zed-editor"}, Kind: ideColon, Markers: []string{".zed"}},
	{ID: "sublime", Name: "Sublime Text", CLI: "subl", App: "Sublime Text.app", Bin: "Contents/SharedSupport/bin/subl",
		Linux: []string{"/opt/sublime_text/sublime_text"}, Windows: []string{"P/Sublime Text/subl.exe"},
		Procs: []string{"sublime_text"}, Kind: ideColon},
}, jetBrains(
	[3]string{"goland", "GoLand", "go.mod"}, [3]string{"webstorm", "WebStorm", "package.json"},
	[3]string{"pycharm", "PyCharm", "pyproject.toml requirements.txt setup.py"}, [3]string{"rustrover", "RustRover", "Cargo.toml"},
	[3]string{"phpstorm", "PhpStorm", "composer.json"}, [3]string{"rubymine", "RubyMine", "Gemfile"},
	[3]string{"idea", "IntelliJ IDEA", "pom.xml build.gradle build.gradle.kts"},
)...)

// jetBrains are the JetBrains IDEs, each with its launcher, the Toolbox's scripts and the project files of its language.
func jetBrains(ides ...[3]string) []ideSpec {
	out := make([]ideSpec, 0, len(ides))
	for _, j := range ides {
		cli := j[0]
		out = append(out, ideSpec{ID: cli, Name: j[1], CLI: cli, App: j[1] + ".app", Bin: "Contents/MacOS/" + cli,
			Linux:   []string{"~/.local/share/JetBrains/Toolbox/scripts/" + cli, "/snap/bin/" + cli},
			Windows: []string{"L/JetBrains/Toolbox/scripts/" + cli + ".cmd"},
			Procs:   []string{cli, cli + "64"}, Kind: ideJetBrains, Markers: []string{".idea"}, Files: strings.Fields(j[2])})
	}
	return out
}

// foundIDE is an IDE installed here, its launcher, and why it ranks where it does.
type foundIDE struct {
	ideSpec
	Launcher string
	Score    int
	Why      []string
}

// ideEnv is what finding IDEs reads, so tests can stand in for the machine.
type ideEnv struct {
	lookPath func(string) (string, error)
	stat     func(string) error
	goos     string
	home     string
	appDirs  []string      // where macOS apps install
	winDirs  [2]string     // %LOCALAPPDATA% and %ProgramFiles%
	running  func() string // the running processes, a command path or a name per line
	editor   string        // $VISUAL or $EDITOR
	chosen   string        // the IDE the user picked before
}

func hostIDEEnv(home string) ideEnv {
	env := ideEnv{
		lookPath: exec.LookPath,
		stat:     func(p string) error { _, err := os.Stat(p); return err }, //nolint:wrapcheck // only whether it is there is read
		goos:     runtime.GOOS,
		home:     home,
		editor:   cmp.Or(os.Getenv("VISUAL"), os.Getenv("EDITOR")),
		chosen:   chosenIDE(home),
		winDirs:  [2]string{os.Getenv("LOCALAPPDATA"), os.Getenv("ProgramFiles")},
		running:  runningProcesses,
	}
	if env.goos == "darwin" {
		env.appDirs = []string{"/Applications", filepath.Join(home, "Applications"), filepath.Join(home, "Applications", "JetBrains Toolbox")}
	}
	return env
}

// runningProcesses lists what runs now: ps on macOS and Linux, tasklist on Windows.
func runningProcesses() string {
	cmd := exec.CommandContext(context.Background(), "ps", "-axo", "comm=")
	if runtime.GOOS == "windows" {
		cmd = exec.CommandContext(context.Background(), "tasklist", "/fo", "csv", "/nh")
	}
	out, err := cmd.Output()
	if err != nil {
		return ""
	}
	return string(out)
}

// installPaths are where s's launcher is when it is not on PATH.
func installPaths(env ideEnv, s ideSpec) []string {
	var out []string
	switch env.goos {
	case "darwin":
		for _, dir := range env.appDirs {
			out = append(out, filepath.Join(dir, s.App, s.Bin))
		}
	case "windows":
		for _, p := range s.Windows {
			base := env.winDirs[0]
			if p[0] == 'P' {
				base = env.winDirs[1]
			}
			if base != "" {
				out = append(out, filepath.Join(base, filepath.FromSlash(p[2:])))
			}
		}
	default:
		for _, p := range s.Linux {
			if strings.HasPrefix(p, "~/") {
				p = filepath.Join(env.home, p[2:])
			}
			out = append(out, p)
		}
	}
	return out
}

// processNames are the names of what runs, lower case and without .exe, from ps or tasklist's lines.
func processNames(running string) map[string]bool {
	names := map[string]bool{}
	for _, l := range strings.Split(running, "\n") {
		l = strings.TrimSpace(l)
		if strings.HasPrefix(l, "\"") { // tasklist: "Code.exe","1234",...
			l, _, _ = strings.Cut(l[1:], "\"")
		}
		l = l[strings.LastIndexAny(l, "/\\")+1:]
		names[strings.TrimSuffix(strings.ToLower(l), ".exe")] = true
	}
	return names
}

// findIDEs lists the IDEs installed here, best fit for the project at root first.
func findIDEs(env ideEnv, root string) []foundIDE {
	running := env.running()
	names := processNames(running)
	var found []foundIDE
	for _, s := range ideSpecs {
		f := foundIDE{ideSpec: s}
		if p, err := env.lookPath(s.CLI); err == nil {
			f.Launcher = p
		}
		for _, p := range installPaths(env, s) {
			if f.Launcher != "" {
				break
			}
			if env.stat(p) == nil {
				f.Launcher = p
			}
		}
		if f.Launcher == "" {
			continue
		}
		add := func(n int, why string) { f.Score += n; f.Why = append(f.Why, why) }
		if s.ID == env.chosen {
			add(scoreChosen, "your choice")
		}
		for _, m := range s.Markers {
			if env.stat(filepath.Join(root, m)) == nil {
				add(scoreMarker, m+" in the project")
			}
		}
		for _, file := range s.Files {
			if env.stat(filepath.Join(root, file)) == nil {
				add(scoreLang, "made for its "+file)
				break
			}
		}
		if strings.Contains(running, "/"+s.App+"/") || slices.ContainsFunc(s.Procs, func(p string) bool { return names[p] }) {
			add(scoreRunning, "running now")
		}
		if ed := strings.ToLower(filepath.Base(strings.Fields(env.editor + " _")[0])); strings.TrimSuffix(ed, ".exe") == s.CLI {
			add(scoreEditor, "your $EDITOR")
		}
		found = append(found, f)
	}
	slices.SortStableFunc(found, func(a, b foundIDE) int { return b.Score - a.Score })
	return found
}

// idePlace is a file and the line to open it at, 0 for its top.
type idePlace struct {
	Path string
	Line int
}

// parsePlace reads PATH[:LINE]; a path is checked to exist so nothing opens an empty new file.
func parsePlace(arg, dir string) (idePlace, error) {
	p := idePlace{Path: arg}
	if i := strings.LastIndex(arg, ":"); i > 0 {
		if n, err := strconv.Atoi(arg[i+1:]); err == nil && n > 0 {
			p = idePlace{Path: arg[:i], Line: n}
		}
	}
	if !filepath.IsAbs(p.Path) {
		p.Path = filepath.Join(dir, p.Path)
	}
	if info, err := os.Stat(p.Path); err != nil || info.IsDir() {
		return idePlace{}, fmt.Errorf("%w: no such file %s", errOpenUsage, arg)
	}
	return p, nil
}

// ideArgs are the launcher's arguments that open the places, one call each where the launcher takes one file at a line.
func ideArgs(kind ideKind, places []idePlace) [][]string {
	at := func(p idePlace) string {
		if p.Line > 0 {
			return p.Path + ":" + strconv.Itoa(p.Line)
		}
		return p.Path
	}
	switch kind {
	case ideGoto:
		args := []string{}
		for _, p := range places {
			args = append(args, "-g", at(p))
		}
		return [][]string{args}
	case ideJetBrains:
		var calls [][]string
		for _, p := range places {
			if p.Line > 0 {
				calls = append(calls, []string{"--line", strconv.Itoa(p.Line), p.Path})
			} else {
				calls = append(calls, []string{p.Path})
			}
		}
		return calls
	default:
		args := []string{}
		for _, p := range places {
			args = append(args, at(p))
		}
		return [][]string{args}
	}
}

func idePath(home string) string { return filepath.Join(config.Dir(home), "ide") }

// chosenIDE is the IDE the user picked last, "" before they picked one.
func chosenIDE(home string) string {
	b, err := os.ReadFile(idePath(home))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

// listIDEs writes the IDEs in the order they fit, numbered, with why.
func listIDEs(w io.Writer, found []foundIDE) {
	for i, f := range found {
		why := ""
		if len(f.Why) > 0 {
			why = "  (" + strings.Join(f.Why, ", ") + ")"
		}
		fmt.Fprintf(w, "%d. %s  %s%s\n", i+1, f.ID, f.Name, why)
	}
}

// launchIDE starts the launcher, never waiting for the IDE to close.
var launchIDE = func(bin string, args []string) error {
	cmd := exec.CommandContext(context.Background(), bin, args...) //nolint:gosec // an IDE launcher found on this machine, with file paths
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("starting %s: %w", bin, err)
	}
	go cmd.Wait() //nolint:errcheck // the launcher's exit says nothing about the files it opened
	return nil
}

// runOpen implements `codeforge open [--list] [--ide ID] PATH[:LINE]...`.
func runOpen(ctx context.Context, home string, args []string, w io.Writer) error {
	return openWith(ctx, home, hostIDEEnv(home), args, w)
}

func openWith(ctx context.Context, home string, env ideEnv, args []string, w io.Writer) error {
	dir, err := os.Getwd()
	if err != nil {
		return fmt.Errorf("finding working directory: %w", err)
	}
	list, pick, changes, printOnly := false, "", false, false
	var places []idePlace
	for i := 0; i < len(args); i++ {
		switch {
		case args[i] == "--list":
			list = true
		case args[i] == "--changes":
			changes = true
		case args[i] == "--print":
			printOnly = true
		case args[i] == "--ide" && i+1 < len(args):
			pick = args[i+1]
			i++
		case strings.HasPrefix(args[i], "-"):
			return fmt.Errorf("%w: unknown flag %s", errOpenUsage, args[i])
		default:
			p, err := parsePlace(args[i], dir)
			if err != nil {
				return err
			}
			places = append(places, p)
		}
	}
	if changes && len(places) > 0 {
		return fmt.Errorf("%w: --changes opens the whole change; give it no paths", errOpenUsage)
	}
	if printOnly && !changes {
		return fmt.Errorf("%w: --print goes with --changes", errOpenUsage)
	}
	root := dir
	if out, err := exec.CommandContext(ctx, "git", "-C", dir, "rev-parse", "--show-toplevel").Output(); err == nil {
		root = strings.TrimSpace(string(out))
	}
	if printOnly {
		// The diff for a viewer of the caller's own, such as Empryo's editor: written, never opened here.
		diff, err := writeChanges(ctx, root)
		if err != nil {
			return err
		}
		fmt.Fprintln(w, diff)
		return nil
	}
	found := findIDEs(env, root)
	if len(found) == 0 {
		return errNoIDE
	}
	if list {
		listIDEs(w, found)
		return nil
	}
	if changes {
		diff, err := writeChanges(ctx, root)
		if err != nil {
			return err
		}
		places = []idePlace{{Path: diff}}
	}
	if len(places) == 0 {
		return errOpenUsage
	}
	var use *foundIDE
	switch {
	case pick != "":
		i := slices.IndexFunc(found, func(f foundIDE) bool { return f.ID == pick })
		if i < 0 {
			listIDEs(w, found)
			return fmt.Errorf("%w: %s is not installed here", errOpenUsage, pick)
		}
		use = &found[i]
		if err := fsutil.AtomicWriteFile(idePath(home), []byte(pick+"\n"), idePerm); err != nil {
			return fmt.Errorf("remembering the IDE: %w", err)
		}
	case found[0].ID == env.chosen || len(found) == 1:
		use = &found[0]
	default:
		listIDEs(w, found)
		return errPickIDE
	}
	if changes {
		// The project first, so the IDE's own changes view has them all; then the whole change as one diff.
		if err := launchIDE(use.Launcher, []string{root}); err != nil {
			return err
		}
	}
	for _, a := range ideArgs(use.Kind, places) {
		if err := launchIDE(use.Launcher, a); err != nil {
			return err
		}
	}
	if changes {
		fmt.Fprintf(w, "Opened the project and all its changes (%s) in %s.\n", places[0].Path, use.Name)
		return nil
	}
	fmt.Fprintf(w, "Opened %d file(s) in %s.\n", len(places), use.Name)
	return nil
}

// errNoChanges says there is nothing uncommitted to show; errNotRepo, that there is no checkout to show it from.
var (
	errNoChanges = errors.New("no uncommitted changes to open")
	errNotRepo   = errors.New("codeforge open --changes needs a git repository")
)

// Past these, a new file is named in the diff, not shown: a big or generated untracked tree stays quick to write and
// to read.
const (
	maxNewFiles    = 200
	maxNewFileSize = 1 << 20
)

// writeChanges writes every uncommitted change in the checkout at root, new files included, as one diff in its git
// directory, and returns the file. One file holds the whole change, so it is read in one place, top to bottom.
func writeChanges(ctx context.Context, root string) (string, error) {
	git := func(args ...string) ([]byte, error) {
		return exec.CommandContext(ctx, "git", append([]string{"-C", root}, args...)...).Output() //nolint:gosec // git with fixed arguments and paths from git
	}
	gitDir, err := git("rev-parse", "--absolute-git-dir")
	if err != nil {
		return "", errNotRepo
	}
	// Git's own diff, never a configured external driver or text conversion: the file shows the change as it is.
	plain := []string{"diff", "--no-color", "--no-ext-diff", "--no-textconv"}
	// Against HEAD; a repository with no commit yet has none, and then what is staged is the change.
	base := "--cached"
	if _, err := git("rev-parse", "--verify", "--quiet", "HEAD"); err == nil {
		base = "HEAD"
	}
	diff, err := git(append(slices.Clone(plain), base)...)
	if err != nil {
		return "", fmt.Errorf("reading the changes: %w", err)
	}
	untracked, err := git("ls-files", "--others", "--exclude-standard", "-z")
	if err != nil {
		return "", fmt.Errorf("listing new files: %w", err)
	}
	var skipped []string
	shown := 0
	for _, f := range strings.Split(strings.TrimRight(string(untracked), "\x00"), "\x00") {
		if f == "" {
			continue
		}
		if info, err := os.Stat(filepath.Join(root, f)); shown >= maxNewFiles || err != nil || info.Size() > maxNewFileSize {
			skipped = append(skipped, f)
			continue
		}
		shown++
		// --no-index exits 1 when the files differ, which a new file always does.
		out, _ := git(append(slices.Clone(plain), "--no-index", "--", os.DevNull, f)...) //nolint:errcheck // exit 1 is the diff
		diff = append(diff, out...)
	}
	if len(skipped) > 0 {
		diff = append(diff, fmt.Sprintf("\n# %d new file(s) too many or too large to show here:\n# %s\n", len(skipped), strings.Join(skipped, "\n# "))...)
	}
	if len(strings.TrimSpace(string(diff))) == 0 {
		return "", errNoChanges
	}
	path := filepath.Join(strings.TrimSpace(string(gitDir)), "codeforge", "changes.diff")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil { //nolint:mnd // private
		return "", fmt.Errorf("writing the changes: %w", err)
	}
	if err := fsutil.AtomicWriteFile(path, diff, idePerm); err != nil {
		return "", fmt.Errorf("writing the changes: %w", err)
	}
	return path, nil
}
