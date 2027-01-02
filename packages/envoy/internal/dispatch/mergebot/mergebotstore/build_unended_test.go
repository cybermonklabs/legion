package mergebotstore_test

import (
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// A bot judges that a started test reached its limit from a read of the staging and of the push's
// journal, and another bot can write between that read and the loss. The loss refuses each write
// that makes the test not due when its transaction runs: a stamp of a good read of the build within
// 31 minutes, as a bot stamps at most once a minute, the admission of a Job that still runs, a passing verdict of a staging that lands, a
// result written within 30 minutes, whatever time its payload gives, or written before with a good
// read of the build since, and a pass or a failure of any age, which a bot with a build tester acts
// on. With none of these, the loss stores the lost work, and keeps a result of none in place of its
// own.
func TestAnUnendedTestsLossRefusesWhatAnotherBotWroteAfterItsRead(t *testing.T) {
	t.Parallel()
	limits := &mergebot.BuildJobLimits{AdmitLimit: time.Hour, Deadline: 3 * time.Hour, EndGrace: 15 * time.Minute}
	planIntent := func(t *testing.T, s *mergebotstore.Store, p *store.Pool, g mergebot.Staging) {
		t.Helper()
		appendAged(t, p, mergebot.BuildEvent{Repo: g.Repo, Staging: g.ID, Push: 1, Kind: mergebot.BuildJobIntent, Job: "plan",
			Role: mergebot.BuildRolePlan, Token: "plan-token", Limits: limits}, "10 hours")
	}
	admitted := func(age string) func(*testing.T, *mergebotstore.Store, *store.Pool, mergebot.Staging) {
		return func(t *testing.T, s *mergebotstore.Store, p *store.Pool, g mergebot.Staging) {
			t.Helper()
			planIntent(t, s, p, g)
			if err := s.AppendBuildEvent(t.Context(), mergebot.BuildEvent{Repo: g.Repo, Staging: g.ID, Push: 1, Kind: mergebot.BuildJobAdmitted,
				Job: "plan", Worker: "dispatch", At: dbTimeAgo(t, p, age)}); err != nil {
				t.Fatal(err)
			}
		}
	}
	result := func(outcome, written string) func(*testing.T, *mergebotstore.Store, *store.Pool, mergebot.Staging) {
		return func(t *testing.T, s *mergebotstore.Store, p *store.Pool, g mergebot.Staging) {
			t.Helper()
			appendAged(t, p, mergebot.BuildEvent{Repo: g.Repo, Staging: g.ID, Push: 1, Kind: mergebot.BuildResult, Result: outcome}, written)
		}
	}
	read := func(t *testing.T, s *mergebotstore.Store, _ *store.Pool, g mergebot.Staging) {
		t.Helper()
		if err := s.RecordBuildRead(t.Context(), g.Repo, g.ID, 1); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		name    string
		github  bool
		write   func(*testing.T, *mergebotstore.Store, *store.Pool, mergebot.Staging)
		lost    bool
		results []string
	}{
		{name: "nothing", write: func(*testing.T, *mergebotstore.Store, *store.Pool, mergebot.Staging) {}, lost: true, results: []string{"none"}},
		{name: "a good read of the build", write: read},
		{name: "a stamp of a good read of the build 30 minutes 30 seconds ago", write: func(t *testing.T, _ *mergebotstore.Store, p *store.Pool, g mergebot.Staging) {
			t.Helper()
			if _, err := p.Exec(t.Context(), `update merge_bot_staging_pushes set build_read_at=now()-interval '30 minutes 30 seconds' where staging=$1 and n=1`, g.ID); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "a stamp of a good read of the build 32 minutes ago", write: func(t *testing.T, _ *mergebotstore.Store, p *store.Pool, g mergebot.Staging) {
			t.Helper()
			if _, err := p.Exec(t.Context(), `update merge_bot_staging_pushes set build_read_at=now()-interval '32 minutes' where staging=$1 and n=1`, g.ID); err != nil {
				t.Fatal(err)
			}
		}, lost: true, results: []string{"none"}},
		{name: "an admission of a Job that still runs", write: admitted("0 minutes")},
		{name: "an admission of a Job that ended", write: admitted("9 hours"), lost: true, results: []string{"none"}},
		{name: "a passing verdict of a staging that lands", write: func(t *testing.T, s *mergebotstore.Store, _ *store.Pool, g mergebot.Staging) {
			t.Helper()
			if ok, err := s.EndStaging(t.Context(), g.Repo, g.ID, 1, 0, mergebot.StagingPassed, nil, nil, mergebot.ModeLand); !ok || err != nil {
				t.Fatalf("EndStaging = %v, %v", ok, err)
			}
		}},
		{name: "a passing verdict of a staging that lands, on GitHub", github: true, write: func(t *testing.T, s *mergebotstore.Store, _ *store.Pool, g mergebot.Staging) {
			t.Helper()
			if ok, err := s.EndStaging(t.Context(), g.Repo, g.ID, 1, 0, mergebot.StagingPassed, nil, nil, mergebot.ModeLand); !ok || err != nil {
				t.Fatalf("EndStaging = %v, %v", ok, err)
			}
		}},
		{name: "a result of none written now whose payload is 31 minutes old", write: func(t *testing.T, s *mergebotstore.Store, p *store.Pool, g mergebot.Staging) {
			t.Helper()
			if err := s.AppendBuildEvent(t.Context(), mergebot.BuildEvent{Repo: g.Repo, Staging: g.ID, Push: 1, Kind: mergebot.BuildResult,
				Result: "none", At: dbTimeAgo(t, p, "31 minutes")}); err != nil {
				t.Fatal(err)
			}
		}, results: []string{"none"}},
		{name: "a result of none written 31 minutes ago and a good read since", write: func(t *testing.T, s *mergebotstore.Store, p *store.Pool, g mergebot.Staging) {
			t.Helper()
			result("none", "31 minutes")(t, s, p, g)
			read(t, s, p, g)
		}, results: []string{"none"}},
		{name: "a pass written 31 minutes ago", write: result("passed", "31 minutes"), results: []string{"passed"}},
		{name: "a failure written 31 minutes ago", write: result("failed", "31 minutes"), results: []string{"failed"}},
		{name: "a result of none written 31 minutes ago", write: result("none", "31 minutes"), lost: true, results: []string{"none"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s, p, g := sentBuildStaging(t)
			tc.write(t, s, p, g)
			var build *mergebot.UnendedBuild
			if !tc.github {
				build = &mergebot.UnendedBuild{Result: mergebot.BuildEvent{Kind: mergebot.BuildResult, Result: "none", Reason: "the build had no result within its test limit"}}
			}
			lost, err := s.ObserveUnendedTest(t.Context(), g.Repo, g.ID, 1, 0, mergebot.BuildServiceWork, mergebot.PushRunsAgain, build)
			if err != nil || lost != tc.lost {
				t.Fatalf("ObserveUnendedTest = %v, %v; want %v", lost, err, tc.lost)
			}
			got, found, err := s.Staging(t.Context(), g.Repo, g.ID)
			if err != nil || !found {
				t.Fatalf("Staging = %v, %v", found, err)
			}
			if stored := len(got.Pushes[0].Cancelled) > 0; stored != tc.lost {
				t.Fatalf("the push's stored lost work is %v; want it stored %v", got.Pushes[0].Cancelled, tc.lost)
			}
			events, err := s.BuildEvents(t.Context(), g.Repo, g.ID, 1)
			if err != nil {
				t.Fatal(err)
			}
			var results []string
			for _, e := range events {
				if e.Kind == mergebot.BuildResult {
					results = append(results, e.Result)
				}
			}
			if len(results) != len(tc.results) || len(results) > 0 && results[0] != tc.results[0] {
				t.Fatalf("the push's journal holds the results %q; want %q", results, tc.results)
			}
		})
	}
}

// A bot can start a Job of a push from a read made before another bot lost the push's run at its
// test limit, replaced the push with a newer one, gave the staging its verdict, or ended the
// staging. The journal refuses the Job's intent and its create for such a push
// (mergebot.ErrBuildRunEnded), so no Job of it runs beside the next push's, after its staging's
// verdict or after its staging ended. It writes them for the newest push of a staging in flight,
// and for a main build, whose push comes after the staging's last, of a staging that lands or
// landed.
func TestTheJournalRefusesAJobOfAPushWhoseRunEnded(t *testing.T) {
	t.Parallel()
	sent := func(end func(*testing.T, *mergebotstore.Store, mergebot.Staging), push int) func(*testing.T) (*mergebotstore.Store, mergebot.Staging, int) {
		return func(t *testing.T) (*mergebotstore.Store, mergebot.Staging, int) {
			t.Helper()
			s, _, g := sentBuildStaging(t)
			end(t, s, g)
			return s, g, push
		}
	}
	landing := func(main, finish bool) func(*testing.T) (*mergebotstore.Store, mergebot.Staging, int) {
		return func(t *testing.T) (*mergebotstore.Store, mergebot.Staging, int) {
			t.Helper()
			s, _ := openStore(t)
			g := confirmedBuildLanding(t, s, "acme/landed")
			run, found, err := s.NextMainBuild(t.Context(), g.Repo)
			if err != nil || !found {
				t.Fatalf("NextMainBuild = %+v, %t, %v; want the landed staging's main build", run, found, err)
			}
			if finish {
				if ok, err := s.FinishLanding(t.Context(), g.Repo, g.ID); !ok || err != nil {
					t.Fatalf("FinishLanding = %t, %v", ok, err)
				}
			}
			if main {
				return s, g, run.Push
			}
			return s, g, run.Push - 1
		}
	}
	for _, tc := range []struct {
		name    string
		start   func(*testing.T) (*mergebotstore.Store, mergebot.Staging, int)
		refused bool
	}{
		{name: "the newest push", start: sent(func(*testing.T, *mergebotstore.Store, mergebot.Staging) {}, 1)},
		{name: "a push whose run was lost at its test limit", start: sent(func(t *testing.T, s *mergebotstore.Store, g mergebot.Staging) {
			t.Helper()
			build := &mergebot.UnendedBuild{Result: mergebot.BuildEvent{Kind: mergebot.BuildResult, Result: "none", Reason: "the build had no result within its test limit"}}
			if lost, err := s.ObserveUnendedTest(t.Context(), g.Repo, g.ID, 1, 0, mergebot.BuildServiceWork, mergebot.PushRunsAgain, build); !lost || err != nil {
				t.Fatalf("ObserveUnendedTest = %v, %v", lost, err)
			}
		}, 1), refused: true},
		{name: "a push that a newer push replaced", start: sent(func(t *testing.T, s *mergebotstore.Store, g mergebot.Staging) {
			t.Helper()
			ref := mergebot.StagingRefPrefix(mergebot.TesterBuild) + g.ID.String() + "/2"
			if ok, err := s.IntendPush(t.Context(), g.Repo, g.ID, 1, 0, mergebot.StagingPush{N: 2, Ref: ref, Reason: mergebot.PushRunsAgain}); !ok || err != nil {
				t.Fatalf("IntendPush = %v, %v", ok, err)
			}
		}, 1), refused: true},
		{name: "a push of a staging whose stalled end ended it", start: sent(func(t *testing.T, s *mergebotstore.Store, g mergebot.Staging) {
			t.Helper()
			judged := inFlight(t, s, g.Repo)
			if ok, err := s.EndStalledStaging(t.Context(), g.Repo, g.ID, judged.Progress(), buildStallReason, mergebot.ModeLand, nil); !ok || err != nil {
				t.Fatalf("EndStalledStaging = %v, %v", ok, err)
			}
		}, 1), refused: true},
		{name: "a main build of a staging that lands", start: sent(func(t *testing.T, s *mergebotstore.Store, g mergebot.Staging) {
			t.Helper()
			if ok, err := s.EndStaging(t.Context(), g.Repo, g.ID, 1, 0, mergebot.StagingPassed, nil, nil, mergebot.ModeLand); !ok || err != nil {
				t.Fatalf("EndStaging = %v, %v", ok, err)
			}
		}, 2)},
		{name: "the last push of a staging that lands", start: sent(func(t *testing.T, s *mergebotstore.Store, g mergebot.Staging) {
			t.Helper()
			if ok, err := s.EndStaging(t.Context(), g.Repo, g.ID, 1, 0, mergebot.StagingPassed, nil, nil, mergebot.ModeLand); !ok || err != nil {
				t.Fatalf("EndStaging = %v, %v", ok, err)
			}
		}, 1), refused: true},
		{name: "the main build of a staging that lands, with its landing confirmed", start: landing(true, false)},
		{name: "the last push of a staging that lands, with its landing confirmed", start: landing(false, false), refused: true},
		{name: "the last push of a staging that landed", start: landing(false, true), refused: true},
		{name: "the main build of a staging that landed", start: landing(true, true)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s, g, push := tc.start(t)
			for _, e := range []mergebot.BuildEvent{
				{Kind: mergebot.BuildJobIntent, Job: "part-1", Role: mergebot.BuildRolePart, Part: 1, Token: "part-token"},
				{Kind: mergebot.BuildJobCreated, Job: "part-1", Name: "part-1-x0001", UID: "uid-1"},
			} {
				e.Repo, e.Staging, e.Push, e.At = g.Repo, g.ID, push, time.Now().UTC()
				if err := s.AppendBuildEvent(t.Context(), e); tc.refused != errors.Is(err, mergebot.ErrBuildRunEnded) || !tc.refused && err != nil {
					t.Fatalf("AppendBuildEvent(%s) = %v; want refused %t", e.Kind, err, tc.refused)
				}
			}
			events, err := s.BuildEvents(t.Context(), g.Repo, g.ID, push)
			if err != nil {
				t.Fatal(err)
			}
			var kinds []string
			for _, e := range events {
				if e.Job == "part-1" {
					kinds = append(kinds, e.Kind)
				}
			}
			want := []string{mergebot.BuildJobIntent, mergebot.BuildJobCreated}
			if tc.refused {
				want = nil
			}
			if !slices.Equal(kinds, want) {
				t.Fatalf("the push's journal holds %q of the part's Job; want %q", kinds, want)
			}
		})
	}
}

// A Job whose intent a bot wrote before another bot gave the staging its verdict has its delayed
// create refused after the verdict (mergebot.ErrBuildRunEnded): the journal keeps the intent alone,
// so the bot deletes the Job it created and no Job of the decided push runs.
func TestTheJournalRefusesTheCreateOfAJobWhoseIntentCameBeforeTheVerdict(t *testing.T) {
	t.Parallel()
	s, _, g := sentBuildStaging(t)
	intent := mergebot.BuildEvent{Repo: g.Repo, Staging: g.ID, Push: 1, Kind: mergebot.BuildJobIntent, Job: "part-1", Role: mergebot.BuildRolePart, Part: 1,
		Token: "part-token", At: time.Now().UTC()}
	if err := s.AppendBuildEvent(t.Context(), intent); err != nil {
		t.Fatalf("the intent before the verdict: %v", err)
	}
	if ok, err := s.EndStaging(t.Context(), g.Repo, g.ID, 1, 0, mergebot.StagingPassed, nil, nil, mergebot.ModeLand); !ok || err != nil {
		t.Fatalf("EndStaging = %v, %v", ok, err)
	}
	created := mergebot.BuildEvent{Repo: g.Repo, Staging: g.ID, Push: 1, Kind: mergebot.BuildJobCreated, Job: "part-1", Name: "part-1-x0001", UID: "uid-1",
		At: time.Now().UTC()}
	if err := s.AppendBuildEvent(t.Context(), created); !errors.Is(err, mergebot.ErrBuildRunEnded) {
		t.Fatalf("the create after the verdict gave %v; want ErrBuildRunEnded", err)
	}
	events, err := s.BuildEvents(t.Context(), g.Repo, g.ID, 1)
	if err != nil {
		t.Fatal(err)
	}
	var kinds []string
	for _, e := range events {
		if e.Job == "part-1" {
			kinds = append(kinds, e.Kind)
		}
	}
	if !slices.Equal(kinds, []string{mergebot.BuildJobIntent}) {
		t.Fatalf("the push's journal holds %q of the part's Job; want the intent alone", kinds)
	}
}

func appendAged(t *testing.T, p *store.Pool, e mergebot.BuildEvent, age string) {
	t.Helper()
	e.At = dbTimeAgo(t, p, age)
	payload, err := json.Marshal(e)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.Exec(t.Context(), `insert into merge_bot_build_journal(repo,staging,push,kind,job,payload,recorded_at) values($1,$2,$3,$4,$5,$6,$7)`,
		e.Repo, e.Staging, e.Push, e.Kind, e.Job, payload, e.At); err != nil {
		t.Fatal(err)
	}
}

func dbTimeAgo(t *testing.T, p *store.Pool, age string) time.Time {
	t.Helper()
	var at time.Time
	if err := p.QueryRow(t.Context(), `select now()-$1::interval`, age).Scan(&at); err != nil {
		t.Fatal(err)
	}
	return at.UTC()
}

// TestAResultAfterThePushsFirstIsRefusedWhileItsStagingIsInFlight: a result of a push of a staging in
// flight that already has a result, such as a pass that a read found after another bot stored the
// loss at the test limit with its result of none, is refused (mergebot.ErrBuildResultExists) and
// not written, so the journal keeps the first result alone. Controls: the first result of a push is
// written, and a later result of a push whose staging ended is kept, as the first decides.
func TestAResultAfterThePushsFirstIsRefusedWhileItsStagingIsInFlight(t *testing.T) {
	t.Parallel()
	results := func(t *testing.T, s *mergebotstore.Store, g mergebot.Staging) []string {
		t.Helper()
		events, err := s.BuildEvents(t.Context(), g.Repo, g.ID, 1)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, e := range events {
			if e.Kind == mergebot.BuildResult {
				out = append(out, e.Result)
			}
		}
		return out
	}
	late := func(g mergebot.Staging) mergebot.BuildEvent {
		return mergebot.BuildEvent{Repo: g.Repo, Staging: g.ID, Push: 1, Kind: mergebot.BuildResult, Result: "passed"}
	}
	t.Run("a pass after the loss at the test limit", func(t *testing.T) {
		t.Parallel()
		s, p, g := sentBuildStaging(t)
		if _, err := p.Exec(t.Context(), `update merge_bot_staging_pushes set sent_at=now()-interval '10 hours' where repo=$1 and staging=$2 and n=1`, g.Repo, g.ID); err != nil {
			t.Fatal(err)
		}
		build := &mergebot.UnendedBuild{Result: mergebot.BuildEvent{Kind: mergebot.BuildResult, Result: "none", Reason: "the build had no result within its test limit"}}
		if lost, err := s.ObserveUnendedTest(t.Context(), g.Repo, g.ID, 1, 0, mergebot.BuildServiceWork, mergebot.PushRunsAgain, build); !lost || err != nil {
			t.Fatalf("UNKNOWN: ObserveUnendedTest = %v, %v; want the loss stored", lost, err)
		}
		if err := s.AppendBuildEvent(t.Context(), late(g)); !errors.Is(err, mergebot.ErrBuildResultExists) {
			t.Fatalf("the pass after the loss's result of none: %v; want ErrBuildResultExists", err)
		}
		if got := results(t, s, g); !slices.Equal(got, []string{"none"}) {
			t.Fatalf("the journal holds the results %v; want the loss's none alone", got)
		}
	})
	t.Run("control: the first result of a push", func(t *testing.T) {
		t.Parallel()
		s, _, g := sentBuildStaging(t)
		if err := s.AppendBuildEvent(t.Context(), late(g)); err != nil {
			t.Fatalf("the push's first result: %v", err)
		}
		if got := results(t, s, g); !slices.Equal(got, []string{"passed"}) {
			t.Fatalf("the journal holds the results %v; want the pass", got)
		}
	})
	t.Run("control: a later result of a push whose staging ended", func(t *testing.T) {
		t.Parallel()
		s, p, g := sentBuildStaging(t)
		appendAged(t, p, mergebot.BuildEvent{Repo: g.Repo, Staging: g.ID, Push: 1, Kind: mergebot.BuildResult, Result: "none"}, "1 minute")
		if _, err := p.Exec(t.Context(), `update merge_bot_stagings set ended_at=now(), verdict='stalled' where repo=$1 and id=$2`, g.Repo, g.ID); err != nil {
			t.Fatal(err)
		}
		if err := s.AppendBuildEvent(t.Context(), late(g)); err != nil {
			t.Fatalf("a later result of a push whose staging ended: %v; want it kept", err)
		}
		if got := results(t, s, g); !slices.Equal(got, []string{"none", "passed"}) {
			t.Fatalf("the journal holds the results %v; want none, then the pass", got)
		}
	})
}
