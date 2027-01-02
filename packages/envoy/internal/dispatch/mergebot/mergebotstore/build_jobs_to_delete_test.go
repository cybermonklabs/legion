package mergebotstore_test

import (
	"context"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type jobsToDelete interface {
	BuildJobsToDelete(ctx context.Context, repo string) ([]mergebot.BuildEvent, error)
}

// TestBuildJobsToDeleteListsTheJobsThatEndedRunsLeft: the store lists, for the bots to delete, each
// Job that Dispatch created, or whose UID it bound after a refused or unanswered create, in a run
// that ended with no pass or failure: a push that a newer push replaced, a push whose lost work is
// stored, a push of a staging that ended stalled or that has its verdict with no pass. It lists the
// intent of a create that got no answer, whose Job only the manager can name, until the journal
// binds a UID to it or refuses it. It lists no Job of the newest push of a staging in flight, of a
// run that passed or failed, or of a landed staging's main build, whose push comes after the
// staging's last, and no Job whose delete or refused delete the journal holds.
func TestBuildJobsToDeleteListsTheJobsThatEndedRunsLeft(t *testing.T) {
	t.Parallel()
	type fixture func(*testing.T) (*mergebotstore.Store, *store.Pool, mergebot.Staging, int)
	sent := func(end func(*testing.T, *mergebotstore.Store, mergebot.Staging)) fixture {
		return func(t *testing.T) (*mergebotstore.Store, *store.Pool, mergebot.Staging, int) {
			t.Helper()
			s, p, g := sentBuildStaging(t)
			end(t, s, g)
			return s, p, g, 1
		}
	}
	replaced := sent(func(t *testing.T, s *mergebotstore.Store, g mergebot.Staging) {
		t.Helper()
		ref := mergebot.StagingRefPrefix(mergebot.TesterBuild) + g.ID.String() + "/2"
		if ok, err := s.IntendPush(t.Context(), g.Repo, g.ID, 1, 0, mergebot.StagingPush{N: 2, Ref: ref, Reason: mergebot.PushRunsAgain}); !ok || err != nil {
			t.Fatalf("IntendPush = %v, %v", ok, err)
		}
	})
	passes := sent(func(t *testing.T, s *mergebotstore.Store, g mergebot.Staging) {
		t.Helper()
		if ok, err := s.EndStaging(t.Context(), g.Repo, g.ID, 1, 0, mergebot.StagingPassed, nil, nil, mergebot.ModeLand); !ok || err != nil {
			t.Fatalf("EndStaging = %v, %v", ok, err)
		}
	})
	landed := func(main bool) fixture {
		return func(t *testing.T) (*mergebotstore.Store, *store.Pool, mergebot.Staging, int) {
			t.Helper()
			s, p := openStore(t)
			g := confirmedBuildLanding(t, s, "acme/landed")
			run, found, err := s.NextMainBuild(t.Context(), g.Repo)
			if err != nil || !found {
				t.Fatalf("NextMainBuild = %+v, %t, %v; want the landed staging's main build", run, found, err)
			}
			if ok, err := s.FinishLanding(t.Context(), g.Repo, g.ID); !ok || err != nil {
				t.Fatalf("FinishLanding = %t, %v", ok, err)
			}
			if main {
				return s, p, g, run.Push
			}
			appendAged(t, p, mergebot.BuildEvent{Repo: g.Repo, Staging: g.ID, Push: run.Push - 1, Kind: mergebot.BuildResult, Result: "passed"}, "1 hour")
			return s, p, g, run.Push - 1
		}
	}
	intent := mergebot.BuildEvent{Kind: mergebot.BuildJobIntent, Job: "part-1", Role: mergebot.BuildRolePart, Part: 1, Token: "part-token"}
	created := mergebot.BuildEvent{Kind: mergebot.BuildJobCreated, Job: "part-1", Name: "part-1-x0001", UID: "uid-1"}
	unknown := mergebot.BuildEvent{Kind: mergebot.BuildJobUnknown, Job: "part-1", Reason: "the create got no answer"}
	bound := mergebot.BuildEvent{Kind: mergebot.BuildJobLost, Job: "part-1", Name: "part-1-x0001", UID: "uid-1", Reason: "the journal refused the record of the Job's create"}
	result := func(outcome string) mergebot.BuildEvent {
		return mergebot.BuildEvent{Kind: mergebot.BuildResult, Result: outcome}
	}
	for _, tc := range []struct {
		name   string
		start  fixture
		events []mergebot.BuildEvent
		want   []string
	}{
		{name: "the newest push of a staging in flight", start: sent(func(*testing.T, *mergebotstore.Store, mergebot.Staging) {}),
			events: []mergebot.BuildEvent{intent, created}},
		{name: "a push that a newer push replaced", start: replaced, events: []mergebot.BuildEvent{intent, created}, want: []string{mergebot.BuildJobCreated}},
		{name: "a push whose run was lost at its test limit", start: sent(func(t *testing.T, s *mergebotstore.Store, g mergebot.Staging) {
			t.Helper()
			build := &mergebot.UnendedBuild{Result: mergebot.BuildEvent{Kind: mergebot.BuildResult, Result: "none", Reason: "the build had no result within its test limit"}}
			if lost, err := s.ObserveUnendedTest(t.Context(), g.Repo, g.ID, 1, 0, mergebot.BuildServiceWork, mergebot.PushRunsAgain, build); !lost || err != nil {
				t.Fatalf("ObserveUnendedTest = %v, %v", lost, err)
			}
		}), events: []mergebot.BuildEvent{intent, created}, want: []string{mergebot.BuildJobCreated}},
		{name: "a push of a staging whose stalled end ended it", start: sent(func(t *testing.T, s *mergebotstore.Store, g mergebot.Staging) {
			t.Helper()
			judged := inFlight(t, s, g.Repo)
			if ok, err := s.EndStalledStaging(t.Context(), g.Repo, g.ID, judged.Progress(), buildStallReason, mergebot.ModeLand, nil); !ok || err != nil {
				t.Fatalf("EndStalledStaging = %v, %v", ok, err)
			}
		}), events: []mergebot.BuildEvent{intent, created}, want: []string{mergebot.BuildJobCreated}},
		{name: "the last push of a staging that lands with no pass in its journal", start: passes, events: []mergebot.BuildEvent{intent, created},
			want: []string{mergebot.BuildJobCreated}},
		{name: "the last push of a staging that lands, whose run passed", start: passes, events: []mergebot.BuildEvent{intent, created, result("passed")}},
		{name: "a replaced push whose run failed", start: replaced, events: []mergebot.BuildEvent{intent, created, result("failed")}},
		{name: "a replaced push whose run had no result", start: replaced, events: []mergebot.BuildEvent{intent, created, result("none")},
			want: []string{mergebot.BuildJobCreated}},
		{name: "the last push of a staging that landed, whose run passed", start: landed(false), events: []mergebot.BuildEvent{intent, created}},
		{name: "the main build of a staging that landed", start: landed(true), events: []mergebot.BuildEvent{intent, created}},
		{name: "a replaced push whose Job's delete the journal holds", start: replaced, events: []mergebot.BuildEvent{intent, created,
			{Kind: mergebot.BuildJobDeleted, Job: "part-1", Name: "part-1-x0001", UID: "uid-1"}}},
		{name: "a replaced push whose Job's refused delete the journal holds", start: replaced, events: []mergebot.BuildEvent{intent, created,
			{Kind: mergebot.BuildRefusal, Job: "part-1", Name: "part-1-x0001", UID: "uid-2", Reason: "the Job's UID uid-2 is not the UID uid-1 of Dispatch's create"}}},
		{name: "a replaced push whose Job was lost with no name", start: replaced, events: []mergebot.BuildEvent{intent, created,
			{Kind: mergebot.BuildJobLost, Job: "part-1", Reason: "the manager holds no Job with its run token"}}, want: []string{mergebot.BuildJobCreated}},
		{name: "a replaced push whose Job's create record the journal refused", start: replaced, events: []mergebot.BuildEvent{intent, bound},
			want: []string{mergebot.BuildJobLost}},
		{name: "a replaced push whose create got no answer", start: replaced, events: []mergebot.BuildEvent{intent, unknown},
			want: []string{mergebot.BuildJobIntent}},
		{name: "a replaced push whose unanswered create's Job the journal bound", start: replaced, events: []mergebot.BuildEvent{intent, unknown, bound},
			want: []string{mergebot.BuildJobLost}},
		{name: "a replaced push whose unanswered create the journal refused", start: replaced, events: []mergebot.BuildEvent{intent, unknown,
			{Kind: mergebot.BuildRefusal, Job: "part-1", Reason: "the manager holds no Job with the run token of this create"}}},
		{name: "the newest push of a staging in flight whose create got no answer", start: sent(func(*testing.T, *mergebotstore.Store, mergebot.Staging) {}),
			events: []mergebot.BuildEvent{intent, unknown}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s, p, g, push := tc.start(t)
			for _, e := range tc.events {
				e.Repo, e.Staging, e.Push = g.Repo, g.ID, push
				appendAged(t, p, e, "10 hours")
			}
			cleanup, ok := any(s).(jobsToDelete)
			if !ok {
				t.Fatal("the store lists no Jobs of ended runs to delete (BuildJobsToDelete)")
			}
			listed, err := cleanup.BuildJobsToDelete(t.Context(), g.Repo)
			if err != nil {
				t.Fatal(err)
			}
			var kinds []string
			for _, e := range listed {
				if e.Staging == g.ID && e.Job == "part-1" {
					if e.Push != push {
						t.Fatalf("the store lists %+v of push %d; want push %d", e, e.Push, push)
					}
					kinds = append(kinds, e.Kind)
				}
			}
			if !slices.Equal(kinds, tc.want) {
				t.Fatalf("the store lists the part's events %q to delete; want %q (all listed: %+v)", kinds, tc.want, listed)
			}
		})
	}
}
