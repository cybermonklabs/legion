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
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/checkkit"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/cichecks"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/delivery"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
)

const (
	ciTrimOwner    = "example-org"
	ciTrimRepo     = "example-repo"
	ciTrimNumber   = 223
	ciTrimSHA      = "5e1d4c3b2a1908f7e6d5c4b3a2918f7e6d5c4b3a"
	ciTrimPlatform = ".github/workflows/platform-checks.yml"
	ciTrimCI       = ".github/workflows/ci.yml"
)

var ciTrimJobs = []string{"plan", "build", "test", "lint", "package", "report"}

type ciTrimRun struct {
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

const (
	ciTrimHeadBound = 96 << 10
	ciTrimHeadPad   = 210
	ciTrimLongPad   = 5900
)

type ciTrimHead struct {
	t      *testing.T
	rig    *apitest.ListenerCIRig
	runs   []ciTrimRun
	facts  map[string]cirecord.SuiteFacts
	nextID uint64
	pad    int
}

func newCITrimHead(t *testing.T, pad int, opts ...cirecordtest.Option) *ciTrimHead {
	t.Helper()
	return &ciTrimHead{t: t, rig: apitest.NewListenerCIRig(t, opts...), facts: map[string]cirecord.SuiteFacts{}, pad: pad}
}

func (h *ciTrimHead) workflowRun(suite uint64, path, event string, attempt int, started time.Time) {
	h.t.Helper()
	h.rig.WorkflowRun(ciTrimOwner, ciTrimRepo, ciTrimNumber, ciTrimSHA, suite, path, event, 9000+suite, attempt, started.Format(time.RFC3339))
	id := strconv.FormatUint(suite, 10)
	facts := h.facts[id]
	facts.Path, facts.Event, facts.RunID = path, event, strconv.FormatUint(9000+suite, 10)
	facts.Attempts = append(facts.Attempts, cirecord.Attempt{Number: attempt, StartedAt: started.Format(time.RFC3339)})
	h.facts[id] = facts
}

func (h *ciTrimHead) run(suite uint64, name, conclusion string, attempt int, started, completed time.Time) {
	h.t.Helper()
	run := h.queued(suite, name, attempt)
	run.Status, run.Conclusion, run.ObservedAt = "completed", conclusion, completed.Format(time.RFC3339)
	run.StartedAt, run.CompletedAt = started.Format(time.RFC3339), completed.Format(time.RFC3339)
	h.observe(run)
}

func (h *ciTrimHead) queued(suite uint64, name string, attempt int) ciTrimRun {
	h.nextID++
	return ciTrimRun{
		Name: name, CheckRunID: h.nextID,
		URL:    fmt.Sprintf("https://github.com/%s/%s/actions/runs/%d/job/%d?%s", ciTrimOwner, ciTrimRepo, 9000+suite, h.nextID, strings.Repeat("x", h.pad)),
		Status: "queued", AppID: contracts.GithubActionsAppID, SuiteID: strconv.FormatUint(suite, 10), RunAttempt: attempt,
	}
}

func (h *ciTrimHead) observe(run ciTrimRun) {
	h.t.Helper()
	h.rig.RecordRun(contracts.CIObservation{Owner: ciTrimOwner, Repo: ciTrimRepo, Number: strconv.Itoa(ciTrimNumber), SHA: ciTrimSHA,
		CheckName: run.Name, CheckRunID: run.CheckRunID, URL: run.URL, Status: run.Status, Conclusion: run.Conclusion,
		ObservedAt: run.ObservedAt, StartedAt: run.StartedAt, CompletedAt: run.CompletedAt,
		AppID: run.AppID, SuiteID: run.SuiteID, RunAttempt: run.RunAttempt})
	if i := slices.IndexFunc(h.runs, func(held ciTrimRun) bool { return held.CheckRunID == run.CheckRunID }); i >= 0 {
		h.runs[i] = run
		return
	}
	h.runs = append(h.runs, run)
}

func (h *ciTrimHead) suiteCompleted(suite uint64, conclusion string, at time.Time, latest int) {
	h.t.Helper()
	observation := apitest.CiSuiteCompleted(ciTrimOwner, ciTrimRepo, ciTrimNumber, ciTrimSHA, suite, conclusion, at.Format(time.RFC3339))
	observation.SuiteLatestRuns = latest
	if _, err := h.rig.Store.RecordSuite(testnats.Context(h.t), observation); err != nil {
		h.t.Fatalf("fold check suite %d: %v", suite, err)
	}
}

func (h *ciTrimHead) dispatched(i, last int, start time.Time) {
	h.t.Helper()
	suite := uint64(1000 + i)
	h.workflowRun(suite, ciTrimPlatform, "workflow_dispatch", 1, start)
	for j, job := range ciTrimJobs {
		h.run(suite, job, ciTrimConclusion(i, last, job), 1, start.Add(time.Duration(j+1)*time.Minute), start.Add(time.Duration(j+2)*time.Minute))
	}
	conclusion := "success"
	if i%7 == 3 {
		conclusion = "failure"
	}
	h.suiteCompleted(suite, conclusion, start.Add(8*time.Minute), len(ciTrimJobs))
}

func ciTrimConclusion(i, last int, job string) string {
	switch {
	case job == "test" && i%7 == 3:
		return "failure"
	case job == "report" && (i%5 == 4 || i == last):
		return "skipped"
	}
	return "success"
}

func (h *ciTrimHead) rerunFailed(i, last int, start, at time.Time) {
	h.t.Helper()
	suite := uint64(1000 + i)
	h.workflowRun(suite, ciTrimPlatform, "workflow_dispatch", 2, at)
	for j, job := range ciTrimJobs {
		if job == "test" {
			h.run(suite, job, "success", 2, at.Add(time.Minute), at.Add(2*time.Minute))
			continue
		}
		h.run(suite, job, ciTrimConclusion(i, last, job), 2, start.Add(time.Duration(j+1)*time.Minute), start.Add(time.Duration(j+2)*time.Minute))
	}
	h.suiteCompleted(suite, "success", at.Add(3*time.Minute), len(ciTrimJobs))
}

func (h *ciTrimHead) truth() cirecord.State {
	h.t.Helper()
	byName := map[string][]ciTrimRun{}
	for _, run := range h.runs {
		key := contracts.CheckNameKey(run.Name)
		byName[key] = append(byName[key], run)
	}
	buf, err := json.Marshal(map[string]any{
		"owner": ciTrimOwner, "repo": ciTrimRepo, "number": strconv.Itoa(ciTrimNumber), "sha": ciTrimSHA,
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

func (h *ciTrimHead) Recorded() (cirecord.State, checkkit.CiRecordedHeadForTest) {
	h.t.Helper()
	state, held, err := h.rig.Reader.Head(testnats.Context(h.t), ciTrimOwner, ciTrimRepo, strconv.Itoa(ciTrimNumber), ciTrimSHA)
	if err != nil || !held {
		h.t.Fatalf("read the listener's record: held %t, %v", held, err)
	}
	return state, checkkit.CiRecordedHeadOfForTest([]checkkit.CiRecordReadForTest{*checkkit.NewCiRecordReadForTest(core.CiRecordReadFieldsForTest{Number: ciTrimNumber, State: state, Held: true})})
}

func ciTrimAnswer(answer cichecks.Answer) string {
	runs := make([]string, len(answer.Runs))
	for index, run := range answer.Runs {
		runs[index] = fmt.Sprintf("%s in suite %d: %s %s, %s to %s", run.Name, run.SuiteID, run.Status, run.Conclusion,
			run.StartedAt.UTC().Format(time.RFC3339), run.CompletedAt.UTC().Format(time.RFC3339))
	}
	return fmt.Sprintf("case %q, conclusion %q, runs %q, mapped %t, attempts unrecorded %t, missing %v, ci-ok proves nothing %t, absence eligible %t",
		answer.Case, answer.Conclusion, runs, answer.Mapped, answer.AttemptsUnrecorded, answer.Missing, answer.CIOKProvesNothing, answer.AbsenceEligible)
}

func (h *ciTrimHead) Compare(step string) (held, all int) {
	h.t.Helper()
	state, recorded := h.Recorded()
	truth := checkkit.CiRecordedHeadOfForTest([]checkkit.CiRecordReadForTest{*checkkit.NewCiRecordReadForTest(core.CiRecordReadFieldsForTest{Number: ciTrimNumber, State: h.truth(), Held: true})})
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
	for _, job := range ciTrimJobs {
		platform[job] = ciTrimPlatform
	}
	names := append([]string{contracts.CIOKJob, "verify", "deploy"}, ciTrimJobs...)
	head := delivery.NewestHead{Repo: ciTrimOwner + "/" + ciTrimRepo, Number: ciTrimNumber, HeadSHA: ciTrimSHA}
	for index, ciMap := range []cichecks.Map{
		{},
		{Workflows: platform},
		{Workflows: map[string]string{"lint": ciTrimCI, contracts.CIOKJob: ciTrimCI}, Checks: map[string][]string{"verify": {"build", "test", "report"}}},
	} {
		for _, current := range []bool{true, false} {
			got, _ := checkkit.CiRecordedSelectionInputForTest(recorded, ciMap, names, current, head)
			want, _ := checkkit.CiRecordedSelectionInputForTest(truth, ciMap, names, current, head)
			gotAnswers, wantAnswers := cichecks.Select(got, names), cichecks.Select(want, names)
			for _, name := range names {
				if g, w := ciTrimAnswer(gotAnswers[name]), ciTrimAnswer(wantAnswers[name]); g != w {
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

// A head whose workflow is dispatched again and again outgrows its record's bound. Each delivery is
// still stored, and every reader of the record, the results read, its check states and the settler,
// reads from it what it would read from a record that kept every run. The record's bound is a
// quarter of the listener's and each run's link is short, so the head passes its bound with a
// shorter record: each write and read decodes the whole record, which the race detector makes slow.
func TestAHeadPastItsRecordsBoundReadsAsTheRecordOfEveryRun(t *testing.T) {
	t.Parallel()
	t.Run("fresh suite attempt needs a whole read", func(t *testing.T) {
		const suite = "10"
		st := cirecord.State{
			RunsWhole: true,
			Suites: map[string]cirecord.Suite{suite: {
				ID: suite, AppID: contracts.GithubActionsAppID, Status: "completed", CompletedAttempt: 1, TrimmedAttempt: 1,
			}},
			SuiteFacts: map[string]cirecord.SuiteFacts{suite: {
				Path: ciTrimCI, Event: "push", Attempts: []cirecord.Attempt{{Number: 1}},
			}},
		}
		stored := []checkkit.CiRecordReadForTest{*checkkit.NewCiRecordReadForTest(core.CiRecordReadFieldsForTest{State: st, Held: true})}
		if got := checkkit.CiRecordedHeadOfForTest(stored); !got.HeldSuites[10] {
			t.Fatal("trimmed attempt 1 should count as held")
		}
		st.SuiteFacts[suite] = cirecord.SuiteFacts{
			Path: ciTrimCI, Event: "push", Attempts: []cirecord.Attempt{{Number: 1}, {Number: 2}},
		}
		if got := checkkit.CiRecordedHeadOfForTest(stored); got.HeldSuites[10] {
			t.Fatal("trimmed attempt 1 should not cover the runs of attempt 2")
		}
	})
	h := newCITrimHead(t, ciTrimHeadPad, cirecordtest.WithRecordBound(ciTrimHeadBound))

	proving := contracts.CIOKEvidenceEnd.Add(-24 * time.Hour)
	h.workflowRun(500, ciTrimCI, "push", 1, proving)
	h.run(500, contracts.CIOKJob, "success", 1, proving.Add(time.Minute), proving.Add(5*time.Minute))
	h.run(500, "lint", "success", 1, proving.Add(time.Minute), proving.Add(3*time.Minute))
	h.suiteCompleted(500, "success", proving.Add(6*time.Minute), 2)
	base := time.Date(2026, 12, 28, 15, 54, 0, 0, time.UTC)
	h.workflowRun(501, ciTrimCI, "push", 1, base)
	h.run(501, contracts.CIOKJob, "failure", 1, base.Add(time.Minute), base.Add(5*time.Minute))
	h.run(501, "lint", "failure", 1, base.Add(time.Minute), base.Add(3*time.Minute))
	h.suiteCompleted(501, "failure", base.Add(6*time.Minute), 2)
	h.Compare("after the push runs")

	const dispatches, lateRerun, rerunLate = 32, 10, 29
	starts := map[int]time.Time{}
	var held, all int
	for i := range dispatches {
		starts[i] = base.Add(time.Duration(10+i*10) * time.Minute)
		h.dispatched(i, dispatches-1, starts[i])
		if i%7 == 3 && i != lateRerun {
			h.rerunFailed(i, dispatches-1, starts[i], starts[i].Add(9*time.Minute))
		}
		if i == rerunLate {
			// The history has outgrown the bound by now, so the record trimmed the suites whose
			// failed attempt was rerun (1003, 1017) down to their attempt 2, and dropped their
			// runs; suite 1010, rerun only now, was trimmed at its attempt 1. A history that no
			// longer reaches the bound trims none of them.
			state, recorded := h.Recorded()
			for _, suite := range []int64{1003, 1017} {
				attempt := state.Suites[strconv.FormatInt(suite, 10)].TrimmedAttempt
				held := slices.ContainsFunc(recorded.Runs, func(run cichecks.Run) bool { return run.SuiteID == suite })
				if attempt != 2 || held {
					t.Errorf("after workflow run %d, suite %d is trimmed through attempt %d and holds runs %t, want attempt 2 and no runs", i, suite, attempt, held)
				}
			}
			if attempt := state.Suites["1010"].TrimmedAttempt; attempt != 1 {
				t.Errorf("before its late rerun, suite 1010 is trimmed through attempt %d, want 1", attempt)
			}
			h.rerunFailed(lateRerun, dispatches-1, starts[lateRerun], starts[i].Add(9*time.Minute))
		}
		held, all = h.Compare(fmt.Sprintf("after workflow run %d", i))
	}
	if held >= all {
		t.Fatalf("the record holds %d of %d runs, want fewer: it stayed within its bound without dropping a run, so this test reads no cut record", held, all)
	}
	if state, _ := h.Recorded(); !cirecordtest.SettlementReady(state) {
		t.Fatal("the record of the head, every suite completed, is not ready to settle")
	}
}

func TestAPartialRerunCannotHideTwoJobsThatBothFailed(t *testing.T) {
	t.Parallel()
	h := newCITrimHead(t, ciTrimLongPad)
	const suite = 500
	base := time.Date(2026, 12, 28, 15, 54, 0, 0, time.UTC)
	firstStart, firstEnd := base.Add(time.Minute), base.Add(3*time.Minute)
	h.workflowRun(suite, ciTrimPlatform, "workflow_dispatch", 1, base)
	h.run(suite, "test", "failure", 1, firstStart, firstEnd)
	h.run(suite, "test", "failure", 1, firstStart, firstEnd.Add(time.Minute))
	h.suiteCompleted(suite, "failure", base.Add(5*time.Minute), 2)

	const dispatches = 12
	for i := range dispatches {
		h.dispatched(i, dispatches-1, base.Add(time.Duration((i+1)*10)*time.Minute))
	}
	state, before := h.Recorded()
	if state.Suites["1000"].TrimmedAttempt == 0 {
		t.Fatal("fixture did not reach compaction")
	}
	head := delivery.NewestHead{Repo: ciTrimOwner + "/" + ciTrimRepo, Number: ciTrimNumber, HeadSHA: ciTrimSHA}
	ciMap := cichecks.Map{Workflows: map[string]string{"test": ciTrimPlatform}}
	answers, _ := checkkit.CiSelectRecordedForTest(before, ciMap, []string{"test"}, true, head)
	if got := answers["test"]; got.Case != "" || got.Conclusion != "success" {
		t.Fatalf("before rerunning the superseded suite, got %+v, want the newer suite's success", got)
	}

	rerun := base.Add(time.Duration((dispatches+1)*10) * time.Minute)
	h.workflowRun(suite, ciTrimPlatform, "workflow_dispatch", 2, rerun)
	h.run(suite, "test", "success", 2, rerun.Add(time.Minute), rerun.Add(2*time.Minute))
	h.run(suite, "test", "failure", 2, firstStart, firstEnd)
	h.suiteCompleted(suite, "failure", rerun.Add(3*time.Minute), 2)
	_, recorded := h.Recorded()
	answers, _ = checkkit.CiSelectRecordedForTest(recorded, ciMap, []string{"test"}, true, head)
	if got := answers["test"]; got.Case != cichecks.CaseAmbiguous {
		t.Fatalf("after a passing rerun and a copy of the other failure, got %+v, want ambiguous", got)
	}
}

// A run that ends skipped proves nothing, so a reader of a check whose newest run skipped reads the
// newest run before it that ran. A newer run still queued may yet end so: while it is queued, the
// record keeps the suite of the check's newest completed run that ran, and reads, before and after
// the queued run skips, as a record that kept every run, whether that earlier run failed or passed.
func TestATrimKeepsTheRunAReaderFallsBackToWhileANewerRunIsQueued(t *testing.T) {
	t.Parallel()
	for _, earlier := range []string{"failure", "success"} {
		t.Run("an earlier "+earlier, func(t *testing.T) {
			t.Parallel()
			h := newCITrimHead(t, ciTrimLongPad)
			base := time.Date(2026, 12, 28, 15, 54, 0, 0, time.UTC)
			h.workflowRun(400, ciTrimCI, "push", 1, base)
			h.run(400, "deploy", earlier, 1, base.Add(time.Minute), base.Add(2*time.Minute))
			h.suiteCompleted(400, earlier, base.Add(3*time.Minute), 1)
			h.workflowRun(401, ciTrimCI, "push", 1, base.Add(4*time.Minute))
			newer := h.queued(401, "deploy", 1)
			newer.ObservedAt = base.Add(5 * time.Minute).Format(time.RFC3339)
			h.observe(newer)

			const dispatches = 11
			for i := range dispatches {
				h.dispatched(i, dispatches-1, base.Add(time.Duration((i+1)*10)*time.Minute))
			}
			if state, _ := h.Recorded(); state.Suites["1000"].TrimmedAttempt == 0 {
				t.Fatal("fixture did not reach compaction")
			}
			h.Compare("with the newer deploy run queued")

			end := base.Add(time.Duration((dispatches+1)*10) * time.Minute)
			newer.Status, newer.Conclusion, newer.ObservedAt = "completed", "skipped", end.Add(time.Minute).Format(time.RFC3339)
			newer.StartedAt, newer.CompletedAt = end.Format(time.RFC3339), end.Add(time.Minute).Format(time.RFC3339)
			h.observe(newer)
			h.suiteCompleted(401, "skipped", end.Add(2*time.Minute), 1)
			h.Compare("after the newer deploy run skipped")
		})
	}
}
