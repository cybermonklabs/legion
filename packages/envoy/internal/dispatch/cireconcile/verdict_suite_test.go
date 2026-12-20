package cireconcile

import (
	"encoding/json"
	"maps"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/contracts"
)

// verdictApp is the verdict App's id, as GitHub's own JSON carries it: the App that writes
// `legion-verdict` and that GitHub makes a check suite for on every push.
const verdictApp = 5341240

// Pin the fixture identity independently of the production filter.
const actionsApp = 15368

// A read leaves every App's legion-verdict run out of the record, and the configured verdict
// App's completed suite too, even when the App is GitHub Actions and its suites could otherwise
// hold the head. The check run still settles it.
func TestAReadLeavesVerdictRunsAndTheVerdictAppsSuiteOutOfTheRecord(t *testing.T) {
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
			h := newHarness(t, strconv.Itoa(row.verdictID))
			h.listHead()
			run := checkRun(1, "ci-ok", "completed", "success", actionsApp, "2026-11-05T03:01:00Z")
			suite := checkSuite(900, "completed", "success", actionsApp, "2026-11-05T03:01:05Z")
			verdictCompleted := checkSuite(901, "completed", "success", verdictApp, "2026-11-05T03:05:00Z")
			h.github.setCheckRuns(gitHubRepository, headSHA, run,
				checkRun(2, "legion-verdict", "completed", "failure", otherApp, "2026-11-05T03:01:01Z"),
				checkRun(3, "legion-verdict", "completed", "failure", verdictApp, "2026-11-05T03:01:02Z"))
			h.github.setCheckSuites(gitHubRepository, headSHA, suite, verdictCompleted)
			settlements := h.subscribe()

			h.pass()

			settled := h.settlement(settlements, "after the pass read the head")
			if settled.SHA != headSHA || settled.Passed.Count != 1 || len(settled.CheckRuns) != 1 || settled.CheckRuns[0].Name != "ci-ok" || settled.Failed.Count != 0 {
				t.Fatalf("settlement = %+v, want the head settled on ci-ok alone", settled)
			}
			state, _, ok := h.record()
			if !ok {
				t.Fatal("the head has no record after the pass")
			}
			if _, held := state.Checks["legion-verdict"]; held {
				t.Fatalf("the record holds a legion-verdict run: %+v", state.Checks)
			}
			requireVerdictWarning(t, h, "legion-verdict", otherApp, h.verdict)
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
// which a pass that recorded the suite would do: the change re-arms the settled record. App 900 is
// the merge window's App here (windowHarness), given only to the listener's store: the listener's
// webhook first writes App 900's merge-window run marked as the window's own, and the pass's
// writer, which sets no mark, keeps the one stored, so its read of the run the webhook wrote
// changes nothing. The first subtest's pass reads its merge-window run with no webhook before it,
// so that run is recorded ordinary. The second's record holds the facts of the suite Actions' run
// names, as a workflow_run delivery would give them, so its read lists no workflow run.
func TestThePassLeavesOutNonHoldingSuites(t *testing.T) {
	t.Parallel()
	t.Run("the pass records Actions' and unnamed suites and every run", func(t *testing.T) {
		t.Parallel()
		h := windowHarness(t, "900")
		h.listHead()
		// Actions' run is in Actions' suite 800, as GitHub gives it: the listener settles no head
		// whose GitHub Actions run names a suite its record lacks.
		h.github.setCheckRuns(gitHubRepository, headSHA,
			actionsRunIn(800, checkRun(1, "ci-ok", "completed", "success", actionsApp, "2026-11-29T03:01:00Z")),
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
		h := windowHarness(t, "900")
		h.listHead()
		// Actions' run is in Actions' suite 800, as GitHub gives it: the listener settles no head
		// whose GitHub Actions run names a suite its record lacks.
		run := checkRun(1, "ci-ok", "completed", "success", actionsApp, "2026-11-29T03:01:00Z")
		run["check_suite"] = object{"id": 800, "head_branch": "feature/x"}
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
		writer, err := h.reconciler.Open()
		if err != nil {
			t.Fatalf("bind the CI record writer: %v", err)
		}
		facts := contracts.SuiteEventObservation{Owner: gitHubOwner, Repo: gitHubName, Number: pullNumber, SHA: headSHA,
			SuiteID: "800", Event: "pull_request", Path: ".github/workflows/ci.yaml", RunID: "5001", Attempt: 1, RunStartedAt: "2026-11-29T03:00:00Z"}
		if _, err := writer.RecordWorkflowRuns(h.ctx, contracts.CIHead{Owner: gitHubOwner, Repo: gitHubName, Number: pullNumber, SHA: headSHA},
			[]contracts.SuiteEventObservation{facts}, nil); err != nil {
			t.Fatalf("record the facts of the suite Actions' run names: %v", err)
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

// windowHarness is newHarness with app as the merge window's App (harness.mergeWindowApp), which
// startListener gives only to the listener's store: the listener first marks a window run, and a
// writer the reconciler binds keeps a mark the listener stored but never sets one.
func windowHarness(t *testing.T, app string) *harness {
	t.Helper()
	h := newHarnessBeforeTheListener(t, "")
	h.mergeWindowApp = app
	h.startListener()
	return h
}

func TestOnlyTheVerdictAppsVerdictIsRecorded(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, appID string
		wantTester  bool
	}{
		{"configured", strconv.Itoa(verdictApp), true},
		{"unset", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t, tc.appID)
			h.listHead()
			h.github.setCheckRuns(gitHubRepository, headSHA,
				checkRun(1, "build", "completed", "success", otherApp, "2026-11-05T03:01:00Z"),
				checkRun(2, "tester", "completed", "success", verdictApp, "2026-11-05T03:01:01Z"),
				checkRun(3, "tester", "completed", "failure", otherApp, "2026-11-05T03:01:02Z"),
			)

			h.pass()

			state, _, ok := h.record()
			if !ok {
				t.Fatal("the head has no record")
			}
			if build, held := state.Checks["build"]; !held || build.CheckRunID != 1 {
				t.Fatalf("the record lost the ordinary check: %+v", state.Checks)
			}
			tester, held := state.Checks["tester"]
			if held != tc.wantTester || (held && (tester.CheckRunID != 2 || tester.Conclusion != "success")) {
				t.Fatalf("tester held=%v run=%+v, want trusted run 2 present=%v", held, tester, tc.wantTester)
			}
			requireVerdictWarning(t, h, "tester", otherApp, tc.appID)
		})
	}
}

func requireVerdictWarning(t *testing.T, h *harness, check string, app int, expectedApp string) {
	t.Helper()
	logs := json.NewDecoder(strings.NewReader(h.logs.String()))
	for logs.More() {
		var entry struct {
			Level         string `json:"level"`
			Check         string `json:"check"`
			AppID         string `json:"app_id"`
			ExpectedAppID string `json:"expected_app_id"`
		}
		if err := logs.Decode(&entry); err != nil {
			t.Fatalf("decode reconcile log: %v", err)
		}
		if entry.Level == "WARN" && entry.Check == check && entry.AppID == strconv.Itoa(app) && entry.ExpectedAppID == expectedApp {
			return
		}
	}
	t.Fatalf("no warning for %s from App %d, expected App %q:\n%s", check, app, expectedApp, h.logs.String())
}
