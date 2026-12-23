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
// due an hour past now() is exactly an hour away. A deferral that finds the document's row already
// there takes the statement's update arm, as every repeated failure and every version change does,
// and that arm stamps on the same now(), not on the row's due time an hour past it: a second
// failure at version 1 is due now() plus twice the base, and the first failure at version 2 counts
// from one, due now() plus the base, each with its jitter. The statements run in one transaction,
// whose now() is one value, read once here, so each is held to that moment exactly and no verdict
// waits on the database's clock moving between statements.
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

	backoff := func(after string) (version, attempts int, retry time.Time) {
		t.Helper()
		if err := tx.QueryRow(ctx, `select version, attempts, next_attempt_at from reference_excerpt_backoff where artifact_id = $1::uuid`, document).Scan(&version, &attempts, &retry); err != nil {
			t.Fatalf("read the backoff after %s: %v", after, err)
		}
		return version, attempts, retry
	}

	if err := DeferExcerptsAt(ctx, tx, document, 1, base, ceiling, nil); err != nil {
		t.Fatalf("defer version 1 again with no moment: %v", err)
	}
	if _, attempts, retry := backoff("a second failure at version 1"); attempts != 2 || retry.Before(now.Add(2*base)) || retry.After(now.Add(2*base+2*base/5)) {
		t.Fatalf("a second failure at version 1 given no moment counts attempts %d and falls due at %v, %v after the database's now() %v; want attempts 2 and [%v, %v] after it, the doubled base on the database's clock",
			attempts, retry, retry.Sub(now), now, 2*base, 2*base+2*base/5)
	}

	if err := DeferExcerptsAt(ctx, tx, document, 2, base, ceiling, nil); err != nil {
		t.Fatalf("defer version 2 with no moment: %v", err)
	}
	if version, attempts, retry := backoff("version 2's first failure"); version != 2 || attempts != 1 || retry.Before(now.Add(base)) || retry.After(now.Add(base+base/5)) {
		t.Fatalf("version 2's first failure given no moment holds version %d, counts attempts %d and falls due at %v, %v after the database's now() %v; want version 2, attempts 1 and [%v, %v] after it, the base again on the database's clock",
			version, attempts, retry, retry.Sub(now), now, base, base+base/5)
	}
}
