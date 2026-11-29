package refs

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// Given no moment (nil), as the reconciliation passes in production (docs'
// reconcileReferenceExcerpts), a backoff is stamped and judged on the database's now(), and the
// wait to it is measured on that clock: a deferral is due exactly that now() plus its jittered
// backoff, a document whose backoff is due exactly at now() is listed, and the next retry of a row
// due an hour past now() is exactly an hour away. The statements run in one transaction, whose
// now() is one value, read once here, so each is held to that moment exactly and no verdict waits
// on the database's clock moving between statements.
//
// The rest of the backoff's clock is held in moment_seams_test.go and not repeated here: on a
// moment of the caller's, a deferral counted from it, its doubling, the drift judged by it and the
// wait measured from it (TestADeferralAtAMomentFallsDueOnThatMomentsClock); with no moment, a
// backoff stamped a century ahead of the database's clock held back and one stamped decades past
// it listed (TestWithNoMomentTheFormsJudgeABackoffOnTheDatabasesClock).
func TestABackoffIsWrittenAndJudgedOnTheDatabasesClock(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	document := owedDocument(t, database, "design")
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	var now time.Time
	if err := tx.QueryRow(ctx, `select now()`).Scan(&now); err != nil {
		t.Fatalf("read the database's now(): %v", err)
	}

	// A first failure waits least(base, ceiling), the base, times 1 + 0.2 * random(). The base is a
	// second, so its fifth of jitter is less than a second, and a stamp a second or more off the
	// database's now() falls outside the bounds.
	const base, ceiling = time.Second, time.Hour
	if err := DeferExcerptsAt(ctx, tx, document, 1, base, ceiling, nil); err != nil {
		t.Fatalf("defer with no moment: %v", err)
	}
	var retry time.Time
	if err := tx.QueryRow(ctx, `select next_attempt_at from reference_excerpt_backoff where artifact_id = $1::uuid`, document).Scan(&retry); err != nil {
		t.Fatalf("read the deferral's next attempt: %v", err)
	}
	if retry.Before(now.Add(base)) || retry.After(now.Add(base+base/5)) {
		t.Fatalf("a deferral given no moment falls due at %v, %v after the database's now() %v; want [%v, %v] after it, the stamp on the database's clock",
			retry, retry.Sub(now), now, base, base+base/5)
	}

	if _, err := tx.Exec(ctx, `update reference_excerpt_backoff set next_attempt_at = now()`); err != nil {
		t.Fatal(err)
	}
	if drifted, err := DriftedExcerptsAt(ctx, tx, 20, nil); err != nil || len(drifted) != 1 || drifted[0] != (ExcerptDrift{FromID: document, Version: 1, BackedOff: true}) {
		t.Fatalf("the drift at the database's now() %v, with the document's backoff due at that now() = %#v, %v; want the document, backed off", now, drifted, err)
	}

	if _, err := tx.Exec(ctx, `update reference_excerpt_backoff set next_attempt_at = now() + interval '1 hour'`); err != nil {
		t.Fatal(err)
	}
	if wait, owed, err := NextExcerptRetryAt(ctx, tx, nil); err != nil || !owed || wait != time.Hour {
		t.Fatalf("the next retry at the database's now() %v, with the document's backoff due an hour after it = %v (owed %t), %v; want owed, an hour",
			now, wait, owed, err)
	}
}
