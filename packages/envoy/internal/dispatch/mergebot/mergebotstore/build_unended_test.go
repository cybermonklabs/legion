package mergebotstore_test

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// A bot judges that a started test reached its limit from a read of the staging and of the push's
// journal, and another bot can write between that read and the loss. The loss refuses each write
// that makes the test not due when its transaction runs: a good read of the build within 30
// minutes, the admission of a Job that still runs, a passing verdict of a staging that lands, and a
// result written within 30 minutes, whatever time its payload gives, or written before with a good
// read of the build since. With none of these, the loss stores the lost work, and keeps a result in
// place of the result of none.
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
	passed := func(written string) func(*testing.T, *mergebotstore.Store, *store.Pool, mergebot.Staging) {
		return func(t *testing.T, s *mergebotstore.Store, p *store.Pool, g mergebot.Staging) {
			t.Helper()
			appendAged(t, p, mergebot.BuildEvent{Repo: g.Repo, Staging: g.ID, Push: 1, Kind: mergebot.BuildResult, Result: "passed"}, written)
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
		{name: "a good read of the build 31 minutes ago", write: func(t *testing.T, _ *mergebotstore.Store, p *store.Pool, g mergebot.Staging) {
			t.Helper()
			if _, err := p.Exec(t.Context(), `update merge_bot_staging_pushes set build_read_at=now()-interval '31 minutes' where staging=$1 and n=1`, g.ID); err != nil {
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
		{name: "a result written now whose payload is 31 minutes old", write: func(t *testing.T, s *mergebotstore.Store, p *store.Pool, g mergebot.Staging) {
			t.Helper()
			if err := s.AppendBuildEvent(t.Context(), mergebot.BuildEvent{Repo: g.Repo, Staging: g.ID, Push: 1, Kind: mergebot.BuildResult,
				Result: "passed", At: dbTimeAgo(t, p, "31 minutes")}); err != nil {
				t.Fatal(err)
			}
		}, results: []string{"passed"}},
		{name: "a result written 31 minutes ago and a good read since", write: func(t *testing.T, s *mergebotstore.Store, p *store.Pool, g mergebot.Staging) {
			t.Helper()
			passed("31 minutes")(t, s, p, g)
			read(t, s, p, g)
		}, results: []string{"passed"}},
		{name: "a result written 31 minutes ago", write: passed("31 minutes"), lost: true, results: []string{"passed"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s, p, g := sentBuildStaging(t)
			tc.write(t, s, p, g)
			var build *mergebot.UnendedBuild
			if !tc.github {
				build = unendedBuild(t, p)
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

func unendedBuild(t *testing.T, p *store.Pool) *mergebot.UnendedBuild {
	t.Helper()
	return &mergebot.UnendedBuild{Result: mergebot.BuildEvent{Kind: mergebot.BuildResult, Result: "none", Reason: "the build had no result within its test limit"},
		KeepAfter: dbTimeAgo(t, p, "30 minutes")}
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
