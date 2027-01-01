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

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

func StagingStepForTest(ctx context.Context, b *Bot, repo string) { b.stageStep(ctx, repo) }

func StagingEvaluationForTest(b *Bot, repo string, snapshot mergewindow.Snapshot, evaluation mergewindow.Evaluation) {
	b.init()
	b.latest[repo] = evaluated{snapshot: snapshot, evaluation: evaluation}
}

func RecordGroupForTest(ctx context.Context, b *Bot, repo string) bool {
	b.init()
	_, err := b.recordGroup(ctx, repo, b.latest[repo])
	return err == nil
}

func ExpireStagingRefusalLogForTest(b *Bot, repo, permission string) {
	b.stagingLogs.mu.Lock()
	defer b.stagingLogs.mu.Unlock()
	b.stagingLogs.refused[repo+"\x00"+permission] = time.Now().Add(-time.Hour)
}

// RulesRetryAtForTest is the time the bot asks again for the rules of repo's default branch after
// its last read of them failed, zero where none failed.
func RulesRetryAtForTest(b *Bot, repo string) time.Time { return b.rulesFailures[repo].until }

// A sent push stalls StagingStallAfter after its send only while its test has not started, and
// the bot asks whether the test started only for an unbound push past that time. A GitHub test
// starts when the push binds its run; a build test with no build tester never starts.
func TestStagingSentPushStallsUntilItsTestStarts(t *testing.T) {
	t.Parallel()
	sent := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	reads := 0
	started := func(answer bool) func() bool { return func() bool { reads++; return answer } }
	unbound := Staging{SHA: "sha", Pushes: []StagingPush{{N: 1, SentAt: sent}}}
	bound := Staging{SHA: "sha", Pushes: []StagingPush{{N: 1, SentAt: sent, Run: 501}}}
	for _, tc := range []struct {
		name      string
		s         Staging
		at        time.Duration
		started   bool
		stall     bool
		readStart bool
	}{
		{"unbound_before_the_limit", unbound, StagingStallAfter - time.Second, false, false, false},
		{"unbound_unstarted_at_the_limit", unbound, StagingStallAfter, false, true, true},
		{"unbound_started_at_the_limit", unbound, StagingStallAfter, true, false, true},
		{"unbound_started_three_hours_later", unbound, 3 * time.Hour, true, false, true},
		{"bound_at_the_limit", bound, StagingStallAfter, false, false, false},
	} {
		reads = 0
		got := stagingStallReason(tc.s, sent.Add(tc.at), started(tc.started))
		if (got != "") != tc.stall || (reads != 0) != tc.readStart {
			t.Errorf("%s: stall reason %q after %d start reads; want a stall %t and a start read %t", tc.name, got, reads, tc.stall, tc.readStart)
		}
	}
	for _, tc := range []struct {
		name string
		s    Staging
		want bool
	}{
		{"github_bound", Staging{Pushes: []StagingPush{{N: 1, Run: 501}}}, true},
		{"github_unbound", Staging{Pushes: []StagingPush{{N: 1}}}, false},
		{"build_without_tester", Staging{Tester: TesterBuild, Pushes: []StagingPush{{N: 1}}}, false},
	} {
		if got := (&Bot{}).testStarted(t.Context(), tc.s); got != tc.want {
			t.Errorf("%s: test started %t, want %t", tc.name, got, tc.want)
		}
	}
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
		{{Name: "test-arm64 (1)", Status: "completed", Conclusion: "failure"}},
		{{Name: CIOKCheck, HeadSHA: "other", Status: "completed", Conclusion: "failure"}, {Name: "test-arm64 (1)", Status: "completed", Conclusion: "failure"}},
		{{Name: CIOKCheck, HeadSHA: "sha", Status: "completed", Conclusion: "skipped"}, {Name: "test-arm64 (1)", Status: "completed", Conclusion: "failure"}},
	} {
		if got := judgeRun(jobs, "sha"); got != RunIncomplete {
			t.Fatalf("missing mandatory work can reach cause-based landing: %s", got)
		}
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

func TestJudgeRunReadsTheStagingGates(t *testing.T) {
	job := func(name, conclusion string) RunJob {
		return RunJob{Name: name, HeadSHA: "sha", Status: "completed", Conclusion: conclusion}
	}
	at := func(head string) RunJob {
		j := job(CIOKCheck, "success")
		j.HeadSHA = head
		return j
	}
	for _, tc := range []struct {
		name string
		jobs []RunJob
		want RunState
	}{
		{"completed push jobs", []RunJob{job(CIOKCheck, "success"), job("test-arm64 (1)", "success")}, RunGreen},
		{"ci-ok alone", []RunJob{job(CIOKCheck, "success")}, RunGreen},
		{"failed job beside ci-ok", []RunJob{job(CIOKCheck, "success"), job("test-arm64 (1)", "failure")}, RunRed},
		{"unfinished job beside ci-ok", []RunJob{job(CIOKCheck, "success"), {Name: "test-arm64 (1)", Status: "in_progress"}}, RunIncomplete},
		{"failed ci-ok", []RunJob{job(CIOKCheck, "failure")}, RunRed},
		{"one-job workflow passes", []RunJob{job("ci", "success")}, RunGreen},
		{"one-job workflow fails", []RunJob{job("ci", "failure")}, RunRed},
		{"one-job workflow skipped", []RunJob{job(CICheck, "skipped")}, RunIncomplete},
		{"one-job verdict at another head", []RunJob{{Name: CICheck, HeadSHA: "other", Status: "completed", Conclusion: "success"}}, RunIncomplete},
		{"one-job verdict with no head", []RunJob{{Name: CICheck, Status: "completed", Conclusion: "success"}}, RunIncomplete},
		{"ci from another workflow layout", []RunJob{job("ci", "success"), job("lint", "success")}, RunIncomplete},
		{"legacy verdict cannot be replaced by ci", []RunJob{job(CIOKCheck, "skipped"), job("ci", "success")}, RunIncomplete},
		{"wrong sole job cannot pass", []RunJob{job("ci (dispatch)", "success")}, RunIncomplete},
		{"dispatch verdict", []RunJob{job("ci-ok (dispatch)", "success")}, RunIncomplete},
		{"push-mode verdict", []RunJob{job("ci-ok (staging)", "success")}, RunIncomplete},
		{"ci-ok at another head", []RunJob{at("other")}, RunIncomplete},
		{"ci-ok with no head", []RunJob{at("")}, RunIncomplete},
		{"two ci-ok jobs", []RunJob{job(CIOKCheck, "success"), job(CIOKCheck, "success")}, RunIncomplete},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := judgeRun(tc.jobs, "sha"); got != tc.want {
				t.Fatalf("judgeRun = %s, want %s", got, tc.want)
			}
		})
	}
}

func TestStagingCIIndexAndVerdictWithPackageJobs(t *testing.T) {
	t.Parallel()
	ci := RunJob{Name: "ci", HeadSHA: "sha", Status: "completed", Conclusion: "success", Steps: 4}
	prepare := RunJob{Name: "prepare-packages", HeadSHA: "sha", Status: "completed", Conclusion: "skipped"}
	part := RunJob{Name: "package-part", HeadSHA: "sha", Status: "completed", Conclusion: "skipped"}
	rollup := RunJob{Name: "ci-ok", HeadSHA: "sha", Status: "completed", Conclusion: "success"}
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
			if got := StagingCIIndex(test.jobs); got != test.want {
				t.Fatalf("StagingCIIndex = %d, want %d", got, test.want)
			}
			want := RunGreen
			if test.want < 0 {
				want = RunIncomplete
			}
			if got := judgeRun(test.jobs, "sha"); got != want {
				t.Fatalf("judgeRun = %s, want %s", got, want)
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
				if StagingCIIndex(jobs) != -1 || judgeRun(jobs, "sha") != RunIncomplete {
					t.Fatalf("accepted malformed placeholder: %+v", jobs[index])
				}
			})
		}
	}
	jobs := []RunJob{prepare, ci, part}
	for index := range jobs {
		jobs[index].HeadSHA = ""
	}
	if StagingCIIndex(jobs) != -1 {
		t.Fatal("accepted three jobs without a head")
	}
	jobs = []RunJob{prepare, ci, part}
	if judgeRun(jobs, "other") != RunIncomplete {
		t.Fatal("accepted ci from a different staging head")
	}
	jobs[1].Conclusion = "failure"
	if judgeRun(jobs, "sha") != RunRed {
		t.Fatal("lost the ci failure")
	}
	jobs[1].Conclusion, jobs[1].Steps = "skipped", 0
	if judgeRun(jobs, "sha") != RunIncomplete {
		t.Fatal("accepted a skipped ci with skipped package jobs")
	}
}

func TestStagingSetupRecognizesGraphCIStepIdentities(t *testing.T) {
	for _, name := range []string{
		"Download this run's selection", "Pull the test container images",
		"Run ./.github/actions/install-tmux", "Run ./.github/actions/install-zsh",
		"Set up Bazel", "Generate en_US.UTF-8 where the runner lacks it",
	} {
		if !StagingSetupStep(name) {
			t.Errorf("setup identity %q not recognized", name)
		}
	}
	for _, name := range []string{"Validate this leg's selection", "Prepare this leg's tests", "Run this leg's ordinary bazel test", "Judge this leg"} {
		if StagingSetupStep(name) {
			t.Errorf("member-controlled step %q recognized as setup", name)
		}
	}
}
