// Package splittest makes the file_split moves the moves tests carry: a map that runs the tests'
// own splitter (testdata/split.go, run with `go run` from the map's registry directory), and the
// move commit a move pull request makes with it.
package splittest

import (
	"context"
	_ "embed"
	"encoding/json"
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

// WithRegistry is tree with m's registry directory added: its manifest.json, and files (names in
// the directory to their contents), split.go the tests' splitter where files names none. It
// returns the tree and m with its Registry set to the directory's tree, as manifest.Read sets it.
func WithRegistry(t testing.TB, r *gitx.Repo, tree string, m manifest.Manifest, files map[string]string) (string, manifest.Manifest) {
	t.Helper()
	ctx := context.Background()
	if files == nil {
		files = map[string]string{"split.go": Splitter}
	}
	data, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	files["manifest.json"] = string(data) + "\n"
	dir := manifest.RegistryDir + "/" + m.ID
	var edits []gitx.Edit
	for name, content := range files {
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
	if m.Registry, err = r.Line(ctx, "rev-parse", "--verify", out+":"+dir); err != nil {
		t.Fatal(err)
	}
	return out, m
}

// MoveCommit commits on parent the split m as a move pull request makes it with legion-carry
// apply: m's registry directory added to parent's tree, then m applied to that tree. It returns
// the commit, which no ref names.
func MoveCommit(t testing.TB, r *gitx.Repo, parent string, m manifest.Manifest) string {
	t.Helper()
	ctx := context.Background()
	tree, m := WithRegistry(t, r, parent+"^{tree}", m, nil)
	moved, err := transform.Apply(ctx, r, tree, m)
	if err != nil {
		t.Fatal(err)
	}
	commit, err := r.CommitTree(ctx, nil, moved, []string{parent}, "move "+m.ID+"\n")
	if err != nil {
		t.Fatal(err)
	}
	return commit
}
