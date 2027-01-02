package delivery

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
)

func ciTestCheck(t *testing.T, name string, id int, status, conclusion string) cistore.Check {
	t.Helper()
	var check cistore.Check
	wire := fmt.Sprintf(`{"name":%q,"check_run_id":%d,"url":"https://github.com/acme/tools/runs/%d","status":%q,"conclusion":%q}`, name, id, id, status, conclusion)
	if err := json.Unmarshal([]byte(wire), &check); err != nil {
		t.Fatalf("decode check %s: %v", name, err)
	}
	return check
}

func ciTestState(checks ...cistore.Check) cistore.State {
	st := cistore.State{Owner: "acme", Repo: "tools", Number: "70", SHA: watchH1, Checks: map[string]cistore.Check{}, RunsWhole: true}
	for _, check := range checks {
		st.Checks[check.Name] = check
	}
	return st
}

func TestTheCIVerdictIsRedAtTheFirstFailedRequiredCheckAndGreenWhenEveryRequiredCheckPassed(t *testing.T) {
	t.Parallel()
	run := func(id int) string { return fmt.Sprintf("https://github.com/acme/tools/runs/%d", id) }
	censusOpen := func(checks ...cistore.Check) cistore.State {
		st := ciTestState(checks...)
		st.RunsWhole = false
		return st
	}
	for _, tc := range []struct {
		name        string
		required    []string
		st          cistore.State
		unresolved  bool
		verdict     string
		failed      []CICheck
		running     []string
		otherFailed []CICheck
	}{
		{
			name: "the first failed required check is red while the other required checks run", required: []string{"build", "lint", "test"},
			st:      ciTestState(ciTestCheck(t, "build", 1, "completed", "failure"), ciTestCheck(t, "lint", 2, "in_progress", ""), ciTestCheck(t, "test", 3, "queued", "")),
			verdict: CIRed, failed: []CICheck{{"build", run(1)}}, running: []string{"lint", "test"},
		},
		{
			name: "a required check that still runs holds the verdict", required: []string{"build", "lint"},
			st:      ciTestState(ciTestCheck(t, "build", 1, "completed", "success"), ciTestCheck(t, "lint", 2, "in_progress", "")),
			verdict: "", running: []string{"lint"},
		},
		{
			name:     "every required check passed or skipped is green: Dispatch's own check and a failed check that is not required do not count",
			required: []string{"build", "lint", "merge-bot"},
			st: ciTestState(ciTestCheck(t, "build", 1, "completed", "success"), ciTestCheck(t, "lint", 2, "completed", "skipped"),
				ciTestCheck(t, "merge-bot", 3, "in_progress", ""), ciTestCheck(t, "docs", 4, "completed", "failure")),
			verdict: CIGreen, otherFailed: []CICheck{{"docs", run(4)}},
		},
		{
			name: "a cancelled required check gives no verdict", required: []string{"build"},
			st:      ciTestState(ciTestCheck(t, "build", 1, "completed", "cancelled")),
			verdict: "",
		},
		{
			name: "a required commit status that failed is red with its link", required: []string{"deploy/preview"},
			st: func() cistore.State {
				st := ciTestState(ciTestCheck(t, "build", 1, "completed", "success"))
				st.Statuses = map[string]cistore.Status{"deploy/preview": {Context: "deploy/preview", State: "failure", URL: "https://ci.example.test/7"}}
				return st
			}(),
			verdict: CIRed, failed: []CICheck{{"deploy/preview", "https://ci.example.test/7"}},
		},
		{
			name: "a lone failed required run is red while the run census is not whole", required: []string{"build", "lint"},
			st:         censusOpen(ciTestCheck(t, "build", 1, "completed", "failure"), ciTestCheck(t, "lint", 2, "in_progress", "")),
			unresolved: true, verdict: CIRed, failed: []CICheck{{"build", run(1)}}, running: []string{"lint"},
		},
		{
			name: "passed required runs give no verdict while the run census is not whole", required: []string{"build", "lint"},
			st:         censusOpen(ciTestCheck(t, "build", 1, "completed", "success"), ciTestCheck(t, "lint", 2, "completed", "success")),
			unresolved: true, verdict: "",
		},
		{
			name:    "without branch rules a failed check is red and every check counts",
			st:      ciTestState(ciTestCheck(t, "a", 1, "completed", "failure"), ciTestCheck(t, "b", 2, "in_progress", "")),
			verdict: CIRed, failed: []CICheck{{"a", run(1)}}, running: []string{"b"},
		},
		{
			name:    "without branch rules a check that still runs holds the verdict",
			st:      ciTestState(ciTestCheck(t, "a", 1, "completed", "success"), ciTestCheck(t, "b", 2, "in_progress", "")),
			verdict: "", running: []string{"b"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if tc.unresolved {
				details := cistore.SummaryOf(tc.st).CheckRunDetails
				if len(details) == 0 || slices.ContainsFunc(details, func(run cistore.CheckRunDetail) bool { return run.Disposition != "unresolved" }) {
					t.Fatalf("the fixture's runs are %+v, want every run unresolved", details)
				}
			}
			var result CIResult
			judgeCI(tc.st, tc.required, &result)
			if result.Verdict != tc.verdict || !slices.Equal(result.Failed, tc.failed) || !slices.Equal(result.Running, tc.running) ||
				!slices.Equal(result.OtherFailed, tc.otherFailed) {
				t.Fatalf("verdict %q, failed %v, running %v, other failed %v; want %q, %v, %v, %v",
					result.Verdict, result.Failed, result.Running, result.OtherFailed, tc.verdict, tc.failed, tc.running, tc.otherFailed)
			}
			if result.Required != (len(tc.required) != 0) {
				t.Fatalf("required %t, want %t", result.Required, len(tc.required) != 0)
			}
		})
	}
}

type fakeCIResults struct {
	mu   sync.Mutex
	told []CIResult
}

func (f *fakeCIResults) TellCIResult(_ context.Context, result CIResult) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.told = append(f.told, result)
	return nil
}

func (f *fakeCIResults) results() []CIResult {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.told)
}

func TestTheRecordWatchTellsEachHeadsCIVerdictOnceAndAgainWhenItChanges(t *testing.T) {
	t.Parallel()
	r := newRecordWatchRig(t, testnats.URL(t))
	if _, err := r.pool.Exec(r.ctx, `insert into pull_request_window_facts (repo, number, head_sha, github_readiness) values ($1, $2, $3, $4)`,
		marksRepo, watchedPull, watchH1, `{"head":"`+watchH1+`","base_ref":"main","rules":{"required":["job-a","job-b"]}}`); err != nil {
		t.Fatalf("store the branch rules of #%d: %v", watchedPull, err)
	}
	teller := &fakeCIResults{}
	r.ciResults = teller
	r.openBucket()
	r.startWatchOnly(r.pool, r.url)
	r.awaitAttaches(1)
	write := func(sha string, checks ...cistore.Check) {
		t.Helper()
		st := ciTestState(checks...)
		st.SHA = sha
		r.put(watchedPull, sha, st)
		r.barrier()
	}
	want := func(step string, n int) []CIResult {
		t.Helper()
		waitFor(t, func() bool { return len(teller.results()) >= n }, func() string {
			return fmt.Sprintf("after %s the watch told %d CI results, want %d", step, len(teller.results()), n)
		})
		told := teller.results()
		if len(told) != n {
			t.Fatalf("after %s the watch told %d CI results %+v, want %d", step, len(told), told, n)
		}
		return told
	}

	write(watchH1, ciTestCheck(t, "job-a", 901, "in_progress", ""), ciTestCheck(t, "job-b", 902, "in_progress", ""))
	want("both required jobs started", 0)
	write(watchH1, ciTestCheck(t, "job-a", 901, "completed", "failure"), ciTestCheck(t, "job-b", 902, "in_progress", ""))
	red := want("the first required job failed", 1)[0]
	if red.Verdict != CIRed || red.Repo != marksRepo || red.Number != watchedPull || red.Head != watchH1 || red.Issue != marksIssue || !red.Required ||
		!slices.Equal(red.Failed, []CICheck{{"job-a", "https://github.com/acme/tools/runs/901"}}) || !slices.Equal(red.Running, []string{"job-b"}) {
		t.Fatalf("the red result is %+v, want red for %s#%d at %.7s of %s, job-a failed with its log link and job-b still running",
			red, marksRepo, watchedPull, watchH1, marksIssue)
	}
	write(watchH1, ciTestCheck(t, "job-a", 901, "completed", "failure"), ciTestCheck(t, "job-b", 902, "completed", "success"))
	want("the other required job passed while the first stays failed", 1)
	write(watchH1, ciTestCheck(t, "job-a", 901, "completed", "failure"), ciTestCheck(t, "job-b", 902, "completed", "success"))
	want("the same red record written again", 1)
	write(watchH2, ciTestCheck(t, "job-a", 904, "completed", "failure"))
	if _, err := r.listener.Record(r.ctx, contracts.CIObservation{Owner: "other", Repo: "repo", Number: strconv.Itoa(unheldPull),
		SHA: watchH1, CheckName: "job-a", CheckRunID: 801, Status: "completed", Conclusion: "failure", ObservedAt: "2026-12-01T09:00:00Z"}); err != nil {
		t.Fatalf("record a run of other/repo#%d: %v", unheldPull, err)
	}
	r.barrier()
	write(watchH1, ciTestCheck(t, "job-a", 903, "completed", "success"), ciTestCheck(t, "job-b", 902, "completed", "success"))
	if green := want("a failure at another head, a failure of a pull request no issue holds and a passed rerun", 2)[1]; green.Verdict != CIGreen ||
		green.Head != watchH1 || green.Number != watchedPull || len(green.Failed) != 0 {
		t.Fatalf("the second result is %+v, want green for #%d at %.7s", green, watchedPull, watchH1)
	}
}
