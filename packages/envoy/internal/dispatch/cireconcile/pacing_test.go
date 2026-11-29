package cireconcile

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/ratelimit"
	"github.com/sjawhar/envoy/internal/testwait"
)

// head is one open pull request of the harness's repository as the tests below give it: pull
// request n at a head commit of its own, which is n written as the 40 hex characters a commit
// has. A test reads the number back out of the URLs the stand-in was asked for (headsAsked), so
// which heads a pass took, and in what order, is the stand-in's own log rather than the pass's
// word for it.
func head(number int64) fakePull {
	return fakePull{number: number, sha: fmt.Sprintf("%040x", number)}
}

// heads is the open pull requests 1..count, which a test gives a repository to fill more than
// one page of a query with: a query reads twenty heads, so 45 heads are three pages.
func heads(count int64) []fakePull {
	made := make([]fakePull, 0, count)
	for number := int64(1); number <= count; number++ {
		made = append(made, head(number))
	}
	return made
}

// headNumber is the pull request number head gave this commit, and false for a commit no head
// of these tests named, which is every other test's own head.
func headNumber(sha string) (int64, bool) {
	number, err := strconv.ParseInt(strings.TrimLeft(sha, "0"), 16, 64)
	if err != nil {
		return 0, false
	}
	return number, true
}

// runsOf is the path the stand-in lists one head's check runs at, which is the request a test
// holds to make GitHub slower than the pass's own bound (fakeGitHub.hold).
func runsOf(pull fakePull) string {
	return "/repos/" + gitHubRepository + "/commits/" + pull.sha + "/check-runs"
}

// suitesOf is the path the stand-in lists one head's check suites at, the second of the two
// reads a head read over REST takes: a limit answered there cuts the head short halfway
// through it.
func suitesOf(pull fakePull) string {
	return "/repos/" + gitHubRepository + "/commits/" + pull.sha + "/check-suites"
}

// headsAsked is the heads the stand-in was asked the check runs of since the request at from, in
// the order it was asked, each named by its pull request number. It is the order the pass took
// the heads it read over REST in, and it holds the head a bound cut off too: the stand-in logs a
// request before it answers it.
func (h *harness) headsAsked(from int) []int64 {
	h.t.Helper()
	var asked []int64
	for _, request := range h.github.received()[from:] {
		path, _, _ := strings.Cut(request.url, "?")
		commit, isRuns := strings.CutSuffix(path, "/check-runs")
		if !isRuns {
			continue
		}
		_, sha, named := strings.Cut(commit, "/commits/")
		if !named {
			continue
		}
		number, ok := headNumber(sha)
		if !ok {
			continue
		}
		asked = append(asked, number)
	}
	return asked
}

// text is one text field of the pass line, which every pass writes whether or not it read a
// head: an alarm reading the line must never have to tell a missing field from an empty one.
func text(t *testing.T, line map[string]any, name string) string {
	t.Helper()
	value, ok := line[name].(string)
	if !ok {
		t.Fatalf("the pass line has no %s: %v", name, line)
	}
	return value
}

// A pass that cannot read every page of every repository within its own bound ends on that
// bound cleanly: it logs the one line every pass logs, the line says the bound ended it and
// names the heads it did read, and nothing it never reached is named at WARN. The pass after it
// takes the cycle up at the page the bound cut off and reads to the last page of the order,
// where it ends -- a pass does not begin the order again -- and the pass after that one starts
// at the first page.
//
// This is what one pass in production could not do: 833 heads over 1,720 REST requests took 26
// minutes of a 5-minute interval and logged nothing until it was over, so the loop looked dead
// for 26 minutes and the pass held its lease for every one of them.
func TestAPassEndsOnItsBoundAndTheNextTakesTheCursorUpThere(t *testing.T) {
	t.Parallel()
	h := newHarness(t, reviewerAppID)
	h.seedProjectDefault(rowRepository)
	// Forty-five open pull requests are three pages of twenty, twenty and five.
	h.listHeads(heads(45)...)
	h.reconciler.PassTimeout = 2 * time.Second
	// GitHub never answers the second page within what the pass has left, so the pass's own
	// bound ends it there.
	h.github.holdQuery(gitHubRepository, 1)

	h.passCutByItsBound()

	line := h.passLine()
	if line["deadline_reached"] != true {
		t.Fatalf("the pass reports deadline_reached = %v, want true: its own bound ended it: %v", line["deadline_reached"], line)
	}
	if line["cycle_complete"] != false {
		t.Errorf("the pass reports cycle_complete = %v, want false: it read one page of three: %v", line["cycle_complete"], line)
	}
	if got := number(t, line, "heads"); got != pullsPerQuery {
		t.Errorf("the pass read %d heads, want the %d of the page it finished before its bound: %v", got, pullsPerQuery, line)
	}
	if got, want := text(t, line, "first_head"), gitHubRepository+"#1"; got != want {
		t.Errorf("the pass's first_head = %q, want %q: %v", got, want, line)
	}
	if got, want := text(t, line, "last_head"), gitHubRepository+"#20"; got != want {
		t.Errorf("the pass's last_head = %q, want %q: %v", got, want, line)
	}
	// The query the bound killed is the pass ending, not a page that failed: reading its heads
	// over REST would be the round trips this pass exists to be rid of.
	if h.logged("ci reconcile read a repository over REST") {
		t.Errorf("the pass read a repository over REST, although its own bound ended it:\n%s", h.logs.String())
	}
	if h.logged("ci reconcile skipped a repository") {
		t.Errorf("the pass skipped a repository, although its own bound ended it:\n%s", h.logs.String())
	}

	// GitHub answers that page again, and the pass after it starts where this one stopped.
	h.github.releaseQuery(gitHubRepository, 1)
	askedBefore := len(h.github.queriesAsked())

	h.pass()

	line = h.passLine()
	if got, want := text(t, line, "first_head"), gitHubRepository+"#21"; got != want {
		t.Errorf("the second pass's first_head = %q, want %q, the first head of the page the bound cut off: %v", got, want, line)
	}
	if line["cycle_complete"] != true {
		t.Errorf("the second pass reports cycle_complete = %v, want true: it reached the last page: %v", line["cycle_complete"], line)
	}
	if asked := h.pagesAsked(askedBefore, gitHubRepository); !slices.Equal(asked, []int{1, 2}) {
		t.Fatalf("the second pass asked for pages %v, want the two the first pass did not finish", asked)
	}

	// A pass that reached the end of the order does not read the first page again: the pass
	// after it does, at the start of the next cycle.
	askedBefore = len(h.github.queriesAsked())

	h.pass()

	if asked := h.pagesAsked(askedBefore, gitHubRepository); !slices.Equal(asked, []int{0, 1, 2}) {
		t.Fatalf("the pass after a whole cycle asked for pages %v, want it to begin the order again at the first", asked)
	}
}

// A run at a page a pass's bound stopped short of is recorded by the pass after it, and a pass
// that reaches the last page of the order ends there rather than reading the first page again.
func TestAPageThePassDidNotReachIsReadByTheNextPass(t *testing.T) {
	t.Parallel()
	h := newHarness(t, reviewerAppID)
	h.seedProjectDefault(rowRepository)
	h.listHeads(heads(45)...)
	h.reconciler.PassTimeout = 2 * time.Second
	// The run the first pass never reaches: it is at a head of the third page.
	late := head(41)
	h.github.setCheckRuns(gitHubRepository, late.sha,
		atHead(gitHubRepository, late.sha, checkRun(1, "ci-ok", "completed", "success", otherApp, "2026-11-05T03:01:00Z")),
	)
	h.github.holdQuery(gitHubRepository, 1)

	h.passCutByItsBound()

	if h.recordOf(late, 41) != nil {
		t.Fatalf("the first pass recorded a head of a page it never reached: %+v", h.recordOf(late, 41))
	}

	h.github.releaseQuery(gitHubRepository, 1)

	h.pass()

	state := h.recordOf(late, 41)
	if state == nil {
		t.Fatal("the pass after the cursor did not record the run at the page the bound cut off")
	}
	if _, held := state.Checks["ci-ok"]; !held {
		t.Fatalf("the record holds %+v, want the run of the page the first pass did not reach", state.Checks)
	}
}

// The gap between two REST requests is the REST work the pass expects divided into the share of
// its bound it may spend waiting, so a pass paces itself by the size of the job rather than by a
// fixed pause -- which is what made a pass of 1,681 requests take 26 minutes of a 5-minute
// interval. The work is the heads a query cannot answer whole, which are the only heads read
// over REST at all.
func TestTheGapComesFromTheWorkThePassExpects(t *testing.T) {
	t.Parallel()
	h := newHarness(t, reviewerAppID)
	clock := h.paceOnTheTestClock()
	h.seedProjectDefault(rowRepository)
	h.listHeads(head(7), head(8))
	h.github.refuseChecks(gitHubRepository, head(7).sha)
	h.github.refuseChecks(gitHubRepository, head(8).sha)
	// Five REST requests share nine tenths of the five-second bound: 900 ms per gap.
	h.reconciler.Pace = 2 * time.Second
	h.reconciler.PassTimeout = 5 * time.Second

	// The first pass of a process knows of no work yet and reads at the floor, which is the
	// fastest it is ever allowed to read; it is the pass that learns the two heads there are.
	h.pass()
	h.requireWaits(clock, 100*time.Millisecond, 100*time.Millisecond, 100*time.Millisecond, 100*time.Millisecond)

	if got, want := text(t, h.passLine(), "pace"), FastestRequestPace.String(); got != want {
		t.Fatalf("the first pass of the process paced itself at %s, want the floor %s: it knows of no work yet: %v",
			got, want, h.passLine())
	}

	h.pass()
	h.requireWaits(clock, 900*time.Millisecond, 900*time.Millisecond, 900*time.Millisecond, 900*time.Millisecond)

	// Two heads read over REST are two listings each, one page apiece, under the one repository
	// whose identity the pass reads: five requests. Nine tenths of the five-second bound is
	// 4.5 seconds, and 4.5 seconds over five requests is 900ms.
	line := h.passLine()
	if got, want := text(t, line, "pace"), (900 * time.Millisecond).String(); got != want {
		t.Errorf("the pass paced itself at %s, want %s: five REST requests over nine tenths of five seconds: %v", got, want, line)
	}
	if got := number(t, line, "heads_known"); got != 2 {
		t.Errorf("the pass reports %d heads known, want the 2 open heads of the repository: %v", got, line)
	}
	if got := number(t, line, "heads_over_rest"); got != 2 {
		t.Errorf("the pass read %d heads over REST, want both: %v", got, line)
	}
	if line["deadline_reached"] != false {
		t.Errorf("the pass ran out of its bound, so what it read says nothing about the gap it set: %v", line)
	}
}

// The gap stays at the floor, or Pace where Pace is shorter, however much work the pass has:
// the secondary limit the floor sits inside is the App's, shared with its other readers.
func TestTheGapNeverGoesBelowTheFloor(t *testing.T) {
	t.Parallel()
	h := newHarness(t, reviewerAppID)
	clock := h.paceOnTheTestClock()
	h.seedProjectDefault(rowRepository)
	h.listHeads(head(7), head(8), head(9), head(10), head(11), head(12))
	for _, pull := range []fakePull{head(7), head(8), head(9), head(10), head(11), head(12)} {
		h.github.refuseChecks(gitHubRepository, pull.sha)
	}
	// The pass that learns the six heads a query cannot answer waits for nothing and is bound
	// by nothing: what this test measures is the gap the pass after it sets itself, and thirteen
	// requests at the floor do not fit in the one-second bound that gives it that floor.
	h.pass()
	h.requireWaits(clock)

	h.reconciler.Pace = RequestPace
	h.reconciler.PassTimeout = time.Second

	h.pass()
	h.requireWaits(clock, 100*time.Millisecond, 100*time.Millisecond, 100*time.Millisecond, 100*time.Millisecond, 100*time.Millisecond, 100*time.Millisecond, 100*time.Millisecond, 100*time.Millisecond, 100*time.Millisecond, 100*time.Millisecond)

	// Six heads read over REST are twelve listing reads, and the repository's own identity:
	// thirteen requests, and 900ms over thirteen is 69ms, which is below the floor.
	line := h.passLine()
	if got, want := text(t, line, "pace"), FastestRequestPace.String(); got != want {
		t.Errorf("the pass paced itself at %s, want the floor %s: the arithmetic alone says 69ms: %v", got, want, line)
	}
	if got := number(t, line, "heads_known"); got != 6 {
		t.Errorf("the pass reports %d heads known, want the six whose arithmetic takes the gap below the floor: %v", got, line)
	}
}

// The gap never grows past the pause a deployment configures: a cycle with little work in it
// reads at Pace rather than minutes apart, so a head opened between two passes is still read at
// the pace the deployment asked for.
func TestTheGapNeverGrowsPastTheConfiguredPace(t *testing.T) {
	t.Parallel()
	h := newHarness(t, reviewerAppID)
	clock := h.paceOnTheTestClock()
	h.seedProjectDefault(rowRepository)
	h.listHead()
	h.github.refuseChecks(gitHubRepository, headSHA)
	h.reconciler.Pace = RequestPace
	h.reconciler.PassTimeout = Interval

	// The pass that learns the one head there is.
	h.pass()
	h.requireWaits(clock, 100*time.Millisecond, 100*time.Millisecond)

	h.pass()
	h.requireWaits(clock, 500*time.Millisecond, 500*time.Millisecond)

	// One head over REST is three requests within a 5-minute bound, which is 90 seconds between
	// them by the arithmetic alone; the pass reads at the configured 500ms instead.
	line := h.passLine()
	if got, want := text(t, line, "pace"), RequestPace.String(); got != want {
		t.Errorf("the pass paced itself at %s, want the configured %s: %v", got, want, line)
	}
}

// A pass with no work expected of it at all paces itself at the floor rather than dividing the
// bound by it. A cycle whose heads the queries answered whole leaves the Reconciler no REST
// work to expect and the heads it listed still counted, so the answer for a process that knows
// of nothing yet is not the one that applies; a project's default cleared after such a cycle
// leaves no repository to read either, and the arithmetic that spreads the expected work over
// the bound then divides by zero. A pass panics into nothing -- its loop recovers none of it --
// so the process would go down with it.
func TestAPassWithNoWorkExpectedOfItPacesItselfAtTheFloor(t *testing.T) {
	t.Parallel()
	h := newHarness(t, reviewerAppID)
	clock := h.paceOnTheTestClock()
	h.seedProjectDefault(rowRepository)
	h.listHead()
	h.reconciler.Pace = RequestPace
	h.reconciler.PassTimeout = Interval

	// A cycle the query answered whole: the head is counted among the heads the pass knows
	// there are, and no head of it was read over REST, so the pass leaves no REST work behind.
	h.pass()
	h.requireWaits(clock)
	if got := number(t, h.passLine(), "heads_known"); got != 1 {
		t.Fatalf("the first pass knows of %d heads, want the one the query answered: %v", got, h.passLine())
	}

	// The last project's default is cleared, as a person clearing the one repository Dispatch
	// reads does.
	if _, err := h.pool.Exec(h.ctx, `update projects set default_repo = null`); err != nil {
		t.Fatalf("clear every project's default repository: %v", err)
	}

	h.pass()
	h.requireWaits(clock)

	line := h.passLine()
	if got, want := text(t, line, "pace"), FastestRequestPace.String(); got != want {
		t.Errorf("the pass paced itself at %s, want the floor %s: it expects no work at all: %v", got, want, line)
	}
}

// The pass's queries go one at a time and leave GitHub the processing time its secondary limit
// asks for: no two queries of a pass overlap, each is followed by a wait of a third of what the
// query before it took, and the query time the pass sustains is three quarters of the clock,
// which is 45 seconds of any minute.
//
// The stand-in answers every query in a fixed time, so the waits the pass leaves are the only
// thing between one query and the next and the arithmetic is the pass's own.
func TestQueriesGoOneAtATimeInsideGitHubsGraphQLBudget(t *testing.T) {
	t.Parallel()
	const answersIn = 150 * time.Millisecond
	h := newHarness(t, reviewerAppID)
	clock := h.paceOnTheTestClock()
	h.seedProjectDefault(rowRepository)
	// Sixty-one open pull requests are four pages, which is four queries and three waits.
	h.listHeads(heads(61)...)
	h.github.everyQueryTakes(answersIn)

	h.pass()
	h.requireWaits(clock, 50*time.Millisecond, 50*time.Millisecond, 50*time.Millisecond)

	asked := h.github.queriesAsked()
	if len(asked) != 4 {
		t.Fatalf("the pass asked %d queries, want the four pages of 61 open pull requests", len(asked))
	}
	for i, query := range asked {
		if query.started.IsZero() || query.ended.IsZero() {
			t.Fatalf("query %d was not timed by the stand-in: %+v", i, query)
		}
		if i == 0 {
			continue
		}
		before := asked[i-1]
		if query.started.Before(before.ended) {
			t.Errorf("query %d began at %s, before query %d ended at %s: the pass's queries overlapped",
				i, query.started, i-1, before.ended)
		}
		// The clock measures both the query's processing time and the production gap exactly.
		want := 50 * time.Millisecond
		if waited := query.started.Sub(before.ended); waited != want {
			t.Errorf("the pass waited %s between queries %d and %d, want exactly %s: %s of query time a minute",
				waited, i-1, i, want, GraphQLTimePerMinute)
		}
	}
	if most := h.github.mostQueriesAtOnce(); most != 1 {
		t.Fatalf("the stand-in had %d queries in flight at once, want one: a pass queries serially", most)
	}

	// The rate the pass sustains, measured from the first query's start to the last one's: the
	// query time inside that span is at most three quarters of it, which is GraphQL's 45
	// seconds of every minute. The last query's own time is outside the span, since the wait
	// that pays for it comes before the query after it.
	span := asked[len(asked)-1].started.Sub(asked[0].started)
	var busy time.Duration
	for _, query := range asked[:len(asked)-1] {
		busy += query.ended.Sub(query.started)
	}
	// The two durations are multiplied out as floats: a Duration is nanoseconds in an int64,
	// and a millisecond times a minute overflows one.
	if allowed := time.Duration(float64(span) * float64(GraphQLTimePerMinute) / float64(time.Minute)); busy > allowed {
		t.Errorf("the pass kept GitHub busy %s of %s, want at most %s of it: %s of query time every %s",
			busy, span, allowed, GraphQLTimePerMinute, time.Minute)
	}
	// The same thing said as the limit itself says it: no 60-second window of the pass holds
	// more than 45 seconds of query time.
	if busiest := busiestMinute(asked); busiest > GraphQLTimePerMinute {
		t.Errorf("one minute of the pass held %s of query time, want at most %s", busiest, GraphQLTimePerMinute)
	}
}

// busiestMinute is the most query time any 60-second window of these queries holds. Each window
// begins at a query's start, which is where a window's load is heaviest: moving a window later
// can only drop a query out of it, and moving it earlier adds no query to it.
func busiestMinute(asked []fakeQuery) time.Duration {
	busiest := time.Duration(0)
	for _, from := range asked {
		window := from.started.Add(time.Minute)
		busy := time.Duration(0)
		for _, query := range asked {
			begin, end := query.started, query.ended
			if begin.Before(from.started) {
				begin = from.started
			}
			if end.After(window) {
				end = window
			}
			if end.After(begin) {
				busy += end.Sub(begin)
			}
		}
		busiest = max(busiest, busy)
	}
	return busiest
}

// requireConditional requires that every head read over REST since the request at from was read
// with the ETag GitHub answered an earlier read of that same URL with, and that the pass's own
// line says GitHub answered 304 for every head it read that way: the heads the pass went back
// over cost the App's budget nothing.
func requireConditional(t *testing.T, h *harness, from int, line map[string]any) {
	t.Helper()
	for _, request := range h.github.received()[from:] {
		if !strings.Contains(request.url, "/check-runs") && !strings.Contains(request.url, "/check-suites") {
			continue
		}
		if want := h.github.etagOf(request.url); request.ifNoneMatch != want {
			t.Errorf("a head was read with If-None-Match %q, want the ETag GitHub answered the read before it with, %q (%s)",
				request.ifNoneMatch, want, request.url)
		}
	}
	heads, notModified := number(t, line, "heads_over_rest"), number(t, line, "heads_not_modified")
	if heads == 0 || notModified != heads {
		t.Errorf("the pass had %d of the %d heads it read over REST answered 304, want every one of them: %v", notModified, heads, line)
	}
}

// A rate limit GitHub answers partway through one head's REST reads leaves the cursor at that
// head rather than past it: the head's two listings were not read whole, so the pass after the
// limit's reset reads that head again first rather than leaving it to the end of a later cycle.
// The head keeps its ETags through the cut, so that read is conditional and GitHub answers 304
// to it, which is what the reads of it that did finish before the limit are worth.
func TestARateLimitLeavesTheCursorAtTheHeadItCutShort(t *testing.T) {
	t.Parallel()
	h := newHarness(t, reviewerAppID)
	h.seedProjectDefault(rowRepository)
	h.listHeads(head(7), head(8), head(9))
	for _, pull := range []fakePull{head(7), head(8), head(9)} {
		h.github.refuseChecks(gitHubRepository, pull.sha)
	}
	h.reconciler.PassTimeout = 2 * time.Second
	h.boundByTheTest()
	h.github.setCheckRuns(gitHubRepository, head(8).sha,
		atHead(gitHubRepository, head(8).sha, checkRun(1, "ci-ok", "completed", "success", otherApp, "2026-11-05T03:01:00Z")),
	)

	// One whole cycle first, which reads every head in full and keeps the ETags GitHub answered
	// with.
	h.pass()

	if h.passLine()["cycle_complete"] != true {
		t.Fatalf("the first pass did not cover the three heads: %v", h.passLine())
	}

	// GitHub then answers the check suites of pull request 8 as an exhausted limit, which ends
	// the pass there: its check runs were read, its check suites were not, so the head was not
	// read whole.
	h.github.rateLimitNext(suitesOf(head(8)))

	h.pass()

	line := h.passLine()
	if line["rate_limited"] != true {
		t.Fatalf("the pass reports rate_limited = %v, want true: %v", line["rate_limited"], line)
	}
	if got, want := text(t, line, "last_head"), gitHubRepository+"#7"; got != want {
		t.Errorf("the pass's last_head = %q, want %q: the head the limit cut short was not read: %v", got, want, line)
	}
	if line["cycle_complete"] != false {
		t.Errorf("the pass reports cycle_complete = %v, want false: a limit ended it: %v", line["cycle_complete"], line)
	}

	// GitHub's reset passes, which takes the limit out of the ledger every Dispatch process
	// shares, and the pass after it takes the cycle up at the head the limit cut short.
	scope := githubapp.InstallationScope(h.github.installationID())
	limit, found, err := h.reconciler.Limits.Get(h.ctx, scope)
	if err != nil || !found {
		t.Fatalf("the limit GitHub answered with was recorded under %s: %v, %v", scope, found, err)
	}
	if err := h.reconciler.Limits.Clear(h.ctx, limit); err != nil {
		t.Fatalf("clear the limit as its reset does: %v", err)
	}
	sentBefore := h.github.count()

	h.pass()

	if asked := h.headsAsked(sentBefore); !slices.Equal(asked, []int64{8, 9}) {
		t.Fatalf("the pass after the reset read heads %v over REST, want it to start at 8, the head the limit cut short", asked)
	}
	requireConditional(t, h, sentBefore, h.passLine())
}

// recordBoundCeiling is the latest the bound of a REST ledger write may fall after the write's
// moment. boundRecordLimits once read that bound off ctx.Deadline against the wall clock and
// failed unless it was live and no later than 5 s ("want a live bound no later than 5s"); it now
// reads the bound off recordClock, and keeps that ceiling. It is a literal rather than
// githubapp.LimitRecordTimeout: a check that reads the constant passes whatever the constant is
// set to, so it cannot catch a change of the constant itself.
const recordBoundCeiling = 5 * time.Second

// boundRecordLimits ends the pass's own bound when a REST limit is recorded, using the caller
// context captured by Wait. With refuse set, Record checks that the client detached the ledger
// write from the pass and bounded it on recordClock, the clock the stand-in's client bounds that
// write on (fakeGitHub.recordClock): the one timer armed there falls after the write's moment by
// a span above zero and no later than recordBoundCeiling, a span that is exactly
// githubapp.LimitRecordTimeout, and once Record moves recordClock by that span, the context the
// write was given ends with DeadlineExceeded. The second half is what shows that bound is the
// write's own, since a client that armed it and then gave the write a context detached from it
// (context.WithoutCancel) passes the first. Record then returns refuse without touching the
// ledger; otherwise it records the limit through the real shared ledger.
type boundRecordLimits struct {
	githubapp.Limits
	t           *testing.T
	recordClock *clocktest.Fake
	falls       func()
	refuse      error
	mu          sync.Mutex
	pass        context.Context
}

func (l *boundRecordLimits) Wait(ctx context.Context, scope string) (time.Duration, time.Time, error) {
	l.mu.Lock()
	l.pass = ctx
	l.mu.Unlock()
	return l.Limits.Wait(ctx, scope)
}

func (l *boundRecordLimits) Record(ctx context.Context, scope string, wait time.Duration) error {
	l.mu.Lock()
	pass := l.pass
	l.mu.Unlock()
	if pass != nil {
		if l.falls != nil {
			l.falls()
		}
		testwait.Receive(l.t, "the pass deadline inside the rate-limit write", pass.Done())
	}
	if l.refuse != nil {
		// The write's bound is the one timer pending on recordClock, read off that timer rather
		// than off ctx, since a deadline context of a clocktest.Fake answers Deadline from its
		// parent. Its span past the write's moment, which nothing moves before this check, must be
		// live, no later than recordBoundCeiling, and LimitRecordTimeout. It is then shown to be
		// ctx's own by moving the clock by that span: ctx ends there with DeadlineExceeded, which
		// a context beside the timer rather than under it (context.WithoutCancel) never does.
		// Nothing else is pending there for AwaitArmed to see first: githubapp's one arm on the
		// client's rate-limit clock is limitRecordContext's WithTimeout (limitNow only reads it),
		// recordClock is that clock for the stand-in's clients alone (fakeGitHub.client), an
		// earlier write's cancel stopped its timer before its request returned, and this pass
		// writes one limit. The count is checked too, so a second timer fails here by name.
		armed := l.recordClock.AwaitArmed(l.t, "the bound of the REST ledger write", 1)
		now := l.recordClock.Now()
		if len(armed) != 1 {
			l.t.Fatalf("recordClock holds %d timers, due at %v, at %v, want the REST ledger write's bound alone", len(armed), armed, now)
		}
		span := armed[0].Sub(now)
		if span <= 0 || span > recordBoundCeiling {
			l.t.Fatalf("the REST ledger write's bound falls %s after the write on recordClock, want a live bound no later than the ceiling of %s", span, recordBoundCeiling)
		}
		if span != githubapp.LimitRecordTimeout {
			l.t.Fatalf("the REST ledger write's bound falls %s after the write on recordClock, within the ceiling of %s, want githubapp.LimitRecordTimeout, %s", span, recordBoundCeiling, githubapp.LimitRecordTimeout)
		}
		if err := ctx.Err(); err != nil {
			l.t.Fatalf("the REST ledger write inherited the ended pass's context: %v", err)
		}
		l.recordClock.Advance(span)
		testwait.Receive(l.t, "the REST ledger write's context to end at its bound, LimitRecordTimeout on recordClock", ctx.Done())
		if err := ctx.Err(); !errors.Is(err, context.DeadlineExceeded) {
			l.t.Fatalf("the REST ledger write's context ended at its bound with %v, want %v", err, context.DeadlineExceeded)
		}
		return l.refuse
	}
	return l.Limits.Record(ctx, scope, wait)
}

// A rate limit GitHub answers while the pass's own bound falls ends the pass as a limit: the
// pass line says rate_limited, which is what an alarm counts limits by, and the limit reaches
// the ledger every process shares, so the pass after it is held rather than asking GitHub inside
// it. Neither holds where the limit's write runs on the pass's own time, or where the bound is
// read before GitHub's answer.
func TestALimitAnsweredAsTheBoundFallsIsALimit(t *testing.T) {
	t.Parallel()
	h := newHarness(t, reviewerAppID)
	h.seedProjectDefault(rowRepository)
	h.listHeads(head(7), head(8))
	h.github.refuseChecks(gitHubRepository, head(7).sha)
	h.github.refuseChecks(gitHubRepository, head(8).sha)
	h.reconciler.PassTimeout = 2 * time.Second
	h.boundByTheTest()
	h.reconciler.GitHub = h.github.client(&boundRecordLimits{Limits: ratelimit.New(h.pool), t: t, falls: h.endBound})
	h.github.rateLimitNext(suitesOf(head(8)))

	h.pass()

	line := h.passLine()
	if line["rate_limited"] != true {
		t.Fatalf("the pass reports rate_limited = %v, want true: GitHub answered a limit as the bound fell: %v", line["rate_limited"], line)
	}
	if got, want := text(t, line, "last_head"), gitHubRepository+"#7"; got != want {
		t.Errorf("the pass's last_head = %q, want %q: the head the limit cut short was not read: %v", got, want, line)
	}
	scope := githubapp.InstallationScope(h.github.installationID())
	if _, found, err := h.reconciler.Limits.Get(h.ctx, scope); err != nil || !found {
		t.Fatalf("the limit GitHub answered as the bound fell is not in the shared ledger under %s: %v, %v", scope, found, err)
	}
}

// A head whose reads were cut short keeps everything the Reconciler holds of it, ETags and all:
// a cut is the pass ending, not a head that failed, and the next pass reads that head again
// from the start. Dropping its ETags would read it in full for nothing -- in production 752 of
// 833 heads answer 304 -- and a long cycle cuts a head short at every pass.
//
// The reads of that head which did finish before the cut answer 304 after it, which is what the
// last pass of each case below proves: every head it reads is read with the ETag GitHub
// answered the read before it with, and GitHub answers each of them 304.
func TestAHeadCutShortKeepsItsETags(t *testing.T) {
	t.Parallel()
	// kept is what the Reconciler holds of pull request 8's head, and whether it holds any.
	kept := func(h *harness) (headState, bool) {
		state, held := h.reconciler.heads[gitHubRepository+"#8@"+head(8).sha]
		return state, held
	}

	for _, cut := range []struct {
		name string
		// cut runs the pass the cut ends, and undo takes the cut away again.
		cut  func(h *harness)
		undo func(h *harness)
	}{
		{
			name: "the pass's own bound",
			cut: func(h *harness) {
				h.github.hold(runsOf(head(8)))
				h.passCutByItsBound()
			},
			undo: func(h *harness) { h.github.release(runsOf(head(8))) },
		},
		{
			name: "a rate limit GitHub answered",
			cut: func(h *harness) {
				h.github.rateLimitNext(suitesOf(head(8)))
				h.pass()
			},
			undo: func(h *harness) {
				scope := githubapp.InstallationScope(h.github.installationID())
				limit, found, err := h.reconciler.Limits.Get(h.ctx, scope)
				if err != nil || !found {
					h.t.Fatalf("the limit GitHub answered with was recorded under %s: %v, %v", scope, found, err)
				}
				if err := h.reconciler.Limits.Clear(h.ctx, limit); err != nil {
					h.t.Fatalf("clear the limit as its reset does: %v", err)
				}
			},
		},
	} {
		t.Run(cut.name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t, reviewerAppID)
			h.seedProjectDefault(rowRepository)
			h.listHeads(head(7), head(8))
			h.github.refuseChecks(gitHubRepository, head(7).sha)
			h.github.refuseChecks(gitHubRepository, head(8).sha)
			h.reconciler.PassTimeout = 2 * time.Second
			h.github.setCheckRuns(gitHubRepository, head(8).sha,
				atHead(gitHubRepository, head(8).sha, checkRun(1, "ci-ok", "completed", "success", otherApp, "2026-11-05T03:01:00Z")),
			)
			// The pass that reads both heads in full and keeps their ETags.
			h.pass()
			before, held := kept(h)
			if !held {
				t.Fatalf("the first pass kept nothing of the head it read in full: %v", h.passLine())
			}

			cut.cut(h)

			after, held := kept(h)
			if !held {
				t.Fatalf("the head the %s cut short lost what the pass kept of it: %v", cut.name, h.passLine())
			}
			if len(after.runs) != len(before.runs) || len(after.suites) != len(before.suites) {
				t.Fatalf("the head the %s cut short kept %+v, want the %+v it had", cut.name, after, before)
			}

			// The pass after the cut is the proof of it: every head, that one included, is read
			// conditionally and GitHub answers 304.
			cut.undo(h)
			sentBefore := h.github.count()

			h.pass()

			requireConditional(t, h, sentBefore, h.passLine())
		})
	}
}

// The cycle after one that covered every head reads every head read over REST conditionally: a
// cycle is as many passes as its bound leaves it, and the pass that closes it forgets by what
// the whole cycle reached rather than by what it read itself. A pass forgetting by its own
// sight alone would drop the ETags of every head the passes before it read, and the cycle after
// it would read all of them in full -- in production, 752 heads of the 833 that answer 304
// today.
func TestASecondCycleReadsEveryHeadConditionally(t *testing.T) {
	t.Parallel()
	h := newHarness(t, reviewerAppID)
	h.seedProjectDefault(rowRepository)
	// Twenty-five heads are two pages, and every one of them is read over REST, so a pass cut
	// short between the pages leaves the second page's heads to the pass after it.
	all := heads(25)
	h.listHeads(all...)
	for _, pull := range all {
		h.github.refuseChecks(gitHubRepository, pull.sha)
	}
	// Only the first pass is bound, and only so that it is cut off at the held page: the two
	// passes after it have every head of the repository to read and nothing to prove about a
	// bound.
	h.reconciler.PassTimeout = 3 * time.Second
	// The first cycle takes two passes: the first is cut off at the second page, and the second
	// reads that page and reaches the end of the order, which closes the cycle.
	h.github.holdQuery(gitHubRepository, 1)

	h.passCutByItsBound()

	h.reconciler.PassTimeout = 0
	h.github.releaseQuery(gitHubRepository, 1)

	h.pass()

	if h.passLine()["cycle_complete"] != true {
		t.Fatalf("the second pass did not close the cycle: %v", h.passLine())
	}
	if held := len(h.reconciler.heads); held != len(all) {
		t.Fatalf("the Reconciler holds %d heads after the cycle closed, want the %d open ones", held, len(all))
	}

	h.pass()

	line := h.passLine()
	if got := number(t, line, "heads"); got != len(all) {
		t.Fatalf("the second cycle's pass read %d heads, want all %d: %v", got, len(all), line)
	}
	if got := number(t, line, "heads_not_modified"); got != len(all) {
		t.Errorf("the second cycle's pass had %d heads answered 304, want all %d: nothing changed on GitHub: %v", got, len(all), line)
	}
}

// A pass whose bound falls in the middle of a page stops there. The heads a query answered
// whole cost no request of their own, so nothing but the bound can end the pass among them,
// and a pass that read on would write every head left on a context that is already dead: those
// writes fail, the cursor moves past the heads they were for, and a pass cut on the last page
// of the last repository records that it completed. The bound is checked between the heads of
// a page for that reason, and what it leaves behind is the cursor the next pass takes up.
func TestAPassCutShortInsideAPageStopsAtTheHeadItWasWriting(t *testing.T) {
	t.Parallel()
	h := newHarness(t, reviewerAppID)
	h.seedProjectDefault(rowRepository)
	// One page, so the pass is cut short on the last page of the last repository: the pass that
	// reaches the end of the order closes the cycle and records that it completed, and this one
	// must do neither.
	all := heads(5)
	h.listHeads(all...)
	for _, pull := range all {
		h.github.setCheckRuns(gitHubRepository, pull.sha,
			atHead(gitHubRepository, pull.sha, checkRun(100+pull.number, "ci-ok", "completed", "success", otherApp, "2026-11-05T03:01:00Z")),
		)
	}
	instance := registerProcess(t, h.pool, 0)
	h.reconciler.Instance = func() string { return instance }
	h.reconciler.PassTimeout = 2 * time.Second
	// The bucket takes the third head's write past what the pass has left.
	h.holdWriteUntilTheBoundFalls(3)

	h.pass()

	line := h.passLine()
	if line["deadline_reached"] != true {
		t.Fatalf("the pass reports deadline_reached = %v, want true: its own bound ended it inside the page: %v", line["deadline_reached"], line)
	}
	if line["cycle_complete"] != false {
		t.Errorf("the pass reports cycle_complete = %v, want false: it never reached the end of the page: %v", line["cycle_complete"], line)
	}
	pass := recent(t, h.pool)[0]
	if pass.State != outcomeDeadline {
		t.Fatalf("the pass recorded %q, want %q: its bound ended it with two heads unread: %+v", pass.State, outcomeDeadline, pass)
	}
	if pass.Cursor == nil || pass.Cursor.Repository != rowRepository || pass.Cursor.Number != 3 {
		t.Fatalf("the pass's cursor is %+v, want the head it was writing when the bound fell", pass.Cursor)
	}
	// The head the bound fell on is the only one whose write failed: the heads after it were
	// never written at all, where a pass reading on would have written both into a dead context.
	failed := h.lines("ci reconcile did not record the check runs of a head")
	if len(failed) != 1 || failed[0]["pr"] != "3" {
		t.Fatalf("the pass failed %d check-run writes, want the one the bound fell on: %+v", len(failed), failed)
	}

	// The pass after it reads the head the cursor names and the heads behind it.
	h.reconciler.PassTimeout = 0

	h.pass()

	for _, pull := range all[2:] {
		state := h.recordOf(pull, pull.number)
		if state == nil {
			t.Fatalf("the pass after the bound recorded nothing for head %d, which the cursor left it", pull.number)
		}
		if _, held := state.Checks["ci-ok"]; !held {
			t.Errorf("the record of head %d holds %+v, want the run the cut pass never wrote", pull.number, state.Checks)
		}
	}
	if h.passLine()["cycle_complete"] != true {
		t.Errorf("the pass after the bound did not close the cycle: %v", h.passLine())
	}
}

// The bound falling during the writes of a page's last head is the pass ending there, as it is
// at any other head of the page. Those writes go to a context that is already dead: they fail,
// the pass drops what it held of the head, and the head is read again -- by the next pass,
// which the cursor leaves standing at it, rather than by the next cycle, a whole sweep of the
// order away. The pass's own line and its row say the bound ended it, where a pass that read on
// to the end of the order would record that it completed.
func TestABoundThatFallsOnAPagesLastHeadEndsThePassThere(t *testing.T) {
	t.Parallel()
	// The second project's default repository, which sorts after the first: the pass reaches it
	// only once it has read the first whole, so a cursor left in the first repository is a
	// cursor the next pass takes up there.
	const (
		laterRow        = "acme/zinc"
		laterRepository = "Acme/Zinc"
		laterID         = 4343
	)
	h := newHarness(t, reviewerAppID)
	h.seedProjectDefault(rowRepository)
	h.seedProjectDefault(laterRow)
	h.github.setRepository(laterRow, laterRepository, laterID)
	// One page each, so the bound falls on the last head of the first repository's only page.
	first, later := heads(3), heads(2)
	h.listHeads(first...)
	for _, pull := range first {
		h.github.setCheckRuns(gitHubRepository, pull.sha,
			atHead(gitHubRepository, pull.sha, checkRun(100+pull.number, "ci-ok", "completed", "success", otherApp, "2026-11-05T03:01:00Z")),
		)
	}
	h.github.setPullRequests(laterRepository, later...)
	for _, pull := range later {
		h.github.setCheckRuns(laterRepository, pull.sha,
			atHead(laterRepository, pull.sha, checkRun(200+pull.number, "ci-ok", "completed", "success", otherApp, "2026-11-05T03:02:00Z")),
		)
	}
	instance := registerProcess(t, h.pool, 0)
	h.reconciler.Instance = func() string { return instance }
	h.reconciler.PassTimeout = 2 * time.Second
	// The bucket takes the third head's write -- the last of the first repository's page --
	// past what the pass has left.
	h.holdWriteUntilTheBoundFalls(3)

	h.pass()

	line := h.passLine()
	if line["deadline_reached"] != true {
		t.Fatalf("the pass reports deadline_reached = %v, want true: its bound fell on the page's last head: %v", line["deadline_reached"], line)
	}
	pass := recent(t, h.pool)[0]
	if pass.State != outcomeDeadline {
		t.Fatalf("the pass recorded %q, want %q: the bound ended it on the last head of the page: %+v", pass.State, outcomeDeadline, pass)
	}
	if pass.Cursor == nil || pass.Cursor.Repository != rowRepository || pass.Cursor.Number != 3 {
		t.Fatalf("the pass's cursor is %+v, want the head it was writing when the bound fell", pass.Cursor)
	}
	if state := h.recordOf(head(3), 3); state != nil {
		t.Fatalf("the head the bound fell on has a record: its writes went to a dead context, %+v", state.Checks)
	}

	// The pass after it reads that head, rather than the repositories after it alone.
	h.reconciler.PassTimeout = 0

	h.pass()

	state := h.recordOf(head(3), 3)
	if state == nil {
		t.Fatal("the pass after the bound recorded nothing for the head the cursor named: it waits a whole cycle for the head the pass before it failed to write")
	}
	if _, held := state.Checks["ci-ok"]; !held {
		t.Errorf("the record of that head holds %+v, want the run the cut pass never wrote", state.Checks)
	}
	if h.passLine()["cycle_complete"] != true {
		t.Errorf("the pass after the bound did not close the cycle: %v", h.passLine())
	}
}

// The same bound on the last head of the last repository of the order. Nothing follows that
// head, so a pass with no check after its writes reads the order out and records that it
// completed -- and closes the cycle, which forgets nothing it should but leaves the head whose
// writes failed to the cycle after.
func TestABoundThatFallsOnTheLastHeadOfTheOrderIsNoCompletePass(t *testing.T) {
	t.Parallel()
	h := newHarness(t, reviewerAppID)
	h.seedProjectDefault(rowRepository)
	all := heads(3)
	h.listHeads(all...)
	for _, pull := range all {
		h.github.setCheckRuns(gitHubRepository, pull.sha,
			atHead(gitHubRepository, pull.sha, checkRun(100+pull.number, "ci-ok", "completed", "success", otherApp, "2026-11-05T03:01:00Z")),
		)
	}
	instance := registerProcess(t, h.pool, 0)
	h.reconciler.Instance = func() string { return instance }
	h.reconciler.PassTimeout = 2 * time.Second
	h.holdWriteUntilTheBoundFalls(len(all))

	h.pass()

	line := h.passLine()
	if line["deadline_reached"] != true {
		t.Fatalf("the pass reports deadline_reached = %v, want true: its own bound ended it on the last head of the order: %v", line["deadline_reached"], line)
	}
	if line["cycle_complete"] != false {
		t.Errorf("the pass reports cycle_complete = %v, want false: the head it was writing was never read whole: %v", line["cycle_complete"], line)
	}
	pass := recent(t, h.pool)[0]
	if pass.State != outcomeDeadline {
		t.Fatalf("the pass recorded %q, want %q: a pass its bound cut short is no pass that finished: %+v", pass.State, outcomeDeadline, pass)
	}
	if pass.Cursor == nil || pass.Cursor.Number != 3 {
		t.Fatalf("the pass's cursor is %+v, want the head it was writing when the bound fell", pass.Cursor)
	}
}
