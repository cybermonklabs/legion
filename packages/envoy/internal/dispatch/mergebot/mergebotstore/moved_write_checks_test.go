package mergebotstore_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// movedWriteCheck is one case of TestMovedWritesKeepTheirChecks: its census row, and the case made
// on a database of its own.
type movedWriteCheck struct {
	row  string
	make func(t *testing.T) (*store.Store, storetest.CheckCase)
}

// TestMovedWritesKeepTheirChecks changes the state each moved write of the merge bot's store checks
// while the write waits for its lock outside its transaction, and requires the answer the changed
// state calls for (storetest.RunCheckCase).
//
//nolint:paralleltest // each case holds storetest.HeldWaitTransactionBound, a wall-clock bound, across a lock try.
func TestMovedWritesKeepTheirChecks(t *testing.T) {
	for _, check := range []movedWriteCheck{
		{"relay/R24", startStagingCheck},
		{"relay/R28", claimStagingStepCheck},
		{"relay/R35", postedSuccessCheck},
	} {
		t.Run(check.row, func(t *testing.T) {
			db, c := check.make(t)
			storetest.RunCheckCase(t, db, c)
		})
	}
}

// The keys the merge bot's store holds before its transactions, written out as SQL, so a key that
// takes another lock, or waits on another statement, fails its case.
var (
	stagingClaimKey = store.AdvisoryKey{
		Session: `select pg_advisory_lock(hashtext('merge_bot_staging_claims:' || $1))`,
		Xact:    `select pg_advisory_xact_lock(hashtext('merge_bot_staging_claims:' || $1))`,
		Args:    []any{holdsRepo},
	}
)

// heldRow is the lock of the rows statement locks, a select ... for update, taken in the holder.
func heldRow(statement string, args ...any) storetest.HeldWaitLock {
	return storetest.HeldWaitLock{Take: func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, statement, args...)
		return err
	}}
}

// changing is a CheckCase.Change that runs statement in the holder's transaction.
func changing(statement string, args ...any) func(context.Context, pgx.Tx) error {
	return func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, statement, args...)
		return err
	}
}

// reading answers query's one value, read on db's pool, as name=value, or the read's error.
func reading(ctx context.Context, db *store.Store, name, query string, args ...any) string {
	var value any
	if err := db.Pool.QueryRow(ctx, query, args...).Scan(&value); err != nil {
		return name + "=" + storetest.CheckErr(err)
	}
	return fmt.Sprintf("%s=%v", name, value)
}

// startStagingCheck: a start of the repository's next staging waits for its staging key, whose
// holder ends the staging in flight meanwhile. The start reads the in-flight row under the key,
// finds none and starts.
func startStagingCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	db := storetest.Open(t)
	s := mergebotstore.New(db.Pool)
	old := mergebot.Staging{Repo: holdsRepo, ID: newID(t), Group: newID(t), BaseSHA: "base", Members: []mergebot.Member{{Number: 1, Head: "head-1"}}}
	if ok, err := s.StartStaging(t.Context(), old, nil); err != nil || !ok {
		t.Fatalf("start the staging in flight: %t, %v", ok, err)
	}
	next := mergebot.Staging{Repo: holdsRepo, ID: newID(t), Group: newID(t), BaseSHA: "base", Members: []mergebot.Member{{Number: 2, Head: "head-2"}}}
	return db, storetest.CheckCase{
		Row:  "relay/R24",
		Form: "RunHolding",
		Lock: storetest.HeldKey(mergebotstore.StagingKey(holdsRepo)),
		Write: func(ctx context.Context) string {
			ok, err := s.StartStaging(ctx, next, nil)
			return fmt.Sprintf("ok=%t err=%s %s", ok, storetest.CheckErr(err),
				reading(ctx, db, "next_in_flight", `select exists (select from merge_bot_stagings where id = $1 and ended_at is null)`, next.ID))
		},
		Change: changing(`update merge_bot_stagings set verdict = 'leaves', ended_at = now(), ended_mode = 'land' where id = $1`, old.ID),
		Want:   "ok=true err=nil next_in_flight=true",
	}
}

// claimStagingStepCheck: a claim of the staging step, whose last claim is an hour old, waits for
// the staging claim key, whose holder, another pod's claim, renews it meanwhile. The claim's upsert
// keeps its lease check: the renewal is a minute old at most, so the claim is not taken.
func claimStagingStepCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	db := storetest.Open(t)
	s := mergebotstore.New(db.Pool)
	if claimed, err := s.ClaimStagingStep(t.Context(), holdsRepo, time.Minute); err != nil || !claimed {
		t.Fatalf("the first claim: %t, %v", claimed, err)
	}
	if _, err := db.Pool.Exec(t.Context(), `update merge_bot_staging_claims set claimed_at = now() - interval '1 hour' where repo = $1`, holdsRepo); err != nil {
		t.Fatal(err)
	}
	return db, storetest.CheckCase{
		Row:  "relay/R28",
		Form: "RunHolding",
		Lock: storetest.HeldKey(stagingClaimKey),
		Write: func(ctx context.Context) string {
			claimed, err := s.ClaimStagingStep(ctx, holdsRepo, time.Minute)
			return fmt.Sprintf("claimed=%t err=%s", claimed, storetest.CheckErr(err))
		},
		Change: changing(`update merge_bot_staging_claims set claimed_at = now() where repo = $1`, holdsRepo),
		Want:   "claimed=false err=nil",
	}
}

// postedSuccessCheck: the record of a merge's posted success waits for its journal row, whose
// holder confirms the merge meanwhile. The update keeps its `confirmed_at is null` check and
// records nothing.
func postedSuccessCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	db := storetest.Open(t)
	s := mergebotstore.New(db.Pool)
	id := intendedMerge(t, s, landingInFlight(t, s))
	return db, storetest.CheckCase{
		Row:  "relay/R35",
		Form: "RunHolding",
		Lock: heldRow(`select 1 from merge_bot_merges where id = $1 for update`, id),
		Write: func(ctx context.Context) string {
			err := s.PostedSuccess(ctx, id)
			return fmt.Sprintf("err=%s %s", storetest.CheckErr(err),
				reading(ctx, db, "action", `select action from merge_bot_merges where id = $1`, id))
		},
		Change: changing(`update merge_bot_merges set confirmed_at = clock_timestamp() where id = $1`, id),
		Want:   fmt.Sprintf("err=merge %d is absent, confirmed, or failed action=merge", id),
	}
}
