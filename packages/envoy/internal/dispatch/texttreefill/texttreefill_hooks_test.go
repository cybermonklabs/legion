//go:build testhooks

package texttreefill

import (
	"context"
	"fmt"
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

// The retention keeps the two newest versions and deletes only what is older, with the cursor of
// every version it drops. Two, because a rolling deploy runs two builds at once: the rows of the
// build beside this one are rows it would otherwise miss on and store again.
func TestTheRetentionKeepsTheTwoNewestVersionsAndTheirCursors(t *testing.T) {
	ctx := context.Background()
	database, fill := openFill(t)
	now := pmdoc.DisplayTreeVersionNow()
	table := texttrees.New(fill)
	for _, version := range []int{now - 2, now - 1, now} {
		restore := pmdoc.SetDisplayTreeVersionForTest(version)
		if err := table.Store(ctx, pmdoc.DisplayLatest, fmt.Sprintf("A text stored at version %d.", version)); err != nil {
			t.Fatalf("store a tree at version %d: %v", version, err)
		}
		if _, err := database.Pool.Exec(ctx,
			`insert into text_tree_rebuild (version, through, done) values ($1, now(), true)`, version); err != nil {
			t.Fatalf("write the cursor of version %d: %v", version, err)
		}
		restore()
	}

	trees, cursors, err := retain(ctx, fill, now)
	if err != nil {
		t.Fatalf("run the retention: %v", err)
	}
	if trees != 1 || cursors != 1 {
		t.Errorf("the retention deleted %d trees and %d cursors, want one of each", trees, cursors)
	}
	counts := versionCounts(t, database)
	if len(counts) != 2 || counts[now] != 1 || counts[now-1] != 1 {
		t.Errorf("the table holds %v, want one row at each of versions %d and %d", counts, now-1, now)
	}
	var left int
	if err := database.Pool.QueryRow(ctx,
		`select count(*)::int from text_tree_rebuild where version = $1`, now-2).Scan(&left); err != nil {
		t.Fatalf("count the dropped version's cursor: %v", err)
	}
	if left != 0 {
		t.Errorf("the cursor of version %d survived the retention", now-2)
	}

	// Nothing is deleted twice, and a second pass of the retention finds nothing to do.
	if trees, cursors, err = retain(ctx, fill, now); err != nil {
		t.Fatalf("run the retention again: %v", err)
	}
	if trees != 0 || cursors != 0 {
		t.Errorf("the second retention deleted %d trees and %d cursors, want none", trees, cursors)
	}
}

// The bound never rises above the version this build runs at, even when newer trees exist.
func TestTheRetentionNeverDeletesTheVersionThisBuildRunsAt(t *testing.T) {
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

	done, err := retain(ctx, fill, now, "current", unpaced())
	if err != nil {
		t.Fatalf("run the retention: %v", err)
	}
	if done.trees != 0 {
		t.Errorf("the retention deleted %d rows, want none: the two newest versions are above this build's", done.trees)
	}
	if counts := versionCounts(t, database); counts[now] != 1 {
		t.Errorf("the table holds %v, want the row at this build's version %d", counts, now)
	}
}
