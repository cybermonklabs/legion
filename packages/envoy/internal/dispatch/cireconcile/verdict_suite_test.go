package cireconcile

import (
	"encoding/json"
	"strconv"
	"strings"
	"testing"
)

// verdictApp is the verdict App's id, as GitHub's own JSON carries it: the App that writes
// `legion-verdict` and that GitHub makes a check suite for on every push.
const verdictApp = 5341240

func TestAReadLeavesVerdictRunsAndTheVerdictAppsSuiteOutOfTheRecord(t *testing.T) {
	t.Parallel()
	h := newHarness(t, strconv.Itoa(verdictApp))
	h.listHead()
	run := checkRun(1, "ci-ok", "completed", "success", otherApp, "2026-11-05T03:01:00Z")
	suite := checkSuite(900, "completed", "success", otherApp, "2026-11-05T03:01:05Z")
	verdictCompleted := checkSuite(901, "completed", "success", verdictApp, "2026-11-05T03:05:00Z")
	h.github.setCheckRuns(gitHubRepository, headSHA, run,
		checkRun(2, "legion-verdict", "completed", "failure", otherApp, "2026-11-05T03:01:01Z"),
		checkRun(3, "legion-verdict", "completed", "failure", verdictApp, "2026-11-05T03:01:02Z"))
	h.github.setCheckSuites(gitHubRepository, headSHA, suite, verdictCompleted)
	settlements := h.subscribe()

	h.pass()

	settled := h.settlement(settlements, "after the pass read the head")
	if settled.SHA != headSHA || len(settled.CheckRuns) != 1 || settled.CheckRuns[0].Name != "ci-ok" || settled.Failed.Count != 0 {
		t.Fatalf("settlement = %+v, want the head settled on ci-ok alone", settled)
	}
	state, _, ok := h.record()
	if !ok {
		t.Fatal("the head has no record after the pass")
	}
	if _, held := state.Checks["legion-verdict"]; held {
		t.Fatalf("the record holds a legion-verdict run: %+v", state.Checks)
	}
	requireVerdictWarning(t, h, "legion-verdict", otherApp, strconv.Itoa(verdictApp))
	if _, held := state.Suites["901"]; held {
		t.Fatalf("the record holds the verdict App's suite: %+v", state.Suites)
	}
	if _, held := state.Suites["900"]; !held {
		t.Fatalf("the record lacks the head's own CI suite, so the read recorded no suite at all: %+v", state.Suites)
	}
	h.noSettlement(settlements, "after the one settlement")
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
