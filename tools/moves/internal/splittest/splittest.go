// Package splittest makes the file_split moves the moves tests carry: a map that runs the tests'
// own splitter (testdata/split.go, run with `go run` from the map's registry directory), and the
// move commit a move pull request makes with it.
package splittest

import (
	"context"
	_ "embed"
	"encoding/json"
	"testing"

	"github.com/cybermonklabs/legion/tools/moves/internal/gitx"
	"github.com/cybermonklabs/legion/tools/moves/internal/manifest"
	"github.com/cybermonklabs/legion/tools/moves/internal/transform"
)

// Splitter is the source of the tests' splitter, which a map's registry directory holds as
// split.go.
//
//go:embed testdata/split.go
var Splitter string

// Map is a file_split map of the shared file to per-entry files under dir, entries starting at
// lines start matches, run by the tests' splitter, with the settle rules settle. It writes the
// shared file and dir.
func Map(id, shared, dir, start string, settle ...string) manifest.Manifest {
	return manifest.Manifest{
		ID: id, Kind: manifest.FileSplit,
		Sources: []string{shared}, Destinations: []string{dir},
		Splitter: []string{"go", "run", "split.go", shared, dir, start},
		Settle:   settle,
		Reads:    []string{shared},
		Writes:   []string{shared, dir},
	}
}

// WithRegistry is tree with m's registry directory added, holding its manifest.json and the
// tests' splitter as split.go. It returns the tree and m with its Registry set to the directory's
// tree, as manifest.Read sets it.
func WithRegistry(t testing.TB, r *gitx.Repo, tree string, m manifest.Manifest) (string, manifest.Manifest) {
	t.Helper()
	ctx := context.Background()
	data, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	dir := manifest.RegistryDir + "/" + m.ID
	var edits []gitx.Edit
	for name, content := range map[string]string{"manifest.json": string(data) + "\n", "split.go": Splitter} {
		blob, err := r.HashBlob(ctx, []byte(content))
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
