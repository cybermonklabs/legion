// Package registry holds one directory per structural move, tools/moves/registry/<id>/, with the
// move's map in manifest.json. Its test is each move pull request's own map test.
package registry_test

import (
	"context"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/moves/internal/check"
	"github.com/sjawhar/legion/tools/moves/internal/gitx"
	"github.com/sjawhar/legion/tools/moves/internal/manifest"
)

// main is the branch every move is checked against: main as the remote has it.
const main = "origin/main"

// TestRegistryMoves holds the checkout's HEAD to its moves: each registry directory HEAD adds
// over its merge base with origin/main must be its map applied to that merge base, and HEAD may
// edit no map origin/main has merged. Where it cannot read origin/main or the merge base, it fails
// and names what it could not read; it never passes having checked nothing.
func TestRegistryMoves(t *testing.T) {
	ctx := context.Background()
	r, err := gitx.Open(ctx, ".")
	if err != nil {
		t.Fatalf("cannot open the checkout that holds this test: %v", err)
	}
	head, err := r.Commit(ctx, "HEAD")
	if err != nil {
		t.Fatalf("cannot read HEAD in %s: %v", r.Dir, err)
	}
	if _, err := r.Commit(ctx, main); err != nil {
		t.Fatalf("cannot read %s in %s, the branch this test checks HEAD's moves against (`git fetch origin main` makes it): %v", main, r.Dir, err)
	}
	bases, err := r.MergeBases(ctx, head, main)
	if err != nil || len(bases) != 1 {
		shallow, _ := r.Line(ctx, "rev-parse", "--is-shallow-repository")
		t.Fatalf("cannot read one merge base of HEAD %s and %s (merge bases %v, shallow history: %s): %v", head, main, bases, shallow, err)
	}
	moves, err := manifest.Enumerate(ctx, r, bases[0], head)
	if err != nil {
		t.Fatalf("cannot read the move maps HEAD adds over %s: %v", bases[0], err)
	}
	var ids []string
	for _, m := range moves {
		ids = append(ids, m.ID)
		if err := check.CheckRegenerates(ctx, r, head, main, m); err != nil {
			t.Error(err)
		}
	}
	if err := check.CheckUnedited(ctx, r, head, main); err != nil {
		t.Error(err)
	}
	t.Logf("HEAD %s adds %d move map(s) over its merge base %s with %s: [%s]; each was checked against its map, and HEAD was checked to edit no map %s holds",
		head, len(moves), bases[0], main, strings.Join(ids, " "), main)
}
