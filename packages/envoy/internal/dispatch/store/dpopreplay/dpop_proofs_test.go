package dpopreplay

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/connwait"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func proofFixture(t *testing.T) (*DPoPProofs, time.Time) {
	t.Helper()
	database := storetest.Open(t)
	return NewArmedDPoPProofs(database.Pool, testwait.BoundArm(t)), databaseNow(t, database.Pool)
}

const windowProofURI = "https://dispatch.test/window"

func recordEndingAfter(t *testing.T, proofs *DPoPProofs, jti string, span time.Duration) time.Time {
	t.Helper()
	var end time.Time
	if err := proofs.pool.QueryRow(context.Background(), `insert into dpop_proofs (jti, htu, expires_at)
		values ($1, $2, clock_timestamp() + make_interval(secs => $3))
		on conflict (jti, htu) do update set expires_at = excluded.expires_at
		returning expires_at`, jti, windowProofURI, span.Seconds()).Scan(&end); err != nil {
		t.Fatalf("stage the record of %s ending %s past the database's clock: %v", jti, span, err)
	}
	return end
}

func TestADPoPProofIsUsedOncePerTargetURI(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	proofs, now := proofFixture(t)
	proofs.judgeAt = &now
	exp := now.Add(time.Minute)
	inside, outside := exp.Add(jtiRetentionMargin-time.Second), exp.Add(jtiRetentionMargin+time.Second)

	used, err := proofs.CheckAndSetDPoPProofUsed(ctx, "jti-1", "jkt", "", "GET", "https://dispatch.test/a", exp)
	if err != nil || used {
		t.Fatalf("the first presentation: used = %v, err = %v; want not used", used, err)
	}
	proofs.judgeAt = &inside
	used, err = proofs.CheckAndSetDPoPProofUsed(ctx, "jti-1", "jkt", "", "GET", "https://dispatch.test/a", exp)
	if err != nil || !used {
		t.Fatalf("the replay: used = %v, err = %v; want used", used, err)
	}
	used, err = proofs.CheckAndSetDPoPProofUsed(ctx, "jti-1", "jkt", "", "GET", "https://dispatch.test/b", exp)
	if err != nil || used {
		t.Fatalf("the same jti against another target URI: used = %v, err = %v; want not used", used, err)
	}
	proofs.judgeAt = &outside
	used, err = proofs.CheckAndSetDPoPProofUsed(ctx, "jti-1", "jkt", "", "GET", "https://dispatch.test/a", exp)
	if err != nil || used {
		t.Fatalf("the presentation 1 s after its record ended: used = %v, err = %v; want not used", used, err)
	}
}

func TestTwoPresentationsOfOneProofAtOnceLeaveExactlyOneUnused(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	proofs, now := proofFixture(t)
	exp := now.Add(time.Minute)
	inside, outside := exp.Add(jtiRetentionMargin-time.Second), exp.Add(jtiRetentionMargin+time.Second)

	const presentations = 8
	presentAtOnce := func(expiry time.Time) int {
		t.Helper()
		outcomes := make([]bool, presentations)
		failures := make([]error, presentations)
		var start sync.WaitGroup
		var done sync.WaitGroup
		start.Add(1)
		for i := range presentations {
			done.Add(1)
			go func() {
				defer done.Done()
				start.Wait()
				outcomes[i], failures[i] = proofs.CheckAndSetDPoPProofUsed(ctx, "jti-at-once", "jkt", "", "GET", "https://dispatch.test/a", expiry)
			}()
		}
		start.Done()
		testwait.Returns(t, fmt.Sprintf("the %d presentations of one proof to be answered", presentations), done.Wait)

		unused := 0
		for i, err := range failures {
			if err != nil {
				t.Fatalf("presentation %d: %v", i, err)
			}
			if !outcomes[i] {
				unused++
			}
		}
		return unused
	}

	proofs.judgeAt = &inside
	if unused := presentAtOnce(exp); unused != 1 {
		t.Fatalf("%d of %d presentations saw the proof unused, want exactly 1", unused, presentations)
	}
	proofs.judgeAt = &outside
	if unused := presentAtOnce(outside.Add(time.Minute)); unused != 1 {
		t.Fatalf("%d of %d presentations of a later proof 1 s after the record ended saw it unused, want exactly 1 to take it over", unused, presentations)
	}
}

func TestAnExpiredRecordIsTakenOver(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	proofs, now := proofFixture(t)

	expired := now.Add(-2 * jtiRetentionMargin)
	if used, err := proofs.CheckAndSetDPoPProofUsed(ctx, "jti-expired", "jkt", "", "GET", "https://dispatch.test/a", expired); err != nil || used {
		t.Fatalf("the expired proof's own presentation: used = %v, err = %v", used, err)
	}
	fresh := now.Add(time.Minute)
	used, err := proofs.CheckAndSetDPoPProofUsed(ctx, "jti-expired", "jkt", "", "GET", "https://dispatch.test/a", fresh)
	if err != nil || used {
		t.Fatalf("a fresh proof of an expired record's key: used = %v, err = %v; want not used", used, err)
	}

	inside, outside := fresh.Add(jtiRetentionMargin-time.Second), fresh.Add(jtiRetentionMargin+time.Second)
	later := outside.Add(time.Minute)
	proofs.judgeAt = &inside
	if used, err := proofs.CheckAndSetDPoPProofUsed(ctx, "jti-expired", "jkt", "", "GET", "https://dispatch.test/a", later); err != nil || !used {
		t.Fatalf("a later proof of the key 1 s before the fresh proof's record ends: used = %v, err = %v; want used", used, err)
	}
	proofs.judgeAt = &outside
	if used, err := proofs.CheckAndSetDPoPProofUsed(ctx, "jti-expired", "jkt", "", "GET", "https://dispatch.test/a", later); err != nil || used {
		t.Fatalf("a later proof of the key 1 s after the fresh proof's record ended: used = %v, err = %v; want not used", used, err)
	}

	proofs.judgeAt = nil
	judgedAroundTheCall(t, proofs.pool, "CheckAndSetDPoPProofUsed on the database's clock", func(span time.Duration) time.Time {
		return recordEndingAfter(t, proofs, "jti-window", span)
	}, func() string {
		used, err := proofs.CheckAndSetDPoPProofUsed(ctx, "jti-window", "jkt", "", "GET", windowProofURI, later)
		if err != nil {
			t.Fatalf("a later proof of the staged record's key: %v", err)
		}
		if used {
			return "used"
		}
		return "not used"
	}, "used", "not used")
}

func TestTheSpendGivesUpAtItsTimeout(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	proofs := NewDPoPProofs(database.Pool)
	const jti, htu = "jti-held", "https://dispatch.test/a"
	exp := time.Now().Add(time.Minute)

	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the transaction that holds the key: %v", err)
	}
	if _, err := holder.Exec(ctx, `insert into dpop_proofs (jti, htu, expires_at) values ($1, $2, $3)`, jti, htu, exp); err != nil {
		t.Fatalf("hold the key with an uncommitted insert: %v", err)
	}

	type spend struct {
		used bool
		err  error
		took time.Duration
	}
	answered := make(chan spend, 1)
	go func() {
		started := time.Now()
		used, err := proofs.CheckAndSetDPoPProofUsed(ctx, jti, "jkt", "", "GET", htu, exp)
		answered <- spend{used: used, err: err, took: time.Since(started)}
	}()
	got := testwait.Receive(t, "the spend of a key another transaction holds to give up", answered)
	if err := holder.Rollback(ctx); err != nil {
		t.Fatalf("let go of the held key: %v", err)
	}

	if got.err == nil {
		t.Fatalf("the spend of a held key answered used = %v and no error, want the deadline's error", got.used)
	}
	if !errors.Is(got.err, context.DeadlineExceeded) && !pgconn.Timeout(got.err) {
		t.Fatalf("the spend of a held key failed with %v, want the deadline of proofSpendTimeout", got.err)
	}
	if got.took < proofSpendTimeout {
		t.Fatalf("the spend of a held key gave up after %s, before its bound of %s", got.took, proofSpendTimeout)
	}
}

func TestASpendThatGetsNoConnectionWithinItsBoundIsARefusedWait(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	bound := 200 * time.Millisecond
	proofs := NewArmedDPoPProofs(database.Pool, func(ctx context.Context, _ time.Duration) (context.Context, context.CancelFunc) {
		return context.WithTimeout(ctx, bound)
	})
	release := storetest.HoldConnections(t, database.Pool, 0)
	exp := time.Now().Add(time.Minute)
	_, err := proofs.CheckAndSetDPoPProofUsed(t.Context(), "jti-waits", "jkt", "", "GET", "https://dispatch.test/a", exp)
	if _, refused := connwait.Refused(err); !refused {
		t.Errorf("the spend while the pool is held failed with %v, want a refused wait for a connection", err)
	}
	release()
	bound = proofSpendTimeout
	if used, err := proofs.CheckAndSetDPoPProofUsed(t.Context(), "jti-waits", "jkt", "", "GET", "https://dispatch.test/a", exp); used || err != nil {
		t.Errorf("the spend once the pool is free: used = %t, %v, want the proof recorded", used, err)
	}
}

func TestSweepDeletesOnlyTheRecordsThatCanNoLongerBePresented(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	proofs, now := proofFixture(t)
	proofs.judgeAt = &now
	never := func() bool { return false }
	gone := now.Add(time.Minute)
	live := gone.Add(2 * time.Second)

	for _, jti := range []string{"jti-gone-1", "jti-gone-2"} {
		if _, err := proofs.CheckAndSetDPoPProofUsed(ctx, jti, "jkt", "", "GET", "https://dispatch.test/a", gone); err != nil {
			t.Fatalf("record %s: %v", jti, err)
		}
	}
	if _, err := proofs.CheckAndSetDPoPProofUsed(ctx, "jti-live", "jkt", "", "GET", "https://dispatch.test/a", live); err != nil {
		t.Fatalf("record the live proof: %v", err)
	}

	sweptAt := gone.Add(jtiRetentionMargin + time.Second)
	proofs.judgeAt = &sweptAt
	deleted, err := proofs.Sweep(ctx, never)
	if err != nil {
		t.Fatalf("Sweep: %v", err)
	}
	if deleted != 2 {
		t.Fatalf("Sweep deleted %d records, want the 2 that had expired", deleted)
	}
	if used, err := proofs.CheckAndSetDPoPProofUsed(ctx, "jti-live", "jkt", "", "GET", "https://dispatch.test/a", live); err != nil || !used {
		t.Fatalf("after the sweep the live record: used = %v, err = %v; want used", used, err)
	}
	liveEnded := live.Add(jtiRetentionMargin + time.Second)
	proofs.judgeAt = &liveEnded
	if deleted, err := proofs.Sweep(ctx, never); err != nil || deleted != 1 {
		t.Fatalf("Sweep 1 s after the live record ended deleted %d records, %v; want that 1", deleted, err)
	}

	proofs.judgeAt = nil
	for _, jti := range []string{"jti-aged-1", "jti-aged-2"} {
		if _, err := proofs.CheckAndSetDPoPProofUsed(ctx, jti, "jkt", "", "GET", "https://dispatch.test/a", now.Add(-2*jtiRetentionMargin)); err != nil {
			t.Fatalf("record %s: %v", jti, err)
		}
	}
	if deleted, err := proofs.Sweep(ctx, never); err != nil || deleted != 2 {
		t.Fatalf("Sweep on the database's clock deleted %d records, %v; want the 2 a margin past their end", deleted, err)
	}
	judgedAroundTheCall(t, proofs.pool, "Sweep on the database's clock", func(span time.Duration) time.Time {
		if _, err := proofs.pool.Exec(ctx, `delete from dpop_proofs`); err != nil {
			t.Fatalf("empty the table before staging a record: %v", err)
		}
		return recordEndingAfter(t, proofs, "jti-window", span)
	}, func() string {
		deleted, err := proofs.Sweep(ctx, never)
		if err != nil {
			t.Fatalf("Sweep: %v", err)
		}
		switch deleted {
		case 0:
			return "kept the record"
		case 1:
			return "deleted the record"
		}
		return fmt.Sprintf("deleted %d records of a table holding one", deleted)
	}, "kept the record", "deleted the record")
}
