package refs

import (
	"context"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

func init() {
	readsWithoutAViewer["DriftedExcerptsAt"] = serverWork
	readsWithoutAViewer["NextExcerptRetryAt"] = serverWork
}

func driftAt(t *testing.T, database *store.Store, at time.Time) []ExcerptDrift {
	t.Helper()
	return driftOf(t, database.Pool, 20, &at)
}

func TestADeferralAtAMomentFallsDueOnThatMomentsClock(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	document := owedDocument(t, database, "design")
	clock := clocktest.New(time.Date(2026, 1, 5, 9, 0, 0, 0, time.UTC))
	const base, ceiling = time.Hour, 6 * time.Hour

	deferred := clock.Now()
	if wait, owed, err := NextExcerptRetryAt(ctx, database.Pool, &deferred); err != nil || owed || wait != 0 {
		t.Fatalf("next retry with no backoff row = %v (owed %t), %v; want none owed", wait, owed, err)
	}
	if err := DeferExcerptsAt(ctx, database.Pool, document, 1, base, ceiling, &deferred); err != nil {
		t.Fatalf("defer at %v: %v", deferred, err)
	}
	var due time.Time
	if err := database.Pool.QueryRow(ctx, `select next_attempt_at from reference_excerpt_backoff where artifact_id = $1::uuid`, document).Scan(&due); err != nil {
		t.Fatalf("read the deferral's next attempt: %v", err)
	}
	if wait := due.Sub(deferred); wait < base || wait > base+base/5 {
		t.Fatalf("the deferral at %v falls due at %v, %v later; want [%v, %v] later", deferred, due, wait, base, base+base/5)
	}
	if wait, owed, err := NextExcerptRetryAt(ctx, database.Pool, &deferred); err != nil || !owed || wait != due.Sub(deferred) {
		t.Fatalf("next retry from %v = %v (owed %t), %v; want owed, %v, the wait to the deferral's next attempt at %v",
			deferred, wait, owed, err, due.Sub(deferred), due)
	}

	if drifted := driftAt(t, database, clock.Now()); len(drifted) != 0 {
		t.Fatalf("drift at the deferral's moment %v = %#v; want none, the document waits out its backoff", clock.Now(), drifted)
	}
	backedOff := ExcerptDrift{FromID: document, Version: 1, BackedOff: true}
	for n, wait := 1, base; n <= 4; n, wait = n+1, min(2*wait, ceiling) {
		if n > 1 {
			deferred = clock.Now()
			if err := DeferExcerptsAt(ctx, database.Pool, document, 1, base, ceiling, &deferred); err != nil {
				t.Fatalf("deferral %d at %v: %v", n, deferred, err)
			}
			if err := database.Pool.QueryRow(ctx, `select next_attempt_at from reference_excerpt_backoff where artifact_id = $1::uuid`, document).Scan(&due); err != nil {
				t.Fatalf("read deferral %d's next attempt: %v", n, err)
			}
			if got := due.Sub(deferred); got < wait || got > wait+wait/5 {
				t.Fatalf("deferral %d at %v falls due at %v, %v later; want [%v, %v] later", n, deferred, due, got, wait, wait+wait/5)
			}
		}
		if drifted := driftAt(t, database, due.Add(-time.Microsecond)); len(drifted) != 0 {
			t.Fatalf("drift short of deferral %d's next attempt at %v = %#v; want none", n, due, drifted)
		}
		clock.Set(due)
		if drifted := driftAt(t, database, clock.Now()); len(drifted) != 1 || drifted[0] != backedOff {
			t.Fatalf("drift at deferral %d's next attempt %v = %#v; want the document, backed off", n, clock.Now(), drifted)
		}
	}
}

func TestWithNoMomentTheFormsJudgeABackoffOnTheDatabasesClock(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	document := owedDocument(t, database, "design")
	const base, ceiling = time.Hour, 6 * time.Hour
	backedOff := ExcerptDrift{FromID: document, Version: 1, BackedOff: true}
	for _, stage := range []struct {
		name     string
		at       time.Time
		heldBack bool
	}{
		{name: "deferred a century ahead", at: time.Date(2200, 1, 1, 0, 0, 0, 0, time.UTC), heldBack: true},
		{name: "deferred again decades past", at: time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)},
	} {
		if err := DeferExcerptsAt(ctx, database.Pool, document, 1, base, ceiling, &stage.at); err != nil {
			t.Fatalf("%s: defer at %v: %v", stage.name, stage.at, err)
		}
		drifted, err := DriftedExcerptsAt(ctx, database.Pool, 20, nil)
		if err != nil {
			t.Fatalf("%s: the drift at the database's now(): %v", stage.name, err)
		}
		if stage.heldBack && len(drifted) != 0 {
			t.Fatalf("%s: the drift at the database's now() = %#v; want none, the document waits out its backoff", stage.name, drifted)
		}
		if !stage.heldBack && (len(drifted) != 1 || drifted[0] != backedOff) {
			t.Fatalf("%s: the drift at the database's now() = %#v; want the document, backed off", stage.name, drifted)
		}
		wait, owed, err := NextExcerptRetryAt(ctx, database.Pool, nil)
		if err != nil || !owed {
			t.Fatalf("%s: the next retry at the database's now() = %v (owed %t), %v; want one owed", stage.name, wait, owed, err)
		}
		if stage.heldBack && wait <= 0 {
			t.Fatalf("%s: the next retry at the database's now() is %v away; want a wait still to come", stage.name, wait)
		}
		if !stage.heldBack && wait >= 0 {
			t.Fatalf("%s: the next retry at the database's now() is %v away; want a wait already spent", stage.name, wait)
		}
		next, err := NextExcerptRetry(ctx, database.Pool)
		if err != nil {
			t.Fatalf("%s: main's next retry: %v", stage.name, err)
		}
		if atStage, owedAt, err := NextExcerptRetryAt(ctx, database.Pool, &stage.at); err != nil || !owedAt || atStage != next.Sub(stage.at) {
			t.Fatalf("%s: the next retry from %v = %v (owed %t), %v; want main's next retry %v less that moment, %v",
				stage.name, stage.at, atStage, owedAt, err, next, next.Sub(stage.at))
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestTheDriftQueryAtAMomentReadsRefsThroughItsIndexesAlone(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	owedDocument(t, database, "design")
	plan := func() string {
		conn, err := database.Pool.Acquire(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Release()
		if _, err := conn.Exec(ctx, `set enable_seqscan = off`); err != nil {
			t.Fatal(err)
		}
		rows, err := conn.Query(ctx, "explain (costs off) "+strings.NewReplacer("$1", "20", "$2", "now()").Replace(driftedExcerptsAtQuery))
		if err != nil {
			t.Fatalf("explain the drift query: %v", err)
		}
		defer rows.Close()
		var plan strings.Builder
		for rows.Next() {
			var line string
			if err := rows.Scan(&line); err != nil {
				t.Fatal(err)
			}
			plan.WriteString(line + "\n")
		}
		if err := rows.Err(); err != nil {
			t.Fatalf("read the drift query's plan: %v", err)
		}
		return plan.String()
	}()
	reads, drift, probes := strings.Count(plan, " on refs"), strings.Count(plan, "refs_excerpt_drift on refs"), strings.Count(plan, "refs_pkey on refs")
	if drift == 0 || reads != drift+probes {
		t.Fatalf("the drift plan at a moment does not read refs through refs_excerpt_drift and refs_pkey alone:\n%s", plan)
	}
}

// If this test fails because it is brittle, delete it.
func TestANewItemPlanBoundToAnItemIsThePlanOfThatItem(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	createReferenceProject(t, tx, "CORE")
	createReferenceIssue(t, tx, "CORE-1", "CORE")

	const body = "The first paragraph cites dispatch://CORE-2.\n\nThe second paragraph cites nothing."
	located := text.ExtractAt(body, testOrigins)
	plan, err := PlanNewItemIndex(ItemComment, body, testOrigins, located)
	if err != nil {
		t.Fatalf("plan the body for a new item: %v", err)
	}
	for _, item := range []struct {
		id string
		at time.Time
	}{
		{createReferenceComment(t, tx, "CORE-1"), time.Date(2026, 10, 30, 12, 0, 0, 0, time.UTC)},
		{createReferenceComment(t, tx, "CORE-1"), time.Date(2026, 10, 30, 12, 0, 1, 0, time.UTC)},
	} {
		index, err := ReadItemIndex(ctx, tx, ItemComment, item.id)
		if err != nil {
			t.Fatalf("read the index of comment %s: %v", item.id, err)
		}
		want, err := PlanItemIndex(index, ItemComment, item.id, body, testOrigins, item.at, located, nil)
		if err != nil {
			t.Fatalf("plan the body for comment %s: %v", item.id, err)
		}
		if len(want.written) != 2 || len(want.pairs) != 1 || want.madeAt == nil || !want.madeAt.Equal(item.at) ||
			!slices.Equal(want.Moved(), []Target{{Kind: "issue", ID: "CORE-2"}}) {
			t.Fatalf("PlanItemIndex's plan of comment %s writes %d blocks and %d links, made at %v, moving %v; want both blocks, the one mention, made at %v, moving CORE-2",
				item.id, len(want.written), len(want.pairs), want.madeAt, want.Moved(), item.at)
		}
		if got := plan.For(item.id, item.at); !reflect.DeepEqual(got, want) {
			t.Fatalf("PlanNewItemIndex's plan bound to comment %s at %v = %+v; want PlanItemIndex's plan of it, %+v", item.id, item.at, got, want)
		}
	}
}
