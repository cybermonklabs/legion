package cireconcile

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/ratelimit/ratelimittest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// A limit one reader of a head met holds every other reader of that head in the process. The pass
// reads the head's check runs on X, and Y refuses its check suites; a read request of the same
// head, which the verify loop answers, then sends nothing in two passes: its whole read would send
// the check runs on X again, which no row the transport checks holds, and throw them away at Y's
// hold. The request stays for the read once the limit ends.
func TestALimitThePassMetHoldsAReadRequestOfTheHead(t *testing.T) {
	t.Parallel()
	h := newHarness(t, verdictAppID)
	h.listHead()
	h.github.setCheckRuns(gitHubRepository, headSHA, checkRun(1, "deploy", "completed", "success", otherApp, "2026-11-30T01:20:00Z"))
	h.holdOnTwoWindows(checkRunsPath, checkSuitesPath)
	before := h.github.count()

	h.pass()
	if runs, suites := len(h.github.sincePath(before, checkRunsPath)), len(h.github.sincePath(before, checkSuitesPath)); runs != 1 || suites != 1 {
		t.Fatalf("control: the pass asked GitHub for the head's check runs %d times and its check suites %d times, want each once, Y refusing the suites", runs, suites)
	}
	h.writeReadRequest(fakePull{number: 7, sha: headSHA})
	h.verifyPass()
	h.verifyPass()

	if runs, suites := len(h.github.sincePath(before, checkRunsPath)), len(h.github.sincePath(before, checkSuitesPath)); runs != 1 || suites != 1 {
		t.Fatalf("a read request of the head the pass's read was held at asked GitHub for its check runs %d times and its check suites %d times in all, want each once: the pass's read alone", runs, suites)
	}
	if listed := h.readRequests(); len(listed) != 1 {
		t.Fatalf("the bucket lists %d read requests after the held passes, want the one written", len(listed))
	}
}

// A limit the verify loop met holds the pass's read of the head: the pass leaves the head out of
// its read of the heads (waitingHeads), so the head takes none of its places and costs GitHub
// nothing, and its line counts the head held.
func TestALimitTheVerifyLoopMetHoldsThePassesReadOfTheHead(t *testing.T) {
	t.Parallel()
	h := newVerifyHarness(t, verdictAppID)
	h.listHead()
	run := checkRun(1, "ci-ok", "completed", "success", otherApp, "2026-11-22T00:05:00Z")
	h.github.setCheckRuns(gitHubRepository, headSHA, run)
	h.post("check_run", webhookBody("check_run", run), "d1")
	h.waitForRequest(0)
	h.holdOnTwoWindows(checkRunsPath, checkSuitesPath)
	before := h.github.count()

	h.verifyPass()
	if runs, suites := len(h.github.sincePath(before, checkRunsPath)), len(h.github.sincePath(before, checkSuitesPath)); runs != 1 || suites != 1 {
		t.Fatalf("control: the verify pass asked GitHub for the head's check runs %d times and its check suites %d times, want each once, Y refusing the suites", runs, suites)
	}
	h.pass()

	if runs, suites := len(h.github.sincePath(before, checkRunsPath)), len(h.github.sincePath(before, checkSuitesPath)); runs != 1 || suites != 1 {
		t.Fatalf("the pass after the verify loop's held read asked GitHub for the head's check runs %d times and its check suites %d times in all, want each once", runs, suites)
	}
	if line := h.passLine(); number(t, line, "heads_held") != 1 || number(t, line, "heads") != 0 {
		t.Fatalf("the pass line is %v, want the head counted held and none read", line)
	}
}

// A hold is kept by the head's pull request and commit, and its repository's name compared
// without case: a reader that names the repository in another case than the reader that met the
// limit is held by it all the same.
func TestAHoldHoldsTheHeadWhateverCaseNamesItsRepository(t *testing.T) {
	t.Parallel()
	r := &Reconciler{now: func() time.Time { return harnessStart }}
	r.noteHeld(heldKeyOf("Acme/Widgets", "7", headSHA), &stop{scope: "installation:1/core/1", until: harnessStart.Add(time.Hour)})

	if at := r.heldStop(t.Context(), heldKeyOf("acme/widgets", "7", headSHA)); at == nil {
		t.Fatal("a hold noted under Acme/Widgets does not hold acme/widgets")
	}
	if at := r.heldStop(t.Context(), heldKeyOf("Acme/Widgets", "8", headSHA)); at != nil {
		t.Fatalf("control: the hold of pull request 7 holds pull request 8: %+v", at)
	}
	if keys := r.heldHeadsAt(harnessStart); len(keys) != 1 || keys[0].repo != "acme/widgets" {
		t.Fatalf("the heads held are %v, want the one, its repository lower-cased for the read of the heads", keys)
	}
}

// heldScope is the scope of the one hold h's Reconciler keeps (heldHeads), failing the test where
// it keeps none or more.
func heldScope(t *testing.T, h *harness) string {
	t.Helper()
	h.reconciler.held.mu.Lock()
	defer h.reconciler.held.mu.Unlock()
	if len(h.reconciler.held.stops) != 1 {
		t.Fatalf("the Reconciler keeps %d holds, want one: %v", len(h.reconciler.held.stops), h.reconciler.held.stops)
	}
	for _, at := range h.reconciler.held.stops {
		return at.scope
	}
	return ""
}

// When a hold of a head comes due, its scope's row in the shared ledger is read once before any
// page of the head's read is sent: another process can have met the same limit since, and GitHub's
// answer to it moved the row's end on. Y refuses the head's check suites for fifteen minutes; the
// row is then recorded again for two hours, as another process's refusal records it, and the pass
// sixteen minutes on asks GitHub for nothing and waits for the row's end. The control is the row
// ended instead, after which that pass reads the head again, its check runs first.
func TestAHoldThatComesDueReadsItsRowBeforeTheHeadIsReadAgain(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		extended bool
	}{
		{"another process's refusal moved the row's end on", true},
		{"the row ended", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t, verdictAppID)
			h.listHead()
			h.github.setCheckRuns(gitHubRepository, headSHA, checkRun(1, "ci-ok", "completed", "success", otherApp, "2026-11-30T01:20:00Z"))
			h.holdOnTwoWindows(checkRunsPath, checkSuitesPath)
			advance := h.clockAt(h.ciClock.Now())
			h.pass()
			scope := heldScope(t, h)
			if row.extended {
				if _, err := h.reconciler.Limits.Record(h.ctx, scope, 2*time.Hour); err != nil {
					t.Fatalf("record %s again for two hours: %v", scope, err)
				}
			} else {
				h.clearLimits()
			}
			advance(16 * time.Minute)
			before := h.github.count()

			h.pass()

			runs := len(h.github.sincePath(before, checkRunsPath))
			if !row.extended {
				if runs != 1 {
					t.Fatalf("control: the pass after the row ended asked GitHub for the head's check runs %d times, want once", runs)
				}
				return
			}
			if runs != 0 {
				t.Fatalf("the pass after Y's row was moved two hours on asked GitHub for the head's check runs %d times, want none", runs)
			}
			wait := h.reconciler.headWaits[headKey{repo: gitHubRepository, number: 7, sha: headSHA}]
			if !wait.retryAt.After(h.reconciler.clock().Add(time.Hour)) || wait.failures != 0 {
				t.Fatalf("the head is remembered as %+v, want no failure and a read again at the row's end, past an hour on", wait)
			}
		})
	}
}

// A limit on the head's installation that the shared cache already places the repository under
// holds the head before its token is asked for: a mint is an App call such a hold makes in vain.
// The cache learns the installation from a lookup alone, which mints nothing; with the
// installation's own row in force, the pass mints no token, and remembers the head until the row
// ends, so the next pass leaves it out.
func TestAnInstallationHoldTheCacheKnowsHoldsTheHeadBeforeItsToken(t *testing.T) {
	t.Parallel()
	h := newHarness(t, verdictAppID)
	h.listHead()
	if _, err := h.reconciler.GitHub.RepositoryInstallation(h.ctx, gitHubOwner, gitHubName); err != nil {
		t.Fatalf("look up the repository's installation: %v", err)
	}
	if _, err := h.reconciler.Limits.Record(h.ctx, githubapp.InstallationScope(h.github.installationID()), time.Hour); err != nil {
		t.Fatalf("record a limit on the installation: %v", err)
	}
	mint := fmt.Sprintf("/app/installations/%d/access_tokens", h.github.installationID())
	before := h.github.count()

	h.pass()

	if minted := len(h.github.sincePath(before, mint)); minted != 0 {
		t.Fatalf("the pass minted the installation's token %d times inside the installation's hold, want none", minted)
	}
	wait, held := h.reconciler.headWaits[headKey{repo: gitHubRepository, number: 7, sha: headSHA}]
	if !held || wait.failures != 0 || !wait.retryAt.After(h.reconciler.clock()) {
		t.Fatalf("the head is remembered as %+v (%t), want no failure and a read again once the installation's row ends", wait, held)
	}
}

// A start read's rollups are deferred one installation at a time. Installation 1's own row is in
// force; its two heads are newest, so their query comes first. The first pass sends installation
// 2's query alone, and counts installation 1's heads deferred; once the row has ended, a later pass
// asks installation 1's rollups, which no pass asked before. Two controls fail it: a read that the
// first installation's limit ends sends no query at all in the first pass, and one that forgets
// the deferred heads sends none in the later pass.
func TestAStartReadDefersOnlyAHeldInstallationsRollupsUntilItsLimitEnds(t *testing.T) {
	t.Parallel()
	h := newHarness(t, verdictAppID)
	const other = "Other/Tools"
	h.github.setRepository(gitHubRepository, gitHubRepository, repositoryID)
	h.github.setRepository(other, other, repositoryID+2)
	h.github.installOn(other, 2)
	b1, a1, a2 := head(503), head(501), head(502)
	h.seedHead(other, b1.number, b1.sha, "open", longAgo)
	h.putRecordAt("Other", "Tools", b1, h.runningRecord())
	h.github.setCheckRuns(other, b1.sha,
		atHead(other, b1.sha, checkRun(runningRunID, "ci-ok", "completed", "success", otherApp, "2026-11-05T03:06:00Z")))
	h.staleHead(a1, longAgo.Add(time.Minute), h.runningRecord())
	h.staleHead(a2, longAgo.Add(2*time.Minute), h.runningRecord())
	if _, err := h.reconciler.Limits.Record(h.ctx, githubapp.InstallationScope(h.github.installationID()), time.Hour); err != nil {
		t.Fatalf("record a limit on installation 1: %v", err)
	}
	advance := h.clockAt(h.ciClock.Now())
	from := h.github.count()

	h.pass()

	if queried := len(h.github.sincePath(from, graphQLPath)); queried != 1 {
		t.Fatalf("the first pass sent %d rollup queries, want one: installation 2's, its limit holding installation 1's", queried)
	}
	if rollups := startRollups(t, h); rollups != nil && number(t, rollups, "deferred") != 2 {
		t.Fatalf("the rollups line is %v, want installation 1's two heads deferred", rollups)
	}
	h.clearLimits()
	advance(time.Hour + time.Minute)
	from = h.github.count()

	h.pass()

	if queried := len(h.github.sincePath(from, graphQLPath)); queried != 1 {
		t.Fatalf("the pass after installation 1's limit ended sent %d rollup queries, want one for its deferred heads", queried)
	}
}

// A start read's repair of a head outlives the pass that found it. A new process's first pass finds
// a head whose marked record carries it while it waits on a run GitHub lists completed, and marks it
// to read whole; but its sibling, taken up first, meets Y's hold, which leaves the installation's
// other heads for the next pass. Once Y's row has ended, the next pass reads the repaired head
// whole, and writes its run completed, rather than stamping it on the record it found. The
// control is the first pass, which sends the repaired head nothing.
func TestAStartReadsRepairOfAHeadOutlivesAPassThatLeftIt(t *testing.T) {
	t.Parallel()
	h := newHarness(t, verdictAppID)
	h.besideAListenerThatMarksRecords()
	h.restart()
	repaired, blocker := head(512), head(511)
	h.staleHead(repaired, longAgo, h.marked(h.runningRecord()))
	h.staleHead(blocker, longAgo.Add(time.Minute), h.runningRecord())
	h.holdOnTwoWindows(runsOf(blocker), suitesOf(blocker))
	advance := h.clockAt(h.ciClock.Now())
	from := h.github.count()

	h.pass()

	if asked := len(h.github.sincePath(from, runsOf(repaired))); asked != 0 {
		t.Fatalf("control: the first pass read the repaired head's check runs %d times behind its sibling's hold, want none", asked)
	}
	if asked := len(h.github.sincePath(from, suitesOf(blocker))); asked != 1 {
		t.Fatalf("control: the first pass asked for the sibling's check suites %d times, want once, refused by Y", asked)
	}
	h.clearLimits()
	advance(16 * time.Minute)
	from = h.github.count()

	h.pass()

	if asked := len(h.github.sincePath(from, runsOf(repaired))); asked != 1 {
		t.Fatalf("the pass after Y's row ended read the repaired head's check runs %d times, want once rather than stamping it", asked)
	}
	wantRunCompleted(t, h.stateAt(gitHubRepository, repaired.number, repaired.sha), "the repaired head after the second pass")
}

// A refusal of the verify loop's named pull request read that GitHub did not answer to the
// installation's token holds nothing. The read is redirected off the API origin, as a moved
// resource can be, and the host there answers 403 with limit-shaped headers to a request that
// carried no credential. The client records no limit and answers the refusal raw
// (githubapp.Client.ReadLimited), so the loop reads it as an inconclusive read: no limit holds the
// head, and the request is held only on the suite GitHub still runs.
func TestANamedPullRefusalOffTheAPIOriginHoldsNothing(t *testing.T) {
	t.Parallel()
	h, _, _ := runningSuiteHarness(t)
	request := h.waitForRequest(0)
	foreign := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-RateLimit-Resource", "core")
		w.Header().Set("X-RateLimit-Remaining", "0")
		w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(time.Now().Add(time.Hour).Unix(), 10))
		w.WriteHeader(http.StatusForbidden)
		fmt.Fprint(w, `{"message":"API rate limit exceeded for installation ID 1."}`)
	}))
	t.Cleanup(foreign.Close)
	h.github.answerOnce(namedPullPath, func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, foreign.URL+r.URL.Path, http.StatusFound)
	})

	h.verifyPass()

	if failed := h.reconciler.verifyFailed[verifyHeadKey(request.Head)]; !failed.limitUntil.IsZero() {
		t.Fatalf("the head is remembered as %+v, want no limit: GitHub refused nothing of the installation's", failed)
	}
	if at := h.reconciler.heldStop(h.ctx, heldKeyOf(gitHubRepository, pullNumber, headSHA)); at != nil {
		t.Fatalf("the head is held by %+v, want nothing", at)
	}
	if lines := h.lines("ci verify kept a running-suite hold: its named pull request read was inconclusive"); len(lines) != 1 {
		t.Fatalf("the loop logged %d inconclusive named-pull reads, want the one", len(lines))
	}
}

// A rate signal survives a refusal whose body is cut short. GitHub answers the head's check suites
// 429 with Retry-After: 7200 and requests remaining, a secondary limit by its status and headers
// alone, and the connection breaks inside its body. The limit is recorded under the installation for
// two hours, and the pass holds the head for them, with no failure counted and nothing given up.
func TestACutShortRateLimitRefusalHoldsTheHead(t *testing.T) {
	t.Parallel()
	h := newHarness(t, verdictAppID)
	h.listHead()
	h.github.setCheckRuns(gitHubRepository, headSHA, checkRun(1, "ci-ok", "completed", "success", otherApp, "2026-11-30T01:20:00Z"))
	header := http.Header{}
	header.Set("Retry-After", "7200")
	header.Set("X-RateLimit-Remaining", "12")
	header.Set("Content-Type", "application/json")
	h.github.answerOnce(checkSuitesPath, cutShort(http.StatusTooManyRequests, header,
		`{"message":"You have exceeded a secondary rate limit. Please wait a few minutes before you try again."}`))

	h.pass()

	wait, held := h.reconciler.headWaits[headKey{repo: gitHubRepository, number: 7, sha: headSHA}]
	if !held || wait.failures != 0 || !wait.retryAt.After(h.reconciler.clock().Add(time.Hour)) {
		t.Fatalf("the head is remembered as %+v (%t), want no failure and a read again two hours on", wait, held)
	}
	if read := h.ciReadSHA(gitHubRepository, 7); read != "" {
		t.Fatalf("the pass stamped the head read at %q, want it left unread: a give-up stamps it, and a held head waits", read)
	}
	scope := githubapp.InstallationScope(h.github.installationID())
	if recorded := ratelimittest.RecordedWait(t, &store.Store{Pool: h.pool}, scope); recorded != 2*time.Hour {
		t.Fatalf("the ledger holds a limit of %s under %s, want GitHub's two hours", recorded, scope)
	}
}

// A limit that holds a verify request's head is written on the head's record with its end, for the
// request's revision (cistore's Writer.MarkDeferred), so the listener waiting on the request gives
// its episode up neither for silence nor for the age of the head's last observation inside it. Y
// refuses the head's check suites; the record then carries the hold of the request and the end the
// loop waits for.
func TestAVerifyHoldWritesItsEndOnTheHeadsRecord(t *testing.T) {
	t.Parallel()
	h := newVerifyHarness(t, verdictAppID)
	h.listHead()
	run := checkRun(1, "ci-ok", "completed", "success", otherApp, "2026-11-22T00:05:00Z")
	h.github.setCheckRuns(gitHubRepository, headSHA, run)
	h.post("check_run", webhookBody("check_run", run), "d1")
	request := h.waitForRequest(0)
	h.holdOnTwoWindows(checkRunsPath, checkSuitesPath)

	h.verifyPass()

	failed := h.reconciler.verifyFailed[verifyHeadKey(request.Head)]
	if failed.limitUntil.IsZero() {
		t.Fatalf("control: the head is remembered as %+v, want held by Y", failed)
	}
	state := h.stateAt(gitHubRepository, 7, headSHA)
	if state == nil || state.VerifyDeferredUntil != failed.limitUntil.UnixMilli() || state.VerifyHeldRev != request.Revision || state.VerifyHeldStream != request.Stream {
		t.Fatalf("the head's record is %+v, want it to carry the hold of request %d and the deferral's end %d", state, request.Revision, failed.limitUntil.UnixMilli())
	}
}
