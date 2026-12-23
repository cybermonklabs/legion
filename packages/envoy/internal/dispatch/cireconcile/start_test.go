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

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/ratelimit"
	"github.com/sjawhar/envoy/internal/dispatch/specresults"
	"github.com/sjawhar/envoy/internal/testwait"
)

func (h *harness) pacedBound() {
	h.t.Helper()
	h.bound = clocktest.New(harnessStart)
	h.reconciler.passClock = pacedPassClock{
		checkedPassClock: checkedPassClock{Clock: h.bound, h: h},
		fake:             h.bound,
	}
}

type pacedPassClock struct {
	checkedPassClock
	fake *clocktest.Fake
}

func (c pacedPassClock) Sleep(ctx context.Context, d time.Duration) error {
	c.fake.Advance(d)
	return ctx.Err()
}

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

func wantRunCompleted(t *testing.T, state *cistore.State, what string) {
	t.Helper()
	if state == nil {
		t.Errorf("%s has no CI record", what)
	} else if check := state.Checks["ci-ok"]; check.Status != "completed" || check.Conclusion != "success" {
		t.Errorf("%s records ci-ok as %+v, want completed with success", what, check)
	}
}

func (h *harness) staleHead(pull fakePull, eventAt time.Time, st cistore.State) {
	h.t.Helper()
	h.seedHead(gitHubRepository, pull.number, pull.sha, "open", eventAt)
	h.putRecordAt(gitHubOwner, gitHubName, pull, st)
	h.github.setCheckRuns(gitHubRepository, pull.sha,
		atHead(gitHubRepository, pull.sha, checkRun(runningRunID, "ci-ok", "completed", "success", otherApp, "2026-11-05T03:06:00Z")))
}

func (h *harness) approvedOnGitHub(pull fakePull) {
	h.t.Helper()
	approved := checkSuite(900, "completed", "success", githubActionsApp, "2026-11-05T03:05:00Z")
	approved["head_sha"] = pull.sha
	approved["latest_check_runs_count"] = 1
	approved["pull_requests"] = []any{}
	h.github.setCheckSuites(gitHubRepository, pull.sha, approved)
}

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
	h.reconciler.now = func() time.Time { return restarted.Add(Interval + h.bound.Now().Sub(paced)) }

	h.seedHead(gitHubRepository, 7, headSHA, "open", longAgo.Add(-time.Hour))
	h.github.setCheckRuns(gitHubRepository, headSHA,
		checkRun(1, "ci-ok", "completed", "success", otherApp, "2026-11-05T03:01:00Z"))
	if state := h.stateAt(gitHubRepository, 7, headSHA); state != nil {
		t.Fatalf("the completed witness already has a CI record before the new process's first pass: %+v", state)
	}
	uncarried, runningCarried, approvalCarried := head(300), head(301), head(302)
	h.staleHead(uncarried, longAgo.Add(-15*time.Minute), h.runningRecord())
	h.staleHead(runningCarried, longAgo.Add(-30*time.Minute), h.marked(h.runningRecord()))
	h.staleHead(approvalCarried, longAgo.Add(-45*time.Minute), h.marked(h.approvalRecord()))
	h.approvedOnGitHub(approvalCarried)
	noCI := make([]int64, 0, held)
	for i := range held {
		pull := head(int64(200 + i))
		h.seedHead(gitHubRepository, pull.number, pull.sha, "open", longAgo.Add(time.Hour+time.Duration(i)*time.Minute))
		noCI = append(noCI, pull.number)
	}
	const oldest, swept = int64(6000), 150
	runs.addAt(oldest, "completed", restarted.Add(-71*24*time.Hour-12*time.Hour))
	for i := range swept {
		id := int64(6001 + i)
		runs.addAt(id, "completed", restarted.Add(-71*24*time.Hour+time.Duration(i)*11*time.Hour))
		h.readByAnEarlierProcess(id)
	}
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

	wantStartMissing(t, h, append(noCI, 7)...)
	for _, line := range h.lines(startMissingLine) {
		if line["pr"] == float64(7) && (line["repository"] != gitHubRepository || line["sha"] != headSHA) {
			t.Errorf("the witness's start line is %v, want %s#7 at %s", line, gitHubRepository, headSHA)
		}
	}
	wantStartCounts(t, startSummary(t, h), 2*held+4, held+1, held+1, true)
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

func TestAProcessThatStartsBehindMoreRecordsThanItsBoundReadsRepairsTheOlderRecordsThatWaitOnAnEnd(t *testing.T) {
	t.Parallel()
	h := newHarness(t, verdictAppID)
	h.besideAListenerThatMarksRecords()

	const backlogPace = 5 * time.Second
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

func TestARollupQueryThatFailsLeavesTheFirstPassInTheStartOrderAndDropsNoHead(t *testing.T) {
	t.Parallel()
	noCI, completed, uncarried := head(401), head(402), head(403)
	startOrder := []int64{noCI.number, completed.number, uncarried.number}
	for _, row := range []struct {
		name          string
		answer        func(*fakeGitHub)
		order         []int64
		rollups       rollupCounts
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

func TestARESTPrimaryLimitLeavesTheRollupQueryGoing(t *testing.T) {
	t.Parallel()
	noCI, completed, uncarried := head(411), head(412), head(413)
	for _, row := range []struct {
		name    string
		record  func(*ratelimit.Store, context.Context, string, time.Duration, ratelimit.Cause) (ratelimit.Limit, error)
		cause   ratelimit.Cause
		rollups rollupCounts
	}{{
		name:    "a REST primary limit",
		record:  (*ratelimit.Store).RecordRESTPrimary,
		cause:   githubrate.CausePrimaryLimit,
		rollups: rollupCounts{heads: 3, queries: 1, concluded: 2, none: 1},
	}, {
		name:    "a limit of another kind",
		record:  (*ratelimit.Store).Record,
		cause:   githubrate.CauseSecondaryLimit,
		rollups: rollupCounts{heads: 3, unread: 3},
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
			scope := githubapp.InstallationScope(h.github.installationID())
			if _, err := row.record(h.reconciler.Limits, h.ctx, scope, time.Hour, row.cause); err != nil {
				t.Fatalf("record a limit of %s: %v", scope, err)
			}

			h.pass()

			rollups := startRollups(t, h)
			wantRollups(t, rollups, row.rollups)
			if text, _ := rollups["error"].(string); (row.rollups.queries == 0) != strings.Contains(text, "rate limit") {
				t.Errorf("the rollups line's error is %q; want it to name the installation's rate limit only where the query was held", text)
			}
			if queried := len(h.github.sincePath(0, graphQLPath)); queried != row.rollups.queries {
				t.Errorf("the first pass sent GitHub %d GraphQL queries, want %d", queried, row.rollups.queries)
			}
			for _, read := range []fakePull{noCI, completed, uncarried} {
				if asked := h.github.sincePath(0, runsOf(read)); len(asked) != 0 {
					t.Errorf("the first pass read the check runs of pull request %d %d times inside the installation's limit, want none", read.number, len(asked))
				}
			}
		})
	}
}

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
	wantStartMissing(t, h)
	wantStartCounts(t, startSummary(t, h), 1, 0, 0, true)
	rollups := startRollups(t, h)
	wantRollups(t, rollups, rollupCounts{heads: 1, queries: 1, concluded: 1})
	if failure, named := rollups["error"]; named {
		t.Errorf("the rollups line names the error %v, want none: GitHub answered the query", failure)
	}
}

func (h *harness) settlerReader() *cistore.Reader {
	h.t.Helper()
	reader, err := cistore.OpenReader(h.bus.Connection(), h.bus.JS(), cistore.WithSettlerLookup())
	if err != nil {
		h.t.Fatalf("open a settler's reader of the CI bucket: %v", err)
	}
	return reader
}

func wantFoldedRun(t *testing.T, h *harness, reader *cistore.Reader, pull fakePull, status, conclusion, when string) {
	t.Helper()
	st, held, err := reader.Head(h.ctx, gitHubOwner, gitHubName, strconv.FormatInt(pull.number, 10), pull.sha)
	if check := st.Checks["ci-ok"]; err != nil || !held || check.CheckRunID != runningRunID || check.Status != status || check.Conclusion != conclusion {
		t.Errorf("%s the settler's reader folds ci-ok of #%d to %+v, held %t (%v); want run %d %s with conclusion %q",
			when, pull.number, check, held, err, runningRunID, status, conclusion)
	}
}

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

func TestARollupReadGitHubIsSlowToAnswerEndsWithinItsShareOfTheFirstPass(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		took    time.Duration
		status  int
		answer  func(*fakeGitHub)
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
			if read := number(t, h.passLine(), "heads"); read < 20 {
				t.Errorf("the new process's first pass read %d heads, want at least 20 in what the read of the rollups left of the heads' share", read)
			}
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
		_, more := r.queryRollups(ctx, token, r.GitHub.TokenScope(token), batch, &c, &read)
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
