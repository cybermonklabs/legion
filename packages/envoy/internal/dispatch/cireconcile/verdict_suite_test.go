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

// actionsApp is GitHub Actions' App id, written out rather than read from
// contracts.GithubActionsAppID, so a change of the constant fails the tests instead of moving with
// them.
const actionsApp = 15368

// A head settles beside the verdict App's queued suite, which the listener leaves out of its
// record. The App's run then completes that suite: the listener leaves the completed suite out
// too, and a reconcile pass that reads it from GitHub's listing leaves it out as well
// (DISPATCH_VERDICT_APP_ID), so the record does not move and the head is published once. A pass
// that recorded the suite would change the settled record, which re-arms it, and the head would
// be published a second time.
func TestAPassOverTheVerdictAppsCompletedSuitePublishesTheHeadOnce(t *testing.T) {
	t.Parallel()
	h := newHarnessBeforeTheListener(t, reviewerAppID)
	h.verdict = strconv.Itoa(verdictApp)
	h.reconciler.VerdictAppID = h.verdict
	h.startListener()
	h.seedProjectDefault(rowRepository)
	h.listHead()
	run := checkRun(1, "ci-ok", "completed", "success", actionsApp, "2026-11-05T03:01:00Z")
	suite := checkSuite(900, "completed", "success", actionsApp, "2026-11-05T03:01:05Z")
	verdictQueued := checkSuite(901, "queued", "", verdictApp, "2026-11-05T03:00:00Z")
	verdictCompleted := checkSuite(901, "completed", "success", verdictApp, "2026-11-05T03:05:00Z")
	settlements := h.subscribe()

	h.post("check_run", webhookBody("check_run", run), "d1")
	h.post("check_suite", webhookBody("check_suite", suite), "d2")
	h.post("check_suite", webhookBody("check_suite", verdictQueued), "d3")
	settled := h.settlement(settlements, "beside the verdict App's queued suite")
	if settled.SHA != headSHA || settled.Passed.Count != 1 {
		t.Fatalf("settlement = %+v, want the head settled on its one passing check", settled)
	}
	h.post("check_suite", webhookBody("check_suite", verdictCompleted), "d4")
	_, before := h.settledRecord()

	h.github.setCheckRuns(gitHubRepository, headSHA, run)
	h.github.setCheckSuites(gitHubRepository, headSHA, suite, verdictCompleted)
	h.pass()

	if asked := h.queriesFor(gitHubRepository); asked != 1 {
		t.Fatalf("the repository was queried %d times, want once: the pass must read the verdict App's suite", asked)
	}
	h.noSettlement(settlements, "after a pass over the verdict App's completed suite")
	state, after, ok := h.record()
	if !ok {
		t.Fatal("the record is gone after the pass")
	}
	if after != before {
		t.Fatalf("the record's revision moved from %d to %d; the pass wrote the verdict App's suite: %+v", before, after, state.Suites)
	}
	if _, held := state.Suites["901"]; held {
		t.Fatalf("the record holds the verdict App's suite: %+v", state.Suites)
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
		h.seedProjectDefault(rowRepository)
		h.listHead()
		h.github.setCheckRuns(gitHubRepository, headSHA,
			inSuite(checkRun(1, "ci-ok", "completed", "success", actionsApp, "2026-11-29T03:01:00Z"), 800),
			inSuite(checkRun(2, "merge-window", "completed", "failure", 900, "2026-11-29T03:01:01Z"), 900),
			inSuite(checkRun(3, "deploy-preview", "completed", "success", 901, "2026-11-29T03:01:02Z"), 901),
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
		h.seedProjectDefault(rowRepository)
		h.listHead()
		run := inSuite(checkRun(1, "ci-ok", "completed", "success", actionsApp, "2026-11-29T03:01:00Z"), 800)
		suite := checkSuite(800, "completed", "success", actionsApp, "2026-11-29T03:01:05Z")
		window := inSuite(checkRun(2, "merge-window", "completed", "failure", 900, "2026-11-29T03:02:00Z"), 900)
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
		h.pass()

		if asked := h.queriesFor(gitHubRepository); asked != 1 {
			t.Fatalf("the repository was queried %d times, want once: the pass must read the window App's suite", asked)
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
