package mergebotstore_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

func stagingFixture(t *testing.T) (*mergebotstore.Store, *store.Pool, mergebot.Staging) {
	t.Helper()
	s, p := openStore(t)
	g := mergebot.Staging{Repo: "acme/widgets", ID: newID(t), Group: newID(t), BaseSHA: "base", Members: []mergebot.Member{{Number: 1, Head: "head-1"}, {Number: 2, Head: "head-2", Lower: 1}}, StartedMode: mergebot.ModeLand}
	if ok, err := s.StartStaging(t.Context(), g, nil); !ok || err != nil {
		t.Fatalf("StartStaging = %v, %v", ok, err)
	}
	return s, p, g
}
func builtStaging(t *testing.T) (*mergebotstore.Store, *store.Pool, mergebot.Staging) {
	t.Helper()
	s, p, g := stagingFixture(t)
	if ok, err := s.RecordStagingBuild(t.Context(), g.Repo, g.ID, "sha", "tree", []string{"c1", "sha"}); !ok || err != nil {
		t.Fatalf("build = %v, %v", ok, err)
	}
	return s, p, g
}
func pushStaging(t *testing.T) (*mergebotstore.Store, *store.Pool, mergebot.Staging) {
	t.Helper()
	s, p, g := builtStaging(t)
	if ok, err := s.IntendPush(t.Context(), g.Repo, g.ID, 0, 0, mergebot.StagingPush{N: 1, Ref: "automation/merge-bot/" + g.ID.String() + "/1", Reason: mergebot.PushFirst}); !ok || err != nil {
		t.Fatalf("IntendPush = %v, %v", ok, err)
	}
	if ok, err := s.MarkPushSent(t.Context(), g.Repo, g.ID, 1); !ok || err != nil {
		t.Fatalf("MarkPushSent = %v, %v", ok, err)
	}
	if ok, err := s.RecordStagingRun(t.Context(), g.Repo, g.ID, 1, 101); !ok || err != nil {
		t.Fatalf("RecordStagingRun = %v, %v", ok, err)
	}
	return s, p, g
}

func TestStartStagingRecordsItsStartMode(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{mergebot.ModeLand, ""} {
		s, p := openStore(t)
		g := mergebot.Staging{Repo: "acme/widgets", ID: newID(t), Group: newID(t), BaseSHA: "base", Members: []mergebot.Member{{Number: 1, Head: "head-1"}}, StartedMode: mode}
		if ok, err := s.StartStaging(t.Context(), g, nil); !ok || err != nil {
			t.Fatalf("StartStaging = %v, %v", ok, err)
		}
		got, _, found, err := s.InFlightStaging(t.Context(), g.Repo)
		var stored *string
		if scanErr := p.QueryRow(t.Context(), `select started_mode from merge_bot_stagings where repo=$1 and id=$2`, g.Repo, g.ID).Scan(&stored); err != nil || scanErr != nil || !found || got.StartedMode != mode || (stored == nil) != (mode == "") {
			t.Fatalf("started under %q: read %q (found %t, %v), stored %v (%v)", mode, got.StartedMode, found, err, stored, scanErr)
		}
	}
}

type stagingDeadline struct {
	context.Context
	at time.Time
}

func (d stagingDeadline) Deadline() (time.Time, bool) { return d.at, true }

func TestStartStagingChecksItsDeadlineAtTheInsert(t *testing.T) {
	t.Parallel()
	s, pool := openStore(t)
	var now time.Time
	if err := pool.QueryRow(t.Context(), `select clock_timestamp()`).Scan(&now); err != nil {
		t.Fatal(err)
	}
	g := mergebot.Staging{
		Repo: "acme/widgets", ID: newID(t), Group: newID(t), BaseSHA: "base",
		Members: []mergebot.Member{{Number: 1, Head: "head-1"}}, StartedMode: mergebot.ModeLand,
	}
	if ok, err := s.StartStaging(stagingDeadline{t.Context(), now.Add(-time.Second)}, g, nil); err != nil || ok {
		t.Fatalf("staging inserted past its deadline: started=%t, err=%v", ok, err)
	}
	if _, _, found, err := s.InFlightStaging(t.Context(), g.Repo); err != nil || found {
		t.Fatalf("expired start left an in-flight staging: found=%t, err=%v", found, err)
	}
	if ok, err := s.StartStaging(stagingDeadline{t.Context(), now.Add(time.Minute)}, g, nil); err != nil || !ok {
		t.Fatalf("live deadline did not allow the staging: started=%t, err=%v", ok, err)
	}
}
func TestStartStagingAllowsOnlyOneInFlight(t *testing.T) {
	t.Parallel()
	s, _, g := stagingFixture(t)
	g.ID = newID(t)
	if ok, err := s.StartStaging(t.Context(), g, nil); ok || err != nil {
		t.Fatalf("second staging = %v, %v", ok, err)
	}
}
func TestStagingRoundTripKeepsMembersAndDatabaseTime(t *testing.T) {
	t.Parallel()
	s, _, g := pushStaging(t)
	got, now, ok, err := s.InFlightStaging(t.Context(), g.Repo)
	if err != nil || !ok {
		t.Fatalf("read = %v %v", ok, err)
	}
	if !reflect.DeepEqual(got.Members, g.Members) || got.SHA != "sha" || len(got.Pushes) != 1 || got.Pushes[0].Run != 101 || now.Before(got.StartedAt) {
		t.Fatalf("round trip = %+v, dbNow %v", got, now)
	}
	rows, err := s.DayStagings(t.Context(), g.Repo, now)
	if err != nil || len(rows) != 1 {
		t.Fatalf("day = %+v %v", rows, err)
	}
}
func TestIntendPushRefusesAStalePushOrRun(t *testing.T) {
	t.Parallel()
	s, _, g := pushStaging(t)
	for _, x := range []struct {
		n int
		r int64
	}{{0, 0}, {1, 102}} {
		if ok, err := s.IntendPush(t.Context(), g.Repo, g.ID, x.n, x.r, mergebot.StagingPush{N: 2, Ref: "automation/merge-bot/" + g.ID.String() + "/2", Reason: mergebot.PushOutsideCancel}); ok || err != nil {
			t.Fatalf("stale intent = %v %v", ok, err)
		}
	}
}

// The store refuses an intent whose number is not the one after the newest push: a first push at
// 2, and after push 1 a push at 3 or at 1 again. It keeps no push row for any of them.
func TestIntendPushRefusesANumberOtherThanTheNext(t *testing.T) {
	t.Parallel()
	s, p, g := builtStaging(t)
	ref := func(n int) string { return fmt.Sprintf("automation/merge-bot/%s/%d", g.ID, n) }
	refused := func(after, n int) {
		t.Helper()
		push := mergebot.StagingPush{N: n, Ref: ref(n), Reason: mergebot.PushOutsideCancel}
		if ok, err := s.IntendPush(t.Context(), g.Repo, g.ID, after, 0, push); ok || err == nil || !strings.Contains(err.Error(), "another number or ref") {
			t.Fatalf("intent after %d at n = %d = %t, %v; want the store's refusal", after, n, ok, err)
		}
	}
	refused(0, 2)
	if ok, err := s.IntendPush(t.Context(), g.Repo, g.ID, 0, 0, mergebot.StagingPush{N: 1, Ref: ref(1), Reason: mergebot.PushFirst}); !ok || err != nil {
		t.Fatalf("first push at n = 1 = %t, %v", ok, err)
	}
	refused(1, 3)
	refused(1, 1)
	var n int
	if err := p.QueryRow(t.Context(), `select count(*) from merge_bot_staging_pushes where repo=$1 and staging=$2`, g.Repo, g.ID).Scan(&n); err != nil || n != 1 {
		t.Fatalf("push rows = %d, %v; want the first push alone", n, err)
	}
}

// The store refuses a second run, or a named-test push, that names no earlier push of the staging,
// and a named-test push with targets and no such push. It keeps a second run's targets and first
// push, and a full second run's first push with no targets.
func TestIntendPushRefusesAMalformedNamedRun(t *testing.T) {
	t.Parallel()
	s, p, g := pushStaging(t)
	push := func(g mergebot.Staging, named []string, of int) mergebot.StagingPush {
		return mergebot.StagingPush{N: 2, Ref: "automation/merge-bot/" + g.ID.String() + "/2", Reason: mergebot.PushSecondRun, Named: named, NamedOf: of}
	}
	for _, bad := range []mergebot.StagingPush{
		push(g, nil, 0),
		push(g, nil, -1),
		push(g, nil, 2),
		push(g, []string{"//a:a_test"}, 0),
		push(g, []string{"//a:a_test"}, -1),
		push(g, []string{"//a:a_test"}, 2),
	} {
		if ok, err := s.IntendPush(t.Context(), g.Repo, g.ID, 1, 101, bad); ok || err == nil || !strings.Contains(err.Error(), "an earlier push of the staging") {
			t.Fatalf("intent of %v after push %d = %t, %v; want the store's refusal", bad.Named, bad.NamedOf, ok, err)
		}
	}
	kept := func(s *mergebotstore.Store, p *store.Pool, g mergebot.Staging, named []string) {
		t.Helper()
		if ok, err := s.IntendPush(t.Context(), g.Repo, g.ID, 1, 101, push(g, named, 1)); !ok || err != nil {
			t.Fatalf("second run of %v after push 1 = %t, %v", named, ok, err)
		}
		var got []string
		var of int
		if err := p.QueryRow(t.Context(), `select named,named_of from merge_bot_staging_pushes where repo=$1 and staging=$2 and n=2`, g.Repo, g.ID).Scan(&got, &of); err != nil ||
			!reflect.DeepEqual(got, named) || of != 1 {
			t.Fatalf("push 2 keeps named %v of push %d (%v); want %v of push 1", got, of, err, named)
		}
	}
	kept(s, p, g, []string{"//a:a_test"})
	full, fullPool, fullStaging := pushStaging(t)
	kept(full, fullPool, fullStaging, nil)
}

// TestFlakyTestsAreOwedForAFullSecondRun: main's failure document owes the flaky tests of each
// accepted second run of a build-service staging, also of a full second run, which names no
// targets.
func TestFlakyTestsAreOwedForAFullSecondRun(t *testing.T) {
	t.Parallel()
	s, p, g := pushStaging(t)
	if _, err := p.Exec(t.Context(), `update merge_bot_stagings set tester='build' where repo=$1 and id=$2`, g.Repo, g.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Exec(t.Context(), `insert into merge_bot_staging_pushes(repo,staging,n,ref,reason,named_of) values($1,$2,2,$3,$4,1)`,
		g.Repo, g.ID, "automation/merge-bot-build/"+g.ID.String()+"/2", mergebot.PushSecondRun); err != nil {
		t.Fatal(err)
	}
	if err := s.AppendBuildEvent(t.Context(), mergebot.BuildEvent{Repo: g.Repo, Staging: g.ID, Push: 2, Kind: mergebot.BuildResult, Result: "passed", Bound: true}); err != nil {
		t.Fatal(err)
	}
	batches, err := s.PendingMainFailureRecords(t.Context(), g.Repo, 0, 5)
	if err != nil || len(batches) != 1 || !batches[0].Flaky || batches[0].Run.Push != 2 || batches[0].FirstRun != 1 || len(batches[0].Named) != 0 {
		t.Fatalf("PendingMainFailureRecords = %+v, %v; want the flaky tests of the full second run after push 1", batches, err)
	}
}

// A run's final cause and a second run after its comparison with the base exclude each other at
// the store, whichever of two pods comes first: once a final cause is journaled, no second run of
// that push is intended, and once the second run is intended, the comparison is not finalized. A
// cause that does not finalize the comparison gives the comparison back.
func TestSecondRunAndFinalCauseExcludeEachOther(t *testing.T) {
	t.Parallel()
	interimAfterFailure := func(t *testing.T) (*mergebotstore.Store, *store.Pool, mergebot.Staging) {
		t.Helper()
		s, p, g := pushStaging(t)
		if err := s.AppendBuildEvent(t.Context(), mergebot.BuildEvent{Repo: g.Repo, Staging: g.ID, Push: 1, Kind: mergebot.BuildResult, Result: "failed", Bound: true}); err != nil {
			t.Fatal(err)
		}
		comparison := mergebot.Cause{Omitted: []mergebot.OmittedTarget{{Job: "part-1", Label: "//b:b_test"}}}
		if got, interim, err := s.RecordBuildCause(t.Context(), mergebot.BuildEvent{Repo: g.Repo, Staging: g.ID, Push: 1, BaseComparison: &comparison}); err != nil ||
			!interim || len(got.Omitted) != 1 || got.Omitted[0].Label != "//b:b_test" {
			t.Fatalf("comparison = %+v, %t, %v; want it journaled as interim", got, interim, err)
		}
		return s, p, g
	}
	final := mergebot.Cause{Complete: true, Targets: []mergebot.CauseTarget{{Label: "//a:a_test"}}}
	finalize := func(t *testing.T, s *mergebotstore.Store, g mergebot.Staging) (mergebot.Cause, error) {
		cause, interim, err := s.RecordBuildCause(t.Context(), mergebot.BuildEvent{Repo: g.Repo, Staging: g.ID, Push: 1, Cause: &final, FinalizesCause: true})
		if err == nil && interim {
			t.Errorf("finalize = %+v; want the final cause, not the comparison", cause)
		}
		return cause, err
	}
	second := func(g mergebot.Staging) mergebot.StagingPush {
		return mergebot.StagingPush{N: 2, Ref: "automation/merge-bot/" + g.ID.String() + "/2", Reason: mergebot.PushSecondRun, Named: []string{"//a:a_test"}, NamedOf: 1}
	}
	pushes := func(t *testing.T, p *store.Pool, g mergebot.Staging) int {
		t.Helper()
		var n int
		if err := p.QueryRow(t.Context(), `select count(*) from merge_bot_staging_pushes where repo=$1 and staging=$2`, g.Repo, g.ID).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	t.Run("final_cause_first", func(t *testing.T) {
		t.Parallel()
		s, p, g := interimAfterFailure(t)
		if got, err := finalize(t, s, g); err != nil || got.Unknown != "" || !got.Complete || len(got.Targets) != 1 || got.Targets[0].Label != "//a:a_test" {
			t.Fatalf("finalize = %+v, %v; want the final cause", got, err)
		}
		if ok, err := s.IntendPush(t.Context(), g.Repo, g.ID, 1, 101, second(g)); ok || err != nil {
			t.Fatalf("second run after the final cause = %t, %v; want a stale intent", ok, err)
		}
		if n := pushes(t, p, g); n != 1 {
			t.Fatalf("push rows = %d; want the first push alone", n)
		}
	})
	t.Run("cause_without_the_pinned_base", func(t *testing.T) {
		t.Parallel()
		s, p, g := interimAfterFailure(t)
		got, interim, err := s.RecordBuildCause(t.Context(), mergebot.BuildEvent{Repo: g.Repo, Staging: g.ID, Push: 1, Cause: &final})
		if err != nil || !interim || len(got.Omitted) != 1 {
			t.Fatalf("cause without the pinned base = %+v, %t, %v; want the comparison back", got, interim, err)
		}
		var causes int
		if err := p.QueryRow(t.Context(), `select count(*) from merge_bot_build_journal where repo=$1 and staging=$2 and push=1
			and kind='evidence' and job='' and payload ? 'Cause'`, g.Repo, g.ID).Scan(&causes); err != nil || causes != 0 {
			t.Fatalf("causes of push 1 = %d, %v; want none", causes, err)
		}
	})
	t.Run("second_run_first", func(t *testing.T) {
		t.Parallel()
		s, p, g := interimAfterFailure(t)
		if ok, err := s.IntendPush(t.Context(), g.Repo, g.ID, 1, 101, second(g)); !ok || err != nil {
			t.Fatalf("second run after the interim cause = %t, %v", ok, err)
		}
		if got, err := finalize(t, s, g); !errors.Is(err, mergebot.ErrBuildCauseSuperseded) {
			t.Fatalf("finalize after the second run = %+v, %v; want %v", got, err, mergebot.ErrBuildCauseSuperseded)
		}
		var finals int
		if err := p.QueryRow(t.Context(), `select count(*) from merge_bot_build_journal where repo=$1 and staging=$2 and push=1
			and kind='evidence' and job='' and payload ? 'Cause'`, g.Repo, g.ID).Scan(&finals); err != nil || finals != 0 {
			t.Fatalf("final causes of push 1 = %d, %v; want none", finals, err)
		}
		if n := pushes(t, p, g); n != 2 {
			t.Fatalf("push rows = %d; want the first push and the second run", n)
		}
	})
	holdRow := func(t *testing.T, p *store.Pool, g mergebot.Staging) pgx.Tx {
		t.Helper()
		tx, err := p.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
		if _, err := tx.Exec(t.Context(), `select 1 from merge_bot_stagings where repo=$1 and id=$2 for update`, g.Repo, g.ID); err != nil {
			t.Fatal(err)
		}
		return tx
	}
	waitsOnTheRow := func(t *testing.T, p *store.Pool, done <-chan error, what string) {
		t.Helper()
		testwait.Eventually(t, what+" waits on the staging row", func() bool {
			if len(done) > 0 {
				return true
			}
			var n int
			return p.QueryRow(t.Context(), `select count(*) from pg_stat_activity where datname=current_database() and wait_event_type='Lock'`).Scan(&n) == nil && n > 0
		})
		if len(done) > 0 {
			t.Fatalf("%s ended without waiting on the staging row: %v", what, <-done)
		}
	}
	t.Run("second_run_commits_while_finalize_waits", func(t *testing.T) {
		t.Parallel()
		s, p, g := interimAfterFailure(t)
		tx := holdRow(t, p, g)
		push := second(g)
		if _, err := tx.Exec(t.Context(), `insert into merge_bot_staging_pushes(repo,staging,n,ref,reason,named,named_of) values($1,$2,$3,$4,$5,$6,$7)`,
			g.Repo, g.ID, push.N, push.Ref, push.Reason, push.Named, push.NamedOf); err != nil {
			t.Fatal(err)
		}
		done := make(chan error, 1)
		go func() {
			_, err := finalize(t, s, g)
			done <- err
		}()
		waitsOnTheRow(t, p, done, "the finalization")
		if err := tx.Commit(t.Context()); err != nil {
			t.Fatal(err)
		}
		if err := testwait.Receive(t, "the finalization", done); !errors.Is(err, mergebot.ErrBuildCauseSuperseded) {
			t.Fatalf("finalize after the second run committed = %v; want %v", err, mergebot.ErrBuildCauseSuperseded)
		}
	})
	t.Run("final_cause_commits_while_intent_waits", func(t *testing.T) {
		t.Parallel()
		s, p, g := interimAfterFailure(t)
		tx := holdRow(t, p, g)
		payload, err := json.Marshal(mergebot.BuildEvent{Repo: g.Repo, Staging: g.ID, Push: 1, Kind: mergebot.BuildEvidence, Cause: &final, FinalizesCause: true})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(t.Context(), `insert into merge_bot_build_journal(repo,staging,push,kind,job,payload) values($1,$2,1,$3,'',$4)`,
			g.Repo, g.ID, mergebot.BuildEvidence, payload); err != nil {
			t.Fatal(err)
		}
		type intent struct {
			ok  bool
			err error
		}
		answered := make(chan intent, 1)
		done := make(chan error, 1)
		go func() {
			ok, err := s.IntendPush(t.Context(), g.Repo, g.ID, 1, 101, second(g))
			answered <- intent{ok, err}
			done <- err
		}()
		waitsOnTheRow(t, p, done, "the second run's intent")
		if err := tx.Commit(t.Context()); err != nil {
			t.Fatal(err)
		}
		if got := testwait.Receive(t, "the second run's intent", answered); got.ok || got.err != nil {
			t.Fatalf("second run after the final cause committed = %t, %v; want a stale intent", got.ok, got.err)
		}
		if n := pushes(t, p, g); n != 1 {
			t.Fatalf("push rows = %d; want the first push alone", n)
		}
	})
}

// A staging that holds a verdict records no further push intent: a land-mode pass stays in flight to land,
// and a pod that judged the run before that verdict cannot start another run of it.
func TestIntendPushRefusesAPushAfterAVerdict(t *testing.T) {
	t.Parallel()
	s, p, g := pushStaging(t)
	if ok, err := s.EndStaging(t.Context(), g.Repo, g.ID, 1, 101, mergebot.StagingLands, nil, nil, mergebot.ModeLand); !ok || err != nil {
		t.Fatalf("EndStaging = %t, %v", ok, err)
	}
	if ok, err := s.IntendPush(t.Context(), g.Repo, g.ID, 1, 101, mergebot.StagingPush{N: 2, Ref: "automation/merge-bot/" + g.ID.String() + "/2", Reason: mergebot.PushRunsAgain}); ok || err != nil {
		t.Fatalf("push after the verdict = %t, %v; want a stale intent", ok, err)
	}
	var n int
	if err := p.QueryRow(t.Context(), `select count(*) from merge_bot_staging_pushes where repo=$1 and staging=$2`, g.Repo, g.ID).Scan(&n); err != nil || n != 1 {
		t.Fatalf("push rows = %d, %v; want the first push alone", n, err)
	}
}
func TestObserveCancelsCountsEachWorkOnce(t *testing.T) {
	t.Parallel()
	s, _, g := pushStaging(t)
	for range 2 {
		counts, ok, err := s.ObserveCancels(t.Context(), g.Repo, g.ID, 1, 101, []string{"shard (x86-64-3)", "shard (x86-64-3)"}, nil, mergebot.PushOutsideCancel)
		if err != nil || !ok || counts["shard (x86-64-3)"] != 1 {
			t.Fatalf("observe = %v %v %v", counts, ok, err)
		}
	}
	ok, err := s.IntendPush(t.Context(), g.Repo, g.ID, 1, 101, mergebot.StagingPush{N: 2, Ref: "automation/merge-bot/" + g.ID.String() + "/2", Reason: mergebot.PushOutsideCancel})
	if !ok || err != nil {
		t.Fatal(ok, err)
	}
	if counts, ok, err := s.ObserveCancels(t.Context(), g.Repo, g.ID, 1, 101, []string{"old"}, nil, mergebot.PushOutsideCancel); ok || err != nil || len(counts) != 0 {
		t.Fatalf("stale cancel = %v %v %v", counts, ok, err)
	}
}
func TestObserveCancelsRefusesTheNewestPushWithAnotherRun(t *testing.T) {
	t.Parallel()
	s, p, g := pushStaging(t)
	counts, ok, err := s.ObserveCancels(t.Context(), g.Repo, g.ID, 1, 102, []string{"shard (x86-64-3)"}, nil, mergebot.PushOutsideCancel)
	if err != nil || ok || len(counts) != 0 {
		t.Fatalf("another run cancel = %v %v %v", counts, ok, err)
	}
	var n int
	if err := p.QueryRow(t.Context(), `select count(*) from merge_bot_staging_cancels`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("cancel rows = %d %v", n, err)
	}
	counts, ok, err = s.ObserveCancels(t.Context(), g.Repo, g.ID, 1, 101, []string{"shard (x86-64-3)"}, nil, mergebot.PushOutsideCancel)
	if err != nil || !ok || counts["shard (x86-64-3)"] != 1 {
		t.Fatalf("matching run control = %v %v %v", counts, ok, err)
	}
}

// The first lost work stored for a push is its recovery: the same call again stores nothing new
// and answers the counts, and a call with other works, another reason or other names stores
// nothing and answers false.
func TestObserveCancelsKeepsAPushsFirstRecovery(t *testing.T) {
	t.Parallel()
	s, p, g := pushStaging(t)
	for range 2 {
		if counts, ok, err := s.ObserveCancels(t.Context(), g.Repo, g.ID, 1, 101, []string{"a shard"}, nil, mergebot.PushRunsAgain); err != nil || !ok || !reflect.DeepEqual(counts, map[string]int{"a shard": 1}) {
			t.Fatalf("the recovery = %v %v %v", counts, ok, err)
		}
	}
	for _, other := range []struct {
		name   string
		works  []string
		named  []int
		reason string
	}{
		{"other works", []string{"start"}, []int{}, mergebot.PushOutsideCancel},
		{"more works", []string{"a shard", "b shard"}, nil, mergebot.PushRunsAgain},
		{"another reason", []string{"a shard"}, nil, mergebot.PushOutsideCancel},
		{"other names", []string{"a shard"}, []int{}, mergebot.PushRunsAgain},
	} {
		if counts, ok, err := s.ObserveCancels(t.Context(), g.Repo, g.ID, 1, 101, other.works, other.named, other.reason); err != nil || ok || len(counts) != 0 {
			t.Fatalf("a recovery with %s = %v %v %v", other.name, counts, ok, err)
		}
	}
	var rows int
	if err := p.QueryRow(t.Context(), `select count(*) from merge_bot_staging_cancels where repo=$1 and staging=$2`, g.Repo, g.ID).Scan(&rows); err != nil || rows != 1 {
		t.Fatalf("cancel rows = %d, %v; want the first recovery's alone", rows, err)
	}
	got, _, _, err := s.InFlightStaging(t.Context(), g.Repo)
	if err != nil || !reflect.DeepEqual(got.Pushes[0].Cancelled, []string{"a shard"}) || got.Pushes[0].CancelReason != mergebot.PushRunsAgain || got.Pushes[0].CancelNamed != nil {
		t.Fatalf("stored recovery = %+v, %v", got.Pushes, err)
	}
}

// A push whose lost work the bot stored takes no run: the recovery that stored it goes on against
// the push with no run. A push with no stored lost work takes its run.
func TestRecordStagingRunRefusesAPushWithStoredLostWork(t *testing.T) {
	t.Parallel()
	for _, lost := range []bool{false, true} {
		t.Run(map[bool]string{false: "no lost work", true: "stored lost work"}[lost], func(t *testing.T) {
			t.Parallel()
			s, _, g := builtStaging(t)
			if ok, err := s.IntendPush(t.Context(), g.Repo, g.ID, 0, 0, mergebot.StagingPush{N: 1, Ref: "automation/merge-bot/" + g.ID.String() + "/1", Reason: mergebot.PushFirst}); !ok || err != nil {
				t.Fatalf("IntendPush = %v, %v", ok, err)
			}
			if ok, err := s.MarkPushSent(t.Context(), g.Repo, g.ID, 1); !ok || err != nil {
				t.Fatalf("MarkPushSent = %v, %v", ok, err)
			}
			if lost {
				if _, ok, err := s.ObserveCancels(t.Context(), g.Repo, g.ID, 1, 0, []string{"start"}, []int{}, mergebot.PushOutsideCancel); !ok || err != nil {
					t.Fatalf("ObserveCancels = %v, %v", ok, err)
				}
			}
			bound, err := s.RecordStagingRun(t.Context(), g.Repo, g.ID, 1, 101)
			got, _, found, readErr := s.InFlightStaging(t.Context(), g.Repo)
			if err != nil || readErr != nil || !found || bound == lost || (got.Pushes[0].Run == 101) == lost {
				t.Fatalf("bind with stored lost work %t = %t, %v; pushes %+v, %v", lost, bound, err, got.Pushes, readErr)
			}
		})
	}
}

// The staging read gives a push its stored lost work, in name order, and the reason and the named
// pull requests the bot stored with it: none known, or none at all. A row that an earlier build
// stored, with neither, reads as an outside cancel's that names no pull request known.
func TestTheStagingReadGivesAPushItsLostWorkAndReason(t *testing.T) {
	t.Parallel()
	s, _, g := pushStaging(t)
	if _, ok, err := s.ObserveCancels(t.Context(), g.Repo, g.ID, 1, 101, []string{"z shard", "a shard"}, nil, mergebot.PushRunsAgain); !ok || err != nil {
		t.Fatalf("ObserveCancels = %v, %v", ok, err)
	}
	got, _, _, err := s.InFlightStaging(t.Context(), g.Repo)
	if err != nil || !reflect.DeepEqual(got.Pushes[0].Cancelled, []string{"a shard", "z shard"}) || got.Pushes[0].CancelReason != mergebot.PushRunsAgain || got.Pushes[0].CancelNamed != nil {
		t.Fatalf("stored lost work = %+v, %v", got.Pushes, err)
	}
	s, _, g = pushStaging(t)
	if _, ok, err := s.ObserveCancels(t.Context(), g.Repo, g.ID, 1, 101, []string{"workflow (cancelled)"}, []int{}, mergebot.PushOutsideCancel); !ok || err != nil {
		t.Fatalf("ObserveCancels = %v, %v", ok, err)
	}
	got, _, _, err = s.InFlightStaging(t.Context(), g.Repo)
	if err != nil || got.Pushes[0].CancelReason != mergebot.PushOutsideCancel || got.Pushes[0].CancelNamed == nil || len(got.Pushes[0].CancelNamed) != 0 {
		t.Fatalf("stored lost work that names no pull request = %+v, %v", got.Pushes, err)
	}
	s, p, g := pushStaging(t)
	if _, err := p.Exec(t.Context(), `insert into merge_bot_staging_cancels(repo,staging,n,run,work) values($1,$2,1,101,'start')`, g.Repo, g.ID); err != nil {
		t.Fatal(err)
	}
	got, _, _, err = s.InFlightStaging(t.Context(), g.Repo)
	if err != nil || !reflect.DeepEqual(got.Pushes[0].Cancelled, []string{"start"}) || got.Pushes[0].CancelReason != mergebot.PushOutsideCancel || got.Pushes[0].CancelNamed != nil {
		t.Fatalf("lost work an earlier build stored = %+v, %v", got.Pushes, err)
	}
}

// A push's recovery keeps its reason and names on the push, stored once with its first lost work.
// Its rows of lost work hold only the work, so a row an earlier build stores beside them changes
// neither, and no read has to choose one of several rows' values.
func TestObserveCancelsStoresTheRecoverysReasonAndNamesOnThePush(t *testing.T) {
	t.Parallel()
	s, p, g := pushStaging(t)
	if _, ok, err := s.ObserveCancels(t.Context(), g.Repo, g.ID, 1, 101, []string{"a shard"}, nil, mergebot.PushRunsAgain); !ok || err != nil {
		t.Fatalf("ObserveCancels = %v, %v", ok, err)
	}
	if _, err := p.Exec(t.Context(), `insert into merge_bot_staging_cancels(repo,staging,n,run,work) values($1,$2,1,101,'start')`, g.Repo, g.ID); err != nil {
		t.Fatal(err)
	}
	var reason *string
	var named []int32
	var rowColumns int
	if err := p.QueryRow(t.Context(), `select p.cancel_reason,p.cancel_named_pull_requests,
 (select count(*) from information_schema.columns where table_schema='public' and table_name='merge_bot_staging_cancels' and column_name in ('reason','named_pull_requests'))
 from merge_bot_staging_pushes p where p.repo=$1 and p.staging=$2 and p.n=1`, g.Repo, g.ID).Scan(&reason, &named, &rowColumns); err != nil {
		t.Fatal(err)
	}
	if reason == nil || *reason != mergebot.PushRunsAgain || named != nil || rowColumns != 0 {
		t.Fatalf("the push holds reason %v and names %v, and the lost-work rows %d recovery columns", reason, named, rowColumns)
	}
	got, _, _, err := s.InFlightStaging(t.Context(), g.Repo)
	if err != nil || !reflect.DeepEqual(got.Pushes[0].Cancelled, []string{"a shard", "start"}) || got.Pushes[0].CancelReason != mergebot.PushRunsAgain || got.Pushes[0].CancelNamed != nil {
		t.Fatalf("the read of a recovery beside an earlier build's row = %+v, %v", got.Pushes, err)
	}
}

// A pod of the release before this one stores lost work with its own insert, with no reason and no
// names, so a push can hold its row beside the recovery a pod of this release stored. The recovery
// as the staging read gives it is the push's recovery, with the reason it stored, and a call with
// another reason still stores nothing.
func TestObserveCancelsResumesARecoveryBesideAnEarlierBuildsLostWork(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, work, reason string
		named              []int
		other              string
	}{
		{"names none", "workflow (cancelled)", mergebot.PushOutsideCancel, []int{}, mergebot.PushRunsAgain},
		{"runs again", "a shard", mergebot.PushRunsAgain, nil, mergebot.PushOutsideCancel},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s, p, g := pushStaging(t)
			if _, ok, err := s.ObserveCancels(t.Context(), g.Repo, g.ID, 1, 101, []string{tc.work}, tc.named, tc.reason); !ok || err != nil {
				t.Fatalf("this release's recovery = %v, %v", ok, err)
			}
			if _, err := p.Exec(t.Context(), `insert into merge_bot_staging_cancels(repo,staging,n,run,work) select $1,$2,$3,$4,work from unnest($5::text[]) work on conflict do nothing`, g.Repo, g.ID, 1, 101, []string{"start"}); err != nil {
				t.Fatal(err)
			}
			got, _, _, err := s.InFlightStaging(t.Context(), g.Repo)
			if err != nil {
				t.Fatal(err)
			}
			push := got.Pushes[0]
			if counts, ok, err := s.ObserveCancels(t.Context(), g.Repo, g.ID, 1, 101, []string{tc.work, "start"}, push.CancelNamed, tc.other); ok || err != nil || len(counts) != 0 {
				t.Fatalf("a recovery with another reason than the read's %q = %v %v %v", push.CancelReason, counts, ok, err)
			}
			counts, ok, err := s.ObserveCancels(t.Context(), g.Repo, g.ID, 1, 101, push.Cancelled, push.CancelNamed, push.CancelReason)
			if !ok || err != nil || !reflect.DeepEqual(counts, map[string]int{tc.work: 1, "start": 1}) {
				t.Fatalf("the recovery as read, %+v = %v %v %v", push, counts, ok, err)
			}
		})
	}
}

// The store keeps a timeout's jobs with the end of the push's run: once, for the push's own run
// alone, and never with no job.
func TestRecordStagingTimeoutStoresItsJobsWithTheRunsEnd(t *testing.T) {
	t.Parallel()
	s, _, g := pushStaging(t)
	if ok, err := s.RecordStagingTimeout(t.Context(), g.Repo, g.ID, 1, 101, nil); ok || err == nil {
		t.Fatalf("timeout with no job = %v, %v", ok, err)
	}
	if ok, err := s.RecordStagingTimeout(t.Context(), g.Repo, g.ID, 1, 102, []string{"slow test"}); ok || err != nil {
		t.Fatalf("another run's timeout = %v, %v", ok, err)
	}
	if ok, err := s.RecordStagingTimeout(t.Context(), g.Repo, g.ID, 1, 101, []string{"slow test"}); !ok || err != nil {
		t.Fatalf("timeout = %v, %v", ok, err)
	}
	if ok, err := s.RecordStagingTimeout(t.Context(), g.Repo, g.ID, 1, 101, []string{"other test"}); ok || err != nil {
		t.Fatalf("second timeout = %v, %v", ok, err)
	}
	got, _, _, err := s.InFlightStaging(t.Context(), g.Repo)
	if err != nil || got.Pushes[0].CompletedAt.IsZero() || !reflect.DeepEqual(got.Pushes[0].TimedOut, []string{"slow test"}) {
		t.Fatalf("stored timeout = %+v, %v", got.Pushes, err)
	}
}

// A push's stored timeout and its stored lost work exclude each other, whichever pod stores first:
// after a timeout the store takes no lost work for the push, and after lost work it takes no
// timeout.
func TestAPushsTimeoutAndLostWorkExcludeEachOther(t *testing.T) {
	t.Parallel()
	for _, first := range []string{"timeout", "lost work"} {
		t.Run(first, func(t *testing.T) {
			t.Parallel()
			s, _, g := pushStaging(t)
			timeout := func() (bool, error) {
				return s.RecordStagingTimeout(t.Context(), g.Repo, g.ID, 1, 101, []string{"slow test"})
			}
			lost := func() (bool, error) {
				_, ok, err := s.ObserveCancels(t.Context(), g.Repo, g.ID, 1, 101, []string{"workflow (cancelled)"}, []int{}, mergebot.PushOutsideCancel)
				return ok, err
			}
			stores, refused := timeout, lost
			if first == "lost work" {
				stores, refused = lost, timeout
			}
			if ok, err := stores(); !ok || err != nil {
				t.Fatalf("the first store = %v, %v", ok, err)
			}
			if ok, err := refused(); ok || err != nil {
				t.Fatalf("the second store = %v, %v; want it refused", ok, err)
			}
			got, _, _, err := s.InFlightStaging(t.Context(), g.Repo)
			if err != nil || (len(got.Pushes[0].TimedOut) > 0) != (first == "timeout") || (len(got.Pushes[0].Cancelled) > 0) != (first == "lost work") {
				t.Fatalf("stored push = %+v, %v", got.Pushes, err)
			}
		})
	}
}

// A run's end that a pod of an earlier build stored without the run's timeout takes the timeout
// later, and keeps its time.
func TestRecordStagingTimeoutKeepsAnEarlierCompletion(t *testing.T) {
	t.Parallel()
	s, _, g := pushStaging(t)
	if ok, err := s.RecordStagingCompletion(t.Context(), g.Repo, g.ID, 1, 101); !ok || err != nil {
		t.Fatalf("completion = %v, %v", ok, err)
	}
	before, _, _, err := s.InFlightStaging(t.Context(), g.Repo)
	if err != nil || before.Pushes[0].CompletedAt.IsZero() {
		t.Fatalf("stored completion = %+v, %v", before.Pushes, err)
	}
	if ok, err := s.RecordStagingTimeout(t.Context(), g.Repo, g.ID, 1, 101, []string{"slow test"}); !ok || err != nil {
		t.Fatalf("timeout after the completion = %v, %v", ok, err)
	}
	got, _, _, err := s.InFlightStaging(t.Context(), g.Repo)
	if err != nil || !got.Pushes[0].CompletedAt.Equal(before.Pushes[0].CompletedAt) || !reflect.DeepEqual(got.Pushes[0].TimedOut, []string{"slow test"}) {
		t.Fatalf("stored timeout = %+v, %v; want the completion's time kept", got.Pushes, err)
	}
}

// A pod that read a push's run before another pod stored the push's lost work ends the staging with
// no verdict from that run. The ends that read no run still end it.
func TestEndStagingWaitsForAPushsStoredLostWork(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		verdict mergebot.StagingVerdict
		ends    bool
	}{
		{mergebot.StagingPassed, false},
		{mergebot.StagingLands, false},
		{mergebot.StagingLeaves, false},
		{mergebot.StagingSplits, false},
		{mergebot.StagingUnknown, false},
		{mergebot.StagingNotReady, true},
		{mergebot.StagingRetryUnproven, true},
		{mergebot.StagingCancelledThrice, true},
		{mergebot.StagingStalled, true},
	} {
		t.Run(string(tc.verdict), func(t *testing.T) {
			t.Parallel()
			s, p, g := pushStaging(t)
			if _, ok, err := s.ObserveCancels(t.Context(), g.Repo, g.ID, 1, 101, []string{"start"}, nil, mergebot.PushOutsideCancel); !ok || err != nil {
				t.Fatalf("lost work = %v, %v", ok, err)
			}
			var ok bool
			var err error
			left := []mergebot.StagingLeft{{Repo: g.Repo, Staging: g.ID, Number: 2, Head: "head-2", Reason: mergebot.LeftOwnFailure, Run: 101, Test: "//pkg:x_test"}}
			switch tc.verdict {
			case mergebot.StagingUnknown:
				left = nil
				ok, err = s.EndUnknownStaging(t.Context(), g.Repo, g.ID, 1, 101, "the unit failed for no named cause", true, mergebot.ModeStage, nil)
			case mergebot.StagingStalled:
				left = nil
				before, _, _, readErr := s.InFlightStaging(t.Context(), g.Repo)
				if readErr != nil {
					t.Fatal(readErr)
				}
				ok, err = s.EndStalledStaging(t.Context(), g.Repo, g.ID, before.Progress(), "stalled", mergebot.ModeStage, nil)
			default:
				ok, err = s.EndStaging(t.Context(), g.Repo, g.ID, 1, 101, tc.verdict, left, nil, mergebot.ModeStage)
			}
			var verdict *string
			var departures int
			if err := p.QueryRow(t.Context(), `select verdict,(select count(*) from merge_bot_staging_left where repo=$1 and staging=$2) from merge_bot_stagings where repo=$1 and id=$2`, g.Repo, g.ID).Scan(&verdict, &departures); err != nil {
				t.Fatal(err)
			}
			if ok != tc.ends || err != nil || (verdict != nil) != tc.ends || departures != map[bool]int{true: len(left)}[tc.ends] {
				t.Fatalf("end = %v, %v; verdict %v, %d departures; want it to end: %t", ok, err, verdict, departures, tc.ends)
			}
		})
	}
}

// A pod that read a push's run before another pod stored the push's lost work stores no end of
// that run.
func TestRecordStagingCompletionWaitsForAPushsStoredLostWork(t *testing.T) {
	t.Parallel()
	s, _, g := pushStaging(t)
	if _, ok, err := s.ObserveCancels(t.Context(), g.Repo, g.ID, 1, 101, []string{"start"}, nil, mergebot.PushOutsideCancel); !ok || err != nil {
		t.Fatalf("lost work = %v, %v", ok, err)
	}
	if ok, err := s.RecordStagingCompletion(t.Context(), g.Repo, g.ID, 1, 101); ok || err != nil {
		t.Fatalf("completion = %v, %v; want it refused", ok, err)
	}
	got, _, _, err := s.InFlightStaging(t.Context(), g.Repo)
	if err != nil || !got.Pushes[0].CompletedAt.IsZero() {
		t.Fatalf("stored push = %+v, %v; want no completion", got.Pushes, err)
	}
}

func TestEndStagingRefusesStaleStateAndRollsBackLeftFailure(t *testing.T) {
	t.Parallel()
	s, p, g := pushStaging(t)
	for _, x := range []struct {
		n int
		r int64
	}{{0, 0}, {1, 102}} {
		if ok, err := s.EndStaging(t.Context(), g.Repo, g.ID, x.n, x.r, mergebot.StagingPassed, nil, nil, mergebot.ModeLand); ok || err != nil {
			t.Fatalf("stale end = %v %v", ok, err)
		}
	}
	if _, err := p.Exec(t.Context(), `alter table merge_bot_staging_left add constraint planted_failure check (number <> 1)`); err != nil {
		t.Fatal(err)
	}
	left := []mergebot.StagingLeft{{Repo: g.Repo, Staging: g.ID, Number: 1, Head: "head-1", Reason: mergebot.LeftOwnFailure, Run: 101, Test: "//pkg:x_test"}}
	if ok, err := s.EndStaging(t.Context(), g.Repo, g.ID, 1, 101, mergebot.StagingLeaves, left, nil, mergebot.ModeLand); ok || err == nil {
		t.Fatalf("planted left insert failure = %v %v", ok, err)
	}
	state, _, ok, err := s.InFlightStaging(t.Context(), g.Repo)
	if err != nil || !ok || state.Verdict != "" {
		t.Fatalf("partial end persisted: %+v %v %v", state, ok, err)
	}
	if _, err := p.Exec(t.Context(), `alter table merge_bot_staging_left drop constraint planted_failure`); err != nil {
		t.Fatal(err)
	}
	if ok, err := s.EndStaging(t.Context(), g.Repo, g.ID, 1, 101, mergebot.StagingLeaves, left, nil, mergebot.ModeLand); !ok || err != nil {
		t.Fatalf("end control = %v %v", ok, err)
	}
	excluded, err := s.ExcludedHeads(t.Context(), g.Repo, g.Members)
	if err != nil || !reflect.DeepEqual(excluded[1], []string{"head-1"}) {
		t.Fatalf("exclusions = %v %v", excluded, err)
	}
	untold, err := s.UntoldLeft(t.Context(), g.Repo, 10)
	if err != nil || len(untold) != 1 {
		t.Fatalf("untold = %v %v", untold, err)
	}
}

func TestPassingLandingVerdictIsRecordedOnlyOnce(t *testing.T) {
	t.Parallel()
	s, p, g := pushStaging(t)
	if ok, err := s.EndStaging(t.Context(), g.Repo, g.ID, 1, 101, mergebot.StagingPassed, nil, nil, mergebot.ModeLand); !ok || err != nil {
		t.Fatalf("first verdict = %t %v", ok, err)
	}
	var before, after time.Time
	if err := p.QueryRow(t.Context(), `select tested_at from merge_bot_stagings where repo=$1 and id=$2`, g.Repo, g.ID).Scan(&before); err != nil {
		t.Fatal(err)
	}
	if ok, err := s.EndStaging(t.Context(), g.Repo, g.ID, 1, 101, mergebot.StagingPassed, nil, nil, mergebot.ModeLand); ok || err != nil {
		t.Fatalf("duplicate verdict = %t %v", ok, err)
	}
	if err := p.QueryRow(t.Context(), `select tested_at from merge_bot_stagings where repo=$1 and id=$2`, g.Repo, g.ID).Scan(&after); err != nil || !after.Equal(before) {
		t.Fatalf("tested time moved from %v to %v: %v", before, after, err)
	}
}

// The members of a staging that passed count GitHub's facts only at the head they land on, so the
// verdict wakes the readiness repair, which reads again those that are behind it.
func TestAPassingVerdictWakesTheReadinessRepair(t *testing.T) {
	t.Parallel()
	s, p, g := pushStaging(t)
	conn, err := p.Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer store.ReleaseAsNew(t.Context(), conn)
	if _, err := conn.Exec(t.Context(), "listen "+delivery.MergeWindowRefreshChannel); err != nil {
		t.Fatal(err)
	}
	if ok, err := s.EndStaging(t.Context(), g.Repo, g.ID, 1, 101, mergebot.StagingPassed, nil, nil, mergebot.ModeLand); !ok || err != nil {
		t.Fatalf("passing verdict = %t %v", ok, err)
	}
	if _, err := p.Exec(t.Context(), `select pg_notify($1, 'marker')`, delivery.MergeWindowRefreshChannel); err != nil {
		t.Fatal(err)
	}
	if got, err := conn.Conn().WaitForNotification(testwait.Context(t)); err != nil || got.Payload != "" {
		t.Fatalf("the verdict notified %+v, %v; want a wake of the readiness repair that names no repository", got, err)
	}
}

// A pass that ends in land keeps the staging in flight to land only when land started it. One
// that stage started, or that started before the start mode was recorded, ends with no landing.
func TestEndStagingKeepsAPassInFlightOnlyForAStagingLandStarted(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{mergebot.ModeLand, mergebot.ModeStage, ""} {
		s, _ := openStore(t)
		g := mergebot.Staging{Repo: "acme/widgets", ID: newID(t), Group: newID(t), BaseSHA: "base", Members: []mergebot.Member{{Number: 1, Head: "head-1"}}, StartedMode: mode}
		if ok, err := s.StartStaging(t.Context(), g, nil); !ok || err != nil {
			t.Fatalf("StartStaging = %v, %v", ok, err)
		}
		if ok, err := s.EndStaging(t.Context(), g.Repo, g.ID, 0, 0, mergebot.StagingPassed, nil, nil, mergebot.ModeLand); !ok || err != nil {
			t.Fatalf("passing verdict = %t %v", ok, err)
		}
		got, found, err := s.Staging(t.Context(), g.Repo, g.ID)
		if err != nil || !found || got.Verdict != mergebot.StagingPassed || got.EndedAt.IsZero() != (mode == mergebot.ModeLand) {
			t.Fatalf("a pass in land of a staging started under %q: %+v %t %v; want in flight only for land", mode, got, found, err)
		}
	}
}

// Land's tested-contents deduplication holds only against a staging land started and ended in land:
// a land staging that passed in drain landed nothing, so land starts the same members at the same
// base again. Stage still stands on that result, and land still stands on a land staging that
// ended in land on a result.
func TestLandStartsAgainWhatPassedInDrain(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		verdict mergebot.StagingVerdict
		ended   string
		mode    string
		starts  bool
	}{
		{"land after a pass in drain", mergebot.StagingPassed, mergebot.ModeDrain, mergebot.ModeLand, true},
		{"stage after a pass in drain", mergebot.StagingPassed, mergebot.ModeDrain, mergebot.ModeStage, false},
		{"land after a conflict in land", mergebot.StagingConflict, mergebot.ModeLand, mergebot.ModeLand, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			s, _ := openStore(t)
			members := []mergebot.Member{{Number: 1, Head: "head-1"}}
			first := mergebot.Staging{Repo: "acme/widgets", ID: newID(t), Group: newID(t), BaseSHA: "base", Members: members, StartedMode: mergebot.ModeLand}
			if ok, err := s.StartStaging(t.Context(), first, nil); !ok || err != nil {
				t.Fatalf("StartStaging = %v, %v", ok, err)
			}
			if ok, err := s.EndStaging(t.Context(), first.Repo, first.ID, 0, 0, row.verdict, nil, nil, row.ended); !ok || err != nil {
				t.Fatalf("EndStaging = %v, %v", ok, err)
			}
			if got, found, err := s.Staging(t.Context(), first.Repo, first.ID); err != nil || !found || got.EndedMode != row.ended {
				t.Fatalf("the ended staging reads ended in %q (found %t, %v), want %q", got.EndedMode, found, err, row.ended)
			}
			again := mergebot.Staging{Repo: first.Repo, ID: newID(t), Group: newID(t), BaseSHA: first.BaseSHA, Members: members, StartedMode: row.mode}
			if ok, err := s.StartStaging(t.Context(), again, nil); ok != row.starts || err != nil {
				t.Fatalf("StartStaging = %v, %v; want %v", ok, err, row.starts)
			}
		})
	}
}

// A passed land staging stays in flight (ended_at null) while its landing runs, and its queue
// entries count as the bot's only while it does, so an unclassified ending from a step that read
// the staging before its verdict must not end it. An unpassed staging is the control.
func TestUnclassifiedEndingLeavesAPassedLandingInFlight(t *testing.T) {
	t.Parallel()
	for _, ending := range []string{"unknown", "stalled"} {
		for _, passed := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s/passed=%t", ending, passed), func(t *testing.T) {
				t.Parallel()
				s, _, g := pushStaging(t)
				before, _, _, err := s.InFlightStaging(t.Context(), g.Repo)
				if err != nil {
					t.Fatal(err)
				}
				if passed {
					if ok, err := s.EndStaging(t.Context(), g.Repo, g.ID, 1, 101, mergebot.StagingPassed, nil, nil, mergebot.ModeLand); !ok || err != nil {
						t.Fatalf("passing verdict = %t %v", ok, err)
					}
				}
				var ended bool
				if ending == "unknown" {
					ended, err = s.EndUnknownStaging(t.Context(), g.Repo, g.ID, 1, 101, "late unknown ending", true, mergebot.ModeLand, nil)
				} else {
					ended, err = s.EndStalledStaging(t.Context(), g.Repo, g.ID, before.Progress(), "late stall", mergebot.ModeLand, nil)
				}
				if err != nil || ended == passed {
					t.Fatalf("%s ending of a staging with passed=%t = %t %v", ending, passed, ended, err)
				}
				got, _, active, err := s.InFlightStaging(t.Context(), g.Repo)
				if err != nil || active != passed || (passed && got.Verdict != mergebot.StagingPassed) {
					t.Fatalf("after the %s ending: in flight %t, verdict %q, %v", ending, active, got.Verdict, err)
				}
			})
		}
	}
}
func TestMarkPushSentKeepsTheFirstDatabaseTime(t *testing.T) {
	t.Parallel()
	s, _, g := pushStaging(t)
	a, _, _, _ := s.InFlightStaging(t.Context(), g.Repo)
	if ok, err := s.MarkPushSent(t.Context(), g.Repo, g.ID, 1); ok || err != nil {
		t.Fatal(ok, err)
	}
	b, _, _, err := s.InFlightStaging(t.Context(), g.Repo)
	if err != nil || !a.Pushes[0].SentAt.Equal(b.Pushes[0].SentAt) {
		t.Fatalf("sent timestamp changed %v %v", a, b)
	}
}
func TestStagingRefsKeepUsesDatabaseTime(t *testing.T) {
	t.Parallel()
	s, p, g := pushStaging(t)
	if ok, err := s.EndStaging(t.Context(), g.Repo, g.ID, 1, 101, mergebot.StagingPassed, nil, nil, mergebot.ModeLand); !ok || err != nil {
		t.Fatal(ok, err)
	}
	rows, err := s.StagingRefsToDelete(t.Context(), g.Repo, time.Hour)
	if err != nil || len(rows) != 0 {
		t.Fatal(rows, err)
	}
	if _, err := p.Exec(t.Context(), `update merge_bot_stagings set ended_at = now()-interval '2 hours' where id=$1`, g.ID); err != nil {
		t.Fatal(err)
	}
	rows, err = s.StagingRefsToDelete(t.Context(), g.Repo, time.Hour)
	if err != nil || len(rows) != 1 {
		t.Fatal(rows, err)
	}
	if err := s.RecordStagingRefsDeleted(t.Context(), g.Repo, g.ID); err != nil {
		t.Fatal(err)
	}
	rows, err = s.StagingRefsToDelete(t.Context(), g.Repo, time.Hour)
	if err != nil || len(rows) != 0 {
		t.Fatal(rows, err)
	}
}

func TestGroupRoundTripKeepsTheLowerLayer(t *testing.T) {
	t.Parallel()
	s, p := openStore(t)
	g := group(t, p, "acme/widgets", day)
	g.Members[1].Lower = g.Members[0].Number
	record(t, s, g)
	got, ok, err := s.LastGroup(t.Context(), g.Repo)
	if err != nil || !ok || got.Members[1].Lower != 7 {
		t.Fatalf("lower layer lost: %+v %v %v", got, ok, err)
	}
}

func TestStagingReadByKeyKeepsTheAdvancedRow(t *testing.T) {
	t.Parallel()
	s, _, first := stagingFixture(t)
	active, found, err := s.Staging(t.Context(), first.Repo, first.ID)
	if err != nil || !found || active.ID != first.ID || !active.EndedAt.IsZero() {
		t.Fatalf("keyed active read = %+v %v %v", active, found, err)
	}
	if ok, err := s.EndStaging(t.Context(), first.Repo, first.ID, 0, 0, mergebot.StagingBuildChanged, nil, nil, mergebot.ModeStage); err != nil || !ok {
		t.Fatal(ok, err)
	}
	second := first
	second.ID = newID(t)
	if ok, err := s.StartStaging(t.Context(), second, nil); err != nil || !ok {
		t.Fatal(ok, err)
	}
	if ok, err := s.EndStaging(t.Context(), second.Repo, second.ID, 0, 0, mergebot.StagingBuildChanged, nil, nil, mergebot.ModeStage); err != nil || !ok {
		t.Fatal(ok, err)
	}
	ended, found, err := s.Staging(t.Context(), first.Repo, first.ID)
	if err != nil || !found || ended.ID != first.ID || ended.EndedAt.IsZero() {
		t.Fatalf("keyed ending read returned another staging: %+v %v %v", ended, found, err)
	}
	if got, found, err := s.Staging(t.Context(), first.Repo, newID(t)); err != nil || found {
		t.Fatalf("missing staging read = %+v %v %v", got, found, err)
	}
	if got, found, err := s.Staging(t.Context(), "other/repository", first.ID); err != nil || found {
		t.Fatalf("foreign repository read = %+v %v %v", got, found, err)
	}
}

func TestStagingRefCleanupUsesItsPendingHistoryIndex(t *testing.T) {
	t.Parallel()
	_, p := openStore(t)
	const repo = "acme/widgets"
	tag, err := p.Exec(t.Context(), `insert into merge_bot_stagings(repo,id,group_id,base_sha,members,commits,ended_at,verdict)
 select $1,gen_random_uuid(),gen_random_uuid(),'base','[]','[]',now()-interval '7 hours','build_changed' from generate_series(1,80)`, repo)
	if err != nil || tag.RowsAffected() != 80 {
		t.Fatalf("cleanup history population = %d %v", tag.RowsAffected(), err)
	}
	tx, err := p.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(t.Context()) }()
	if _, err := tx.Exec(t.Context(), `set local enable_seqscan=off`); err != nil {
		t.Fatal(err)
	}
	var plan string
	if err := tx.QueryRow(t.Context(), `explain (format json) select s.id from merge_bot_stagings s
 where s.repo=$1 and s.ended_at < now()-$2::bigint*interval '1 microsecond' and s.refs_deleted_at is null
 order by s.ended_at,s.id limit 20`, repo, time.Hour.Microseconds()).Scan(&plan); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(plan, "merge_bot_stagings_refs_pending") || strings.Contains(plan, `"Node Type": "Sort"`) {
		t.Fatalf("ref cleanup still sorts staging history instead of using its pending index: %s", plan)
	}
}

// A departure that the landing records, of a member that leaves after its staging passed, keeps
// the log line it carries, as a staging's departure does, and UntoldLeft reads it back for R8's
// comment. One with no log line keeps the column's empty default. PostgreSQL's text holds no NUL,
// so a NUL in a log line is kept as U+FFFD, and the departure is still written.
func TestRecordLandingDepartureKeepsItsLogLine(t *testing.T) {
	t.Parallel()
	s, _, g := stagingFixture(t)
	const line = "pkg/x.go:3:2: undefined: y"
	if err := s.RecordLandingDepartures(t.Context(), []mergebot.StagingLeft{
		{Repo: g.Repo, Staging: g.ID, Number: 1, Head: "head-1", Reason: mergebot.LeftOwnFailure, Run: 401, Test: "//pkg:x_test", Log: line},
		{Repo: g.Repo, Staging: g.ID, Number: 2, Head: "head-2", Reason: mergebot.LeftConflict, Test: "pkg/y.go"},
		{Repo: g.Repo, Staging: g.ID, Number: 3, Head: "head-3", Reason: mergebot.LeftOwnFailure, Run: 401, Test: "//pkg:z_test", Log: "FAIL\x00 here"},
	}); err != nil {
		t.Fatalf("record the departures, #3's with a NUL in its log line: %v", err)
	}
	untold, err := s.UntoldLeft(t.Context(), g.Repo, 10)
	if err != nil || len(untold) != 3 {
		t.Fatalf("untold = %+v %v; want the three departures", untold, err)
	}
	logs := map[int]string{}
	for _, l := range untold {
		logs[l.Number] = l.Log
	}
	if logs[1] != line || logs[2] != "" || logs[3] != "FAIL\uFFFD here" {
		t.Fatalf("departure log lines %v; want #1's %q, none for #2, and #3's with U+FFFD for the NUL", logs, line)
	}
}
