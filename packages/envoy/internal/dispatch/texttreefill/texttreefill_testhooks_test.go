//go:build testhooks

package texttreefill

import (
	"context"
	"fmt"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

// A deploy that raises the display parser version is a deploy whose reads miss every stored tree,
// because a tree is served only at the version that read it. The pass keys on the version this
// build runs at, finds no finished row for it, and stores the new version's trees beside the old
// ones.
func TestAVersionBumpStartsAPassThatStoresTheNewVersionsTrees(t *testing.T) {
	ctx := context.Background()
	database, fill := openFill(t)
	bodies := seedBroadcasts(t, database, 3)
	was := pmdoc.DisplayTreeVersionNow()

	if _, err := fillVersion(ctx, fill, was, unpaced()); err != nil {
		t.Fatalf("fill at this version: %v", err)
	}
	restore := pmdoc.SetDisplayTreeVersionForTest(was + 1)
	defer restore()
	done, err := fillVersion(ctx, fill, pmdoc.DisplayTreeVersionNow(), unpaced())
	if err != nil {
		t.Fatalf("fill at the next version: %v", err)
	}
	if !done.finished || done.texts != len(bodies) {
		t.Fatalf("the pass at the next version took %d texts and finished=%v, want %d and true",
			done.texts, done.finished, len(bodies))
	}
	for _, body := range bodies {
		if _, held := storedTreeOf(t, fill, pmdoc.DisplayBody, body); !held {
			t.Errorf("no tree of %q at the new version", body)
		}
	}
	// The version before this one keeps its rows: the pods still running it read them.
	rows := versionCounts(t, database)
	if rows[was] != len(bodies) || rows[was+1] != len(bodies) {
		t.Errorf("the table holds %v, want %d rows at each of versions %d and %d", rows, len(bodies), was, was+1)
	}
}

// The bound never rises above the version this build runs at, even when newer trees exist.
func TestTheRetentionNeverDropsTheVersionThisBuildRunsAt(t *testing.T) {
	ctx := context.Background()
	database, fill := openFill(t)
	now := pmdoc.DisplayTreeVersionNow()
	table := texttrees.New(fill)
	for _, version := range []int{now, now + 1, now + 2} {
		restore := pmdoc.SetDisplayTreeVersionForTest(version)
		if err := table.Store(ctx, pmdoc.DisplayLatest, fmt.Sprintf("A text stored at version %d.", version)); err != nil {
			t.Fatalf("store a tree at version %d: %v", version, err)
		}
		restore()
	}

	done, err := retain(ctx, fill, now, "current")
	if err != nil {
		t.Fatalf("run the retention: %v", err)
	}
	if done.keptFrom != now || !slices.Equal(done.dropped, []string{"text_trees_legacy"}) {
		t.Errorf("the retention kept from %d and dropped %v, want %d and the empty legacy partition alone: the two newest versions are above this build's", done.keptFrom, done.dropped, now)
	}
	if counts := versionCounts(t, database); counts[now] != 1 || counts[now+1] != 1 || counts[now+2] != 1 {
		t.Errorf("the table holds %v, want a row at each of %d, %d and %d", counts, now, now+1, now+2)
	}
}
