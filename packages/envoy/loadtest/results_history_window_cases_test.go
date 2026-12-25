package main

import (
	"context"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/loadtest/githubfake"
)

// Every move of the default branch but the overtaken late push has a result of its own: an issue
// with a merged pull request, a result written before the move at a commit the move brings and
// that holds that merge, and the move names that issue, so the window reads it.
func TestEveryDefaultBranchMoveHasAResultOfItsOwn(t *testing.T) {
	t.Parallel()
	plan := mustPlanSeeded(t, historyFixtureSeeded(1500), 1, 120, 0)
	dags := historyDAGs(t, plan)
	merges := map[string]string{}
	for repo, d := range dags {
		for _, pull := range d.repo.Pulls {
			if pull.State == "merged" {
				merges[repo+"#"+strconv.Itoa(pull.Number)] = pull.MergeCommit
			}
		}
	}
	before := map[string][]historyResult{}
	for _, r := range plan.Prewindow.Results {
		before[r.Issue] = append(before[r.Issue], r)
	}
	var tips []string
	moves := 0
	for _, s := range plan.Window {
		if s.Move == nil || s.Move.Branch != historyDefaultBranch || s.Kind == historyStepBasePush {
			continue
		}
		tips = append(tips, s.Move.Tip)
		if s.Kind == historyStepLatePush && len(s.Events) == 0 {
			continue
		}
		moves++
		d := dags[s.Move.Repository]
		own := false
		for _, key := range s.Issues {
			for _, r := range before[key] {
				merge := merges[r.Repo+"#"+strconv.Itoa(r.Number)]
				if merge != "" && d.reaches(s.Move.Tip, r.Commit) && d.reaches(r.Commit, merge) && !d.reaches(d.repo.Branches[historyDefaultBranch], r.Commit) {
					own = true
				}
			}
		}
		if !own {
			t.Errorf("the %s move to %s names the issues %v, none with a result written before the window at a commit the move brings that holds its merge",
				s.Kind, s.Move.Tip, s.Issues)
		}
	}
	if moves < 2 || len(tips) != moves+1 {
		t.Errorf("the window moves the default branch %d times, %d of them with a result of their own; want every move but the overtaken late push", len(tips), moves)
	}
}

// A side base is moved only where the plan can place a result at a commit that move brings and
// that holds its issue's merge, and the move names that issue; every other base is left where it
// is, with the reason.
func TestEverySideBaseMoveCarriesAResultOfItsOwn(t *testing.T) {
	t.Parallel()
	plan := mustPlanSeeded(t, historyFixtureSeeded(1500), 1, 120, 0)
	dags := historyDAGs(t, plan)
	before := map[string][]historyResult{}
	for _, r := range plan.Prewindow.Results {
		before[r.Issue] = append(before[r.Issue], r)
	}
	moved := 0
	for _, s := range plan.Window {
		if s.Kind != historyStepBasePush {
			continue
		}
		moved++
		d := dags[s.Move.Repository]
		own := false
		for _, key := range s.Issues {
			for _, r := range before[key] {
				if d.reaches(s.Move.Tip, r.Commit) && !d.reaches(d.repo.Branches[historyDefaultBranch], r.Commit) {
					own = true
				}
			}
		}
		if !own {
			t.Errorf("the move of %s's %s to %s names the issues %v, none with a result at a commit only that push brings",
				s.Move.Repository, s.Move.Branch, s.Move.Tip, s.Issues)
		}
	}
	if moved == 0 {
		t.Error("the window moves no side base and the plan names none it left where it is")
	}
}

// A head left to the one-time history fill gets no CI events: the whole heads are the fed heads
// with check runs.
func TestAHeadLeftToTheFillGetsNoCI(t *testing.T) {
	t.Parallel()
	plan := mustPlanSeeded(t, historyFixtureSeeded(1200), 1, 120, 0)
	ci := map[string]bool{}
	for _, head := range plan.Prewindow.CIHeads {
		ci[head.Repo+"#"+strconv.Itoa(head.Number)] = true
	}
	fill, fed := 0, 0
	for _, h := range plan.Heads {
		id := h.Repo + "#" + strconv.Itoa(h.Number)
		switch h.Class {
		case historyClassFill:
			fill++
			if ci[id] || h.Whole {
				t.Errorf("%s is left to the fill and gets CI (whole %t)", id, h.Whole)
			}
		case historyClassFed:
			if h.CheckRuns > 0 {
				fed++
			}
		}
	}
	if fill == 0 || fed == 0 {
		t.Errorf("the plan leaves %d heads to the fill and feeds %d with check runs; want some of each", fill, fed)
	}
}

// The watches on a left-out head are the reads a results GET would make for the withheld facts of
// that head alone: its commit's pull requests, its pull request and its check runs. A fixed
// comparison of two commits is a read v29 allows, so no watch is armed on one.
func TestNoWatchOnALeftOutHeadMatchesAFixedComparison(t *testing.T) {
	t.Parallel()
	plan := mustPlanSeeded(t, historyFixtureSeeded(1200), 1, 120, 0)
	classes := map[string]int{}
	for _, rule := range plan.Watches {
		classes[rule.Class]++
	}
	if classes[historyCompareClass] > 0 {
		t.Errorf("the plan arms %d watches on comparisons; want none, since a fixed comparison is a read the check allows", classes[historyCompareClass])
	}
	if classes[historyCommitPullsClass] == 0 || classes[historyPullClass] == 0 || classes[historyCheckRunsClass] == 0 {
		t.Errorf("the plan arms the watches %v; want the commit pulls, the pull request and the check runs of each left-out head", classes)
	}
}

type historyUnknownDispatch struct {
	mu    sync.Mutex
	reads []time.Time
}

func (d *historyUnknownDispatch) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	d.mu.Lock()
	d.reads = append(d.reads, time.Now())
	d.mu.Unlock()
	_, _ = w.Write([]byte(`{"checks":[{"block_id":"loadgen-after","pass_stands":{"answer":"` + historyAnswerUnknown + `","reason":"not_recorded"}}],"items":[{"block_id":"loadgen-after","pass_stands":{"answer":"` + historyAnswerUnknown + `","reason":"not_recorded"}}]}`))
}

// A stale result's reads are judged from the push's StoredAt until the next move of the default
// branch reaches the fake, so the window stops them there: an answer that stays not known does not
// carry the probe past that move, into a branch state the stale read cannot be judged against.
func TestTheStaleReadsStopAtTheNextMoveOfTheDefaultBranch(t *testing.T) {
	t.Parallel()
	sample, err := githubfake.DefaultSample()
	if err != nil {
		t.Fatal(err)
	}
	plan := mustPlanSeeded(t, historyFixtureSeeded(1500), 1, 120, 60)
	fake := historyFakeServer(t, sample)
	if err := newHistoryFakeClient(fake).post(context.Background(), githubfake.HistoryPath, plan.History); err != nil {
		t.Fatalf("tell the fake the history: %v", err)
	}
	listener := &historyListenerSpy{secret: "secret"}
	listenerSrv := httptest.NewServer(listener)
	t.Cleanup(listenerSrv.Close)
	dispatch := &historyUnknownDispatch{}
	dispatchSrv := httptest.NewServer(dispatch)
	t.Cleanup(dispatchSrv.Close)
	w := &historyWindow{plan: plan, idx: newHistoryIndex(plan.History), fake: newHistoryFakeClient(fake), dispatch: newHistoryDispatch(dispatchSrv.URL, "dispatch-token"),
		poster: webhookPoster{client: listenerSrv.Client(), listener: listenerSrv.URL, secret: "secret"},
		tips: func(_ context.Context, repo, branch string) (string, error) {
			return historyFakeTip(fake, repo, branch), nil
		},
		duration: 4 * time.Second, completeRate: 0, staleEvery: 20 * time.Millisecond, movedEvery: time.Hour, withheldEvery: time.Hour,
		storedEvery: 10 * time.Millisecond, storedLongest: 2 * time.Second, now: time.Now, sleep: sleepUntil, lg: log.New(io.Discard, "", 0)}
	rec := w.run(context.Background(), time.Now())

	var pushAt, nextAt time.Time
	for _, s := range rec.Steps {
		if s.Kind == historyStepPush && s.Branch == historyDefaultBranch {
			pushAt = s.At
		}
		if !pushAt.IsZero() && s.At.After(pushAt) && s.Branch == historyDefaultBranch && s.Tip != "" && nextAt.IsZero() {
			nextAt = s.At
		}
	}
	if pushAt.IsZero() || nextAt.IsZero() {
		t.Fatalf("the window ran no push of %s followed by another move of it: %+v", historyDefaultBranch, rec.Steps)
	}
	late, stale := 0, 0
	for _, r := range rec.Reads {
		if r.Class != historyReadStale {
			continue
		}
		stale++
		if r.At.After(nextAt) {
			late++
		}
	}
	if stale == 0 {
		t.Fatal("the window made no stale read")
	}
	if late > 0 {
		t.Errorf("%d of the %d stale reads came after the next move of %s reached the fake at %s; want the probe to stop there",
			late, stale, historyDefaultBranch, nextAt.Format(time.RFC3339Nano))
	}
}
