package texttreefill

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

// The retention's rows: which display parser versions of text_trees and their sources a pass
// drops, and how (retain).

// The retention drops no version while this build's own fill is unfinished: a pass stopped before
// its fill reached the end leaves the old version whole, and the pass that
// finishes the fill then drops it. The two would otherwise run over the same table at the same
// time, the delete of one version beside the inserts of another.
func TestTheRetentionWaitsUntilThisBuildsFillHasFinished(t *testing.T) {
	ctx := context.Background()
	database, _ := openFill(t)
	now := pmdoc.DisplayTreeVersionNow()
	seedTrees(t, database, now-2, 5)
	seedTrees(t, database, now-1, 5)
	seed(t, database, fmt.Sprintf(`insert into text_tree_builds (build_commit, version) values ('previous', %d)`, now-1))
	seedBroadcasts(t, database, 6)
	withFillBatch(t, 2)
	fake := clocktest.New(time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC))
	stopped := newRestRecorder(fake)
	stopped.stop = func(rests int) bool { return rests == 0 }

	pass(ctx, database.Pool, stopped.pace(discard), "current")
	if counts := versionCounts(t, database); counts[now-2] != 5 || counts[now] != 2 {
		t.Fatalf("a pass stopped after its first batch left %v, want the 5 rows of version %d kept and the 2 trees of that batch at %d",
			counts, now-2, now)
	}

	pass(ctx, database.Pool, newRestRecorder(fake).pace(discard), "current")
	if counts := versionCounts(t, database); len(counts) != 2 || counts[now-1] != 5 || counts[now] != 6 {
		t.Errorf("the pass that finished the fill left %v, want 5 rows at version %d and 6 at %d and none at %d",
			counts, now-1, now, now-2)
	}
}

// versionCounts is how many rows text_trees holds at each display parser version.
func versionCounts(t *testing.T, database *store.Store) map[int]int {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(),
		`select version, count(*)::int from text_trees group by version`)
	if err != nil {
		t.Fatalf("count the stored trees by version: %v", err)
	}
	defer rows.Close()
	counts := map[int]int{}
	for rows.Next() {
		var version, count int
		if err := rows.Scan(&version, &count); err != nil {
			t.Fatalf("count the stored trees by version: %v", err)
		}
		counts[version] = count
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("count the stored trees by version: %v", err)
	}
	return counts
}

// seedTrees writes count rows of text_trees at version, each with a sum of its own, and the
// version's finished cursor. The tree bytes are no reading of any text: the retention reads none.
func seedTrees(t *testing.T, database *store.Store, version, count int) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `
		insert into text_trees (sum, mode, version, tree)
		select sha256(convert_to($1::integer || '/' || n, 'UTF8')), 0, $1::integer, '\x7b7d'::bytea
		  from generate_series(1, $2) n
	`, version, count); err != nil {
		t.Fatalf("seed %d trees at version %d: %v", count, version, err)
	}
	if _, err := database.Pool.Exec(context.Background(),
		`insert into text_tree_rebuild (version, through, done) values ($1, now(), true)`, version); err != nil {
		t.Fatalf("write the cursor of version %d: %v", version, err)
	}
}

// The retention deletes the sources of the versions it drops with their trees, and keeps those of
// the versions it keeps: the build that served before this one, and this build.
func TestTheRetentionDeletesTheSourcesOfTheVersionsItDrops(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	now := pmdoc.DisplayTreeVersionNow()
	markdown := "# A version\n\nIts words.\n"
	sum := pmdoc.TextSum(markdown)
	tree, _, encoded := pmdoc.DisplayTreeWithSourcesToStore(sum, markdown, pmdoc.DisplayLatest)
	if _, err := database.Pool.Exec(ctx, `
		with trees as (
			insert into text_trees (sum, mode, version, tree)
			select $1, $2, version, $4 from generate_series($3::integer - 2, $3) as version
			returning sum, mode, version
		)
		insert into text_tree_sources (sum, mode, version, sources)
		select sum, mode, version, $5 from trees`,
		sum[:], int16(pmdoc.DisplayLatest), now, []byte(tree), encoded,
	); err != nil {
		t.Fatalf("seed trees and sources at three parser versions: %v", err)
	}
	seed(t, database, fmt.Sprintf(`insert into text_tree_builds (build_commit, version) values ('previous', %d)`, now-1))
	fake := clocktest.New(time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC))
	fill, _ := tracedFill(t, database, fake, 100*time.Millisecond)

	if _, err := retain(ctx, fill, now, "current", newRestRecorder(fake).pace(discard)); err != nil {
		t.Fatalf("run the retention: %v", err)
	}
	want := []int{now - 1, now}
	for _, table := range []string{"text_trees", "text_tree_sources"} {
		var got []int
		if err := database.Pool.QueryRow(ctx, `select array_agg(version order by version) from `+table).Scan(&got); err != nil {
			t.Fatalf("read retained %s versions: %v", table, err)
		}
		if !slices.Equal(got, want) {
			t.Errorf("%s holds parser versions %v, want %v", table, got, want)
		}
	}
}

// The retention deletes older versions in batches of at most retainBatch rows, one statement each
// and a rest after each as long as it ran, and then the cursor of every version it dropped.
func TestTheRetentionDeletesInBatchesAndKeepsTheBuildVersions(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	now := pmdoc.DisplayTreeVersionNow()
	seedTrees(t, database, now-3, 7)
	seedTrees(t, database, now-2, 18)
	seedTrees(t, database, now-1, 4)
	seedTrees(t, database, now, 3)
	seed(t, database, fmt.Sprintf(`insert into text_tree_builds (build_commit, version) values ('previous', %d)`, now-1))
	withRetainBatch(t, 10)
	fake := clocktest.New(time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC))
	fill, tracer := tracedFill(t, database, fake, 100*time.Millisecond)
	rests := newRestRecorder(fake)

	done, err := retain(ctx, fill, now, "current", rests.pace(discard))
	if err != nil {
		t.Fatalf("run the retention: %v", err)
	}
	if done.trees != 25 || done.cursors != 2 {
		t.Errorf("the retention deleted %d trees and %d cursors, want 25 and 2", done.trees, done.cursors)
	}
	if want := []int64{10, 10, 5}; !slices.Equal(tracer.deletes, want) {
		t.Errorf("the retention deleted %v rows a statement, want %v: batches of at most %d", tracer.deletes, want, retainBatch)
	}
	if len(rests.rests) != 2 {
		t.Errorf("the retention rested %d times, want once after each of its two full batches: %+v", len(rests.rests), rests.rests)
	}
	for index, rest := range rests.rests {
		if rest.worked <= 0 || rest.rested < rest.worked {
			t.Errorf("rest %d was %s after %s of work, want at least as long as the work", index, rest.rested, rest.worked)
		}
	}
	counts := versionCounts(t, database)
	if len(counts) != 2 || counts[now] != 3 || counts[now-1] != 4 {
		t.Errorf("the table holds %v, want 4 rows at version %d and 3 at %d", counts, now-1, now)
	}
	var cursors []int
	rows, err := database.Pool.Query(ctx, `select version from text_tree_rebuild order by version`)
	if err != nil {
		t.Fatalf("read the cursors: %v", err)
	}
	if cursors, err = pgx.CollectRows(rows, pgx.RowTo[int]); err != nil {
		t.Fatalf("read the cursors: %v", err)
	}
	if want := []int{now - 1, now}; !slices.Equal(cursors, want) {
		t.Errorf("the cursors left are those of versions %v, want %v", cursors, want)
	}

	// Nothing is deleted twice, and a second pass of the retention finds nothing to do.
	again, err := retain(ctx, fill, now, "current", rests.pace(discard))
	if err != nil {
		t.Fatalf("run the retention again: %v", err)
	}
	if again.trees != 0 || again.cursors != 0 {
		t.Errorf("the second retention deleted %d trees and %d cursors, want none", again.trees, again.cursors)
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
