// Package splittest makes the file_split moves the moves tests carry: maps that run the tests' own
// splitters and joiner (testdata/*.go, each run with `go run` from the map's registry directory),
// and the move commit a move pull request makes with one.
package splittest

import (
	"context"
	"embed"
	"encoding/json"
	"slices"
	"testing"

	"github.com/sjawhar/legion/tools/moves/internal/gitx"
	"github.com/sjawhar/legion/tools/moves/internal/manifest"
	"github.com/sjawhar/legion/tools/moves/internal/transform"
)

// Splitter is the source of the tests' splitter, which a map's registry directory holds as
// split.go.
//
//go:embed testdata/split.go
var Splitter string

// programs holds the tests' splitters and joiner by file name: split.go (Map's splitter),
// pysplit.go (PythonMap's), gosplit.go (GoMap's) and join.go (the joiner of each).
//
//go:embed testdata/*.go
var programs embed.FS

// fileSplit is a file_split map of the shared file to per-entry files under dir, split by
// splitter. It reads the shared file and writes the shared file and dir.
func fileSplit(id, shared, dir string, splitter []string) manifest.Manifest {
	return manifest.Manifest{
		ID: id, Kind: manifest.FileSplit,
		Sources: []string{shared}, Destinations: []string{dir},
		Splitter: splitter,
		Reads:    []string{shared},
		Writes:   []string{shared, dir},
	}
}

// Map is a file_split map of the shared file to per-entry files under dir, entries starting at
// lines start matches, run by the tests' splitter, with the settle rules settle. It writes the
// shared file and dir. It names no joiner, so the carry merges its entries one by one.
func Map(id, shared, dir, start string, settle ...string) manifest.Manifest {
	m := fileSplit(id, shared, dir, []string{"go", "run", "split.go", shared, dir, start})
	m.Settle = settle
	return m
}

// JoinedMap is Map with the tests' joiner named, which puts each entry back at its
// "@entry <path>" line of the skeleton, so the carry may merge the shared file whole.
func JoinedMap(id, shared, dir, start string) manifest.Manifest {
	m := Map(id, shared, dir, start)
	m.Joiner = Joiner(shared, "^@entry (.+)$")
	return m
}

// PythonMap is a file_split map of the Python module shared to one file per top-level def or class
// under dir, split by pysplit.go, whose skeleton imports each entry in its place, and joined by the
// tests' joiner.
func PythonMap(id, shared, dir string) manifest.Manifest {
	m := fileSplit(id, shared, dir, []string{"go", "run", "pysplit.go", shared, dir})
	m.Joiner = Joiner(shared, `^from [\w.]+ import \w+  # entry (\S+)$`)
	return m
}

// GoMap is a file_split map of the Go file shared to one file per top-level function under dir,
// split by gosplit.go, which parses only a whole Go file, and joined by the tests' joiner.
func GoMap(id, shared, dir string) manifest.Manifest {
	m := fileSplit(id, shared, dir, []string{"go", "run", "gosplit.go", dir, shared})
	m.Joiner = Joiner(shared, `^// entry (\S+)$`)
	return m
}

// Joiner is the command of the tests' joiner, join.go, for the shared file: a skeleton line that
// placeholder matches stands for the entry whose path its first group holds. The shared path
// comes last, as gosplit.go takes it, since go run would build an argument ending in .go that
// follows the program's own file.
func Joiner(shared, placeholder string) []string {
	return []string{"go", "run", "join.go", placeholder, shared}
}

// Beside is m with its entries beside its shared file: glob, a pattern of the shared file's own
// directory, is its one destination, and its writes are the shared file and glob. m's splitter
// writes its entries in that directory.
func Beside(m manifest.Manifest, glob string) manifest.Manifest {
	m.Destinations = []string{glob}
	m.Writes = []string{m.Sources[0], glob}
	return m
}

// WithRegistry is tree with m's registry directory added, holding its manifest.json and each of
// the tests' programs that m's splitter or joiner names. It returns the tree and m with its
// Registry set to the directory's tree, as manifest.Read sets it.
func WithRegistry(t testing.TB, r *gitx.Repo, tree string, m manifest.Manifest) (string, manifest.Manifest) {
	t.Helper()
	ctx := context.Background()
	data, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	dir := manifest.RegistryDir + "/" + m.ID
	files := map[string][]byte{"manifest.json": append(data, '\n')}
	for _, arg := range slices.Concat(m.Splitter, m.Joiner) {
		if source, err := programs.ReadFile("testdata/" + arg); err == nil {
			files[arg] = source
		}
	}
	var edits []gitx.Edit
	for name, content := range files {
		blob, err := r.HashBlob(ctx, content)
		if err != nil {
			t.Fatal(err)
		}
		edits = append(edits, gitx.Edit{Path: dir + "/" + name, Mode: "100644", OID: blob})
	}
	out, err := r.EditTree(ctx, tree, edits)
	if err != nil {
		t.Fatal(err)
	}
	// <tree>:<dir> names the directory's tree; Repo.Tree would add ^{tree} to the path itself.
	if m.Registry, err = r.Line(ctx, "rev-parse", "--verify", "--end-of-options", out+":"+dir); err != nil {
		t.Fatal(err)
	}
	return out, m
}

// MoveTree is tree as the split m's move pull request makes it with legion-carry apply: m's
// registry directory added, then m applied.
func MoveTree(t testing.TB, r *gitx.Repo, tree string, m manifest.Manifest) string {
	t.Helper()
	tree, m = WithRegistry(t, r, tree, m)
	moved, err := transform.Apply(context.Background(), r, tree, m)
	if err != nil {
		t.Fatal(err)
	}
	return moved
}

// MoveCommit commits on parent the split m as its move pull request makes it. It returns the
// commit, which no ref names.
func MoveCommit(t testing.TB, r *gitx.Repo, parent string, m manifest.Manifest) string {
	t.Helper()
	commit, err := r.CommitTree(context.Background(), nil, MoveTree(t, r, parent+"^{tree}", m), []string{parent}, "move "+m.ID+"\n")
	if err != nil {
		t.Fatal(err)
	}
	return commit
}
