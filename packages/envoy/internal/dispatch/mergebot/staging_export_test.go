package mergebot

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

func StagingStepForTest(ctx context.Context, b *Bot, repo string) { b.stageStep(ctx, repo) }

func StagingEvaluationForTest(b *Bot, repo string, snapshot mergewindow.Snapshot, evaluation mergewindow.Evaluation) {
	b.init()
	b.latest[repo] = evaluated{snapshot: snapshot, evaluation: evaluation}
}

func RecordGroupForTest(ctx context.Context, b *Bot, repo string) bool {
	b.init()
	return b.recordGroup(ctx, repo, b.latest[repo])
}

func ExpireStagingRefusalLogForTest(b *Bot, repo, permission string) {
	b.stagingLogs.mu.Lock()
	defer b.stagingLogs.mu.Unlock()
	b.stagingLogs.refused[repo+"\x00"+permission] = time.Now().Add(-time.Hour)
}

func TestMergeBotStagingSplitsAtTheNearestWholeUnitBoundary(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		members []Member
		want    [][]int
	}{
		{"stacked_pair", []Member{{Number: 1}, {Number: 2, Lower: 1}, {Number: 3}, {Number: 4}}, [][]int{{1, 2}, {3, 4}}},
		{"earlier_tie", []Member{{Number: 1}, {Number: 2}, {Number: 3}}, [][]int{{1}, {2, 3}}},
		{"chain_of_three", []Member{{Number: 1}, {Number: 2, Lower: 1}, {Number: 3, Lower: 2}, {Number: 4}}, [][]int{{1, 2, 3}, {4}}},
		{"one_unit", []Member{{Number: 1}, {Number: 2, Lower: 1}}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := splitStaging(tc.members); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("split = %v; want %v", got, tc.want)
			}
		})
	}
}

func TestMergeBotStagingTokenRefusalLogsOncePerRepositoryPerHour(t *testing.T) {
	t.Parallel()
	var logs bytes.Buffer
	b := Bot{Log: slog.New(slog.NewTextHandler(&logs, nil))}
	for range 3 {
		b.logTokenRefusal("acme/widgets", "Contents: write", errors.New("refused"))
	}
	b.logTokenRefusal("acme/other", "Contents: write", errors.New("refused"))
	if got := strings.Count(logs.String(), "Contents: write"); got != 2 {
		t.Fatalf("permission logs = %d: %s", got, logs.String())
	}
	ExpireStagingRefusalLogForTest(&b, "acme/widgets", "Contents: write")
	b.logTokenRefusal("acme/widgets", "Contents: write", errors.New("refused"))
	if got := strings.Count(logs.String(), "Contents: write"); got != 3 {
		t.Fatalf("expired permission log = %d: %s", got, logs.String())
	}
	for range 2 {
		b.logTokenRefusal("acme/widgets", "Actions: write", errors.New("refused"))
	}
	if got := strings.Count(logs.String(), "Actions: write"); got != 1 {
		t.Fatalf("actions permission logs = %d: %s", got, logs.String())
	}
}

func TestMergeBotStagingMissingGatesCannotBecomeAnUnrelatedFailureLanding(t *testing.T) {
	t.Parallel()
	for _, jobs := range [][]RunJob{
		{{Name: "private-names", Status: "completed", Conclusion: "success"}, {Name: "test-arm64 (1)", Status: "completed", Conclusion: "failure"}},
		{{Name: contracts.CIOKJob, HeadSHA: "other", Status: "completed", Conclusion: "failure"}, {Name: "test-arm64 (1)", Status: "completed", Conclusion: "failure"}},
		{{Name: contracts.CIOKJob, HeadSHA: "sha", Status: "completed", Conclusion: "skipped"}, {Name: "private-names", Status: "completed", Conclusion: "failure"}},
	} {
		if got := judgeNames.JudgeRun(jobs, "sha"); got != RunIncomplete {
			t.Fatalf("missing mandatory work can reach cause-based landing: %s", got)
		}
	}
	if got := judgeNames.JudgeRun([]RunJob{{Name: contracts.CIOKJob, HeadSHA: "sha", Status: "completed", Conclusion: "success"},
		{Name: "private-names", Status: "completed", Conclusion: "failure"}}, "sha"); got != RunGreen {
		t.Fatalf("a green ci-ok beside a failed private-names = %s, want green", got)
	}
}

type stagingRequestTestTokens struct{}

func (stagingRequestTestTokens) StagingAccess(context.Context, string, bool) (StagingAccess, error) {
	return StagingAccess{Token: "contents-write"}, nil
}

func TestMergeBotStagingRequestRejectsMissingLower(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		members []Member
		ok      bool
		below   []string
	}{
		{"root", []Member{{Number: 1, Head: "one"}}, true, []string{""}},
		{"whole_chain", []Member{{Number: 1, Head: "one"}, {Number: 2, Head: "two", Lower: 1}}, true, []string{"", "one"}},
		{"missing_lower", []Member{{Number: 2, Head: "two", Lower: 1}}, false, nil},
		{"missing_lower_head", []Member{{Number: 1}, {Number: 2, Head: "two", Lower: 1}}, false, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := Bot{Tokens: stagingRequestTestTokens{}, StagingGitHub: memberChanges{}}
			request, ok := b.stagingRequest(t.Context(), Staging{Repo: "acme/widgets", BaseSHA: "base", Members: tc.members})
			if ok != tc.ok {
				t.Fatalf("staging request accepted=%t, want %t: %+v", ok, tc.ok, request)
			}
			if ok {
				below := make([]string, len(request.Members))
				for i, member := range request.Members {
					below[i] = member.Below
				}
				if !reflect.DeepEqual(below, tc.below) {
					t.Fatalf("lower heads=%v, want %v", below, tc.below)
				}
			}
		})
	}
}

func TestStagingCIIndexReadsTheLayout(t *testing.T) {
	t.Parallel()
	split := StagingConfig{SingleJob: "ci", VerdictJob: "ci-ok"}
	publisher := StagingConfig{SingleJob: "ci", VerdictJob: "ci-ok", ReportJob: "report / report", ExemptJob: "private-names"}
	same := StagingConfig{SingleJob: "V", VerdictJob: "V"}
	for _, tc := range []struct {
		name   string
		config StagingConfig
		jobs   []string
		want   int
	}{
		{"the single job alone", split, []string{"ci"}, 0},
		{"the single job beside a job no setting names", split, []string{"report / report", "ci"}, -1},
		{"the single job beside the publisher", publisher, []string{"report / report", "ci"}, 1},
		{"the single job beside the exempt job", publisher, []string{"ci", "private-names"}, -1},
		{"the single job beside two jobs of the publisher's name", publisher, []string{"ci", "report / report", "report / report"}, -1},
		{"the single job beside the verdict job", split, []string{"ci", "ci-ok"}, -1},
		{"the single job twice", split, []string{"ci", "ci"}, -1},
		{"no single job", split, []string{"report / report"}, -1},
		{"no single job configured", StagingConfig{VerdictJob: "ci-ok"}, []string{"ci"}, -1},
		{"only the single job configured, beside a job no setting names", StagingConfig{SingleJob: "ci"}, []string{"ci", "report / report"}, -1},
		{"the same name for both, alone", same, []string{"V"}, 0},
		{"the same name for both, beside a leg", same, []string{"test (1)", "V"}, -1},
		{"the same name for both, twice", same, []string{"V", "V"}, -1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			jobs := make([]RunJob, len(tc.jobs))
			for i, name := range tc.jobs {
				jobs[i] = RunJob{Name: name, HeadSHA: "sha", Status: "completed", Conclusion: "success"}
			}
			if got := tc.config.StagingCIIndex(jobs); got != tc.want {
				t.Fatalf("StagingCIIndex(%+v, %v) = %d, want %d", tc.config, tc.jobs, got, tc.want)
			}
		})
	}
}

func TestJudgeRunReadsTheStagingGates(t *testing.T) {
	job := func(name, conclusion string) RunJob {
		return RunJob{Name: name, HeadSHA: "sha", Status: "completed", Conclusion: conclusion}
	}
	at := func(head string) RunJob {
		j := job(contracts.CIOKJob, "success")
		j.HeadSHA = head
		return j
	}
	for _, tc := range []struct {
		name string
		jobs []RunJob
		want RunState
	}{
		{"push run gates", []RunJob{job(contracts.CIOKJob, "success"), job("private-names", "success"), job("test-arm64 (1)", "success")}, RunGreen},
		{"ci-ok alone", []RunJob{job(contracts.CIOKJob, "success")}, RunGreen},
		{"one-job workflow passes", []RunJob{job("ci", "success")}, RunGreen},
		{"one-job workflow fails", []RunJob{job("ci", "failure")}, RunRed},
		{"one-job workflow skipped", []RunJob{job(contracts.CIJob, "skipped")}, RunIncomplete},
		{"one-job verdict at another head", []RunJob{{Name: contracts.CIJob, HeadSHA: "other", Status: "completed", Conclusion: "success"}}, RunIncomplete},
		{"one-job verdict with no head", []RunJob{{Name: contracts.CIJob, Status: "completed", Conclusion: "success"}}, RunIncomplete},
		{"ci beside a job no setting names", []RunJob{job("ci", "success"), job("lint", "success")}, RunIncomplete},
		{"ci passed beside a skipped job no setting names", []RunJob{job("ci", "success"), job("report", "skipped")}, RunIncomplete},
		{"ci failed beside a passed job no setting names", []RunJob{job("ci", "failure"), job("report", "success")}, RunIncomplete},
		{"ci failed beside a skipped job no setting names", []RunJob{job("ci", "failure"), job("report", "skipped")}, RunIncomplete},
		{"ci passed beside a failed job no setting names", []RunJob{job("ci", "success"), job("report", "failure")}, RunIncomplete},
		{"ci skipped beside a passed job", []RunJob{job("ci", "skipped"), job("report", "success")}, RunIncomplete},
		{"ci beside a running job", []RunJob{job("ci", "success"), {Name: "report", HeadSHA: "sha", Status: "in_progress"}}, RunIncomplete},
		{"two ci jobs", []RunJob{job("ci", "success"), job("ci", "success")}, RunIncomplete},
		{"ci beside the verdict job is a layout the reader does not know", []RunJob{job("ci", "success"), job(contracts.CIOKJob, "failure")}, RunIncomplete},
		{"legacy verdict cannot be replaced by ci", []RunJob{job(contracts.CIOKJob, "skipped"), job("ci", "success")}, RunIncomplete},
		{"failed private names", []RunJob{job(contracts.CIOKJob, "success"), job("private-names", "failure")}, RunGreen},
		{"failed ci-ok", []RunJob{job(contracts.CIOKJob, "failure"), job("private-names", "success")}, RunRed},
		{"wrong sole job cannot pass", []RunJob{job("ci (dispatch)", "success")}, RunIncomplete},
		{"dispatch gates", []RunJob{job("ci-ok (dispatch)", "success"), job("private-names (dispatch)", "success")}, RunIncomplete},
		{"push-mode gates", []RunJob{job("ci-ok (staging)", "success"), job("private-names (staging)", "success")}, RunIncomplete},
		{"ci-ok at another head", []RunJob{at("other"), job("private-names", "success")}, RunIncomplete},
		{"ci-ok with no head", []RunJob{at(""), job("private-names", "success")}, RunIncomplete},
		{"two ci-ok jobs", []RunJob{job(contracts.CIOKJob, "success"), job(contracts.CIOKJob, "success")}, RunIncomplete},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := judgeNames.JudgeRun(tc.jobs, "sha"); got != tc.want {
				t.Fatalf("judgeRun = %s, want %s", got, tc.want)
			}
		})
	}
}

var judgeNames = StagingConfig{VerdictJob: "ci-ok", SingleJob: "ci", ExemptJob: "private-names"}

// One rule reads the job layout of a staging run: the single job, the publisher beside it, and the
// package jobs where every one of them is skipped at the single job's head. The exempt job runs in
// the split workflow, so a run that lists it is a layout this rule does not read.
func TestStagingCIIndexAndVerdictWithPackageJobs(t *testing.T) {
	t.Parallel()
	names := judgeNames
	names.ReportJob = "report / report"
	names.PackageJobs = []string{"prepare-packages", "package-part"}
	ci := RunJob{Name: "ci", HeadSHA: "sha", Status: "completed", Conclusion: "success", Steps: 4}
	prepare := RunJob{Name: "prepare-packages", HeadSHA: "sha", Status: "completed", Conclusion: "skipped"}
	part := RunJob{Name: "package-part", HeadSHA: "sha", Status: "completed", Conclusion: "skipped"}
	rollup := RunJob{Name: "ci-ok", HeadSHA: "sha", Status: "completed", Conclusion: "success"}
	report := RunJob{Name: "report / report", HeadSHA: "sha", Status: "completed", Conclusion: "success"}
	other := RunJob{Name: "lint", HeadSHA: "sha", Status: "completed", Conclusion: "skipped"}
	for _, test := range []struct {
		name string
		jobs []RunJob
		want int
	}{
		{"sole ci", []RunJob{ci}, 0},
		{"ci first", []RunJob{ci, prepare, part}, 0},
		{"ci middle", []RunJob{part, ci, prepare}, 1},
		{"ci last", []RunJob{prepare, part, ci}, 2},
		{"ci beside the publisher", []RunJob{ci, report}, 0},
		{"ci beside the publisher and both package jobs", []RunJob{report, ci, prepare, part}, 1},
		{"no jobs", nil, -1},
		{"no ci", []RunJob{prepare, part}, -1},
		{"missing prepare", []RunJob{ci, part}, -1},
		{"missing part", []RunJob{ci, prepare}, -1},
		{"duplicate prepare", []RunJob{ci, prepare, prepare}, -1},
		{"duplicate part", []RunJob{ci, part, part}, -1},
		{"duplicate ci", []RunJob{ci, ci, part}, -1},
		{"unknown skipped job", []RunJob{ci, other, part}, -1},
		{"extra skipped job", []RunJob{ci, prepare, part, other}, -1},
		{"mixed verdicts", []RunJob{ci, rollup}, -1},
		{"rollup in place of ci", []RunJob{rollup, prepare, part}, -1},
		{"extra rollup", []RunJob{ci, prepare, part, rollup}, -1},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := names.StagingCIIndex(test.jobs); got != test.want {
				t.Fatalf("StagingCIIndex = %d, want %d", got, test.want)
			}
			want := RunGreen
			if test.want < 0 {
				want = RunIncomplete
			}
			if got := names.JudgeRun(test.jobs, "sha"); got != want {
				t.Fatalf("JudgeRun = %s, want %s", got, want)
			}
		})
	}
	for _, change := range []struct {
		name string
		edit func(*RunJob)
	}{
		{"unfinished", func(job *RunJob) { job.Status = "in_progress" }},
		{"passed", func(job *RunJob) { job.Conclusion = "success" }},
		{"neutral", func(job *RunJob) { job.Conclusion = "neutral" }},
		{"failed", func(job *RunJob) { job.Conclusion = "failure" }},
		{"no conclusion", func(job *RunJob) { job.Conclusion = "" }},
		{"has steps", func(job *RunJob) { job.Steps = 1 }},
		{"different head", func(job *RunJob) { job.HeadSHA = "other" }},
		{"missing head", func(job *RunJob) { job.HeadSHA = "" }},
	} {
		for _, index := range []int{0, 2} {
			jobs := []RunJob{prepare, ci, part}
			t.Run(jobs[index].Name+"/"+change.name, func(t *testing.T) {
				change.edit(&jobs[index])
				if names.StagingCIIndex(jobs) != -1 || names.JudgeRun(jobs, "sha") != RunIncomplete {
					t.Fatalf("accepted malformed placeholder: %+v", jobs[index])
				}
			})
		}
	}
	jobs := []RunJob{prepare, ci, part}
	for index := range jobs {
		jobs[index].HeadSHA = ""
	}
	if names.StagingCIIndex(jobs) != -1 {
		t.Fatal("accepted three jobs without a head")
	}
	jobs = []RunJob{prepare, ci, part}
	if names.JudgeRun(jobs, "other") != RunIncomplete {
		t.Fatal("accepted ci from a different staging head")
	}
	jobs[1].Conclusion = "failure"
	if names.JudgeRun(jobs, "sha") != RunRed {
		t.Fatal("lost the ci failure")
	}
	jobs[1].Conclusion, jobs[1].Steps = "skipped", 0
	if names.JudgeRun(jobs, "sha") != RunIncomplete {
		t.Fatal("accepted a skipped ci with skipped package jobs")
	}
}

// The broad reading of a failed report job belongs to the staging transition, which knows it reads
// a staging run. JudgeRun keeps its contract for every caller: a report job that did not pass
// makes the run red, whether or not the settings name it.
func TestJudgeRunKeepsItsContractForTheReportJob(t *testing.T) {
	t.Parallel()
	named := judgeNames
	named.ReportJob = "report"
	job := func(name, conclusion string) RunJob {
		return RunJob{Name: name, HeadSHA: "sha", Status: "completed", Conclusion: conclusion}
	}
	for _, tc := range []struct {
		name   string
		config StagingConfig
		jobs   []RunJob
		want   RunState
	}{
		{"a failed report job with the settings naming it", named, []RunJob{job(contracts.CIOKJob, "success"), job("report", "failure")}, RunRed},
		{"a failed report job with no report job configured", judgeNames, []RunJob{job(contracts.CIOKJob, "success"), job("report", "failure")}, RunRed},
		{"a passed report job with the settings naming it", named, []RunJob{job(contracts.CIOKJob, "success"), job("report", "success")}, RunGreen},
		{"a passed report job with no report job configured", judgeNames, []RunJob{job(contracts.CIOKJob, "success"), job("report", "success")}, RunGreen},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.config.JudgeRun(tc.jobs, "sha"); got != tc.want {
				t.Fatalf("JudgeRun = %s, want %s", got, tc.want)
			}
		})
	}
}

// Two jobs of the configured name are no publisher: a cancellation of either runs the group
// again, as it does where no report job is configured.
func TestRecoveryReadsTheReportJobOnlyWhereItIsUnique(t *testing.T) {
	t.Parallel()
	named := judgeNames
	named.ReportJob = "report"
	job := func(name, conclusion string) RunJob {
		return RunJob{Name: name, HeadSHA: "sha", Status: "completed", Conclusion: conclusion, Steps: 1, FailedSteps: 1}
	}
	one := []RunJob{job(contracts.CIOKJob, "success"), job("report", "cancelled")}
	if got := named.recoveryOf(one, nil); got.Restart {
		t.Fatalf("a cancelled report job ran the group again: %+v", got)
	}
	two := []RunJob{job(contracts.CIOKJob, "success"), job("report", "success"), job("report", "cancelled")}
	if got := named.recoveryOf(two, nil); !got.Restart {
		t.Fatalf("two jobs named report did not run the group again: %+v", got)
	}
}

func TestFailedOnlyInReport(t *testing.T) {
	t.Parallel()
	named := judgeNames
	named.ReportJob = "report"
	job := func(name, conclusion string) RunJob {
		return RunJob{Name: name, HeadSHA: "sha", Status: "completed", Conclusion: conclusion}
	}
	for _, tc := range []struct {
		name   string
		config StagingConfig
		jobs   []RunJob
		want   bool
	}{
		{"the report job alone failed", named, []RunJob{job(contracts.CIOKJob, "success"), job("report", "failure")}, true},
		{"no verdict job beside it", named, []RunJob{job("report", "failure")}, false},
		{"a skipped verdict job beside it", named, []RunJob{job(contracts.CIOKJob, "skipped"), job("report", "failure")}, false},
		{"a verdict job at another head", named, []RunJob{{Name: contracts.CIOKJob, HeadSHA: "other", Status: "completed", Conclusion: "success"}, job("report", "failure")}, false},
		{"two verdict jobs beside it", named, []RunJob{job(contracts.CIOKJob, "success"), job(contracts.CIOKJob, "success"), job("report", "failure")}, false},
		{"an unfinished report job", named, []RunJob{job(contracts.CIOKJob, "success"), {Name: "report", HeadSHA: "sha", Status: "in_progress"}}, false},
		{"a report job with no conclusion", named, []RunJob{job(contracts.CIOKJob, "success"), {Name: "report", HeadSHA: "sha", Status: "completed"}}, false},
		{"the report job timed out", named, []RunJob{job(contracts.CIOKJob, "success"), job("report", "timed_out")}, true},
		{"the report job was cancelled", named, []RunJob{job(contracts.CIOKJob, "success"), job("report", "cancelled")}, true},
		{"a third job failed beside it", named, []RunJob{job(contracts.CIOKJob, "success"), job("report", "failure"), job("lint", "failure")}, false},
		{"the exempt job failed beside it", named, []RunJob{job(contracts.CIOKJob, "success"), job("private-names", "failure"), job("report", "failure")}, false},
		{"the verdict job failed beside it", named, []RunJob{job(contracts.CIOKJob, "failure"), job("report", "failure")}, false},
		{"a third job is still running", named, []RunJob{job(contracts.CIOKJob, "success"), job("report", "failure"), {Name: "lint", Status: "in_progress"}}, false},
		{"the report job passed", named, []RunJob{job(contracts.CIOKJob, "success"), job("report", "success")}, false},
		{"the report job was skipped", named, []RunJob{job(contracts.CIOKJob, "success"), job("report", "skipped")}, false},
		{"no report job is configured", judgeNames, []RunJob{job(contracts.CIOKJob, "success"), job("report", "failure")}, false},
		{"a matrix entry of the report job", named, []RunJob{job(contracts.CIOKJob, "success"), job("report (1)", "failure")}, false},
		{"two jobs of the report job's name", named, []RunJob{job(contracts.CIOKJob, "success"), job("report", "success"), job("report", "failure")}, false},
		{"the report job also named exempt", StagingConfig{VerdictJob: "ci-ok", SingleJob: "ci", ExemptJob: "report", ReportJob: "report"},
			[]RunJob{job(contracts.CIOKJob, "success"), job("report", "failure")}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.config.failedOnlyInReport(tc.jobs, "sha"); got != tc.want {
				t.Fatalf("failedOnlyInReport = %t, want %t", got, tc.want)
			}
		})
	}
}

func TestStagingSetupRecognizesConfiguredActionCleanup(t *testing.T) {
	t.Parallel()
	config := StagingConfig{SetupSteps: []string{"Run acme/prepare-runner"}}
	for _, tc := range []struct {
		step   string
		single bool
		setup  bool
	}{
		{step: "Post Run acme/prepare-runner@v2", setup: true},
		{step: "Post Run acme/test-candidate@v2"},
		{step: "Post Run acme/prepare-runner@v2", single: true},
	} {
		if got := config.IsSetupStep(tc.step, tc.single); got != tc.setup {
			t.Errorf("step %q in single-job layout %t: setup = %t, want %t", tc.step, tc.single, got, tc.setup)
		}
	}
}
