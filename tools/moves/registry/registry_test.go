// Package registry holds one directory per structural move, tools/moves/registry/<id>/, with the
// move's map in manifest.json. Its test is each move pull request's own map test.
package registry_test

import (
	"context"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/moves/internal/check"
)

// main is the branch every move is checked against: main as the remote has it.
const main = "origin/main"

// TestRegistryMoves holds the head of the checkout this test runs in (git's HEAD, or jj's @-) to
// its moves: each registry directory the head adds over its merge base with origin/main must be
// its map applied to that merge base, and the head may edit no map origin/main has merged. Where
// it cannot read the head, origin/main or the merge base, it fails and names what it could not
// read; it never passes having checked nothing.
func TestRegistryMoves(t *testing.T) {
	report, err := check.Head(context.Background(), ".", main)
	if err != nil {
		t.Fatal(err)
	}
	for _, problem := range report.Problems {
		t.Error(problem)
	}
	t.Logf("the head %s adds %d move map(s) over its merge base %s with %s: [%s]; each was checked against its map, and the head was checked to edit no map %s holds",
		report.Head, len(report.Moves), report.Base, main, strings.Join(report.Moves, " "), main)
}
