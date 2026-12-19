package mergebot

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

// StagingStepForTest exercises one staging step without the outer outcome rate claim.
func StagingStepForTest(ctx context.Context, b *Bot, repo string) { b.stageStep(ctx, repo) }

func StagingEvaluationForTest(b *Bot, repo string, snapshot mergewindow.Snapshot, evaluation mergewindow.Evaluation) {
	b.init()
	b.latest[repo] = evaluated{snapshot: snapshot, evaluation: evaluation}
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
	// Each permission keeps its own hour: a logged Contents refusal does not hide an Actions one.
	for range 2 {
		b.logTokenRefusal("acme/widgets", "Actions: write", errors.New("refused"))
	}
	if got := strings.Count(logs.String(), "Actions: write"); got != 1 {
		t.Fatalf("actions permission logs = %d: %s", got, logs.String())
	}
}

// Only an answer that proves GitHub started no run releases a dispatch claim: a 4xx, a rate limit,
// or a refused Actions: write token. A 5xx, a lost answer or a timeout may hide a started run.
func TestMergeBotStagingDefiniteDispatchRefusal(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		err  error
		want bool
	}{
		{"422", fmt.Errorf("POST dispatches: %w", &githubapp.StatusError{Status: 422}), true},
		{"403", fmt.Errorf("POST dispatches: %w", &githubapp.StatusError{Status: 403}), true},
		{"404", &githubapp.StatusError{Status: 404}, true},
		{"rate_limit", fmt.Errorf("POST dispatches: %w", &githubapp.RateLimitError{}), true},
		{"actions_write_refused", fmt.Errorf("mint: %w", githubapp.ErrNoActionsWrite), true},
		{"500", &githubapp.StatusError{Status: 500}, false},
		{"502", fmt.Errorf("POST dispatches: %w", &githubapp.StatusError{Status: 502}), false},
		{"lost_answer", errors.New("dispatch answer lost"), false},
		{"timeout", context.DeadlineExceeded, false},
	} {
		if got := definiteDispatchRefusal(tc.err); got != tc.want {
			t.Errorf("%s: definite = %t, want %t", tc.name, got, tc.want)
		}
	}
}

func TestMergeBotStagingRetryRecordErrorsLogOncePerStaging(t *testing.T) {
	t.Parallel()
	var logs bytes.Buffer
	b := Bot{Log: slog.New(slog.NewTextHandler(&logs, nil))}
	s := Staging{Repo: "acme/widgets", ID: uuid.Must(uuid.NewV7())}
	for range 3 {
		b.logRetryError(s, errors.New("unreadable"))
	}
	s.ID = uuid.Must(uuid.NewV7())
	b.logRetryError(s, errors.New("unreadable"))
	if got := strings.Count(logs.String(), "retry record"); got != 2 {
		t.Fatalf("retry error logs = %d: %s", got, logs.String())
	}
}

func TestMergeBotStagingMissingGatesCannotBecomeAnUnrelatedFailureLanding(t *testing.T) {
	t.Parallel()
	for _, jobs := range [][]RunJob{
		{{Name: StagingCIOKCheck, Status: "completed", Conclusion: "failure"}, {Name: "test-arm64 (1)", Status: "completed", Conclusion: "failure"}},
		{{Name: StagingPrivateNamesCheck, Status: "completed", Conclusion: "success"}, {Name: "test-arm64 (1)", Status: "completed", Conclusion: "failure"}},
		{{Name: StagingCIOKCheck, Status: "completed", Conclusion: "failure"}, {Name: StagingPrivateNamesCheck, Status: "completed", Conclusion: "skipped"}},
	} {
		if got := judgeRun(jobs); got != RunIncomplete {
			t.Fatalf("missing mandatory work can reach cause-based landing: %s", got)
		}
	}
}

type stagingRequestTestTokens struct{}

func (stagingRequestTestTokens) ContentsWriteToken(context.Context, string) (string, error) {
	return "contents-write", nil
}
func (stagingRequestTestTokens) ActionsWriteToken(context.Context, string) (string, error) {
	return "actions-write", nil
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
			b := Bot{Tokens: stagingRequestTestTokens{}}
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
		return RunJob{Name: name, Status: "completed", Conclusion: conclusion}
	}
	for _, tc := range []struct {
		name string
		jobs []RunJob
		want RunState
	}{
		{"staging gates", []RunJob{job("ci-ok (staging)", "success"), job("private-names (staging)", "success"), job("test-arm64 (1)", "success")}, RunGreen},
		{"plain gates", []RunJob{job("ci-ok", "success"), job("private-names", "success")}, RunIncomplete},
		{"plain ci gate", []RunJob{job("ci-ok", "success"), job("private-names (staging)", "success")}, RunIncomplete},
		{"missing private names", []RunJob{job("ci-ok (staging)", "success")}, RunIncomplete},
		{"failed private names", []RunJob{job("ci-ok (staging)", "success"), job("private-names (staging)", "failure")}, RunRed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := judgeRun(tc.jobs); got != tc.want {
				t.Fatalf("judgeRun = %s, want %s", got, tc.want)
			}
		})
	}
}

func TestStagingSetupRecognizesGraphCIStepIdentities(t *testing.T) {
	for _, name := range []string{
		"Download the targets job's checkout", "Check out this run's commit from the targets job's checkout",
		"Download this run's selection", "Pull the test container images", "Wait for the test container images",
		"Run ./.github/actions/install-model-tools",
		"Set up Go for the graph checks", "Set up Bazel for the graph checks",
		"Run ./.github/actions/install-tmux", "Run ./.github/actions/install-zsh",
		"Run docker/setup-buildx-action",
		"Set up Bazel and bazel-diff", "Generate en_US.UTF-8 where the runner lacks it",
		"Lay out Oh My Pi from Bazel's repository",
	} {
		if !StagingSetupStep(name) {
			t.Errorf("setup identity %q not recognized", name)
		}
	}
	for _, name := range []string{"Validate this leg's selection", "Prepare this leg's tests", "Run this leg's ordinary bazel test", "Judge this leg",
		"Check the graph, its inputs, the image triggers and the Go test name lists"} {
		if StagingSetupStep(name) {
			t.Errorf("member-controlled step %q recognized as setup", name)
		}
	}
}
