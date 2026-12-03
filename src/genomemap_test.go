package src

import (
	"database/sql"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// genomeRepo writes a checkout with a.go and its Genome: run calls helper, helper calls nothing, and other is a
// function whose name run writes in a comment only.
func genomeRepo(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	code := "package a\n\nfunc run() {\n\t// other\n\thelper()\n}\n\nfunc helper() {}\n\nfunc other() {}\n"
	path := filepath.Join(root, "a.go")
	require.NoError(t, os.WriteFile(path, []byte(code), 0o600))
	info, err := os.Stat(path)
	require.NoError(t, err)
	require.NoError(t, os.MkdirAll(filepath.Join(root, ".empryo"), 0o700))
	db, err := sql.Open("sqlite", filepath.Join(root, genomeDB))
	require.NoError(t, err)
	defer db.Close()
	for _, q := range []string{
		`CREATE TABLE files (id INTEGER PRIMARY KEY, path TEXT NOT NULL UNIQUE, mtime_ms REAL NOT NULL)`,
		`CREATE TABLE symbols (id INTEGER PRIMARY KEY, file_id INTEGER NOT NULL, name TEXT NOT NULL, kind TEXT NOT NULL, line INTEGER NOT NULL, end_line INTEGER NOT NULL)`,
		`CREATE TABLE calls (caller_symbol_id INTEGER NOT NULL, callee_name TEXT NOT NULL, callee_symbol_id INTEGER, callee_file_id INTEGER, line INTEGER NOT NULL)`,
		`INSERT INTO symbols VALUES (1, 1, 'run', 'function', 3, 6), (2, 1, 'helper', 'function', 8, 8), (3, 1, 'other', 'function', 10, 10)`,
		`INSERT INTO calls VALUES (1, 'helper', 2, 1, 5)`,
	} {
		_, err := db.ExecContext(t.Context(), q)
		require.NoError(t, err, q)
	}
	_, err = db.ExecContext(t.Context(), `INSERT INTO files VALUES (1, 'a.go', ?)`, float64(info.ModTime().UnixNano())/1e6)
	require.NoError(t, err)
	return root
}

func genomeReader(root string) *codeReader {
	return &codeReader{
		root: root,
		path: func(f string) string { return f },
		read: func(f string) (string, bool) {
			b, err := os.ReadFile(filepath.Join(root, f))
			return string(b), err == nil
		},
	}
}

var genomeStops = []walkStop{{Path: "a.go", Line: 5}, {Path: "a.go", Line: 8}, {Path: "a.go", Line: 10}}

func TestReviewMapNodes_TheGenomeGivesTheCallsNotTheNamesWritten(t *testing.T) {
	root := genomeRepo(t)
	nodes, fromGenome := reviewMapNodes(t.Context(), genomeStops, genomeReader(root))
	require.True(t, fromGenome)
	require.Equal(t, []mapNode{{Name: "run", Uses: []int{1}}, {Name: "helper"}, {Name: "other"}}, nodes,
		"run calls helper; naming other in a comment is no call")
	byName := walkMap(genomeStops, genomeReader(root).read)
	require.Equal(t, []int{1, 2}, byName[0].Uses, "read by name, the comment links run to other")
}

func TestReviewMapNodes_ReadsTheCodeWhenTheGenomeCannotBeTrusted(t *testing.T) {
	t.Run("a file changed since it was indexed", func(t *testing.T) {
		root := genomeRepo(t)
		later := time.Now().Add(time.Hour)
		require.NoError(t, os.Chtimes(filepath.Join(root, "a.go"), later, later))
		_, fromGenome := reviewMapNodes(t.Context(), genomeStops, genomeReader(root))
		require.False(t, fromGenome)
	})
	t.Run("no Genome", func(t *testing.T) {
		root := genomeRepo(t)
		require.NoError(t, os.Remove(filepath.Join(root, genomeDB)))
		nodes, fromGenome := reviewMapNodes(t.Context(), genomeStops, genomeReader(root))
		require.False(t, fromGenome)
		require.Equal(t, "run", nodes[0].Name)
	})
	t.Run("a PR's head, not the working tree", func(t *testing.T) {
		r := genomeReader(genomeRepo(t))
		r.ref = "refs/codeforge/head"
		_, fromGenome := reviewMapNodes(t.Context(), genomeStops, r)
		require.False(t, fromGenome)
	})
}
