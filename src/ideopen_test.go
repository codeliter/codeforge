package src

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/codeliter/codeforge/src/config"
)

// focused records the IDEs codeforge brought to the front; tests never focus a real app.
var (
	focusedMu sync.Mutex
	focused   []string
)

func init() { //nolint:gochecknoinits // keeps every test in the package off the real desktop
	focusIDE = func(_ string, use *foundIDE) {
		focusedMu.Lock()
		defer focusedMu.Unlock()
		focused = append(focused, use.ID)
	}
}

func TestAppToFocus(t *testing.T) {
	inApp := &foundIDE{ideSpec: ideSpec{App: "GoLand.app"}, Launcher: "/Applications/GoLand.app/Contents/MacOS/goland"}
	require.Equal(t, []string{"/Applications/GoLand.app"}, appToFocus("darwin", inApp), "the bundle the launcher is in")
	onPath := &foundIDE{ideSpec: ideSpec{App: "Visual Studio Code.app"}, Launcher: "/usr/local/bin/code"}
	require.Equal(t, []string{"-a", "Visual Studio Code"}, appToFocus("darwin", onPath), "else the app by name")
	require.Nil(t, appToFocus("darwin", &foundIDE{Launcher: "/usr/bin/subl"}), "no app")
	require.Nil(t, appToFocus("linux", inApp), "the window manager decides off macOS")
}

// fakeIDEEnv is a machine with the given launchers on PATH, apps installed and processes running.
func fakeIDEEnv(onPath []string, apps []string, running, editor, chosen string) ideEnv {
	files := map[string]bool{}
	for _, a := range apps {
		files[a] = true
	}
	return ideEnv{
		lookPath: func(n string) (string, error) {
			for _, p := range onPath {
				if p == n {
					return "/usr/local/bin/" + n, nil
				}
			}
			return "", errNoIDE
		},
		stat: func(p string) error {
			if files[p] {
				return nil
			}
			if _, err := os.Stat(p); err == nil {
				return nil
			}
			return os.ErrNotExist
		},
		goos: "darwin", home: "/home/u", appDirs: []string{"/Applications"}, winDirs: [2]string{`C:\Users\u\AppData\Local`, `C:\Program Files`},
		running: func() string { return running },
		editor:  editor, chosen: chosen,
	}
}

func ids(found []foundIDE) []string {
	var out []string
	for _, f := range found {
		out = append(out, f.ID)
	}
	return out
}

func TestFindIDEs_RanksWhatFitsTheProjectFirst(t *testing.T) {
	root := t.TempDir()
	require.NoError(t, os.Mkdir(filepath.Join(root, ".idea"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(root, "go.mod"), []byte("module x\n"), 0o600))
	env := fakeIDEEnv([]string{"code"}, []string{"/Applications/GoLand.app/Contents/MacOS/goland", "/Applications/WebStorm.app/Contents/MacOS/webstorm", "/Applications/Zed.app/Contents/MacOS/cli"},
		"/Applications/Zed.app/Contents/MacOS/zed\n", "", "")
	found := findIDEs(env, root)
	require.Equal(t, []string{"goland", "webstorm", "zed", "vscode"}, ids(found),
		"the JetBrains IDE for the project's language, then any JetBrains IDE, then the one running, then the rest")
	require.Equal(t, []string{".idea in the project", "made for its go.mod"}, found[0].Why)
	require.Equal(t, "/Applications/GoLand.app/Contents/MacOS/goland", found[0].Launcher, "an app with no launcher on PATH still opens")

	env.chosen = "vscode"
	require.Equal(t, "vscode", findIDEs(env, root)[0].ID, "the user's own pick comes first")
	env.chosen, env.editor = "", "zed --wait"
	require.Equal(t, []string{"running now", "your $EDITOR"}, findIDEs(env, t.TempDir())[0].Why)
}

func TestFindIDEs_OnLinuxAndWindows(t *testing.T) {
	linux := fakeIDEEnv(nil, []string{"/home/u/.local/share/JetBrains/Toolbox/scripts/goland", "/snap/bin/code"}, "bash\ncode\n", "", "")
	linux.goos = "linux"
	found := findIDEs(linux, t.TempDir())
	require.Equal(t, []string{"vscode", "goland"}, ids(found), "the Toolbox's scripts and snaps count; ps names what runs")
	require.Equal(t, "/snap/bin/code", found[0].Launcher)
	require.Equal(t, []string{"running now"}, found[0].Why)

	local := filepath.Join(`C:\Users\u\AppData\Local`, "Programs", "Microsoft VS Code", "bin", "code.cmd")
	win := fakeIDEEnv(nil, []string{local}, "\"Code.exe\",\"4242\",\"Console\",\"1\",\"90,000 K\"\n", "", "")
	win.goos = "windows"
	found = findIDEs(win, t.TempDir())
	require.Equal(t, []string{"vscode"}, ids(found))
	require.Equal(t, local, found[0].Launcher)
	require.Equal(t, []string{"running now"}, found[0].Why, "tasklist's Code.exe is VS Code running")
}

func TestOpen_ChangesOpensEachFileSideBySide(t *testing.T) {
	home, repo := t.TempDir(), t.TempDir()
	require.NoError(t, os.MkdirAll(config.Dir(home), 0o700))
	git := func(args ...string) {
		out, err := exec.CommandContext(t.Context(), "git", append([]string{"-C", repo, "-c", "user.email=e@e", "-c", "user.name=e"}, args...)...).CombinedOutput()
		require.NoError(t, err, string(out))
	}
	git("init", "-q")
	require.NoError(t, os.WriteFile(filepath.Join(repo, "a.go"), []byte("package a\n\nfunc Old() {}\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(repo, "gone.go"), []byte("package a\n"), 0o600))
	git("add", "-A")
	git("commit", "-q", "-m", "base")
	repo, err := filepath.EvalSymlinks(repo) // git names the checkout by its real path
	require.NoError(t, err)
	t.Chdir(repo)
	var launched [][]string
	old := launchIDE
	launchIDE = func(_ string, args []string) error { launched = append(launched, args); return nil }
	t.Cleanup(func() { launchIDE = old })
	webstorm := fakeIDEEnv([]string{"webstorm"}, nil, "", "", "webstorm")

	var out strings.Builder
	require.ErrorIs(t, openWith(t.Context(), home, webstorm, []string{"--changes"}, &out), errNoChanges)

	require.NoError(t, os.WriteFile(filepath.Join(repo, "a.go"), []byte("package a\n\nfunc Old() {}\n\nfunc A() {}\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(repo, "b.go"), []byte("package a\n"), 0o600))
	require.NoError(t, os.Remove(filepath.Join(repo, "gone.go")))
	require.NoError(t, openWith(t.Context(), home, webstorm, []string{"--changes"}, &out))
	require.Len(t, launched, 1, "one diff window, and no project launch that could stop to ask where to open")
	focusedMu.Lock()
	require.Equal(t, "webstorm", focused[len(focused)-1], "and the IDE comes to the front")
	focusedMu.Unlock()
	call := launched[0]
	require.Equal(t, "diff", call[0], "JetBrains' own diff view, never a .diff file")
	before, after := call[1], call[2]
	was, err := os.ReadFile(filepath.Join(before, "a.go"))
	require.NoError(t, err)
	require.Equal(t, "package a\n\nfunc Old() {}\n", string(was), "a.go as it was")
	link, err := os.Readlink(filepath.Join(after, "a.go"))
	require.NoError(t, err)
	require.Equal(t, filepath.Join(repo, "a.go"), link, "the file itself on the right, so an edit there lands in it")
	_, err = os.Stat(filepath.Join(before, "b.go"))
	require.ErrorIs(t, err, os.ErrNotExist, "a new file is only on the right")
	_, err = os.Stat(filepath.Join(before, "gone.go"))
	require.NoError(t, err, "a deleted file is only on the left")
	_, err = os.Lstat(filepath.Join(after, "gone.go"))
	require.ErrorIs(t, err, os.ErrNotExist)
	require.Contains(t, out.String(), "3 changed file(s) in WebStorm's diff view")

	// VS Code and its kin: the project, then a diff tab per file.
	launched = nil
	require.NoError(t, openWith(t.Context(), home, fakeIDEEnv([]string{"code"}, nil, "", "", "vscode"), []string{"--changes"}, &out))
	require.Len(t, launched, 4)
	require.Equal(t, []string{repo}, launched[0])
	require.Equal(t, []string{"--diff", filepath.Join(before, "a.go"), filepath.Join(repo, "a.go")}, launched[1])
	require.Equal(t, []string{"--diff", os.DevNull, filepath.Join(repo, "b.go")}, launched[2], "a new file was empty before")
	require.Equal(t, []string{"--diff", filepath.Join(before, "gone.go"), os.DevNull}, launched[3])

	// An IDE without a diff view gets each file at its first change; a deleted file has nowhere to open.
	launched = nil
	require.NoError(t, openWith(t.Context(), home, fakeIDEEnv([]string{"zed"}, nil, "", "", "zed"), []string{"--changes"}, &out))
	require.Len(t, launched, 2)
	require.Equal(t, []string{filepath.Join(repo, "a.go") + ":4", filepath.Join(repo, "b.go") + ":1"}, launched[1])

	// --print still writes one diff for a viewer of the caller's own, opening nothing.
	launched = nil
	var printed strings.Builder
	require.NoError(t, openWith(t.Context(), home, fakeIDEEnv(nil, nil, "", "", ""), []string{"--changes", "--print"}, &printed))
	require.Empty(t, launched)
	written, err := os.ReadFile(strings.TrimSpace(printed.String()))
	require.NoError(t, err)
	require.Contains(t, string(written), "+func A() {}")
	require.ErrorIs(t, openWith(t.Context(), home, webstorm, []string{"--print", "a.go"}, &out), errOpenUsage)
}

func TestOpen_ChangesWithoutACommitOrARepository(t *testing.T) {
	home, repo := t.TempDir(), t.TempDir()
	require.NoError(t, os.MkdirAll(config.Dir(home), 0o700))
	t.Chdir(repo)
	old := launchIDE
	var launched [][]string
	launchIDE = func(_ string, args []string) error { launched = append(launched, args); return nil }
	t.Cleanup(func() { launchIDE = old })
	env := fakeIDEEnv([]string{"zed"}, nil, "", "", "zed")
	var out strings.Builder
	require.ErrorIs(t, openWith(t.Context(), home, env, []string{"--changes"}, &out), errNotRepo)
	require.ErrorIs(t, openWith(t.Context(), home, env, []string{"--changes", "a.go"}, &out), errOpenUsage, "paths are not mixed in")

	out2, err := exec.CommandContext(t.Context(), "git", "-C", repo, "init", "-q").CombinedOutput()
	require.NoError(t, err, string(out2))
	require.NoError(t, os.WriteFile(filepath.Join(repo, "staged.go"), []byte("package a\n"), 0o600))
	out2, err = exec.CommandContext(t.Context(), "git", "-C", repo, "add", "staged.go").CombinedOutput()
	require.NoError(t, err, string(out2))
	require.NoError(t, openWith(t.Context(), home, env, []string{"--changes"}, &out))
	resolved, err := filepath.EvalSymlinks(repo)
	require.NoError(t, err)
	require.Equal(t, []string{filepath.Join(resolved, "staged.go") + ":1"}, launched[len(launched)-1], "with no commit, the staged file is the change")
}

func TestIDEArgs_OpenEachFileAtItsLine(t *testing.T) {
	places := []idePlace{{Path: "/r/a.go", Line: 12}, {Path: "/r/b.go"}}
	require.Equal(t, [][]string{{"-g", "/r/a.go:12", "-g", "/r/b.go"}}, ideArgs(ideGoto, places))
	require.Equal(t, [][]string{{"/r/a.go:12", "/r/b.go"}}, ideArgs(ideColon, places))
	require.Equal(t, [][]string{{"--line", "12", "/r/a.go"}, {"/r/b.go"}}, ideArgs(ideJetBrains, places))
}

func TestOpen_AsksToPickThenRemembersThePick(t *testing.T) {
	home, dir := t.TempDir(), t.TempDir()
	require.NoError(t, os.MkdirAll(config.Dir(home), 0o700))
	t.Chdir(dir)
	require.NoError(t, os.WriteFile("a.go", []byte("package a\n"), 0o600))
	var launched [][]string
	old := launchIDE
	launchIDE = func(bin string, args []string) error {
		launched = append(launched, append([]string{bin}, args...))
		return nil
	}
	t.Cleanup(func() { launchIDE = old })
	env := fakeIDEEnv([]string{"code", "zed"}, nil, "", "", "")

	var out strings.Builder
	require.ErrorIs(t, openWith(t.Context(), home, env, []string{"a.go:3"}, &out), errPickIDE, "two IDEs and no pick yet: nothing opens")
	require.Contains(t, out.String(), "1. vscode  Visual Studio Code")
	require.Contains(t, out.String(), "2. zed  Zed")
	require.Empty(t, launched)

	out.Reset()
	require.NoError(t, openWith(t.Context(), home, env, []string{"--ide", "zed", "a.go:3"}, &out))
	require.Equal(t, [][]string{{"/usr/local/bin/zed", filepath.Join(dir, "a.go") + ":3"}}, launched)
	require.Equal(t, "zed", chosenIDE(home), "the pick is remembered")

	env.chosen = chosenIDE(home)
	require.NoError(t, openWith(t.Context(), home, env, []string{"a.go"}, &out), "the remembered IDE opens without asking")
	require.Len(t, launched, 2)

	require.ErrorIs(t, openWith(t.Context(), home, env, []string{"missing.go:1"}, &out), errOpenUsage, "a file that is not there is not created")
	require.ErrorIs(t, openWith(t.Context(), home, env, []string{"--ide", "notepad", "a.go"}, &out), errOpenUsage)
}
