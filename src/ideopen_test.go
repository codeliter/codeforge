package src

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/codeliter/codeforge/src/config"
)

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
