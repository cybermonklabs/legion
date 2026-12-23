package mergebotstore_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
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
		{"relay/R25", stagingTransitionCheck},
		{"relay/R26", discardStagingCheck},
		{"relay/R27", stagingRefsDeletedCheck},
		{"relay/R28", claimStagingStepCheck},
		{"relay/R29", halfCursorSaveCheck},
		{"relay/R30", claimOutcomeStepCheck},
		{"relay/R31", runCauseCheck},
		{"relay/R32", outcomesCheck},
		{"relay/R33", recordGroupCheck},
		{"relay/R34", intendMergeCheck},
		{"relay/R35", postedSuccessCheck},
		{"relay/R36", postedFailureCheck},
		{"relay/R37", failLandingCheck},
		{"relay/R38", landingDepartureCheck},
		{"relay/R39", finishLandingCheck},
		{"relay/R40", retireStagingHalfCheck},
		{"relay/R41", consumeStagingHalfCheck},
		{"relay/R42", stageEraHalvesCheck},
		{"relay/R43", applyRunnerEventCheck},
		{"relay/R44", parkRunnerEventCheck},
		{"relay/R45", replayParkedRunnerEventCheck},
	} {
		t.Run(check.row, func(t *testing.T) {
			db, c := check.make(t)
			storetest.RunCheckCase(t, db, c)
		})
	}
}

// The keys the merge bot's store holds before its transactions that it does not export, written out
// as SQL, so a key that takes another lock, or waits on another statement, fails its case.
var (
	stagingClaimKey = sqlKey(`hashtext('merge_bot_staging_claims:' || $1)`, holdsRepo)
	outcomeClaimKey = sqlKey(`hashtext('merge_bot_outcome_claims:' || $1)`, holdsRepo)
	judgementKey    = sqlKey(`hashtext('merge_bot_judgements:' || $1)`, holdsRepo)
	positionKey     = sqlKey(`hashtext('merge_bot_runner_event_positions:' || $1)`, bus.DispatchMergeBotRunnerDurable)
)

// sqlKey is the advisory key of the value of expression with args.
func sqlKey(expression string, args ...any) store.AdvisoryKey {
	return store.AdvisoryKey{
		Session: `select pg_advisory_lock(` + expression + `)`,
		Xact:    `select pg_advisory_xact_lock(` + expression + `)`,
		Args:    args,
	}
}

// heldRow is the lock of the rows statement locks, or writes, taken in the holder.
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

// stagingCase is a database of its own and the merge bot's store on it.
func stagingCase(t *testing.T) (*store.Store, *mergebotstore.Store) {
	t.Helper()
	db := storetest.Open(t)
	return db, mergebotstore.New(db.Pool)
}

// startedStaging starts a staging of member 1 at head-1 in mode and answers it.
func startedStaging(t *testing.T, s *mergebotstore.Store, mode string) mergebot.Staging {
	t.Helper()
	g := mergebot.Staging{Repo: holdsRepo, ID: newID(t), Group: newID(t), BaseSHA: "base",
		Members: []mergebot.Member{{Number: 1, Head: "head-1"}}, StartedMode: mode}
	if ok, err := s.StartStaging(t.Context(), g, nil); err != nil || !ok {
		t.Fatalf("start the staging: %t, %v", ok, err)
	}
	return g
}

// heldStagings is the repository's staging key, held by another staging writer.
var heldStagings = storetest.HeldKey(mergebotstore.StagingKey(holdsRepo))

// startStagingCheck: a start of the repository's next staging waits for its staging key, whose
// holder ends the staging in flight meanwhile. The start reads the in-flight row under the key,
// finds none and starts.
func startStagingCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	db, s := stagingCase(t)
	old := startedStaging(t, s, "")
	next := mergebot.Staging{Repo: holdsRepo, ID: newID(t), Group: newID(t), BaseSHA: "base", Members: []mergebot.Member{{Number: 2, Head: "head-2"}}}
	return db, storetest.CheckCase{
		Row:  "relay/R24",
		Form: "RunHolding",
		Lock: heldStagings,
		Write: func(ctx context.Context) string {
			ok, err := s.StartStaging(ctx, next, nil)
			return fmt.Sprintf("ok=%t err=%s %s", ok, storetest.CheckErr(err),
				reading(ctx, db, "next_in_flight", `select exists (select from merge_bot_stagings where id = $1 and ended_at is null)`, next.ID))
		},
		Change: changing(`update merge_bot_stagings set verdict = 'leaves', ended_at = now(), ended_mode = 'land' where id = $1`, old.ID),
		Want:   "ok=true err=nil next_in_flight=true",
	}
}

// stagingTransitionCheck: the record of push 1's run waits for the staging key, whose holder
// intends push 2 meanwhile. The transition reads the newest push under the key, finds push 2, and
// records no run on push 1.
func stagingTransitionCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	db, s := stagingCase(t)
	g := startedStaging(t, s, "")
	if ok, err := s.RecordStagingBuild(t.Context(), g.Repo, g.ID, "sha", "tree", []string{"c1", "sha"}); !ok || err != nil {
		t.Fatalf("RecordStagingBuild = %v, %v", ok, err)
	}
	if ok, err := s.IntendPush(t.Context(), g.Repo, g.ID, 0, 0, mergebot.StagingPush{N: 1, Ref: "automation/merge-bot/" + g.ID.String() + "/1", Reason: mergebot.PushFirst}); !ok || err != nil {
		t.Fatalf("IntendPush = %v, %v", ok, err)
	}
	if ok, err := s.MarkPushSent(t.Context(), g.Repo, g.ID, 1); !ok || err != nil {
		t.Fatalf("MarkPushSent = %v, %v", ok, err)
	}
	return db, storetest.CheckCase{
		Row:  "relay/R25",
		Form: "RunHolding",
		Lock: heldStagings,
		Write: func(ctx context.Context) string {
			ok, err := s.RecordStagingRun(ctx, g.Repo, g.ID, 1, 101)
			return fmt.Sprintf("ok=%t err=%s %s", ok, storetest.CheckErr(err),
				reading(ctx, db, "run", `select coalesce(run, 0) from merge_bot_staging_pushes where staging = $1 and n = 1`, g.ID))
		},
		Change: changing(`insert into merge_bot_staging_pushes (repo, staging, n, ref, reason) values ($1, $2, 2, $3, 'first')`,
			g.Repo, g.ID, "automation/merge-bot/"+g.ID.String()+"/2"),
		Want: "ok=false err=nil run=0",
	}
}

// discardStagingCheck: a discard of the staging in flight waits for the staging key, whose holder,
// another pod's discard, discards and ends it meanwhile. The discard reads the row under the key,
// finds it discarded and ended, and changes nothing: the first reason stands.
func discardStagingCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	db, s := stagingCase(t)
	g := startedStaging(t, s, "")
	return db, storetest.CheckCase{
		Row:  "relay/R26",
		Form: "RunHolding",
		Lock: heldStagings,
		Write: func(ctx context.Context) string {
			discarded, err := s.DiscardStaging(ctx, holdsRepo, g.ID, "a member left")
			return fmt.Sprintf("discarded=%t err=%s %s", discarded, storetest.CheckErr(err),
				reading(ctx, db, "reason", `select discard_reason from merge_bot_stagings where id = $1`, g.ID))
		},
		Change: changing(`update merge_bot_stagings set discarded_at = clock_timestamp(), discard_reason = 'another-pod',
			ended_at = clock_timestamp(), verdict = 'not_ready' where id = $1`, g.ID),
		Want: "discarded=false err=nil reason=another-pod",
	}
}

// stagingRefsDeletedCheck: the stamp of an ended staging's refs deleted waits for the staging key,
// whose holder, another pod's cleanup, stamps them meanwhile. The update keeps its
// `refs_deleted_at is null` check, so the first stamp stands.
func stagingRefsDeletedCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	db, s := stagingCase(t)
	parent, _ := splitStaging(t, s, db.Pool)
	return db, storetest.CheckCase{
		Row:  "relay/R27",
		Form: "RunHolding",
		Lock: heldStagings,
		Write: func(ctx context.Context) string {
			err := s.RecordStagingRefsDeleted(ctx, holdsRepo, parent.ID)
			return "err=" + storetest.CheckErr(err) + " " +
				reading(ctx, db, "first_stamp", `select refs_deleted_at = 'epoch' from merge_bot_stagings where id = $1`, parent.ID)
		},
		Change: changing(`update merge_bot_stagings set refs_deleted_at = 'epoch' where id = $1`, parent.ID),
		Want:   "err=nil first_stamp=true",
	}
}

// staleClaim claims table's row through claim and dates the claim an hour back.
func staleClaim(t *testing.T, db *store.Store, table string, claim func(context.Context) (bool, error)) {
	t.Helper()
	if claimed, err := claim(t.Context()); err != nil || !claimed {
		t.Fatalf("the first claim of %s: %t, %v", table, claimed, err)
	}
	if _, err := db.Pool.Exec(t.Context(), `update `+table+` set claimed_at = now() - interval '1 hour' where repo = $1`, holdsRepo); err != nil {
		t.Fatal(err)
	}
}

// claimStagingStepCheck: a claim of the staging step, whose last claim is an hour old, waits for
// the staging claim key, whose holder, another pod's claim, renews it meanwhile. The claim's upsert
// keeps its lease check: the renewal is a minute old at most, so the claim is not taken.
func claimStagingStepCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	db, s := stagingCase(t)
	claim := func(ctx context.Context) (bool, error) { return s.ClaimStagingStep(ctx, holdsRepo, time.Minute) }
	staleClaim(t, db, "merge_bot_staging_claims", claim)
	return db, storetest.CheckCase{
		Row:  "relay/R28",
		Form: "RunHolding",
		Lock: storetest.HeldKey(stagingClaimKey),
		Write: func(ctx context.Context) string {
			claimed, err := claim(ctx)
			return fmt.Sprintf("claimed=%t err=%s", claimed, storetest.CheckErr(err))
		},
		Change: changing(`update merge_bot_staging_claims set claimed_at = now() where repo = $1`, holdsRepo),
		Want:   "claimed=false err=nil",
	}
}

// halfCursorSaveCheck: a save of the half cursor from none waits for the staging claim key, whose
// holder, another pod's paging, saves its own cursor meanwhile. The upsert keeps its check that the
// cursor is still none, so the other pod's cursor stands.
func halfCursorSaveCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	db, s := stagingCase(t)
	if claimed, err := s.ClaimStagingStep(t.Context(), holdsRepo, 0); err != nil || !claimed {
		t.Fatalf("claim the staging step: %t, %v", claimed, err)
	}
	saved := newID(t)
	return db, storetest.CheckCase{
		Row:  "relay/R29",
		Form: "RunHolding",
		Lock: storetest.HeldKey(stagingClaimKey),
		Write: func(ctx context.Context) string {
			err := s.SaveHalfCursorForTest(ctx, holdsRepo, day, saved, 1)
			return "err=" + storetest.CheckErr(err) + " " +
				reading(ctx, db, "ordinal", `select half_cursor_ordinal from merge_bot_staging_claims where repo = $1`, holdsRepo)
		},
		Change: changing(`update merge_bot_staging_claims set half_cursor_at = $2, half_cursor_id = $3, half_cursor_ordinal = 5 where repo = $1`,
			holdsRepo, day, newID(t)),
		Want: "err=nil ordinal=5",
	}
}

// claimOutcomeStepCheck: a claim of the outcome step, whose last claim is an hour old, waits for
// the outcome claim key, whose holder, another pod's claim, renews it meanwhile. The upsert keeps
// its lease check, so the claim is not taken.
func claimOutcomeStepCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	db, s := stagingCase(t)
	claim := func(ctx context.Context) (bool, error) { return s.ClaimOutcomeStep(ctx, holdsRepo, time.Minute) }
	staleClaim(t, db, "merge_bot_outcome_claims", claim)
	return db, storetest.CheckCase{
		Row:  "relay/R30",
		Form: "RunHolding",
		Lock: storetest.HeldKey(outcomeClaimKey),
		Write: func(ctx context.Context) string {
			claimed, err := claim(ctx)
			return fmt.Sprintf("claimed=%t err=%s", claimed, storetest.CheckErr(err))
		},
		Change: changing(`update merge_bot_outcome_claims set claimed_at = now() where repo = $1`, holdsRepo),
		Want:   "claimed=false err=nil",
	}
}

// runCauseCheck: the record of run 7's first attempt waits for another pod's insert of the same
// attempt, which commits meanwhile with verdict unknown. The insert keeps its `on conflict do
// nothing`, so the first cause stands.
func runCauseCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	db, s := stagingCase(t)
	return db, storetest.CheckCase{
		Row:  "relay/R31",
		Form: "RunHolding",
		Lock: heldRow(`insert into merge_bot_run_causes (repo, run, attempt, group_sha, at, verdict, named, tests, cancelled)
			values ($1, 7, 1, 'group', $2, 'lands', '{}', '{}', false)`, holdsRepo, day),
		Write: func(ctx context.Context) string {
			inserted, err := s.RecordRunCause(ctx, mergebot.RunCause{Repo: holdsRepo, Run: 7, Attempt: 1, GroupSHA: "group", At: day, Verdict: "leaves", Named: []int{1}})
			return fmt.Sprintf("inserted=%t err=%s %s", inserted, storetest.CheckErr(err),
				reading(ctx, db, "verdict", `select verdict from merge_bot_run_causes where repo = $1 and run = 7`, holdsRepo))
		},
		Change: changing(`update merge_bot_run_causes set verdict = 'unknown' where repo = $1 and run = 7`, holdsRepo),
		Want:   "inserted=false err=nil verdict=unknown",
	}
}

// outcomesCheck: the record of #1's outcome at head-1 waits for another pod's insert of the same
// outcome, which commits meanwhile as landed. The insert keeps its `on conflict do nothing`, so
// the first outcome stands.
func outcomesCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	db, s := stagingCase(t)
	return db, storetest.CheckCase{
		Row:  "relay/R32",
		Form: "RunHolding",
		Lock: heldRow(`insert into merge_bot_outcomes (repo, number, head, kind, ended_at) values ($1, 1, 'head-1', 'left_own_failure', $2)`, holdsRepo, day),
		Write: func(ctx context.Context) string {
			err := s.RecordOutcomes(ctx, []mergebot.Outcome{{Repo: holdsRepo, Number: 1, Head: "head-1", Kind: "left_other", At: day}})
			return "err=" + storetest.CheckErr(err) + " " +
				reading(ctx, db, "kind", `select kind from merge_bot_outcomes where repo = $1 and number = 1`, holdsRepo)
		},
		Change: changing(`update merge_bot_outcomes set kind = 'landed' where repo = $1 and number = 1`, holdsRepo),
		Want:   "err=nil kind=landed",
	}
}

// recordGroupCheck: the record of a group waits for the repository's judgement key, whose holder
// records a later judgement meanwhile. The record reads the marker under the key, finds its
// judgement stale and records nothing.
func recordGroupCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	db, s := stagingCase(t)
	record(t, s, group(t, db.Pool, holdsRepo, day))
	g := group(t, db.Pool, holdsRepo, day.Add(time.Hour))
	return db, storetest.CheckCase{
		Row:  "relay/R33",
		Form: "RunHolding",
		Lock: storetest.HeldKey(judgementKey),
		Write: func(ctx context.Context) string {
			inserted, err := s.RecordGroup(ctx, g)
			return fmt.Sprintf("inserted=%t err=%s %s", inserted, storetest.CheckErr(err),
				reading(ctx, db, "groups", `select count(*) from merge_bot_groups where repo = $1`, holdsRepo))
		},
		Change: changing(`update merge_bot_judgements set judgement = $2 where repo = $1`, holdsRepo, g.Judgement+1),
		Want:   "inserted=false err=nil groups=1",
	}
}

// intendMergeCheck: the journal of a landing's merge waits for the staging key, whose holder fails
// the landing meanwhile. The insert's authority keeps its check that the landing has not failed,
// so no merge is journaled.
func intendMergeCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	db, s := stagingCase(t)
	g := landingInFlight(t, s)
	return db, storetest.CheckCase{
		Row:  "relay/R34",
		Form: "RunHolding",
		Lock: heldStagings,
		Write: func(ctx context.Context) string {
			_, err := s.IntendMerge(ctx, holdsRepo, g.ID, g.Members, "main-sha")
			return "err=" + storetest.CheckErr(err) + " " +
				reading(ctx, db, "merges", `select count(*) from merge_bot_merges where staging = $1`, g.ID)
		},
		Change: changing(`update merge_bot_stagings set landing_failure = 'stopped' where id = $1`, g.ID),
		Want:   "err=merge does not name members of a passed staging whose landing is in flight merges=0",
	}
}

// heldMerge is the lock of journal row id, held by another landing writer.
func heldMerge(id int64) storetest.HeldWaitLock {
	return heldRow(`select 1 from merge_bot_merges where id = $1 for update`, id)
}

// confirming confirms journal row id in the holder's transaction.
func confirming(id int64) func(context.Context, pgx.Tx) error {
	return changing(`update merge_bot_merges set confirmed_at = clock_timestamp() where id = $1`, id)
}

// postedSuccessCheck: the record of a merge's posted success waits for its journal row, whose
// holder confirms the merge meanwhile. The update keeps its `confirmed_at is null` check and
// records nothing.
func postedSuccessCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	db, s := stagingCase(t)
	id := intendedMerge(t, s, landingInFlight(t, s))
	return db, storetest.CheckCase{
		Row:  "relay/R35",
		Form: "RunHolding",
		Lock: heldMerge(id),
		Write: func(ctx context.Context) string {
			err := s.PostedSuccess(ctx, id)
			return "err=" + storetest.CheckErr(err) + " " + reading(ctx, db, "action", `select action from merge_bot_merges where id = $1`, id)
		},
		Change: confirming(id),
		Want:   fmt.Sprintf("err=merge %d is absent, confirmed, or failed action=merge", id),
	}
}

// postedFailureCheck: the record of a merge's posted failure waits for its journal row, whose
// holder confirms the merge meanwhile. The write reads the row locked, finds it confirmed and
// refuses.
func postedFailureCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	db, s := stagingCase(t)
	id := intendedMerge(t, s, landingInFlight(t, s))
	return db, storetest.CheckCase{
		Row:  "relay/R36",
		Form: "RunHolding",
		Lock: heldMerge(id),
		Write: func(ctx context.Context) string {
			err := s.PostedFailure(ctx, id, []mergebot.MergeLayer{{}})
			return "err=" + storetest.CheckErr(err) + " " + reading(ctx, db, "action", `select action from merge_bot_merges where id = $1`, id)
		},
		Change: confirming(id),
		Want:   fmt.Sprintf("err=merge %d is confirmed action=merge", id),
	}
}

// failLandingCheck: a landing's failure waits for the staging key, whose holder records another
// failure meanwhile. The write reads the row under the key and keeps the first failure, which it
// also revokes the staging with.
func failLandingCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	db, s := stagingCase(t)
	g := landingInFlight(t, s)
	return db, storetest.CheckCase{
		Row:  "relay/R37",
		Form: "RunHolding",
		Lock: heldStagings,
		Write: func(ctx context.Context) string {
			err := s.FailLanding(ctx, holdsRepo, g.ID, "the landing stopped")
			return "err=" + storetest.CheckErr(err) + " " +
				reading(ctx, db, "failure", `select landing_failure || '/' || coalesce(discard_reason, '') from merge_bot_stagings where id = $1`, g.ID)
		},
		Change: changing(`update merge_bot_stagings set landing_failure = 'first' where id = $1`, g.ID),
		Want:   "err=nil failure=first/first",
	}
}

// landingDepartureCheck: the record of a member's departure from a landing waits for the staging
// key, whose holder ends the landing meanwhile. The insert keeps its check that the staging is in
// flight and records nothing.
func landingDepartureCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	db, s := stagingCase(t)
	g := landingInFlight(t, s)
	return db, storetest.CheckCase{
		Row:  "relay/R38",
		Form: "RunHolding",
		Lock: heldStagings,
		Write: func(ctx context.Context) string {
			err := s.RecordLandingDeparture(ctx, mergebot.StagingLeft{Repo: holdsRepo, Staging: g.ID, Number: 1, Head: "head-1", Reason: "conflict"})
			return "err=" + storetest.CheckErr(err) + " " +
				reading(ctx, db, "departures", `select count(*) from merge_bot_staging_left where staging = $1`, g.ID)
		},
		Change: changing(`update merge_bot_stagings set ended_at = clock_timestamp() where id = $1`, g.ID),
		Want:   "err=nil departures=0",
	}
}

// finishLandingCheck: the finish of a landing whose every member is confirmed waits for the
// staging key, whose holder discards the staging meanwhile. The update keeps its `discarded_at is
// null` check and does not end the landing.
func finishLandingCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	db, s := stagingCase(t)
	g := landingInFlight(t, s)
	if err := s.ConfirmMerge(t.Context(), intendedMerge(t, s, g), []mergebot.MergeLayer{{Commit: "squash-1"}}, false); err != nil {
		t.Fatalf("confirm the unit: %v", err)
	}
	return db, storetest.CheckCase{
		Row:  "relay/R39",
		Form: "RunHolding",
		Lock: heldStagings,
		Write: func(ctx context.Context) string {
			finished, err := s.FinishLanding(ctx, holdsRepo, g.ID)
			return fmt.Sprintf("finished=%t err=%s %s", finished, storetest.CheckErr(err),
				reading(ctx, db, "ended", `select ended_at is not null from merge_bot_stagings where id = $1`, g.ID))
		},
		Change: changing(`update merge_bot_stagings set discarded_at = clock_timestamp() where id = $1`, g.ID),
		Want:   "finished=false err=nil ended=false",
	}
}

// retireStagingHalfCheck: the retirement of a split's first half, whose member's head moved,
// waits for that member's head link read lock, whose holder, a head write, moves the head again
// meanwhile. The write compares the head row's version under the lock with the fact's, finds it
// moved and retires nothing.
func retireStagingHalfCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	db, s := stagingCase(t)
	parent, half := splitStaging(t, s, db.Pool)
	var now time.Time
	if err := db.Pool.QueryRow(t.Context(), `select now()`).Scan(&now); err != nil {
		t.Fatal(err)
	}
	if err := delivery.UpsertPullRequestHead(t.Context(), db.Pool, nil, delivery.PullRequestHead{Repo: holdsRepo, Number: half[0], HeadSHA: "moved-head", HeadRef: "work", BaseRef: "main", State: "open", CheckedAt: &now}); err != nil {
		t.Fatal(err)
	}
	fact, err := s.RecordedStagingPull(t.Context(), holdsRepo, half[0])
	if err != nil {
		t.Fatal(err)
	}
	return db, storetest.CheckCase{
		Row:  "relay/R40",
		Form: "RunHolding",
		Lock: storetest.HeldKey(refs.PullRequestHeadKey(holdsRepo, int64(half[0]))),
		Write: func(ctx context.Context) string {
			retired, err := s.RetireStagingHalf(ctx, holdsRepo, parent.ID, half, []mergebot.StagingPullFact{fact})
			return fmt.Sprintf("retired=%t err=%s %s", retired, storetest.CheckErr(err),
				reading(ctx, db, "consumed", `select cardinality(consumed_halves) from merge_bot_stagings where id = $1`, parent.ID))
		},
		Change: changing(`update pull_request_heads set head_sha = 'moved-again' where repo = $1 and number = $2`, holdsRepo, half[0]),
		Want:   "retired=false err=nil consumed=0",
	}
}

// consumeStagingHalfCheck: the consumption of a split's first half waits for the staging key,
// whose holder consumes that half meanwhile. The update keeps its check that the half is not
// consumed and consumes nothing again.
func consumeStagingHalfCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	db, s := stagingCase(t)
	parent, half := splitStaging(t, s, db.Pool)
	return db, storetest.CheckCase{
		Row:  "relay/R41",
		Form: "RunHolding",
		Lock: heldStagings,
		Write: func(ctx context.Context) string {
			changed, err := s.ConsumeStagingHalf(ctx, holdsRepo, parent.ID, half, nil)
			return fmt.Sprintf("changed=%t err=%s %s", changed, storetest.CheckErr(err),
				reading(ctx, db, "consumed", `select array_to_string(consumed_halves, ',') from merge_bot_stagings where id = $1`, parent.ID))
		},
		Change: changing(`update merge_bot_stagings set consumed_halves = '{1}' where id = $1`, parent.ID),
		Want:   "changed=false err=nil consumed=1",
	}
}

// stageEraHalvesCheck: the settle of the halves of another mode's splits waits for the staging
// key, whose holder consumes the first half for land meanwhile. The update computes the halves
// left from the row it holds, so it consumes the second alone and keeps the first's reason.
func stageEraHalvesCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	db, s := stagingCase(t)
	parent, _ := splitStaging(t, s, db.Pool)
	return db, storetest.CheckCase{
		Row:  "relay/R42",
		Form: "RunHolding",
		Lock: heldStagings,
		Write: func(ctx context.Context) string {
			err := s.SettleStageEraHalves(ctx, holdsRepo)
			return "err=" + storetest.CheckErr(err) + " " +
				reading(ctx, db, "reasons", `select string_agg(key || ':' || value, ',' order by key) from merge_bot_stagings, jsonb_each_text(consumed_half_reasons) where id = $1`, parent.ID)
		},
		Change: changing(`update merge_bot_stagings set consumed_halves = '{1}', consumed_half_reasons = '{"1": "land"}' where id = $1`, parent.ID),
		Want:   "err=nil reasons=1:land,2:stage_era",
	}
}

// runnerEvents is a database whose runner event position stands at event 1 of stream-1.
func runnerEvents(t *testing.T) (*store.Store, *mergebotstore.Store) {
	t.Helper()
	db, s := stagingCase(t)
	if applied, err := s.ApplyRunnerEvent(t.Context(), "stream-1", 1, "run-1", "event-1", applyNothing); err != nil || !applied {
		t.Fatalf("the first apply = %t, %v; want it applied", applied, err)
	}
	return db, s
}

func applyNothing(context.Context, pgx.Tx) error { return nil }

// movingPosition moves the runner event position to 5 in the holder's transaction.
var movingPosition = changing(`update merge_bot_runner_event_positions set stream_sequence = 5 where durable = $1`, bus.DispatchMergeBotRunnerDurable)

// position reads the runner event position.
func position(ctx context.Context, db *store.Store) string {
	return reading(ctx, db, "position", `select stream_sequence from merge_bot_runner_event_positions where durable = $1`, bus.DispatchMergeBotRunnerDurable)
}

// applyRunnerEventCheck: the apply of event 2 waits for the position's key, whose holder, another
// reader, moves the position past it meanwhile. The apply reads the position under the key, finds
// the event at or below it and applies nothing.
func applyRunnerEventCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	db, s := runnerEvents(t)
	return db, storetest.CheckCase{
		Row:  "relay/R43",
		Form: "BeginHolding",
		Lock: storetest.HeldKey(positionKey),
		Write: func(ctx context.Context) string {
			applied, err := s.ApplyRunnerEvent(ctx, "stream-1", 2, "run-1", "event-2", applyNothing)
			return fmt.Sprintf("applied=%t err=%s %s %s", applied, storetest.CheckErr(err), position(ctx, db),
				reading(ctx, db, "events", `select count(*) from merge_bot_runner_events`))
		},
		Change: movingPosition,
		Want:   "applied=false err=nil position=5 events=1",
	}
}

// parkRunnerEventCheck: the park of event 2 waits for the position's key, whose holder moves the
// position past it meanwhile. The park reads the position under the key and parks nothing.
func parkRunnerEventCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	db, s := runnerEvents(t)
	return db, storetest.CheckCase{
		Row:  "relay/R44",
		Form: "BeginHolding",
		Lock: storetest.HeldKey(positionKey),
		Write: func(ctx context.Context) string {
			err := s.ParkRunnerEvent(ctx, "stream-1", 2, "merge-bot.runner", []byte(`{}`), "decode", 1)
			return fmt.Sprintf("err=%s %s %s", storetest.CheckErr(err), position(ctx, db),
				reading(ctx, db, "parked", `select count(*) from merge_bot_runner_events_parked`))
		},
		Change: movingPosition,
		Want:   "err=nil position=5 parked=0",
	}
}

// replayParkedRunnerEventCheck: the replay of parked event 2 waits for the position's key, whose
// holder, another replay, removes the parked row and applies the event meanwhile. The replay's
// delete finds the row gone and applies nothing.
func replayParkedRunnerEventCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	db, s := runnerEvents(t)
	if err := s.ParkRunnerEvent(t.Context(), "stream-1", 2, "merge-bot.runner", []byte(`{}`), "decode", 1); err != nil {
		t.Fatalf("park event 2: %v", err)
	}
	return db, storetest.CheckCase{
		Row:  "relay/R45",
		Form: "BeginHolding",
		Lock: storetest.HeldKey(positionKey),
		Write: func(ctx context.Context) string {
			applied, err := s.ReplayParkedRunnerEvent(ctx, "stream-1", 2, "run-1", "event-2", applyNothing)
			return fmt.Sprintf("applied=%t err=%s %s", applied, storetest.CheckErr(err),
				reading(ctx, db, "events", `select count(*) from merge_bot_runner_events`))
		},
		Change: changing(`with replayed as (delete from merge_bot_runner_events_parked where stream_id = 'stream-1' and stream_sequence = 2)
			insert into merge_bot_runner_events (run_id, event) values ('run-1', 'event-2')`),
		Want: "applied=false err=no runner event is parked at sequence 2 of stream stream-1 events=2",
	}
}
