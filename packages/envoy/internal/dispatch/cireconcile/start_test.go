package cireconcile

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/limitstate"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/ratelimit"
	"github.com/sjawhar/envoy/internal/dispatch/specresults"
	"github.com/sjawhar/envoy/internal/testwait"
)

// pacedBound gives the pass a fake clock that its own pace moves: each pause the pass leaves
// before a request to GitHub (Reconciler.pace) moves the fake on by that pause, firing the pass's
// bound once the pauses reach it, so a pass's bound ends after as many requests as its pace fits
// in it, as on the real clock, with no wall time spent. checkedPassClock still checks that the
// pass bound itself at its PassTimeout.
func (h *harness) pacedBound() {
	h.t.Helper()
	h.bound = clocktest.New(harnessStart)
	h.reconciler.passClock = pacedPassClock{
		checkedPassClock: checkedPassClock{Clock: h.bound, h: h},
		fake:             h.bound,
	}
}

// pacedPassClock checks the pass's configured bound and moves its clock through its pacing gaps,
// so the requests a pass fits in that bound cost no wall time.
type pacedPassClock struct {
	checkedPassClock
	fake *clocktest.Fake
}

// Sleep moves the fake on by d, firing the pass's bound where d reaches it, and answers ctx's
// error then, as a sleep that its context's end cut short answers.
func (c pacedPassClock) Sleep(ctx context.Context, d time.Duration) error {
	c.fake.Advance(d)
	return ctx.Err()
}

// readByAnEarlierProcess records a read of attempt 1 of each of runs of the harness's repository,
// as the reads of a process before the one under test left them: refused, which a later listing
// finds recorded, so it reads nothing of the run. No read looks at the project of a read it finds.
func (h *harness) readByAnEarlierProcess(runs ...int64) {
	h.t.Helper()
	for _, id := range runs {
		if _, err := specresults.RefuseRead(h.ctx, h.pool, specresults.RunRead{
			RunKey:       specresults.RunKey{Repository: rowRepository, RunID: id, Attempt: 1},
			Project:      "CIR1",
			WorkflowPath: contracts.CIResultsPath,
			Event:        "schedule",
			HeadSHA:      runsHead,
		}, "READ_BEFORE", "a process before this one read the run"); err != nil {
			h.t.Fatalf("record a read of CI-results run %d: %v", id, err)
		}
	}
}

// wantRunCompleted fails the test unless state, the record of the head what names, holds ci-ok
// completed with success.
func wantRunCompleted(t *testing.T, state *cistore.State, what string) {
	t.Helper()
	if state == nil {
		t.Errorf("%s has no CI record", what)
	} else if check := state.Checks["ci-ok"]; check.Status != "completed" || check.Conclusion != "success" {
		t.Errorf("%s records ci-ok as %+v, want completed with success", what, check)
	}
}

// staleHead seeds pull's open row of the harness's repository, its event at eventAt, gives it the
// record st, which holds the run runningRunID in progress or none at all, and makes GitHub list
// that run completed with success: a head whose record lacks the end of a run GitHub ran, which
// only a read of the head writes.
func (h *harness) staleHead(pull fakePull, eventAt time.Time, st cistore.State) {
	h.t.Helper()
	h.seedHead(gitHubRepository, pull.number, pull.sha, "open", eventAt)
	h.putRecordAt(gitHubOwner, gitHubName, pull, st)
	h.github.setCheckRuns(gitHubRepository, pull.sha,
		atHead(gitHubRepository, pull.sha, checkRun(runningRunID, "ci-ok", "completed", "success", otherApp, "2026-11-05T03:06:00Z")))
}

// approvedOnGitHub makes GitHub list suite 900 of pull, the suite approvalRecord holds waiting for
// approval, completed with success, a person having approved its run, which ran (staleHead).
func (h *harness) approvedOnGitHub(pull fakePull) {
	h.t.Helper()
	approved := checkSuite(900, "completed", "success", githubActionsApp, "2026-11-05T03:05:00Z")
	approved["head_sha"] = pull.sha
	approved["latest_check_runs_count"] = 1
	approved["pull_requests"] = []any{}
	h.github.setCheckSuites(gitHubRepository, pull.sha, approved)
}

// wantRepairs fails the test unless the process logged exactly one repair line for each of pulls of
// the harness's repository, and no other.
func wantRepairs(t *testing.T, h *harness, pulls ...fakePull) {
	t.Helper()
	want := make([]string, 0, len(pulls))
	for _, pull := range pulls {
		want = append(want, fmt.Sprintf("%s#%d@%s", gitHubRepository, pull.number, pull.sha))
	}
	var got []string
	for _, line := range h.lines(repairedLine) {
		got = append(got, fmt.Sprintf("%v#%v@%v", line["repository"], line["pr"], line["sha"]))
	}
	slices.Sort(want)
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Errorf("the process logged the repairs %v, want exactly %v", got, want)
	}
}

// A process that starts with no waits repairs the CI records of completed heads and records a
// completed CI-results run in its first pass, even behind more heads with no CI at all than its
// bound reads, more held heads than it reads, and a 72-day sweep of more CI-results runs than its
// share of the bound lists. The preceding process reads completed fork heads no webhook marked,
// leaving each unread and waiting; a restart forgets those waits. Before the restarted process's
// first pass, as many heads as it held are pushed with no record and no CI at all, each event newer
// than every other head's. Four completed heads have a record that lacks what GitHub holds, each
// event older than every held head's: the witness, a head with no record, the oldest; a head whose
// record carries nothing, an earlier process's read while its run ran, in progress and with no
// webhook mark; a head whose marked record carries it while it holds its run in progress; and a
// head whose marked record carries it on GitHub Actions' suite alone, waiting for a person to
// approve its run. GitHub lists each one's run completed, and the last one's suite approved. The
// restarted process's first pass runs one Interval after the restart, as its loop first ticks,
// asks GitHub in one query for the CI rollup of every head whose record does not carry it and of
// the two carried heads, whose records wait on an end, takes up the heads whose CI concluded
// before the heads with no CI -- among them the head with no record first, then the records that
// wait on an end, then the held heads -- reads the carried heads whose CI concluded rather than
// stamping them, and begins its CI-results runs where its heads leave the rest of its bound to
// them (CIResultsShare). The run is the oldest CI-results run created in the hour before the
// restart, 59 minutes before it, with no read recorded, ahead of 12 more with none, more than the
// runs' share of the bound reads at a call each five seconds; the sweep's older windows hold a run
// with no read in its oldest window and 150 runs whose reads an earlier process recorded. The first
// pass writes the four completed heads' records and the run's result and ends in its listing of
// the hour, so the oldest window's run has no read after it, and a later pass records that run and
// asks for no rollup. The control is the start order alone, which takes up the heads with no record
// first, newest first, then the rest, newest first, and stamps a carried head with no read: its
// first pass spends its bound on the no-CI heads and leaves the four completed heads unread. A pass
// that takes the newest event first with no start read, that lists a new process's runs as a sweep
// alone, oldest window first, or that lists the hour before its runs began rather than the hour
// before the restart, leaves the witness unread or the run unlisted.
func TestAProcessThatStartsBehindAHeldBacklogRepairsACompletedHeadAndRecordsACIResultsRunInItsFirstPass(t *testing.T) {
	t.Parallel()
	h := newHarness(t, verdictAppID)
	runs := newCIResultsRuns(t, h)
	h.besideAListenerThatMarksRecords()

	const backlogPace = 5 * time.Second
	held := int(Interval/(2*backlogPace)) + 10
	for i := range held {
		pull := head(int64(100 + i))
		h.seedHead(gitHubRepository, pull.number, pull.sha, "open", longAgo)
		h.github.setCheckRuns(gitHubRepository, pull.sha,
			atHead(gitHubRepository, pull.sha, checkRun(int64(1000+i), "ci-ok", "completed", "success", otherApp, "2026-11-05T03:01:00Z")))
	}

	h.pass()
	if waiting := number(t, h.passLine(), "heads_waiting"); waiting != held {
		t.Fatalf("the preceding process left %d heads waiting, want the whole backlog of %d", waiting, held)
	}

	h.restart()
	restarted := h.ciClock.Now()
	h.logs = &syncBuffer{}
	h.reconciler.Logger = slog.New(slog.NewJSONHandler(h.logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	h.reconciler.Pace = backlogPace
	h.reconciler.PassTimeout = Interval
	h.pacedBound()
	paced := h.bound.Now()
	// The restarted process's loop first runs a pass one Interval after the restart, as
	// cmd/dispatch's loop first ticks, on a clock its paced bound moves from paced on, so the pass
	// begins its CI-results runs where the heads' share of its bound ends.
	h.reconciler.now = func() time.Time { return restarted.Add(Interval + h.bound.Now().Sub(paced)) }

	h.seedHead(gitHubRepository, 7, headSHA, "open", longAgo.Add(-time.Hour))
	h.github.setCheckRuns(gitHubRepository, headSHA,
		checkRun(1, "ci-ok", "completed", "success", otherApp, "2026-11-05T03:01:00Z"))
	if state := h.stateAt(gitHubRepository, 7, headSHA); state != nil {
		t.Fatalf("the completed witness already has a CI record before the new process's first pass: %+v", state)
	}
	// The three stale records, each event between the witness's and the held backlog's. The held
	// heads' records carry nothing and their CI concluded too, so they are of the same rollup class,
	// and they are newer: the stale records come first within that class because each waits on an
	// end (a run in progress, a suite that holds the head), carried or not.
	uncarried, runningCarried, approvalCarried := head(300), head(301), head(302)
	h.staleHead(uncarried, longAgo.Add(-15*time.Minute), h.runningRecord())
	h.staleHead(runningCarried, longAgo.Add(-30*time.Minute), h.marked(h.runningRecord()))
	h.staleHead(approvalCarried, longAgo.Add(-45*time.Minute), h.marked(h.approvalRecord()))
	h.approvedOnGitHub(approvalCarried)
	// The no-CI backlog: as many heads as the preceding process held, with no record and no check
	// run, check suite or status at all, each event newer than every other head's.
	noCI := make([]int64, 0, held)
	for i := range held {
		pull := head(int64(200 + i))
		h.seedHead(gitHubRepository, pull.number, pull.sha, "open", longAgo.Add(time.Hour+time.Duration(i)*time.Minute))
		noCI = append(noCI, pull.number)
	}
	// The sweep's older windows: run 6000 completed with no read, the oldest of them, then 150 runs
	// an earlier process read, one each 11 hours from 71 days before the restart.
	const oldest, swept = int64(6000), 150
	runs.addAt(oldest, "completed", restarted.Add(-71*24*time.Hour-12*time.Hour))
	for i := range swept {
		id := int64(6001 + i)
		runs.addAt(id, "completed", restarted.Add(-71*24*time.Hour+time.Duration(i)*11*time.Hour))
		h.readByAnEarlierProcess(id)
	}
	// The hour before the restart: run 8001, 59 minutes before it, then hourRuns more with no read,
	// one each 4 minutes from 50 minutes before it, more than the runs' share of the first pass
	// reads, so that pass's listing of the hour ends at its bound before the sweep begins.
	const hourRuns = 12
	runs.addAt(8001, "completed", restarted.Add(-59*time.Minute))
	for i := range hourRuns {
		runs.addAt(int64(8002+i), "completed", restarted.Add(-50*time.Minute+time.Duration(i)*4*time.Minute))
	}
	for _, id := range []int64{oldest, 8001} {
		if stored, found := h.readOf(id); found {
			t.Fatalf("CI-results run %d already has a read before the new process's first pass: %+v", id, stored)
		}
	}
	settlements := h.subscribe()

	from := h.github.count()
	h.pass()

	state := h.stateAt(gitHubRepository, 7, headSHA)
	if state == nil {
		t.Errorf("the new process's first pass left the completed witness without a CI record")
	} else if check := state.Checks["ci-ok"]; check.Status != "completed" || check.Conclusion != "success" {
		t.Errorf("the new process's first pass recorded ci-ok as %+v, want completed with success", check)
	}
	wantRunCompleted(t, h.stateAt(gitHubRepository, uncarried.number, uncarried.sha),
		"after the new process's first pass the head whose unmarked record held its run in progress")
	wantRunCompleted(t, h.stateAt(gitHubRepository, runningCarried.number, runningCarried.sha),
		"after the new process's first pass the head whose marked record held its run in progress")
	approved := h.stateAt(gitHubRepository, approvalCarried.number, approvalCarried.sha)
	wantRunCompleted(t, approved, "after the new process's first pass the head whose marked record held a suite waiting for approval")
	if approved != nil && approved.Suites["900"].Conclusion != "success" {
		t.Errorf("after the new process's first pass the head approved on GitHub records suite 900 as %+v, want it completed with success", approved.Suites["900"])
	}
	if stored, found := h.readOf(8001); !found || stored.Outcome != specresults.ReadRecorded {
		t.Errorf("the new process's first pass left CI-results run 8001 with outcome %q, found %t; want %q", stored.Outcome, found, specresults.ReadRecorded)
	}
	if stored, found := h.readOf(oldest); found {
		t.Errorf("the new process's first pass read CI-results run %d, in the sweep's oldest window: %+v; want it left to a later pass", oldest, stored)
	}
	line := h.passLine()
	if line["deadline_reached"] != true {
		t.Errorf("the new process's first pass reached its deadline = %v, want true", line["deadline_reached"])
	}
	if read := number(t, line, "heads"); read >= held+1 {
		t.Errorf("the new process's first pass read %d heads, want fewer than the no-CI backlog and the witness, %d, and so fewer than the backlogs together",
			read, held+1)
	}

	// The start read inspects every head: it finds the no-CI backlog's records and the witness's
	// missing, the held backlog's and the uncarried head's carrying nothing, and the two marked
	// records carrying their heads.
	wantStartMissing(t, h, append(noCI, 7)...)
	for _, line := range h.lines(startMissingLine) {
		if line["pr"] == float64(7) && (line["repository"] != gitHubRepository || line["sha"] != headSHA) {
			t.Errorf("the witness's start line is %v, want %s#7 at %s", line, gitHubRepository, headSHA)
		}
	}
	wantStartCounts(t, startSummary(t, h), 2*held+4, held+1, held+1, true)
	// The query asks for the rollup of every head, the two carried heads among them since their
	// records wait on an end: the held backlog's and the four completed heads' concluded, and the
	// no-CI backlog has none. One installation holds them all, so a query of each 100 heads.
	asked := 2*held + 4
	queries := (asked + 99) / 100
	rollups := startRollups(t, h)
	wantRollups(t, rollups, rollupCounts{heads: asked, queries: queries, concluded: held + 4, none: held})
	if failure, named := rollups["error"]; named {
		t.Errorf("the rollups line names the error %v, want none: GitHub answered the query", failure)
	}
	if queried := len(h.github.sincePath(from, graphQLPath)); queried != queries {
		t.Errorf("the new process's first pass sent GitHub %d GraphQL queries, want %d for the %d heads of its one installation", queried, queries, asked)
	}
	wantRepairs(t, h, fakePull{number: 7, sha: headSHA}, uncarried, runningCarried, approvalCarried)
	logs := h.logs.String()
	summaryAt := strings.Index(logs, startSummaryLine)
	repairAt := strings.Index(logs, repairedLine)
	if summaryAt < 0 || repairAt < 0 || summaryAt >= repairAt {
		t.Errorf("the start summary at %d must precede the repair line at %d", summaryAt, repairAt)
	}

	// The passes after the first take up the heads it left, the no-CI backlog among them, each to
	// the heads' share of its bound, and read in the rest of it the runs the first left: the rest of
	// the hour, then the sweep from its oldest window, whose run one of them records. None of them
	// reads the start again or asks for a rollup.
	const laterPasses = 4
	from = h.github.count()
	passes := 0
	for passes < laterPasses {
		h.pass()
		passes++
		if stored, found := h.readOf(oldest); found && stored.Outcome == specresults.ReadRecorded {
			break
		}
	}
	if stored, found := h.readOf(oldest); !found || stored.Outcome != specresults.ReadRecorded {
		t.Errorf("after %d more passes of the new process CI-results run %d, in the sweep's oldest window, has outcome %q, found %t; want %q",
			passes, oldest, stored.Outcome, found, specresults.ReadRecorded)
	}
	if missing := h.lines(startMissingLine); len(missing) != held+1 {
		t.Errorf("after %d more passes the new process logged %d start lines for missing records, want still %d", passes, len(missing), held+1)
	}
	if summaries := h.lines(startSummaryLine); len(summaries) != 1 {
		t.Errorf("after %d more passes the new process logged %d start summaries, want still one", passes, len(summaries))
	}
	if lines := h.lines(startRollupsLine); len(lines) != 1 {
		t.Errorf("after %d more passes the new process logged %d rollups lines, want still one", passes, len(lines))
	}
	if queried := len(h.github.sincePath(from, graphQLPath)); queried != 0 {
		t.Errorf("the new process's %d passes after its first sent GitHub %d GraphQL queries, want none: only the first pass asks for rollups", passes, queried)
	}

	if t.Failed() {
		return
	}
	settled := h.settlement(settlements, "after the new process's first pass")
	if settled.Number != pullNumber || settled.SHA != headSHA {
		t.Errorf("the settlement is of %s at %s, want %s at %s", settled.Number, settled.SHA, pullNumber, headSHA)
	}
	if settled.Failed.Count != 0 {
		t.Errorf("settlement = %+v, want no failed checks", settled)
	}
}

// A process that starts behind more records than its bound reads, each up to date, reads first the
// older records that wait on an end, carried or not. The preceding process reads completed fork
// heads no webhook marked and leaves each unread and waiting, their records holding what GitHub
// lists, so a read of one writes nothing; a restart forgets those waits, and they are more than the
// restarted process's first pass reads in its bound. Behind them, older, are two stale records of a
// run GitHub lists completed, each holding it in progress: one marked, which carries its head, and
// one unmarked, which carries nothing. No head lacks its record. The first pass asks GitHub for the
// rollup of every head, the carried stale one among them since its record waits on an end, reads
// the two stale heads first, the carried one rather than stamping it, writes both runs completed
// and logs a repair line for each. The control is the start order alone, which takes up the newer
// records first, spends its bound on them, and stamps the carried stale head with no read.
func TestAProcessThatStartsBehindMoreRecordsThanItsBoundReadsRepairsTheOlderRecordsThatWaitOnAnEnd(t *testing.T) {
	t.Parallel()
	h := newHarness(t, verdictAppID)
	h.besideAListenerThatMarksRecords()

	const backlogPace = 5 * time.Second
	// More records than the first pass's whole bound reads, at two requests a head.
	recorded := int(Interval/backlogPace) + 10
	for i := range recorded {
		pull := head(int64(100 + i))
		h.seedHead(gitHubRepository, pull.number, pull.sha, "open", longAgo)
		h.github.setCheckRuns(gitHubRepository, pull.sha,
			atHead(gitHubRepository, pull.sha, checkRun(int64(1000+i), "ci-ok", "completed", "success", otherApp, "2026-11-05T03:01:00Z")))
	}

	h.pass()
	if waiting := number(t, h.passLine(), "heads_waiting"); waiting != recorded {
		t.Fatalf("the preceding process left %d heads waiting, want all %d it recorded", waiting, recorded)
	}

	h.restart()
	h.logs = &syncBuffer{}
	h.reconciler.Logger = slog.New(slog.NewJSONHandler(h.logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	h.reconciler.Pace = backlogPace
	h.reconciler.PassTimeout = Interval
	h.pacedBound()
	carried, uncarried := head(301), head(302)
	h.staleHead(carried, longAgo.Add(-time.Hour), h.marked(h.runningRecord()))
	h.staleHead(uncarried, longAgo.Add(-2*time.Hour), h.runningRecord())

	from := h.github.count()
	h.pass()

	wantRunCompleted(t, h.stateAt(gitHubRepository, carried.number, carried.sha),
		"after the new process's first pass the head whose marked record held its run in progress")
	wantRunCompleted(t, h.stateAt(gitHubRepository, uncarried.number, uncarried.sha),
		"after the new process's first pass the head whose unmarked record held its run in progress")
	if asked := len(h.github.sincePath(from, runsOf(carried))); asked != 1 {
		t.Errorf("the new process's first pass read the check runs of the head whose marked record held its run in progress %d times, want once rather than stamping it", asked)
	}
	wantRepairs(t, h, carried, uncarried)
	line := h.passLine()
	if line["deadline_reached"] != true {
		t.Errorf("the new process's first pass reached its deadline = %v, want true", line["deadline_reached"])
	}
	if read := number(t, line, "heads"); read >= recorded {
		t.Errorf("the new process's first pass read %d heads, want fewer than the %d up-to-date records", read, recorded)
	}
	// The start read finds every head's record: the up-to-date ones and the unmarked stale one
	// carrying nothing, and the marked stale one carrying its head.
	wantStartMissing(t, h)
	wantStartCounts(t, startSummary(t, h), recorded+2, 0, recorded+1, true)
	asked := recorded + 2
	queries := (asked + 99) / 100
	rollups := startRollups(t, h)
	wantRollups(t, rollups, rollupCounts{heads: asked, queries: queries, concluded: asked})
	if failure, named := rollups["error"]; named {
		t.Errorf("the rollups line names the error %v, want none: GitHub answered the query", failure)
	}
	if queried := len(h.github.sincePath(from, graphQLPath)); queried != queries {
		t.Errorf("the new process's first pass sent GitHub %d GraphQL queries, want %d for the %d heads of its one installation", queried, queries, asked)
	}
}

// A rollup query GitHub does not answer leaves a new process's first pass in the start order, and
// the pass drops no head. Three heads have records that do not carry them, and the pass has no
// bound, so it takes up all three: A, with no record and no CI at all, the newest event; B, a
// completed head with no record, older; and C, a completed head whose record a read wrote while its
// run ran, in progress and with no webhook mark, which GitHub lists completed, the oldest. Where
// GitHub answers the query with a 502 or with its rate limit, the pass reads A, B and C in the
// start order -- the heads with no record first, newest first, then the rest -- reads all three
// with no failure, writes B's and C's completed runs, and its rollups line counts every head unread
// and names the failure. Where GitHub refuses B's rollup alone, answering it null with a FORBIDDEN
// entry against its path, as it answers a token that cannot read checks, B's rollup is unread
// rather than null: the pass reads C, whose CI concluded, then B, then A, which has no CI, and the
// line counts B unread and names GitHub's refusal. The control is GitHub answering the query: the
// pass reads the completed heads first, B then C, and A, which has no CI, last, and the line
// counts no head unread and names no error.
func TestARollupQueryThatFailsLeavesTheFirstPassInTheStartOrderAndDropsNoHead(t *testing.T) {
	t.Parallel()
	noCI, completed, uncarried := head(401), head(402), head(403)
	startOrder := []int64{noCI.number, completed.number, uncarried.number}
	for _, row := range []struct {
		name string
		// answer makes GitHub answer the rollup query as the row says; nil leaves the stand-in's
		// route to answer it.
		answer  func(*fakeGitHub)
		order   []int64
		rollups rollupCounts
		// failed says the rollups line names the query's failure, limit that the failure it names
		// is GitHub's rate limit, and names a word the failure it names holds.
		failed, limit bool
		names         string
	}{{
		name:    "GitHub answers the query 502",
		answer:  func(g *fakeGitHub) { g.answerStatus(graphQLPath, http.StatusBadGateway) },
		order:   startOrder,
		rollups: rollupCounts{heads: 3, queries: 1, unread: 3},
		failed:  true,
	}, {
		name:    "GitHub answers the query with its rate limit",
		answer:  func(g *fakeGitHub) { g.rateLimitNext(graphQLPath) },
		order:   startOrder,
		rollups: rollupCounts{heads: 3, queries: 1, unread: 3},
		failed:  true,
		limit:   true,
	}, {
		name:    "GitHub refuses B's rollup",
		answer:  func(g *fakeGitHub) { g.refuseRollup(gitHubRepository, completed.sha) },
		order:   []int64{uncarried.number, completed.number, noCI.number},
		rollups: rollupCounts{heads: 3, queries: 1, concluded: 1, none: 1, unread: 1},
		failed:  true,
		names:   "FORBIDDEN",
	}, {
		name:    "GitHub answers the query",
		order:   []int64{completed.number, uncarried.number, noCI.number},
		rollups: rollupCounts{heads: 3, queries: 1, concluded: 2, none: 1},
	}} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t, verdictAppID)
			h.github.setRepository(gitHubRepository, gitHubRepository, repositoryID)
			h.staleHead(uncarried, longAgo, h.runningRecord())
			h.seedHead(gitHubRepository, completed.number, completed.sha, "open", longAgo.Add(time.Hour))
			h.seedHead(gitHubRepository, noCI.number, noCI.sha, "open", longAgo.Add(2*time.Hour))
			h.github.setCheckRuns(gitHubRepository, completed.sha,
				atHead(gitHubRepository, completed.sha, checkRun(2, "ci-ok", "completed", "success", otherApp, "2026-11-05T03:01:00Z")))
			if row.answer != nil {
				row.answer(h.github)
			}

			h.pass()

			if order := h.firstRunReads(0, noCI, completed, uncarried); !slices.Equal(order, row.order) {
				t.Errorf("the first pass read the check runs of pull requests %v in that order, want %v", order, row.order)
			}
			if line := h.passLine(); number(t, line, "heads") != 3 || number(t, line, "heads_failed") != 0 {
				t.Errorf("the first pass line is %v, want all three heads read and none failed", line)
			}
			wantRunCompleted(t, h.stateAt(gitHubRepository, completed.number, completed.sha), "the completed head with no record")
			wantRunCompleted(t, h.stateAt(gitHubRepository, uncarried.number, uncarried.sha), "the completed head whose record held its run in progress")
			wantStartMissing(t, h, noCI.number, completed.number)
			wantStartCounts(t, startSummary(t, h), 3, 2, 1, true)
			rollups := startRollups(t, h)
			wantRollups(t, rollups, row.rollups)
			if rollups == nil {
				return
			}
			failure, named := rollups["error"]
			text, _ := failure.(string)
			lower := strings.ToLower(text)
			switch {
			case !row.failed && named:
				t.Errorf("the rollups line names the error %v, want none: GitHub answered the query", failure)
			case row.failed && text == "":
				t.Errorf("the rollups line is %v, want it to name the query's failure", rollups)
			case row.limit && !strings.Contains(lower, "rate limit") && !strings.Contains(lower, "rate-limit"):
				t.Errorf("the rollups line's error is %q, want it to name GitHub's rate limit", text)
			case row.names != "" && !strings.Contains(text, row.names):
				t.Errorf("the rollups line's error is %q, want it to name %s", text, row.names)
			}
		})
	}
}

// Rollup queries ignore REST primary limits on the installation and limits on individual REST
// windows, but stop for a limit shared across the installation's transports.
func TestARollupReadObeysOnlySharedLimitsOnTheInstallation(t *testing.T) {
	t.Parallel()
	noCI, completed, uncarried := head(411), head(412), head(413)
	for _, row := range []struct {
		name     string
		window   bool
		restHeld bool
		record   func(*ratelimit.Store, context.Context, string, time.Duration, githubrate.Cause) (limitstate.Limit, error)
		cause    githubrate.Cause
		rollups  rollupCounts
	}{
		{
			name:    "a REST window's row",
			window:  true,
			record:  (*ratelimit.Store).Record,
			cause:   githubrate.CausePrimaryLimit,
			rollups: rollupCounts{heads: 3, queries: 1, concluded: 2, none: 1},
		},
		{
			name:     "a REST primary limit on the installation",
			restHeld: true,
			record:   (*ratelimit.Store).RecordRESTPrimary,
			cause:    githubrate.CausePrimaryLimit,
			rollups:  rollupCounts{heads: 3, queries: 1, concluded: 2, none: 1},
		},
		{
			name:     "a limit shared across the installation's transports",
			restHeld: true,
			record:   (*ratelimit.Store).Record,
			cause:    githubrate.CauseSecondaryLimit,
			rollups:  rollupCounts{heads: 3, unread: 3},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t, verdictAppID)
			h.github.setRepository(gitHubRepository, gitHubRepository, repositoryID)
			h.staleHead(uncarried, longAgo, h.runningRecord())
			h.seedHead(gitHubRepository, completed.number, completed.sha, "open", longAgo.Add(time.Hour))
			h.seedHead(gitHubRepository, noCI.number, noCI.sha, "open", longAgo.Add(2*time.Hour))
			h.github.setCheckRuns(gitHubRepository, completed.sha,
				atHead(gitHubRepository, completed.sha, checkRun(2, "ci-ok", "completed", "success", otherApp, "2026-11-05T03:01:00Z")))
			scope := githubapp.InstallationScope(h.github.installationID())
			if row.window {
				scope = githubapp.WindowScope(scope, "core", time.Now().Add(time.Hour))
			}
			if _, err := row.record(h.reconciler.Limits, h.ctx, scope, time.Hour, row.cause); err != nil {
				t.Fatalf("record a limit under %s: %v", scope, err)
			}
			from := h.github.count()

			h.pass()

			rollups := startRollups(t, h)
			wantRollups(t, rollups, row.rollups)
			failure, _ := rollups["error"].(string)
			if row.rollups.queries == 0 {
				if !strings.Contains(failure, "rate limit on "+scope) || !strings.Contains(failure, rollupsRead) {
					t.Errorf("the rollups line's error is %q, want the limit on %s ending the %s", failure, scope, rollupsRead)
				}
			} else if strings.Contains(failure, "rate limit") {
				t.Errorf("the rollups line's error is %q, want no rate limit", failure)
			}
			if queried := len(h.github.sincePath(from, graphQLPath)); queried != row.rollups.queries {
				t.Errorf("the first pass sent GitHub %d GraphQL queries, want %d", queried, row.rollups.queries)
			}
			if row.restHeld {
				for _, read := range []fakePull{noCI, completed, uncarried} {
					if asked := h.github.sincePath(from, runsOf(read)); len(asked) != 0 {
						t.Errorf("the first pass read the check runs of pull request %d %d times inside the installation's limit, want none", read.number, len(asked))
					}
				}
			}
		})
	}
}

// A new process's first pass reads a lone carried head whose record waits on an end GitHub's CI
// rollup says has come, rather than stamping it. Beside a listener that marks records, the only
// head an event left unread has a marked record that holds its run in progress, which carries the
// head, and GitHub lists that run completed. The restarted process's first pass asks GitHub in one
// query for the rollup of that head alone, reads the head's check runs once, writes the run
// completed and logs a repair line for it. The control is a first pass that asks for no rollup
// where it has fewer than two heads to ask about, which stamps the carried head with no read and
// leaves its run in progress.
func TestAProcessWhoseOnlyUnreadHeadIsCarriedAndWaitsOnAnEndReadsItInItsFirstPass(t *testing.T) {
	t.Parallel()
	h := newHarness(t, verdictAppID)
	h.besideAListenerThatMarksRecords()

	h.restart()
	h.logs = &syncBuffer{}
	h.reconciler.Logger = slog.New(slog.NewJSONHandler(h.logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	carried := head(301)
	h.staleHead(carried, longAgo, h.marked(h.runningRecord()))

	from := h.github.count()
	h.pass()

	if queried := len(h.github.sincePath(from, graphQLPath)); queried != 1 {
		t.Errorf("the new process's first pass sent GitHub %d GraphQL queries, want one for its one carried head whose record waits on an end", queried)
	}
	if asked := len(h.github.sincePath(from, runsOf(carried))); asked != 1 {
		t.Errorf("the new process's first pass read the check runs of the head whose marked record held its run in progress %d times, want once rather than stamping it", asked)
	}
	wantRunCompleted(t, h.stateAt(gitHubRepository, carried.number, carried.sha),
		"after the new process's first pass the head whose marked record held its run in progress")
	wantRepairs(t, h, carried)
	// The start read finds the head's record, which carries it.
	wantStartMissing(t, h)
	wantStartCounts(t, startSummary(t, h), 1, 0, 0, true)
	rollups := startRollups(t, h)
	wantRollups(t, rollups, rollupCounts{heads: 1, queries: 1, concluded: 1})
	if failure, named := rollups["error"]; named {
		t.Errorf("the rollups line names the error %v, want none: GitHub answered the query", failure)
	}
}

// settlerReader is a reader of the harness's CI bucket opened as the check states settler's is
// (cmd/dispatch's ciRecordReaders): it folds every key of a head under any case of its
// repository's name.
func (h *harness) settlerReader() *cistore.Reader {
	h.t.Helper()
	reader, err := cistore.OpenReader(h.bus.Connection(), h.bus.JS(), cistore.WithSettlerLookup(), cistore.WithReaderClock(clocktest.TimeoutsAtGiveUp(h.t, h.ciClock)))
	if err != nil {
		h.t.Fatalf("open a settler's reader of the CI bucket: %v", err)
	}
	return reader
}

// wantFoldedRun fails the test unless reader, asked under the harness's repository, folds ci-ok of
// pull's head to run runningRunID in status with conclusion.
func wantFoldedRun(t *testing.T, h *harness, reader *cistore.Reader, pull fakePull, status, conclusion, when string) {
	t.Helper()
	st, held, err := reader.Head(h.ctx, gitHubOwner, gitHubName, strconv.FormatInt(pull.number, 10), pull.sha)
	if check := st.Checks["ci-ok"]; err != nil || !held || check.CheckRunID != runningRunID || check.Status != status || check.Conclusion != conclusion {
		t.Errorf("%s the settler's reader folds ci-ok of #%d to %+v, held %t (%v); want run %d %s with conclusion %q",
			when, pull.number, check, held, err, runningRunID, status, conclusion)
	}
}

// A new process's first pass reads a head whose marked record of a finished run hides a newer run
// of the same check that a record no listener asks a read of holds in progress, and so repairs the
// CI the check states settler reads once GitHub has finished that run and its end webhook was lost.
// Beside a listener that marks records, the only head an event left unread has a marked record,
// under the name GitHub gives the repository, of ci-ok's run 1, finished, and an unmarked record of
// its run runningRunID in progress under the row's lower-cased spelling, which an earlier read
// wrote, and GitHub lists that run completed. The settler's reader folds the run in progress. The
// first pass's start read counts records one at a time, finds the marked record carrying the head
// and waiting on nothing, and asks GitHub for no rollup; the look before the read (cistore's
// CarriesHead) answers the head uncarried, so the pass reads its check runs once and writes the run
// completed, the settler's reader then folds it completed, and the head is stamped read. The
// control is a look that folds nothing, which stamps the head with no read and leaves the settler's
// fold in progress.
func TestAProcessReadsAHeadWhoseFinishedMarkedRecordHidesANewerRunningRunInItsFirstPass(t *testing.T) {
	t.Parallel()
	h := newHarness(t, verdictAppID)
	h.besideAListenerThatMarksRecords()

	h.restart()
	h.logs = &syncBuffer{}
	h.reconciler.Logger = slog.New(slog.NewJSONHandler(h.logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	pull := head(311)
	h.staleHead(pull, longAgo, h.marked(h.completedRecord()))
	h.putRecordAt(rowOwner, rowName, pull, h.runningRecord())
	settler := h.settlerReader()
	wantFoldedRun(t, h, settler, pull, "in_progress", "", "before the first pass")

	from := h.github.count()
	h.pass()

	if asked := len(h.github.sincePath(from, runsOf(pull))); asked != 1 {
		t.Errorf("the first pass read the check runs of the head whose finished marked record hides a running run %d times, want once", asked)
	}
	if queried := len(h.github.sincePath(from, graphQLPath)); queried != 0 {
		t.Errorf("the first pass sent GitHub %d GraphQL queries, want none: the start read finds the marked record carrying the head and waiting on nothing", queried)
	}
	wantFoldedRun(t, h, settler, pull, "completed", "success", "after the first pass")
	if read := h.ciReadSHA(gitHubRepository, pull.number); read != pull.sha {
		t.Errorf("the head whose read repaired its CI is stamped read at %q, want %q", read, pull.sha)
	}
	wantStartMissing(t, h)
	wantStartCounts(t, startSummary(t, h), 1, 0, 0, true)
}

// A new process's first pass reads the CI rollups of its heads within a share of the pass's period
// of its own, and its first failed query ends that read (RollupShare), so a GitHub slow to answer
// the queries, or failing them, leaves the heads the rest of their share of the bound. The process
// starts behind UnreadPerPass heads with no record and no CI at all, of one installation, so its
// read of their rollups takes five queries; its first pass is bound as a deployment's is, at one
// Interval and a pace of five seconds, one Interval after the restart, and the CI-results runs it
// reads in its share of the bound include run 8001, created 59 minutes before the restart, with no
// read recorded. GitHub takes five seconds of the pass's clock over each query and answers it 502;
// or takes fifteen seconds, or nine and a half, and answers it; or answers each at once with no
// field and an errors entry that names none, which fails the whole query. A query that fails ends
// the read, and a query whose wait after the query before it would pass the read's share, or whose
// pause after that wait ends past it, is not sent: either way the pass sends GitHub one
// query, its rollups line counts unread every head that query did not class and names the failure
// that ended the read, the share where the share did, and the pass reads at least 20 heads, the
// newest head the read left unread first, and records run 8001. The controls are a read that goes
// on past a failed query, which sends a second query after a 502 at five seconds, its wait of 25
// seconds inside the share, and four more after the answer that names no field; a read that sends
// a query once its pause is over, which sends a second at nine and a half seconds, 62 seconds into
// the read; and a read with no share of its own, whose five queries at fifteen seconds, each after
// the first waiting five times the query before it, go past the whole bound and end the pass
// inside the read.
func TestARollupReadGitHubIsSlowToAnswerEndsWithinItsShareOfTheFirstPass(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		// took is how long GitHub takes over each query on the pass's clock, and status what it
		// answers each with, zero for its route's answer; answer, where it is not nil, makes
		// GitHub answer each query so.
		took   time.Duration
		status int
		answer func(*fakeGitHub)
		// classed is how many heads the one query sent classes, each with no CI; share says the
		// read's share of the bound ended it, and names a word the failure the line names holds.
		classed int
		share   bool
		names   string
	}{{
		name:   "GitHub answers each query 502 after five seconds",
		took:   5 * time.Second,
		status: http.StatusBadGateway,
	}, {
		name:    "GitHub answers each query after fifteen seconds",
		took:    15 * time.Second,
		classed: rollupsPerQuery,
		share:   true,
	}, {
		// The wait before the second query, 47.5 s, ends 57 s into the read, inside its share,
		// and the pause before that query, five seconds, at 62 s, past it.
		name:    "GitHub answers each query after nine and a half seconds",
		took:    9500 * time.Millisecond,
		classed: rollupsPerQuery,
		share:   true,
	}, {
		name: "GitHub answers each query with an errors entry that names no field",
		answer: func(g *fakeGitHub) {
			g.answerGraphQL(map[string]any{
				"data":   map[string]any{},
				"errors": []any{map[string]any{"message": "Something went wrong while executing your query."}},
			})
		},
		names: "Something went wrong",
	}} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t, verdictAppID)
			runs := newCIResultsRuns(t, h)
			h.restart()
			restarted := h.ciClock.Now()
			h.reconciler.Pace = 5 * time.Second
			h.reconciler.PassTimeout = Interval
			h.pacedBound()
			paced := h.bound.Now()
			h.reconciler.now = func() time.Time { return restarted.Add(Interval + h.bound.Now().Sub(paced)) }
			h.reconciler.GitHub = h.github.client(h.reconciler.Limits, githubapp.WithRateLimitClock(h.bound))
			h.github.atGraphQL(func() { h.bound.Advance(row.took) })
			if row.status != 0 {
				h.github.answerStatus(graphQLPath, row.status)
			}
			if row.answer != nil {
				row.answer(h.github)
			}
			// The heads, each event newer than the one before it, so the batch holds them newest
			// first, the last seeded first.
			pulls := make([]fakePull, UnreadPerPass)
			for i := range pulls {
				pulls[i] = head(int64(1000 + i))
				h.seedHead(gitHubRepository, pulls[i].number, pulls[i].sha, "open", longAgo.Add(time.Duration(i)*time.Minute))
			}
			runs.addAt(8001, "completed", restarted.Add(-59*time.Minute))

			from := h.github.count()
			h.pass()

			if queried := len(h.github.sincePath(from, graphQLPath)); queried != 1 {
				t.Errorf("the new process's first pass sent GitHub %d GraphQL queries, want one: the first query's end ends the read", queried)
			}
			rollups := startRollups(t, h)
			wantRollups(t, rollups, rollupCounts{heads: UnreadPerPass, queries: 1, none: row.classed, unread: UnreadPerPass - row.classed})
			if failure, _ := rollups["error"].(string); failure == "" {
				t.Errorf("the rollups line is %v, want it to name what ended the read", rollups)
			} else if row.share && !strings.Contains(failure, "bound") {
				t.Errorf("the rollups line's error is %q, want it to name the read's bound", failure)
			} else if row.names != "" && !strings.Contains(failure, row.names) {
				t.Errorf("the rollups line's error is %q, want it to name %s", failure, row.names)
			}
			if stored, found := h.readOf(8001); !found || stored.Outcome != specresults.ReadRecorded {
				t.Errorf("the new process's first pass left CI-results run 8001 with outcome %q, found %t; want %q", stored.Outcome, found, specresults.ReadRecorded)
			}
			// The heads' share of the bound is four fifths of Interval, 240 s (CIResultsShare). The
			// read spends row.took of it, or 62 s at nine and a half seconds a query with its wait
			// and pause, and a head with no CI two requests five seconds apart, 10 s, so some 18 to
			// 24 heads fit in the 178 s to 240 s left, and more after the CI-results runs.
			if read := number(t, h.passLine(), "heads"); read < 20 {
				t.Errorf("the new process's first pass read %d heads, want at least 20 in what the read of the rollups left of the heads' share", read)
			}
			// The read leaves unread every head its one query did not class, the newest of them
			// the batch's first after that query's heads, which the start order takes up first.
			newest := pulls[len(pulls)-1-row.classed]
			if order := h.firstRunReads(from, pulls...); len(order) == 0 || order[0] != newest.number {
				t.Errorf("the new process's first pass read first pull requests %v, want #%d first, the newest head the read left unread", order[:min(len(order), 3)], newest.number)
			}
		})
	}
}

func TestARollupQueryCanceledWaitingForItsSlotIsNotCounted(t *testing.T) {
	t.Parallel()
	h := newHarness(t, verdictAppID)
	h.github.setRepository(rowRepository, gitHubRepository, repositoryID)
	limits := waitingRollupSlot{Limits: h.reconciler.Limits, waiting: make(chan struct{})}
	r := h.reconciler
	r.GitHub = h.github.client(limits)
	token, err := r.GitHub.RepositoryToken(h.ctx, rowOwner, rowName)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(h.ctx)
	defer cancel()
	from := h.github.count()
	var c counts
	done := make(chan bool, 1)
	go func() {
		var read rollupRead
		batch := []rollupHead{{owner: rowOwner, name: rowName, sha: "head"}}
		_, more, _ := r.queryRollups(ctx, token, r.GitHub.TokenScope(token), batch, &c, &read)
		done <- more
	}()
	testwait.Receive(t, "the rollup read waiting to acquire a slot", limits.waiting)
	cancel()
	more := testwait.Receive(t, "the canceled rollup read returning", done)
	sent := len(h.github.sincePath(from, graphQLPath))
	if more || sent != 0 || c.queries != 0 {
		t.Fatalf("canceled slot wait: continue=%t, %d GitHub requests, %d queries counted; want false, zero, zero", more, sent, c.queries)
	}
}

type waitingRollupSlot struct {
	githubapp.Limits
	waiting chan struct{}
}

func (s waitingRollupSlot) TakeGraphQLSlot(ctx context.Context, _ int64, _ bool) (func(), error) {
	close(s.waiting)
	<-ctx.Done()
	return nil, ctx.Err()
}
