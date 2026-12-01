package docs

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/benchtime"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/vectorsets"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// The window probe's bounds: how often it names its set again, since a served build drops a set
// no process names (vectorsets' namedGrace, ten minutes), how many ticks in a row that move no mark
// end the arm's run, its marks then taken as owners it cannot window, and how often it says how
// far it is.
const (
	probeNameEvery  = 2 * time.Minute
	probeIdleTicks  = 30
	probeReportTick = 100
)

// TestANewSetWindowsEveryOwnerOfTheCopy is the window probe of dispatch://INFRA-5538 (its plan's
// task 11, step 1): how long a new set of text version 2 takes to get every owner's windows on
// the database DISPATCH_BENCH_DATABASE_URL names, a copy of the corpus or the seed of
// cmd/dispatch-seed, which the --estimate sum of a copy run leaves out. It registers a set of the
// new store under an identity no embedder has (vectorsets.Register), so that no embedding call is
// made; runs the backfill, which marks every owner the window arm takes for the set
// (vectorsets.MarkOwners); and runs the block-index tick (ReconcileBlockIndex), whose window arm
// writes the set's windows for each marked owner, until no mark of the set is left or
// probeIdleTicks ticks in a row move none. It prints the owners marked, the owners windowed a
// minute, the owners it could not window and the total time, and fails where an owner could not
// be windowed, since a set with such a mark is never filled and search never moves to it. It
// records the set dropped at its end, which a served build's drop then empties. It runs only with
// DISPATCH_BENCH_DATABASE_URL, so CI never runs it.
func TestANewSetWindowsEveryOwnerOfTheCopy(t *testing.T) {
	// Not parallel: a measurement on a database of its own.
	databaseURL := os.Getenv(benchtime.DatabaseURLEnv)
	if databaseURL == "" {
		t.Skip(benchtime.DatabaseURLEnv + " must name a copy of the corpus or the seeded database (the window probe); CI leaves it unset")
	}
	ctx := context.Background()
	database := benchtime.OpenStore(t, databaseURL)
	// The links of a document are read by the origins of the served build, COPY_RUN_URL in a
	// copy run's Job, as the build's own tick reads them.
	documents := New(Deps{Store: database, Events: events.NewBroker(), Origins: text.NewOrigins(os.Getenv("COPY_RUN_URL")), Settle: time.Hour})
	testcleanup.Add(t, func() {
		if err := documents.Shutdown(context.Background()); err != nil {
			t.Errorf("shut down the document service: %v", err)
		}
	})

	// An identity of the run's own, so that no earlier probe's set, nor any embedder's, is taken.
	identity := "window-probe:" + time.Now().UTC().Format("20060102T150405.000")
	setup := vectorsets.Setup{Current: &vectorsets.Key{Identity: identity, TextVersion: itemblocks.TextTwo, Dimension: embed.DefaultDimension}}
	name := func() vectorsets.Set {
		t.Helper()
		sets, err := vectorsets.Register(ctx, database, setup)
		if err != nil {
			t.Fatalf("register the probe's vector set: %v", err)
		}
		return *sets.State().Current
	}
	set := name()
	named := time.Now()
	defer func() {
		if _, err := database.Pool.Exec(context.WithoutCancel(ctx),
			`update embedding_sets set dropped_at = now() where id = $1 and dropped_at is null`, set.ID); err != nil {
			t.Errorf("record the probe's vector set dropped: %v", err)
		}
	}()
	marks := func() int64 {
		t.Helper()
		var left int64
		if err := database.Pool.QueryRow(ctx, `select count(*) from embedding_windows_owed where set_id = $1`, set.ID).Scan(&left); err != nil {
			t.Fatalf("count the marks of %s: %v", set, err)
		}
		return left
	}

	started := time.Now()
	if err := vectorsets.MarkOwners(ctx, database); err != nil {
		t.Fatalf("the backfill of %s: %v", set, err)
	}
	marked := marks()
	backfilled := time.Since(started)
	t.Logf("the backfill marked %d owners for %s in %s", marked, set, backfilled.Round(time.Millisecond))

	armStarted := time.Now()
	left := marked
	var cursors BlockIndexCursors
	ticks := 0
	for idle := 0; left > 0 && idle < probeIdleTicks; ticks++ {
		tick, err := documents.ReconcileBlockIndex(ctx, cursors, nil)
		if err != nil {
			t.Fatalf("a tick of the block-index reconciliation: %v", err)
		}
		cursors = tick.Cursor
		now := marks()
		if now < left {
			idle = 0
		} else {
			idle++
		}
		left = now
		if time.Since(named) > probeNameEvery {
			name()
			named = time.Now()
		}
		if (ticks+1)%probeReportTick == 0 {
			t.Logf("the window arm: %d ticks, %d of %d owners left, %s", ticks+1, left, marked, time.Since(armStarted).Round(time.Second))
		}
	}
	arm := time.Since(armStarted)
	windowed := marked - left
	var windows int64
	if err := database.Pool.QueryRow(ctx, `select count(*) from embedding_set_rows where set_id = $1 and kind <> 'issue'`, set.ID).Scan(&windows); err != nil {
		t.Fatalf("count the windows of %s: %v", set, err)
	}
	perMinute := 0.0
	if minutes := arm.Minutes(); minutes > 0 {
		perMinute = float64(windowed) / minutes
	}
	t.Logf("%s: %d owners marked, %d windowed into %d windows in %d ticks, %.0f owners a minute; %d owners it could not window; the backfill %s, the window arm %s, in all %s",
		set, marked, windowed, windows, ticks, perMinute, left, backfilled.Round(time.Millisecond), arm.Round(time.Millisecond),
		time.Since(started).Round(time.Millisecond))
	if left == 0 {
		return
	}
	rows, err := database.Pool.Query(ctx, `select kind, count(*) from embedding_windows_owed where set_id = $1 group by kind order by kind`, set.ID)
	if err != nil {
		t.Fatalf("read the owners %s is still owed: %v", set, err)
	}
	var kinds []string
	var kind string
	var count int64
	if _, err := pgx.ForEachRow(rows, []any{&kind, &count}, func() error {
		kinds = append(kinds, fmt.Sprintf("%s %d", kind, count))
		return nil
	}); err != nil {
		t.Fatalf("read the owners %s is still owed: %v", set, err)
	}
	t.Errorf("%d owners of %s are still owed their windows after %d ticks that moved no mark (%s): a set holding such a mark is never filled",
		left, set, probeIdleTicks, strings.Join(kinds, ", "))
}
