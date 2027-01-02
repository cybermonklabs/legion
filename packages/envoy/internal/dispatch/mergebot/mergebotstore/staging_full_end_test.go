package mergebotstore_test

import (
	"cmp"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const fullReason = "the build service is full: job plan is lost: the Job was not admitted within 1h0m0s of its creation"

const stallReason = "no bot read the staging's build within 30 minutes of its push's send or of its last read"

func endFull(t *testing.T, s *mergebotstore.Store, g mergebot.Staging) (bool, error) {
	t.Helper()
	return s.EndFullStaging(t.Context(), g.Repo, g.ID, 1, 0, mergebot.ModeLand, nil)
}

// The first result of a push's journal decides whether the push ends full or runs again, under the
// staging's row, whatever another bot read or wrote before. Where that result says that the build
// service was full (BuildEvent.ServiceFull), no lost work is stored for the push, by a run again
// (ObserveCancels) or by a loss at the test limit (ObserveUnendedTest), and no verdict of a run
// ends it, nor an ordinary stalled end (EndStalledStaging), as after a full end that did not commit:
// the staging ends full. A full end (EndFullStaging) ends it only there, and not where another bot,
// as of a release before, stored lost work for the push, or where the first result is of another
// cause. The controls: a full end after a full result ends the staging stalled with that result's
// reason, lost work after a result of another cause is stored, a stalled end after a result of
// another cause ends the staging with its own reason, and a pod that finds lost work of a release
// before after a full result goes on with that lost work.
func TestAFullEndAndALossOfTheSamePushAreExclusive(t *testing.T) {
	t.Parallel()
	fullResult := func(t *testing.T, p *store.Pool, g mergebot.Staging) {
		t.Helper()
		appendAged(t, p, mergebot.BuildEvent{Repo: g.Repo, Staging: g.ID, Push: 1, Kind: mergebot.BuildResult, Result: "none",
			ServiceFull: true, Reason: fullReason}, "31 minutes")
	}
	otherResult := func(t *testing.T, p *store.Pool, g mergebot.Staging) {
		t.Helper()
		appendAged(t, p, mergebot.BuildEvent{Repo: g.Repo, Staging: g.ID, Push: 1, Kind: mergebot.BuildResult, Result: "none",
			Reason: "job plan is lost: the manager holds no Job with its run token"}, "31 minutes")
	}
	lostWork := func(t *testing.T, p *store.Pool, g mergebot.Staging) {
		t.Helper()
		if _, err := p.Exec(t.Context(), `insert into merge_bot_staging_cancels(repo,staging,n,run,work) values($1,$2,1,0,$3)`,
			g.Repo, g.ID, mergebot.BuildServiceWork); err != nil {
			t.Fatal(err)
		}
	}
	runAgain := func(t *testing.T, s *mergebotstore.Store, g mergebot.Staging) (bool, error) {
		t.Helper()
		_, ok, err := s.ObserveCancels(t.Context(), g.Repo, g.ID, 1, 0, []string{mergebot.BuildServiceWork}, []int{}, mergebot.PushRunsAgain, false)
		return ok, err
	}
	resumeLostWork := func(t *testing.T, s *mergebotstore.Store, g mergebot.Staging) (bool, error) {
		t.Helper()
		_, ok, err := s.ObserveCancels(t.Context(), g.Repo, g.ID, 1, 0, []string{mergebot.BuildServiceWork}, nil, mergebot.PushOutsideCancel, false)
		return ok, err
	}
	loseAtTheLimit := func(t *testing.T, s *mergebotstore.Store, g mergebot.Staging) (bool, error) {
		t.Helper()
		build := &mergebot.UnendedBuild{Result: mergebot.BuildEvent{Kind: mergebot.BuildResult, Result: "none", Reason: "the build had no result within its test limit"}}
		return s.ObserveUnendedTest(t.Context(), g.Repo, g.ID, 1, 0, mergebot.BuildServiceWork, mergebot.PushRunsAgain, build)
	}
	pass := func(t *testing.T, s *mergebotstore.Store, g mergebot.Staging) (bool, error) {
		t.Helper()
		return s.EndStaging(t.Context(), g.Repo, g.ID, 1, 0, mergebot.StagingPassed, nil, nil, mergebot.ModeStage)
	}
	stalledEnd := func(t *testing.T, s *mergebotstore.Store, g mergebot.Staging) (bool, error) {
		t.Helper()
		read, found, err := s.Staging(t.Context(), g.Repo, g.ID)
		if err != nil || !found {
			t.Fatalf("Staging = %t, %v", found, err)
		}
		return s.EndStalledStaging(t.Context(), g.Repo, g.ID, read.Progress(), stallReason, mergebot.ModeLand, nil)
	}
	for _, tc := range []struct {
		name    string
		write   []func(*testing.T, *store.Pool, mergebot.Staging)
		act     func(*testing.T, *mergebotstore.Store, mergebot.Staging) (bool, error)
		ok      bool
		verdict mergebot.StagingVerdict
		lost    bool
		reason  string
	}{
		{name: "a run again after a full result", write: []func(*testing.T, *store.Pool, mergebot.Staging){fullResult}, act: runAgain},
		{name: "a loss at the test limit after a full result", write: []func(*testing.T, *store.Pool, mergebot.Staging){fullResult}, act: loseAtTheLimit},
		{name: "a passing verdict after a full result", write: []func(*testing.T, *store.Pool, mergebot.Staging){fullResult}, act: pass},
		{name: "a full end after another bot stored lost work", write: []func(*testing.T, *store.Pool, mergebot.Staging){fullResult, lostWork}, act: endFull, lost: true},
		{name: "a full end where the first result is of another cause", write: []func(*testing.T, *store.Pool, mergebot.Staging){otherResult, fullResult}, act: endFull},
		{name: "an ordinary stalled end after a full result", write: []func(*testing.T, *store.Pool, mergebot.Staging){fullResult}, act: stalledEnd},
		{name: "control: a full end after a full result", write: []func(*testing.T, *store.Pool, mergebot.Staging){fullResult}, act: endFull, ok: true, verdict: mergebot.StagingStalled},
		{name: "control: a run again after a result of another cause", write: []func(*testing.T, *store.Pool, mergebot.Staging){otherResult}, act: runAgain, ok: true, lost: true},
		{name: "control: a loss at the test limit after a result of another cause", write: []func(*testing.T, *store.Pool, mergebot.Staging){otherResult}, act: loseAtTheLimit, ok: true, lost: true},
		{name: "control: a run again after a full result and lost work another bot stored", write: []func(*testing.T, *store.Pool, mergebot.Staging){fullResult, lostWork}, act: resumeLostWork, ok: true, lost: true},
		{name: "control: an ordinary stalled end after a result of another cause", write: []func(*testing.T, *store.Pool, mergebot.Staging){otherResult}, act: stalledEnd, ok: true, verdict: mergebot.StagingStalled, reason: stallReason},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s, p, g := sentBuildStaging(t)
			for _, write := range tc.write {
				write(t, p, g)
			}
			if ok, err := tc.act(t, s, g); ok != tc.ok || err != nil {
				t.Fatalf("the write answered %t, %v; want %t", ok, err, tc.ok)
			}
			got, found, err := s.Staging(t.Context(), g.Repo, g.ID)
			if err != nil || !found {
				t.Fatalf("Staging = %t, %v", found, err)
			}
			if got.Verdict != tc.verdict || (tc.verdict == "") != got.EndedAt.IsZero() {
				t.Fatalf("the staging's verdict is %q, ended at %s; want %q", got.Verdict, got.EndedAt, tc.verdict)
			}
			if lost := len(got.Pushes[0].Cancelled) > 0; lost != tc.lost {
				t.Fatalf("the push's lost work is %v; want it stored %t", got.Pushes[0].Cancelled, tc.lost)
			}
			if tc.verdict == "" {
				return
			}
			var reason string
			if err := p.QueryRow(t.Context(), `select coalesce(unknown_reason,'') from merge_bot_stagings where repo=$1 and id=$2`, g.Repo, g.ID).Scan(&reason); err != nil {
				t.Fatal(err)
			}
			if want := cmp.Or(tc.reason, fullReason); reason != want {
				t.Fatalf("the staging's reason is %q; want %q", reason, want)
			}
		})
	}
}
