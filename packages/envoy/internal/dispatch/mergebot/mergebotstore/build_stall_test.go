package mergebotstore_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
	"github.com/sjawhar/envoy/internal/testwait"
)

func sentBuildStaging(t *testing.T) (*mergebotstore.Store, *store.Pool, mergebot.Staging) {
	t.Helper()
	s, p := openStore(t)
	g := mergebot.Staging{Repo: "acme/widgets", ID: newID(t), Group: newID(t), BaseSHA: "base", Tester: mergebot.TesterBuild,
		Members: []mergebot.Member{{Number: 1, Head: "head-1"}}, StartedMode: mergebot.ModeLand}
	if ok, err := s.StartStaging(t.Context(), g, nil); !ok || err != nil {
		t.Fatalf("StartStaging = %v, %v", ok, err)
	}
	if ok, err := s.RecordStagingBuild(t.Context(), g.Repo, g.ID, "sha", "tree", []string{"sha"}); !ok || err != nil {
		t.Fatalf("RecordStagingBuild = %v, %v", ok, err)
	}
	ref := mergebot.StagingRefPrefix(mergebot.TesterBuild) + g.ID.String() + "/1"
	if ok, err := s.IntendPush(t.Context(), g.Repo, g.ID, 0, 0, mergebot.StagingPush{N: 1, Ref: ref, Reason: mergebot.PushFirst}); !ok || err != nil {
		t.Fatalf("IntendPush = %v, %v", ok, err)
	}
	if ok, err := s.MarkPushSent(t.Context(), g.Repo, g.ID, 1); !ok || err != nil {
		t.Fatalf("MarkPushSent = %v, %v", ok, err)
	}
	return s, p, g
}

func inFlight(t *testing.T, s *mergebotstore.Store, repo string) mergebot.Staging {
	t.Helper()
	got, _, ok, err := s.InFlightStaging(t.Context(), repo)
	if err != nil || !ok {
		t.Fatalf("InFlightStaging = %v, %v", ok, err)
	}
	return got
}

const buildStallReason = "no bot read the staging's build within 30 minutes"

// A bot judges a build stalled from a read of the staging, and another bot can record a start of
// the build's Job between that read and the end. The end refuses a push whose journal holds an
// admission, a worker copy of a Job or a pod when its transaction runs; a Job that is only
// intended or created has not started, and the end goes on.
func TestAStalledEndRefusesABuildWhoseJobStartedAfterItsRead(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		kind    string
		refuses bool
	}{
		{mergebot.BuildJobIntent, false},
		{mergebot.BuildJobCreated, false},
		{mergebot.BuildJobAdmitted, true},
		{mergebot.BuildJobWorker, true},
		{mergebot.BuildPodSeen, true},
		{mergebot.BuildPodEnd, true},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			t.Parallel()
			s, _, g := sentBuildStaging(t)
			judged := inFlight(t, s, g.Repo)
			if err := s.AppendBuildEvent(t.Context(), mergebot.BuildEvent{Repo: g.Repo, Staging: g.ID, Push: 1, Kind: tc.kind, Job: "plan"}); err != nil {
				t.Fatal(err)
			}
			ended, err := s.EndStalledStaging(t.Context(), g.Repo, g.ID, judged.Progress(), buildStallReason, mergebot.ModeLand, nil)
			if err != nil || ended == tc.refuses {
				t.Fatalf("EndStalledStaging after a %s written past its read = %v, %v; want ended %t", tc.kind, ended, err, !tc.refuses)
			}
			if tc.refuses {
				if got := inFlight(t, s, g.Repo); got.Verdict != "" {
					t.Fatalf("the refused end wrote verdict %q", got.Verdict)
				}
			}
		})
	}
}

// RecordBuildRead stamps a sent push with the database time of a good read, the store gives the
// stamp with the push, and a stamp that another bot writes after a stalled end's read refuses the
// end: some bot read the build within the 30 minutes.
func TestAStalledEndRefusesABuildReadAfterItsRead(t *testing.T) {
	t.Parallel()
	t.Run("a push not sent, and a push that does not exist", func(t *testing.T) {
		t.Parallel()
		s, _, g := builtStaging(t)
		if ok, err := s.IntendPush(t.Context(), g.Repo, g.ID, 0, 0, mergebot.StagingPush{N: 1, Ref: "automation/merge-bot/" + g.ID.String() + "/1", Reason: mergebot.PushFirst}); !ok || err != nil {
			t.Fatalf("IntendPush = %v, %v", ok, err)
		}
		for _, n := range []int{1, 2} {
			if err := s.RecordBuildRead(t.Context(), g.Repo, g.ID, n); err != nil {
				t.Fatal(err)
			}
		}
		if pushes := inFlight(t, s, g.Repo).Pushes; len(pushes) != 1 || !pushes[0].BuildReadAt.IsZero() {
			t.Fatalf("a read of a push not sent stamped %+v", pushes)
		}
	})
	for _, tc := range []struct {
		name  string
		after bool
	}{{"read before the judgement", false}, {"read after the judgement", true}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s, _, g := sentBuildStaging(t)
			if !tc.after {
				if err := s.RecordBuildRead(t.Context(), g.Repo, g.ID, 1); err != nil {
					t.Fatal(err)
				}
			}
			judged := inFlight(t, s, g.Repo)
			if read := judged.Pushes[0].BuildReadAt; read.IsZero() == !tc.after || !tc.after && read.Before(judged.Pushes[0].SentAt) {
				t.Fatalf("the staging's push gives read time %v, sent %v", read, judged.Pushes[0].SentAt)
			}
			if tc.after {
				if err := s.RecordBuildRead(t.Context(), g.Repo, g.ID, 1); err != nil {
					t.Fatal(err)
				}
			}
			ended, err := s.EndStalledStaging(t.Context(), g.Repo, g.ID, judged.Progress(), buildStallReason, mergebot.ModeLand, nil)
			if err != nil || ended == tc.after {
				t.Fatalf("EndStalledStaging = %v, %v; want ended %t", ended, err, !tc.after)
			}
		})
	}
}

// A start of a Job of a staging in flight waits for the staging's row while a stalled end holds
// it, so the end's check of the journal and the start's write have one order: the end refuses a
// start that committed first, and a start that waits is written after the end. A Job's intent
// and its create, and a result, of a staging in flight wait the same way for an end at the test
// limit, which reads the journal in the transaction that holds the row; a result through
// RecordBuildResult waits too, under the lock of the staging's start. A Job or a result of an
// ended staging (a main build's) waits for nothing.
//
//nolint:paralleltest // it asks pg_stat_activity for the backend that waits, which a parallel test's waits would blur.
func TestABuildJobStartWaitsForTheStagingRowAStalledEndHolds(t *testing.T) {
	for _, tc := range []struct {
		name   string
		kind   string
		ended  bool
		waits  bool
		record bool
	}{
		{"an admission of a staging in flight", mergebot.BuildJobAdmitted, false, true, false},
		{"a pod of a staging in flight", mergebot.BuildPodSeen, false, true, false},
		{"an intent of a staging in flight", mergebot.BuildJobIntent, false, true, false},
		{"a create of a staging in flight", mergebot.BuildJobCreated, false, true, false},
		{"an admission of an ended staging's main build", mergebot.BuildJobAdmitted, true, false, false},
		{"a result of a staging in flight", mergebot.BuildResult, false, true, false},
		{"a result of an ended staging's main build", mergebot.BuildResult, true, false, false},
		{"a result of a staging in flight through RecordBuildResult", mergebot.BuildResult, false, true, true},
		{"a result of an ended staging's main build through RecordBuildResult", mergebot.BuildResult, true, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, p, g := sentBuildStaging(t)
			ctx := t.Context()
			if tc.ended {
				judged := inFlight(t, s, g.Repo)
				if ok, err := s.EndStalledStaging(ctx, g.Repo, g.ID, judged.Progress(), buildStallReason, mergebot.ModeLand, nil); err != nil || !ok {
					t.Fatal(ok, err)
				}
			}
			holder, err := p.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = holder.Rollback(context.WithoutCancel(ctx)) }()
			if _, err := holder.Exec(ctx, `select 1 from merge_bot_stagings where repo=$1 and id=$2 for update`, g.Repo, g.ID); err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() {
				e := mergebot.BuildEvent{Repo: g.Repo, Staging: g.ID, Push: 1, Kind: tc.kind, Job: "plan"}
				if !tc.record {
					done <- s.AppendBuildEvent(ctx, e)
					return
				}
				e.Result = "passed"
				recorded, err := s.RecordBuildResult(ctx, e)
				if err == nil && !recorded {
					err = errors.New("RecordBuildResult recorded no result")
				}
				done <- err
			}()
			var appended bool
			var appendErr error
			testwait.Eventually(t, "the append's end or its wait for the staging row", func() bool {
				select {
				case appendErr = <-done:
					appended = true
					return true
				default:
				}
				var waiting bool
				if err := p.QueryRow(ctx, `select exists(select from pg_stat_activity where datname=current_database()
					and wait_event_type='Lock' and query ilike '%merge_bot_stagings%')`).Scan(&waiting); err != nil {
					t.Fatal(err)
				}
				return waiting
			})
			if appended == tc.waits {
				t.Fatalf("while the staging row was held, the append returned %t (%v); want a wait %t", appended, appendErr, tc.waits)
			}
			if err := holder.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			if !appended {
				appendErr = <-done
			}
			if appendErr != nil {
				t.Fatalf("the append gave %v once the staging row was free", appendErr)
			}
		})
	}
}

// A loss at the test limit (ObserveUnendedTest) holds the staging's row and takes no advisory
// lock, so it never waits for the lock of a staging's start that another transaction holds.
// RecordBuildResult takes that lock before the row, so a loss that took the lock after the row
// could deadlock with it. The control, RecordBuildResult, waits for the same hold.
//
//nolint:paralleltest // it asks pg_stat_activity for the backend that waits, which a parallel test's waits would blur.
func TestALossAtTheTestLimitTakesNoLockOfAStagingStart(t *testing.T) {
	for _, tc := range []struct {
		name  string
		waits bool
		call  func(context.Context, *mergebotstore.Store, mergebot.Staging) error
	}{
		{"ObserveUnendedTest", false, func(ctx context.Context, s *mergebotstore.Store, g mergebot.Staging) error {
			lost, err := s.ObserveUnendedTest(ctx, g.Repo, g.ID, 1, 0, mergebot.BuildServiceWork, mergebot.PushRunsAgain, nil)
			if err == nil && !lost {
				err = errors.New("ObserveUnendedTest stored no lost work")
			}
			return err
		}},
		{"control: RecordBuildResult", true, func(ctx context.Context, s *mergebotstore.Store, g mergebot.Staging) error {
			recorded, err := s.RecordBuildResult(ctx, mergebot.BuildEvent{Repo: g.Repo, Staging: g.ID, Push: 1, Kind: mergebot.BuildResult, Job: "plan", Result: "passed"})
			if err == nil && !recorded {
				err = errors.New("RecordBuildResult recorded no result")
			}
			return err
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, p, g := sentBuildStaging(t)
			ctx := t.Context()
			holder, err := p.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = holder.Rollback(context.WithoutCancel(ctx)) }()
			if _, err := advisorystore.LockMergeBotStagingStart(g.Repo).Exec(ctx, holder); err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() { done <- tc.call(ctx, s, g) }()
			var returned bool
			var callErr error
			testwait.Eventually(t, "the call's end or its wait for a lock", func() bool {
				select {
				case callErr = <-done:
					returned = true
					return true
				default:
				}
				var waiting bool
				if err := p.QueryRow(ctx, `select exists(select from pg_stat_activity where datname=current_database()
					and wait_event_type='Lock')`).Scan(&waiting); err != nil {
					t.Fatal(err)
				}
				return waiting
			})
			if returned == tc.waits {
				t.Fatalf("while another transaction held the lock of %s's staging start, the call returned %t (%v); want a wait %t", g.Repo, returned, callErr, tc.waits)
			}
			if err := holder.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			if !returned {
				callErr = <-done
			}
			if callErr != nil {
				t.Fatalf("the call gave %v", callErr)
			}
		})
	}
}

type stalledEnd struct {
	ended bool
	err   error
}

func endStalled(ctx context.Context, s *mergebotstore.Store, g, judged mergebot.Staging) <-chan stalledEnd {
	ends := make(chan stalledEnd, 1)
	go func() {
		ended, err := s.EndStalledStaging(ctx, g.Repo, g.ID, judged.Progress(), buildStallReason, mergebot.ModeLand, nil)
		ends <- stalledEnd{ended, err}
	}()
	return ends
}

func returnsOrWaits[T any](t *testing.T, p *store.Pool, done <-chan T, statement string) (T, bool) {
	t.Helper()
	var got T
	var returned bool
	testwait.Eventually(t, "a return or a wait for a lock in "+statement, func() bool {
		select {
		case got = <-done:
			returned = true
			return true
		default:
		}
		var waiting bool
		if err := p.QueryRow(t.Context(), `select exists(select from pg_stat_activity where datname=current_database()
			and wait_event_type='Lock' and query ilike $1)`, statement+"%").Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		return waiting
	})
	return got, returned
}

// A good read's stamp of a staging in flight waits for the staging's row while a stalled end holds
// it, so the end's check of the stamp and the stamp's write have one order: the end refuses a stamp
// that committed first, and a stamp that waited for an end that ended the staging stamps nothing.
// Where the end moves on without an end, the stamp that waited for it stamps the push.
//
//nolint:paralleltest // it asks pg_stat_activity for the backend that waits, which a parallel test's waits would blur.
func TestABuildReadStampWaitsForTheStagingRowAStalledEndHolds(t *testing.T) {
	for _, tc := range []struct {
		name string
		ends bool
	}{{"an end that ends the staging", true}, {"an end that refuses", false}} {
		t.Run(tc.name, func(t *testing.T) {
			s, p, g := sentBuildStaging(t)
			ctx := t.Context()
			holder, err := p.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = holder.Rollback(context.WithoutCancel(ctx)) }()
			if _, err := holder.Exec(ctx, `select ended_at from merge_bot_stagings where repo=$1 and id=$2 for update`, g.Repo, g.ID); err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() { done <- s.RecordBuildRead(ctx, g.Repo, g.ID, 1) }()
			if err, returned := returnsOrWaits(t, p, done, "select from merge_bot_stagings"); returned {
				t.Fatalf("while a stalled end held the staging row, the stamp returned (%v); want a wait", err)
			}
			if tc.ends {
				if _, err := holder.Exec(ctx, `update merge_bot_stagings set verdict=$3,unknown_reason=$4,ended_at=now() where repo=$1 and id=$2`,
					g.Repo, g.ID, mergebot.StagingStalled, buildStallReason); err != nil {
					t.Fatal(err)
				}
			}
			if err := holder.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			if err := <-done; err != nil {
				t.Fatalf("the stamp gave %v once the staging row was free", err)
			}
			var read *time.Time
			if err := p.QueryRow(ctx, `select build_read_at from merge_bot_staging_pushes where repo=$1 and staging=$2 and n=1`, g.Repo, g.ID).Scan(&read); err != nil {
				t.Fatal(err)
			}
			if (read != nil) == tc.ends {
				t.Fatalf("after the end the push's stamp is %v; want a stamp %t", read, !tc.ends)
			}
		})
	}
}

// A start of a Job of a staging in flight holds the staging's row until its write commits, so a
// stalled end that comes between the start's wait for the row and its write waits for the write,
// and then refuses. A Job's intent holds the row the same way, so the end waits for its write too,
// but an intent is no start: the end then ends the staging.
//
//nolint:paralleltest // it asks pg_stat_activity for the backend that waits, which a parallel test's waits would blur.
func TestAJobStartHoldsTheStagingRowUntilItsWriteCommits(t *testing.T) {
	for _, tc := range []struct {
		kind           string
		holds, refuses bool
	}{{mergebot.BuildJobAdmitted, true, true}, {mergebot.BuildJobIntent, true, false}} {
		t.Run(tc.kind, func(t *testing.T) {
			s, p, g := sentBuildStaging(t)
			ctx := t.Context()
			judged := inFlight(t, s, g.Repo)
			journal, err := p.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = journal.Rollback(context.WithoutCancel(ctx)) }()
			if _, err := journal.Exec(ctx, `lock table merge_bot_build_journal in share mode`); err != nil {
				t.Fatal(err)
			}
			appended := make(chan error, 1)
			go func() {
				appended <- s.AppendBuildEvent(ctx, mergebot.BuildEvent{Repo: g.Repo, Staging: g.ID, Push: 1, Kind: tc.kind, Job: "plan"})
			}()
			if err, returned := returnsOrWaits(t, p, appended, "insert into merge_bot_build_journal"); returned {
				t.Fatalf("while the journal was locked, the %s's write returned (%v); want a wait", tc.kind, err)
			}
			ends := endStalled(ctx, s, g, judged)
			got, returned := returnsOrWaits(t, p, ends, "select ended_at from merge_bot_stagings")
			if returned == tc.holds {
				t.Fatalf("while the %s's write waited, the stalled end returned %t (%+v); want a wait %t", tc.kind, returned, got, tc.holds)
			}
			if err := journal.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			if err := <-appended; err != nil {
				t.Fatalf("the %s's write gave %v once the journal was free", tc.kind, err)
			}
			if !returned {
				got = <-ends
			}
			if got.err != nil || got.ended == tc.refuses {
				t.Fatalf("the stalled end gave %+v after the %s's write; want ended %t", got, tc.kind, !tc.refuses)
			}
		})
	}
}

// A good read's stamp holds the staging's row until its write commits, so a stalled end that comes
// between the stamp's wait for the row and its write waits for the write, and then refuses.
//
//nolint:paralleltest // it asks pg_stat_activity for the backend that waits, which a parallel test's waits would blur.
func TestAStalledEndWaitsForAStampThatHoldsTheStagingRow(t *testing.T) {
	s, p, g := sentBuildStaging(t)
	ctx := t.Context()
	judged := inFlight(t, s, g.Repo)
	pushes, err := p.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = pushes.Rollback(context.WithoutCancel(ctx)) }()
	if _, err := pushes.Exec(ctx, `lock table merge_bot_staging_pushes in share mode`); err != nil {
		t.Fatal(err)
	}
	stamped := make(chan error, 1)
	go func() { stamped <- s.RecordBuildRead(ctx, g.Repo, g.ID, 1) }()
	if err, returned := returnsOrWaits(t, p, stamped, "update merge_bot_staging_pushes"); returned {
		t.Fatalf("while the pushes were locked, the stamp's write returned (%v); want a wait", err)
	}
	ends := endStalled(ctx, s, g, judged)
	if got, returned := returnsOrWaits(t, p, ends, "select ended_at from merge_bot_stagings"); returned {
		t.Fatalf("while the stamp's write waited, the stalled end returned %+v; want a wait", got)
	}
	if err := pushes.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-stamped; err != nil {
		t.Fatalf("the stamp gave %v once the pushes were free", err)
	}
	if got := <-ends; got.err != nil || got.ended {
		t.Fatalf("the stalled end gave %+v after the stamp's write; want a refusal", got)
	}
}

// A push is stamped at most once a minute, also where two bots' passes read the same stamp: a stamp
// within a minute of the push's last one keeps it, and a later one renews it.
func TestABuildReadStampKeepsTheLastStampForAMinute(t *testing.T) {
	t.Parallel()
	s, p, g := sentBuildStaging(t)
	stamp := func() time.Time {
		t.Helper()
		if err := s.RecordBuildRead(t.Context(), g.Repo, g.ID, 1); err != nil {
			t.Fatal(err)
		}
		var read *time.Time
		if err := p.QueryRow(t.Context(), `select build_read_at from merge_bot_staging_pushes where repo=$1 and staging=$2 and n=1`, g.Repo, g.ID).Scan(&read); err != nil || read == nil {
			t.Fatalf("the push's stamp is %v, %v; want one", read, err)
		}
		return *read
	}
	first := stamp()
	if second := stamp(); !second.Equal(first) {
		t.Fatalf("a second stamp at once moved the stamp from %v to %v; want it kept", first, second)
	}
	if _, err := p.Exec(t.Context(), `update merge_bot_staging_pushes set build_read_at=build_read_at-interval '61 seconds' where repo=$1 and staging=$2 and n=1`, g.Repo, g.ID); err != nil {
		t.Fatal(err)
	}
	if renewed := stamp(); !renewed.After(first) {
		t.Fatalf("a stamp 61 seconds after the last one gave %v; want one after %v", renewed, first)
	}
}
