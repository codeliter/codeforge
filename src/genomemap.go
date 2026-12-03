package src

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"net/url"
	"os"
	"path/filepath"

	_ "modernc.org/sqlite" // the Genome's index is a SQLite database
)

// The Genome is Empryo's index of a repository, kept live in the project's .empryo/genome.db while Empryo runs: every
// declaration with its exact lines, and every call resolved to the declaration it calls. Empryo publishes no API for
// it, so the map reads the database itself, read-only, and trusts it only where it is sure the index describes the
// code on disk; anywhere else the map falls back to reading names from the code (walkMap).

// genomeDB is where Empryo keeps a project's index.
const genomeDB = ".empryo/genome.db"

// errGenomeStale says the index does not describe the code as it is on disk.
var errGenomeStale = errors.New("the Genome is out of date")

// genomeStop is the declaration a stop sits in, as the Genome knows it.
type genomeStop struct {
	id, file int64
	name     string
	from, to int
}

// genomeMap reads how the stops connect from the Genome of the checkout at root: a stop is the innermost declaration
// its line sits in, and it uses another stop when code in it calls that stop's declaration. paths are the stops'
// paths relative to root. It fails when there is no index, it cannot be read, or a stop's file changed since it was
// indexed: the caller then reads the map from the code.
func genomeMap(ctx context.Context, root string, paths []string, stops []walkStop) ([]mapNode, error) {
	db, err := openGenome(root)
	if err != nil {
		return nil, err
	}
	defer db.Close()
	files := map[string]int64{}
	for _, p := range paths {
		if _, ok := files[p]; ok {
			continue
		}
		id, err := genomeFile(ctx, db, root, p)
		if err != nil {
			return nil, err
		}
		files[p] = id
	}
	at := make([]genomeStop, len(stops))
	for i, s := range stops {
		row := db.QueryRowContext(ctx, `SELECT id, name, line, end_line FROM symbols
			WHERE file_id = ? AND kind IN ('function', 'type') AND line <= ? AND end_line >= ?
			ORDER BY end_line - line, line DESC LIMIT 1`, files[paths[i]], s.Line, s.Line)
		g := genomeStop{file: files[paths[i]]}
		switch err := row.Scan(&g.id, &g.name, &g.from, &g.to); {
		case errors.Is(err, sql.ErrNoRows): // in no declaration: on the map with no name and no links
		case err != nil:
			return nil, fmt.Errorf("reading the Genome's declarations: %w", err)
		}
		at[i] = g
	}
	nodes := make([]mapNode, len(stops))
	for i, a := range at {
		nodes[i].Name = a.name
		if a.id == 0 {
			continue
		}
		callees, err := genomeCallees(ctx, db, a)
		if err != nil {
			return nil, err
		}
		for j, b := range at {
			if i != j && b.id != 0 && b.id != a.id && callees[b.id] {
				nodes[i].Uses = append(nodes[i].Uses, j)
			}
		}
	}
	return nodes, nil
}

// openGenome opens root's index read-only; Empryo may be writing it.
func openGenome(root string) (*sql.DB, error) {
	path := filepath.Join(root, filepath.FromSlash(genomeDB))
	if _, err := os.Stat(path); err != nil {
		return nil, fmt.Errorf("no Genome in %s: %w", root, err)
	}
	u := url.URL{Scheme: "file", Path: path}
	q := u.Query()
	q.Set("mode", "ro")
	q.Add("_pragma", "busy_timeout(500)")
	q.Add("_pragma", "query_only(1)")
	u.RawQuery = q.Encode()
	db, err := sql.Open("sqlite", u.String())
	if err != nil {
		return nil, fmt.Errorf("opening the Genome: %w", err)
	}
	db.SetMaxOpenConns(1)
	return db, nil
}

// genomeFile is the index's id for the file at path under root, when the index read it as it is on disk now.
func genomeFile(ctx context.Context, db *sql.DB, root, path string) (int64, error) {
	var id int64
	var mtime float64
	err := db.QueryRowContext(ctx, "SELECT id, mtime_ms FROM files WHERE path = ?", path).Scan(&id, &mtime)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, fmt.Errorf("%s is not in the Genome: %w", path, errGenomeStale)
	}
	if err != nil {
		return 0, fmt.Errorf("reading the Genome's files: %w", err)
	}
	info, err := os.Stat(filepath.Join(root, filepath.FromSlash(path)))
	if err != nil {
		return 0, fmt.Errorf("reading %s: %w", path, err)
	}
	if math.Abs(float64(info.ModTime().UnixNano())/1e6-mtime) >= 1 {
		return 0, fmt.Errorf("%s changed since it was indexed: %w", path, errGenomeStale)
	}
	return id, nil
}

// reviewMapNodes reads how the stops connect: from the Genome when r reads the working tree and the Genome knows
// every stop's file as it is, from the code by name otherwise. fromGenome says which.
func reviewMapNodes(ctx context.Context, stops []walkStop, r *codeReader) (nodes []mapNode, fromGenome bool) {
	if r.root != "" && r.ref == "" {
		paths := make([]string, len(stops))
		local := true
		for i, s := range stops {
			paths[i] = filepath.ToSlash(filepath.Clean(r.path(s.Path)))
			local = local && validRepoPath(paths[i])
		}
		if local {
			if nodes, err := genomeMap(ctx, r.root, paths, stops); err == nil {
				return nodes, true
			}
		}
	}
	return walkMap(stops, r.read), false
}

// genomeCallees are the declarations called anywhere in a's, a function written inside it included: the Genome
// names the innermost caller.
func genomeCallees(ctx context.Context, db *sql.DB, a genomeStop) (map[int64]bool, error) {
	rows, err := db.QueryContext(ctx, `SELECT c.callee_symbol_id FROM calls c JOIN symbols s ON s.id = c.caller_symbol_id
		WHERE s.file_id = ? AND s.line >= ? AND s.end_line <= ? AND c.callee_symbol_id IS NOT NULL`, a.file, a.from, a.to)
	if err != nil {
		return nil, fmt.Errorf("reading the Genome's calls: %w", err)
	}
	defer rows.Close()
	callees := map[int64]bool{}
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("reading the Genome's calls: %w", err)
		}
		callees[id] = true
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("reading the Genome's calls: %w", err)
	}
	return callees, nil
}
