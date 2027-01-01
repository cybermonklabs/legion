//go:build testhooks

package checks_test

import (
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/cirecord"
	"github.com/cybermonklabs/legion/packages/envoy/cirecord/cirecordtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/checkkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/cichecks"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/delivery"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
)

const (
	ciPackedOwner    = "example-org"
	ciPackedRepo     = "example-repo"
	ciPackedNumber   = 223
	ciPackedSHA      = "5e1d4c3b2a1908f7e6d5c4b3a2918f7e6d5c4b3a"
	ciPackedPlatform = ".github/workflows/platform-checks.yml"
	ciPackedCI       = ".github/workflows/ci.yml"
)

var ciPackedJobs = []string{"plan", "build", "test", "lint", "package", "report"}

type ciPackedRun struct {
	Name        string `json:"name"`
	CheckRunID  uint64 `json:"check_run_id"`
	URL         string `json:"url"`
	Status      string `json:"status"`
	Conclusion  string `json:"conclusion"`
	ObservedAt  string `json:"observed_at"`
	AppID       string `json:"app_id"`
	SuiteID     string `json:"suite_id"`
	StartedAt   string `json:"started_at"`
	CompletedAt string `json:"completed_at"`
	RunAttempt  int    `json:"run_attempt,omitempty"`
}

type ciPackedHead struct {
	t      *testing.T
	rig    *apitest.ListenerCIRig
	runs   []ciPackedRun
	facts  map[string]cirecord.SuiteFacts
	nextID uint64
	listed *ciPackedListing
}

type ciPackedListing struct {
	workflows []contracts.SuiteEventObservation
	runs      cirecord.HeadListing
}

func (h *ciPackedHead) list(fill func()) {
	h.t.Helper()
	listed := &ciPackedListing{}
	h.listed = listed
	fill()
	h.listed = nil
	head := contracts.CIHead{Owner: ciPackedOwner, Repo: ciPackedRepo, Number: strconv.Itoa(ciPackedNumber), SHA: ciPackedSHA}
	writer := h.rig.Writer()
	if _, err := writer.RecordWorkflowRuns(testnats.Context(h.t), head, listed.workflows, nil); err != nil {
		h.t.Fatalf("fold a listing of %d workflow runs: %v", len(listed.workflows), err)
	}
	if _, err := writer.RecordHeadRuns(testnats.Context(h.t), head, listed.runs); err != nil {
		h.t.Fatalf("fold a listing of %d check runs: %v", len(listed.runs.Runs), err)
	}
}

func (h *ciPackedHead) suiteEvent(suite uint64, path, event string, attempt int, started time.Time, ended string) {
	h.t.Helper()
	observation := contracts.SuiteEventObservation{Owner: ciPackedOwner, Repo: ciPackedRepo, Number: strconv.Itoa(ciPackedNumber), SHA: ciPackedSHA,
		SuiteID: strconv.FormatUint(suite, 10), Event: event, Path: path, RunID: strconv.FormatUint(9000+suite, 10),
		Attempt: attempt, RunStartedAt: started.Format(time.RFC3339), RunEndedAt: ended}
	if h.listed != nil {
		h.listed.workflows = append(h.listed.workflows, observation)
		return
	}
	if _, err := h.rig.Store.RecordSuiteEvent(testnats.Context(h.t), observation); err != nil {
		h.t.Fatalf("fold attempt %d of suite %d, ended %q: %v", attempt, suite, ended, err)
	}
}

func (h *ciPackedHead) workflowRun(suite uint64, path, event string, attempt int, started time.Time) {
	h.t.Helper()
	h.suiteEvent(suite, path, event, attempt, started, "")
	id := strconv.FormatUint(suite, 10)
	facts := h.facts[id]
	facts.Path, facts.Event, facts.RunID = path, event, strconv.FormatUint(9000+suite, 10)
	facts.Attempts = append(facts.Attempts, cirecord.Attempt{Number: attempt, StartedAt: started.Format(time.RFC3339)})
	h.facts[id] = facts
}

func (h *ciPackedHead) run(suite uint64, name, conclusion string, attempt int, started, completed time.Time) {
	h.t.Helper()
	run := h.queued(suite, name, attempt)
	run.Status, run.Conclusion, run.ObservedAt = "completed", conclusion, completed.Format(time.RFC3339)
	run.StartedAt, run.CompletedAt = started.Format(time.RFC3339), completed.Format(time.RFC3339)
	h.observe(run)
}

func (h *ciPackedHead) queued(suite uint64, name string, attempt int) ciPackedRun {
	h.nextID++
	return ciPackedRun{
		Name: name, CheckRunID: h.nextID,
		URL:    fmt.Sprintf("https://github.com/%s/%s/actions/runs/%d/job/%d?%s", ciPackedOwner, ciPackedRepo, 9000+suite, h.nextID, strings.Repeat("x", 1900)),
		Status: "queued", AppID: contracts.GithubActionsAppID, SuiteID: strconv.FormatUint(suite, 10), RunAttempt: attempt,
	}
}

func (h *ciPackedHead) observe(run ciPackedRun) {
	h.t.Helper()
	observation := contracts.CIObservation{Owner: ciPackedOwner, Repo: ciPackedRepo, Number: strconv.Itoa(ciPackedNumber), SHA: ciPackedSHA,
		CheckName: run.Name, CheckRunID: run.CheckRunID, URL: run.URL, Status: run.Status, Conclusion: run.Conclusion,
		ObservedAt: run.ObservedAt, StartedAt: run.StartedAt, CompletedAt: run.CompletedAt,
		AppID: run.AppID, SuiteID: run.SuiteID, RunAttempt: run.RunAttempt}
	if h.listed != nil {
		h.listed.runs.Runs = append(h.listed.runs.Runs, observation)
	} else {
		h.rig.RecordRun(observation)
	}
	if i := slices.IndexFunc(h.runs, func(held ciPackedRun) bool { return held.CheckRunID == run.CheckRunID }); i >= 0 {
		h.runs[i] = run
		return
	}
	h.runs = append(h.runs, run)
}

func (h *ciPackedHead) suiteCompleted(suite uint64, conclusion string, at time.Time, latest int) {
	h.t.Helper()
	observation := apitest.CiSuiteCompleted(ciPackedOwner, ciPackedRepo, ciPackedNumber, ciPackedSHA, suite, conclusion, at.Format(time.RFC3339))
	observation.SuiteLatestRuns = latest
	if h.listed != nil {
		h.listed.runs.Suites = append(h.listed.runs.Suites, observation)
		return
	}
	if _, err := h.rig.Store.RecordSuite(testnats.Context(h.t), observation); err != nil {
		h.t.Fatalf("fold check suite %d: %v", suite, err)
	}
}

func ciPackedStart(base time.Time, i int) time.Time {
	return base.Add(time.Duration((i+1)*10) * time.Minute)
}

func (h *ciPackedHead) withPackedDispatchHistory(dispatches int, base time.Time) {
	h.t.Helper()
	last := dispatches - 1
	h.list(func() {
		for i := range last {
			h.dispatched(i, last, ciPackedStart(base, i))
		}
	})
	h.dispatched(last, last, ciPackedStart(base, last))
	h.wantPacked()
}

func (h *ciPackedHead) dispatched(i, last int, start time.Time) {
	h.t.Helper()
	suite := uint64(1000 + i)
	h.workflowRun(suite, ciPackedPlatform, "workflow_dispatch", 1, start)
	for j, job := range ciPackedJobs {
		h.run(suite, job, ciPackedConclusion(i, last, job), 1, start.Add(time.Duration(j+1)*time.Minute), start.Add(time.Duration(j+2)*time.Minute))
	}
	conclusion := "success"
	if i%7 == 3 {
		conclusion = "failure"
	}
	h.suiteCompleted(suite, conclusion, start.Add(8*time.Minute), len(ciPackedJobs))
}

func ciPackedConclusion(i, last int, job string) string {
	switch {
	case job == "test" && i%7 == 3:
		return "failure"
	case job == "report" && (i%5 == 4 || i == last):
		return "skipped"
	}
	return "success"
}

func (h *ciPackedHead) rerunFailed(i, last int, start, at time.Time) {
	h.t.Helper()
	suite := uint64(1000 + i)
	h.workflowRun(suite, ciPackedPlatform, "workflow_dispatch", 2, at)
	for j, job := range ciPackedJobs {
		if job == "test" {
			h.run(suite, job, "success", 2, at.Add(time.Minute), at.Add(2*time.Minute))
			continue
		}
		h.run(suite, job, ciPackedConclusion(i, last, job), 2, start.Add(time.Duration(j+1)*time.Minute), start.Add(time.Duration(j+2)*time.Minute))
	}
	ended := at.Add(3 * time.Minute)
	h.attemptEnded(suite, 2, at, ended)
	h.suiteCompleted(suite, "success", ended, len(ciPackedJobs))
}

func (h *ciPackedHead) attemptEnded(suite uint64, attempt int, started, ended time.Time) {
	h.t.Helper()
	facts := h.facts[strconv.FormatUint(suite, 10)]
	h.suiteEvent(suite, facts.Path, facts.Event, attempt, started, ended.Format(time.RFC3339))
}

func (h *ciPackedHead) truth() cirecord.State {
	h.t.Helper()
	byName := map[string][]ciPackedRun{}
	for _, run := range h.runs {
		key := contracts.CheckNameKey(run.Name)
		byName[key] = append(byName[key], run)
	}
	buf, err := json.Marshal(map[string]any{
		"owner": ciPackedOwner, "repo": ciPackedRepo, "number": strconv.Itoa(ciPackedNumber), "sha": ciPackedSHA,
		"checks": map[string]any{}, "runs": byName, "suite_facts": h.facts, "runs_whole": true,
	})
	if err != nil {
		h.t.Fatalf("encode the uncut record: %v", err)
	}
	var st cirecord.State
	if err := json.Unmarshal(buf, &st); err != nil {
		h.t.Fatalf("decode the uncut record: %v", err)
	}
	return st
}

func (h *ciPackedHead) recorded() (cirecord.State, checkkit.CiRecordedHeadForTest) {
	h.t.Helper()
	state, held, err := h.rig.Reader.Head(testnats.Context(h.t), ciPackedOwner, ciPackedRepo, strconv.Itoa(ciPackedNumber), ciPackedSHA)
	if err != nil || !held {
		h.t.Fatalf("read the listener's record: held %t, %v", held, err)
	}
	return state, checkkit.CiRecordedHeadOfForTest([]checkkit.CiRecordReadForTest{*checkkit.NewCiRecordReadForTest(core.CiRecordReadFieldsForTest{Number: ciPackedNumber, State: state, Held: true})})
}

func (h *ciPackedHead) wantPacked() {
	h.t.Helper()
	if packed, size := h.packed(); !packed {
		h.t.Fatalf("the stored record of %d bytes holds its runs plain, so this test reads no packed record", size)
	}
}

func (h *ciPackedHead) packed() (packed bool, size int) {
	h.t.Helper()
	entry, err := h.rig.Bucket().Get(testnats.Context(h.t), cirecord.Key(ciPackedOwner, ciPackedRepo, strconv.Itoa(ciPackedNumber), ciPackedSHA))
	if err != nil {
		h.t.Fatalf("read the stored record: %v", err)
	}
	return strings.Contains(string(entry.Value()), `"packed_runs":`), len(entry.Value())
}

func ciPackedAnswer(answer cichecks.Answer) string {
	runs := make([]string, len(answer.Runs))
	for index, run := range answer.Runs {
		runs[index] = fmt.Sprintf("%s in suite %d: %s %s, %s to %s", run.Name, run.SuiteID, run.Status, run.Conclusion,
			run.StartedAt.UTC().Format(time.RFC3339), run.CompletedAt.UTC().Format(time.RFC3339))
	}
	return fmt.Sprintf("case %q, conclusion %q, runs %q, mapped %t, attempts unrecorded %t, missing %v, ci-ok proves nothing %t, absence eligible %t",
		answer.Case, answer.Conclusion, runs, answer.Mapped, answer.AttemptsUnrecorded, answer.Missing, answer.CIOKProvesNothing, answer.AbsenceEligible)
}

func (h *ciPackedHead) compare(step string) (held, all int) {
	h.t.Helper()
	state, recorded := h.recorded()
	truth := checkkit.CiRecordedHeadOfForTest([]checkkit.CiRecordReadForTest{*checkkit.NewCiRecordReadForTest(core.CiRecordReadFieldsForTest{Number: ciPackedNumber, State: h.truth(), Held: true})})
	if state.Overflowed || !recorded.RunsWhole || !state.HoldsEverySuite() {
		h.t.Fatalf("%s: the record is overflowed %t, holds every run %t and the facts of every suite %t, want none overflowed and both",
			step, state.Overflowed, recorded.RunsWhole, state.HoldsEverySuite())
	}
	if !reflect.DeepEqual(recorded.Suites, truth.Suites) {
		h.t.Fatalf("%s: the record gives the suites %+v, want %+v", step, recorded.Suites, truth.Suites)
	}
	if checkkit.CiListsUnheldSuiteForTest(truth.Runs, recorded.HeldSuites) {
		h.t.Fatalf("%s: the record holds the suites %v, short of a suite of GitHub's runs %+v, so each results read asks a whole read", step, recorded.HeldSuites, truth.HeldSuites)
	}
	platform := map[string]string{}
	for _, job := range ciPackedJobs {
		platform[job] = ciPackedPlatform
	}
	names := append([]string{contracts.CIOKJob, "verify", "deploy"}, ciPackedJobs...)
	head := delivery.NewestHead{Repo: ciPackedOwner + "/" + ciPackedRepo, Number: ciPackedNumber, HeadSHA: ciPackedSHA}
	for index, ciMap := range []cichecks.Map{
		{},
		{Workflows: platform},
		{Workflows: map[string]string{"lint": ciPackedCI, contracts.CIOKJob: ciPackedCI}, Checks: map[string][]string{"verify": {"build", "test", "report"}}},
	} {
		for _, current := range []bool{true, false} {
			got, _ := checkkit.CiRecordedSelectionInputForTest(recorded, ciMap, names, current, head)
			want, _ := checkkit.CiRecordedSelectionInputForTest(truth, ciMap, names, current, head)
			gotAnswers, wantAnswers := cichecks.Select(got, names), cichecks.Select(want, names)
			for _, name := range names {
				if g, w := ciPackedAnswer(gotAnswers[name]), ciPackedAnswer(wantAnswers[name]); g != w {
					h.t.Fatalf("%s, map %d, open %t: the record answers %s with %s, want %s", step, index, current, name, g, w)
				}
			}
			if g, w := cichecks.SelectFailures(got, names), cichecks.SelectFailures(want, names); !reflect.DeepEqual(g, w) {
				h.t.Fatalf("%s, map %d, open %t: the record reports the failures %+v, want %+v", step, index, current, g, w)
			}
		}
	}
	return len(recorded.Runs), len(truth.Runs)
}

func TestAPartialRerunOfAPackedHeadHidesNoneOfTwoJobsThatBothFailed(t *testing.T) {
	t.Parallel()
	h := &ciPackedHead{t: t, rig: apitest.NewListenerCIRig(t), facts: map[string]cirecord.SuiteFacts{}}
	const suite = 500
	base := time.Date(2026, 12, 28, 15, 54, 0, 0, time.UTC)
	firstStart, firstEnd := base.Add(time.Minute), base.Add(3*time.Minute)
	h.workflowRun(suite, ciPackedPlatform, "workflow_dispatch", 1, base)
	h.run(suite, "test", "failure", 1, firstStart, firstEnd)
	h.run(suite, "test", "failure", 1, firstStart, firstEnd.Add(time.Minute))
	h.suiteCompleted(suite, "failure", base.Add(5*time.Minute), 2)

	const dispatches = 36
	h.withPackedDispatchHistory(dispatches, base)
	_, before := h.recorded()
	head := delivery.NewestHead{Repo: ciPackedOwner + "/" + ciPackedRepo, Number: ciPackedNumber, HeadSHA: ciPackedSHA}
	ciMap := cichecks.Map{Workflows: map[string]string{"test": ciPackedPlatform}}
	answers, _ := checkkit.CiSelectRecordedForTest(before, ciMap, []string{"test"}, true, head)
	if got := answers["test"]; got.Case != "" || got.Conclusion != "success" {
		t.Fatalf("before rerunning the superseded suite, got %+v, want the newer suite's success", got)
	}

	rerun := ciPackedStart(base, dispatches)
	h.workflowRun(suite, ciPackedPlatform, "workflow_dispatch", 2, rerun)
	h.run(suite, "test", "success", 2, rerun.Add(time.Minute), rerun.Add(2*time.Minute))
	h.run(suite, "test", "failure", 2, firstStart, firstEnd)
	h.suiteCompleted(suite, "failure", rerun.Add(3*time.Minute), 2)
	_, recorded := h.recorded()
	answers, _ = checkkit.CiSelectRecordedForTest(recorded, ciMap, []string{"test"}, true, head)
	if got := answers["test"]; got.Case != cichecks.CaseAmbiguous {
		t.Fatalf("after a passing rerun and a copy of the other failure, got %+v, want ambiguous", got)
	}
}

// A head whose workflow is dispatched again and again outgrows the listener's record bound. Each
// delivery is still stored, and every reader of the record, the results read, its check states and
// the settler, reads from it what it would read from a record that kept every run.
func TestAHeadPastItsRecordsBoundReadsAsTheRecordOfEveryRun(t *testing.T) {
	t.Parallel()
	for _, marks := range []string{`"trimmed_attempt":1,"trimmed_through":1`, `"trimmed_through":1`} {
		t.Run("a record an earlier build trimmed decides nothing: "+marks, func(t *testing.T) {
			var st cirecord.State
			if err := json.Unmarshal([]byte(`{"runs_whole":true,"checks":{"test":{"check_run_id":2,"app_id":"15368","suite_id":"11","status":"completed","conclusion":"success"}},
			"suites":{"10":{"id":"10","app_id":"15368","status":"completed","latest_runs":1,`+marks+`}},
			"suite_facts":{"10":{"path":"`+ciPackedCI+`","event":"push","run_id":"9","attempts":[{"number":1}]}}}`), &st); err != nil {
				t.Fatal(err)
			}
			recorded := checkkit.CiRecordedHeadOfForTest([]checkkit.CiRecordReadForTest{*checkkit.NewCiRecordReadForTest(core.CiRecordReadFieldsForTest{Number: ciPackedNumber, State: st, Held: true})})
			head := delivery.NewestHead{Repo: ciPackedOwner + "/" + ciPackedRepo, Number: ciPackedNumber, HeadSHA: ciPackedSHA}
			answers, _ := checkkit.CiSelectRecordedForTest(recorded, cichecks.Map{}, []string{"test"}, true, head)
			if got := answers["test"]; recorded.RunsWhole || recorded.HeldSuites[10] || got.Case != cichecks.CaseReadFailed {
				t.Fatalf("a record without the runs an earlier build trimmed reads whole %t, holds suite 10 %t and answers %+v, want no answer until the head is read whole",
					recorded.RunsWhole, recorded.HeldSuites[10], got)
			}
		})
	}
	h := &ciPackedHead{t: t, rig: apitest.NewListenerCIRig(t), facts: map[string]cirecord.SuiteFacts{}}

	proving := contracts.CIOKEvidenceEnd.Add(-24 * time.Hour)
	h.workflowRun(500, ciPackedCI, "push", 1, proving)
	h.run(500, contracts.CIOKJob, "success", 1, proving.Add(time.Minute), proving.Add(5*time.Minute))
	h.run(500, "lint", "success", 1, proving.Add(time.Minute), proving.Add(3*time.Minute))
	h.suiteCompleted(500, "success", proving.Add(6*time.Minute), 2)
	base := time.Date(2026, 12, 28, 15, 54, 0, 0, time.UTC)
	h.workflowRun(501, ciPackedCI, "push", 1, base)
	h.run(501, contracts.CIOKJob, "failure", 1, base.Add(time.Minute), base.Add(5*time.Minute))
	h.run(501, "lint", "failure", 1, base.Add(time.Minute), base.Add(3*time.Minute))
	h.suiteCompleted(501, "failure", base.Add(6*time.Minute), 2)
	h.compare("after the push runs")

	const dispatches, listed, lateRerun, rerunLate = 32, 24, 10, 29
	h.list(func() {
		for i := range listed {
			h.dispatched(i, dispatches-1, ciPackedStart(base, i))
		}
	})
	h.compare("after the listed workflow runs")
	var held, all int
	for i := range dispatches {
		start, rerun := ciPackedStart(base, i), i%7 == 3 && i != lateRerun
		if i < listed && !rerun {
			continue
		}
		record := h.list
		if i == listed {
			if packed, size := h.packed(); packed {
				t.Fatalf("the listed runs alone pack the record, at %d bytes, so no single delivery takes it past its bound", size)
			}
			record = func(deliver func()) { deliver() }
		}
		record(func() {
			if i >= listed {
				h.dispatched(i, dispatches-1, start)
			}
			if rerun {
				h.rerunFailed(i, dispatches-1, start, start.Add(9*time.Minute))
			}
			if i == rerunLate {
				h.rerunFailed(lateRerun, dispatches-1, ciPackedStart(base, lateRerun), start.Add(9*time.Minute))
			}
		})
		step := fmt.Sprintf("after workflow run %d", i)
		if i < listed {
			step = fmt.Sprintf("after the rerun of listed workflow run %d", i)
		}
		held, all = h.compare(step)
		if i == listed {
			h.wantPacked()
		}
	}
	h.wantPacked()
	if held != all {
		t.Fatalf("the record holds %d of %d runs, want each of them", held, all)
	}
	if state, _ := h.recorded(); !cirecordtest.SettlementReady(state) {
		t.Fatal("the record of the head, every suite completed, is not ready to settle")
	}
}

// A run that ends skipped proves nothing, so a reader of a check whose newest run skipped reads the
// newest run before it that ran. A newer run still queued may yet end so: while it is queued, the
// record keeps the suite of the check's newest completed run that ran, and reads, before and after
// the queued run skips, as a record that kept every run, whether that earlier run failed or passed.
func TestAPackedRecordKeepsTheRunAReaderFallsBackToWhileANewerRunIsQueued(t *testing.T) {
	t.Parallel()
	for _, earlier := range []string{"failure", "success"} {
		t.Run("an earlier "+earlier, func(t *testing.T) {
			t.Parallel()
			h := &ciPackedHead{t: t, rig: apitest.NewListenerCIRig(t), facts: map[string]cirecord.SuiteFacts{}}
			base := time.Date(2026, 12, 28, 15, 54, 0, 0, time.UTC)
			h.workflowRun(400, ciPackedCI, "push", 1, base)
			h.run(400, "deploy", earlier, 1, base.Add(time.Minute), base.Add(2*time.Minute))
			h.suiteCompleted(400, earlier, base.Add(3*time.Minute), 1)
			h.workflowRun(401, ciPackedCI, "push", 1, base.Add(4*time.Minute))
			newer := h.queued(401, "deploy", 1)
			newer.ObservedAt = base.Add(5 * time.Minute).Format(time.RFC3339)
			h.observe(newer)

			const dispatches = 36
			h.withPackedDispatchHistory(dispatches, base)
			h.compare("with the newer deploy run queued")

			end := ciPackedStart(base, dispatches)
			newer.Status, newer.Conclusion, newer.ObservedAt = "completed", "skipped", end.Add(time.Minute).Format(time.RFC3339)
			newer.StartedAt, newer.CompletedAt = end.Format(time.RFC3339), end.Add(time.Minute).Format(time.RFC3339)
			h.observe(newer)
			h.suiteCompleted(401, "skipped", end.Add(2*time.Minute), 1)
			h.compare("after the newer deploy run skipped")
		})
	}
}
