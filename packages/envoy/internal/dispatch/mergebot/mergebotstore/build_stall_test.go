package mergebotstore_test

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

// sentBuildStaging is a staging tested on the build service whose first push is sent.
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
// start that committed first, and a start that waits is written after the end. A Job that is only
// intended, and a Job of an ended staging (a main build's), wait for nothing.
//
//nolint:paralleltest // it asks pg_stat_activity for the backend that waits, which a parallel test's waits would blur.
func TestABuildJobStartWaitsForTheStagingRowAStalledEndHolds(t *testing.T) {
	for _, tc := range []struct {
		name  string
		kind  string
		ended bool
		waits bool
	}{
		{"an admission of a staging in flight", mergebot.BuildJobAdmitted, false, true},
		{"a pod of a staging in flight", mergebot.BuildPodSeen, false, true},
		{"an intent of a staging in flight", mergebot.BuildJobIntent, false, false},
		{"an admission of an ended staging's main build", mergebot.BuildJobAdmitted, true, false},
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
				done <- s.AppendBuildEvent(ctx, mergebot.BuildEvent{Repo: g.Repo, Staging: g.ID, Push: 1, Kind: tc.kind, Job: "plan"})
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
