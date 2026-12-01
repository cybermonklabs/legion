package cireconcile

import (
	"maps"
	"slices"
	"strconv"
	"testing"

	"github.com/sjawhar/envoy/internal/cistore"
)

// verdictApp is the verdict App's id, as GitHub's own JSON carries it: the App that writes
// `legion-verdict` and that GitHub makes a check suite for on every push.
const verdictApp = 5341240

// Pin the fixture identity independently of the production filter.
const actionsApp = 15368

// The pass leaves out the configured verdict App's completed suite, even when the App
// is GitHub Actions and its suites could otherwise hold the head. The check run still settles it.
func TestAReadLeavesTheVerdictAppsCompletedSuiteOutOfTheRecord(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name        string
		verdictID   int
		keepActions bool
	}{
		{name: "Legion verdict App", verdictID: verdictApp, keepActions: true},
		{name: "GitHub Actions configured as verdict App", verdictID: actionsApp, keepActions: false},
	} {
		t.Run(row.name, func(t *testing.T) {
			h := newHarnessBeforeTheListener(t, reviewerAppID)
			h.verdict = strconv.Itoa(row.verdictID)
			h.reconciler.VerdictAppID = h.verdict
			h.startListener()
			h.listHead()
			run := checkRun(1, "ci-ok", "completed", "success", actionsApp, "2026-11-05T03:01:00Z")
			suite := checkSuite(900, "completed", "success", actionsApp, "2026-11-05T03:01:05Z")
			verdictCompleted := checkSuite(901, "completed", "success", verdictApp, "2026-11-05T03:05:00Z")
			h.github.setCheckRuns(gitHubRepository, headSHA, run)
			h.github.setCheckSuites(gitHubRepository, headSHA, suite, verdictCompleted)
			settlements := h.subscribe()

			h.pass()

			settled := h.settlement(settlements, "after the pass read the head")
			if settled.SHA != headSHA || settled.Passed.Count != 1 {
				t.Fatalf("settlement = %+v, want the head settled on its one passing check", settled)
			}
			state, _, ok := h.record()
			if !ok {
				t.Fatal("the head has no record after the pass")
			}
			if _, held := state.Suites["901"]; held {
				t.Fatalf("the record holds the Legion verdict App's suite: %+v", state.Suites)
			}
			if _, held := state.Suites["900"]; held != row.keepActions {
				t.Fatalf("Actions suite recorded = %t with VerdictAppID = %q, want %t: %+v", held, h.verdict, row.keepActions, state.Suites)
			}
			h.noSettlement(settlements, "after the one settlement")
		})
	}
}

// With no verdict App set, a pass records only the check suites whose App can hold a head
// (contracts.GithubSuiteCanHold): GitHub Actions' and one naming no App. The completed suites of
// Apps 900 and 901 are left out, while every check run of theirs, the merge window's
// `merge-window` among them, is recorded. Once the head has settled on App 900's merge-window run,
// a pass that reads App 900's completed suite changes nothing and publishes no second settlement,
// which a pass that recorded the suite would do: the change re-arms the settled record.
func TestThePassLeavesOutNonHoldingSuites(t *testing.T) {
	t.Parallel()
	t.Run("the pass records Actions' and unnamed suites and every run", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t, reviewerAppID)
		h.listHead()
		h.github.setCheckRuns(gitHubRepository, headSHA,
			checkRun(1, "ci-ok", "completed", "success", actionsApp, "2026-11-29T03:01:00Z"),
			checkRun(2, "merge-window", "completed", "failure", 900, "2026-11-29T03:01:01Z"),
			checkRun(3, "deploy-preview", "completed", "success", 901, "2026-11-29T03:01:02Z"),
		)
		unnamed := checkSuite(801, "completed", "success", 0, "2026-11-29T03:01:04Z")
		delete(unnamed, "app")
		h.github.setCheckSuites(gitHubRepository, headSHA,
			checkSuite(800, "completed", "success", actionsApp, "2026-11-29T03:01:03Z"),
			unnamed,
			checkSuite(900, "completed", "failure", 900, "2026-11-29T03:01:05Z"),
			checkSuite(901, "completed", "success", 901, "2026-11-29T03:01:06Z"),
		)
		settlements := h.subscribe()

		h.pass()

		h.settlement(settlements, "from the pass")
		state, _ := h.settledRecord()
		if got, want := slices.Sorted(maps.Keys(state.Suites)), []string{"800", "801"}; !slices.Equal(got, want) {
			t.Errorf("the record holds suites %v (%+v), want %v: Actions' and the unnamed one, not Apps 900's and 901's", got, state.Suites, want)
		}
		if got, want := slices.Sorted(maps.Keys(state.Checks)), []string{"ci-ok", "deploy-preview", "merge-window"}; !slices.Equal(got, want) {
			t.Errorf("the record holds checks %v, want every run %v", got, want)
		}
	})
	t.Run("a pass over the window App's suite after its run settled publishes nothing", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t, reviewerAppID)
		h.listHead()
		run := checkRun(1, "ci-ok", "completed", "success", actionsApp, "2026-11-29T03:01:00Z")
		suite := checkSuite(800, "completed", "success", actionsApp, "2026-11-29T03:01:05Z")
		window := checkRun(2, "merge-window", "completed", "failure", 900, "2026-11-29T03:02:00Z")
		windowSuite := checkSuite(900, "completed", "failure", 900, "2026-11-29T03:02:01Z")
		settlements := h.subscribe()

		h.post("check_run", webhookBody("check_run", run), "d1")
		h.post("check_suite", webhookBody("check_suite", suite), "d2")
		h.settlement(settlements, "on Actions' run")
		h.post("check_run", webhookBody("check_run", window), "d3")
		for {
			settled := h.settlement(settlements, "on the merge-window run")
			if slices.ContainsFunc(settled.CheckRuns, func(ref cistore.CheckRunRef) bool { return ref.Name == "merge-window" }) {
				break
			}
		}
		_, before := h.settledRecord()
		after := h.subscribe()

		h.github.setCheckRuns(gitHubRepository, headSHA, run, window)
		h.github.setCheckSuites(gitHubRepository, headSHA, suite, windowSuite)
		h.writeReadRequest(fakePull{number: 7, sha: headSHA})
		sent := h.github.count()
		h.verifyPass()

		calls := h.github.received()[sent:]
		for _, route := range []string{checkRunsRoute, checkSuitesRoute} {
			if !slices.ContainsFunc(calls, func(call fakeRequest) bool { return call.route == route }) {
				t.Fatalf("the requested head read skipped %s: %+v", route, calls)
			}
		}
		if requests := h.readRequests(); len(requests) != 0 {
			t.Fatalf("the head read was not answered: %+v", requests)
		}
		h.noSettlement(after, "after a pass over the window App's completed suite")
		state, revision, ok := h.record()
		if !ok {
			t.Fatal("the record is gone after the pass")
		}
		if revision != before {
			t.Fatalf("the record's revision moved from %d to %d; the pass wrote the window App's suite: %+v", before, revision, state.Suites)
		}
		if _, held := state.Suites["900"]; held {
			t.Fatalf("the record holds the window App's suite: %+v", state.Suites)
		}
	})
}
