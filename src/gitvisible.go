package src

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/codeliter/codeforge/src/guard"
)

// The walk-through question is about changes the user would commit. Most writes of a session are not: a screenshot
// copied to the scratch folder, a key piped to a file there, a script that only parses JSON. Other tabs change the same
// checkout too, so "something is uncommitted" does not make it this session's. What the session changed is therefore
// read from git and the file system: the file an edit tool named, or one that changed while a command ran.

// editSlack covers clocks and file systems that round a file's time.
const editSlack = 2 * time.Second

// changedForGit reports whether any of edits left a change git shows as uncommitted. cwd is where the session works.
// Outside a repository there is nothing to commit, so nothing to ask.
func changedForGit(ctx context.Context, cwd string, edits []guard.FileEdit) bool {
	var timed []guard.FileEdit
	seen := map[string]bool{}
	for _, e := range edits {
		if e.Path == "" {
			timed = append(timed, e)
			continue
		}
		p := e.Path
		if !filepath.IsAbs(p) {
			p = filepath.Join(cwd, p)
		}
		if seen[p] {
			continue
		}
		seen[p] = true
		if uncommittedPath(ctx, p) {
			return true
		}
	}
	return len(timed) > 0 && changedDuring(ctx, cwd, timed, false)
}

// pickUndone reports whether edits made after a pick changed something the call in could now commit, so the pick was about
// another change. When where the call works cannot be read, any edit counts.
func pickUndone(ctx context.Context, in guard.Input, edits []guard.FileEdit) bool {
	dirs, ok := guard.RunsIn(in)
	named := func(e guard.FileEdit) bool { return e.Path != "" }
	timed := slices.DeleteFunc(slices.Clone(edits), named)
	if !ok || changedForGit(ctx, in.Cwd, slices.DeleteFunc(slices.Clone(edits), func(e guard.FileEdit) bool { return !named(e) })) {
		return true
	}
	seen := map[string]bool{}
	for _, d := range dirs {
		if !seen[d] && len(timed) > 0 && changedDuring(ctx, d, timed, true) {
			return true
		}
		seen[d] = true
	}
	return false
}

// uncommittedPath reports whether git shows the file at p as changed, new or deleted, in whatever repository holds it.
func uncommittedPath(ctx context.Context, p string) bool {
	if engineState(p) {
		return false
	}
	dir := existingDir(filepath.Dir(p))
	rel, err := filepath.Rel(dir, p)
	if err != nil {
		return false
	}
	out, err := exec.CommandContext(ctx, "git", "-C", dir, "status", "--porcelain", "--", ":(literal)"+rel).Output()
	return err == nil && len(strings.TrimSpace(string(out))) > 0
}

// changedDuring reports whether an uncommitted file of the checkout at cwd changed while one of edits ran. strict also
// counts a file moved into place or given an older time then, which keeps the modification time of its content.
func changedDuring(ctx context.Context, cwd string, edits []guard.FileEdit, strict bool) bool {
	root, err := guard.RepoRoot(ctx, cwd)
	if err != nil {
		return false
	}
	out, err := exec.CommandContext(ctx, "git", "-C", root, "status", "--porcelain", "-z", "--untracked-files=all", "--no-renames").Output()
	if err != nil {
		return false
	}
	for entry := range strings.SplitSeq(string(out), "\x00") {
		const status = 3 // two letters and a space
		if len(entry) <= status || engineState(entry[status:]) {
			continue
		}
		p := filepath.Join(root, filepath.FromSlash(entry[status:]))
		info, err := os.Lstat(p)
		if err != nil {
			// A deleted or moved file has no time of its own: its folder changed when it went.
			info, err = os.Stat(existingDir(filepath.Dir(p)))
		}
		if err == nil && (ranAt(edits, info.ModTime()) || strict && ranAt(edits, changeTime(info))) {
			return true
		}
	}
	return false
}

// ranAt reports whether one of edits was running at t. An edit whose time is unknown counts as running.
func ranAt(edits []guard.FileEdit, t time.Time) bool {
	return slices.ContainsFunc(edits, func(e guard.FileEdit) bool {
		return e.From.IsZero() || !t.Before(e.From.Add(-editSlack)) && (e.To.IsZero() || !t.After(e.To.Add(editSlack)))
	})
}

// engineState reports a path in Empryo's own folder of a project, where its scratch files are.
func engineState(p string) bool {
	return slices.Contains(strings.Split(filepath.ToSlash(p), "/"), ".empryo")
}

// existingDir is dir, or the nearest folder above it that is still there.
func existingDir(dir string) string {
	for {
		if info, err := os.Stat(dir); err == nil && info.IsDir() || filepath.Dir(dir) == dir {
			return dir
		}
		dir = filepath.Dir(dir)
	}
}
