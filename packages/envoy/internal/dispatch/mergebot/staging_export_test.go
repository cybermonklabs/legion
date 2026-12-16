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

// RecordGroupForTest records the group the latest evaluation builds, as each step's recheck does.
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
	// Each permission keeps its own hour: a logged Contents refusal does not hide a Workflows one.
	for range 2 {
		b.logTokenRefusal("acme/widgets", "Workflows: write", errors.New("refused"))
	}
	if got := strings.Count(logs.String(), "Workflows: write"); got != 1 {
		t.Fatalf("workflows permission logs = %d: %s", got, logs.String())
	}
}

// workflowsRefusedTokens refuses only the Workflows write mint, as an installation without that
// grant does.
type workflowsRefusedTokens struct{ stagingRequestTestTokens }

func (workflowsRefusedTokens) WorkflowsWriteToken(context.Context, string) (string, error) {
	return "", fmt.Errorf("mint: %w", githubapp.ErrNoWorkflowsWrite)
}

// A push of a workflow change refused for want of Workflows write logs that permission, not
// Contents write, which the App holds.
func TestMergeBotStagingAWorkflowsRefusalNamesWorkflowsWrite(t *testing.T) {
	t.Parallel()
	var logs bytes.Buffer
	reads := &stagingChangeReads{changes: map[int]MemberChange{1: {Number: 1, Files: []string{".github/workflows/ci.yaml"}}}}
	b := Bot{Tokens: workflowsRefusedTokens{}, StagingGitHub: reads, Log: slog.New(slog.NewTextHandler(&logs, nil))}
	_, ok := b.stagingRequest(t.Context(), Staging{Repo: "acme/widgets", BaseSHA: "base", Members: []Member{{Number: 1, Head: "one"}}}, true, &causeCache{})
	if ok || !strings.Contains(logs.String(), "staging needs Workflows: write") || strings.Contains(logs.String(), "Contents: write") {
		t.Fatalf("a refused Workflows write push: accepted=%t, logs: %s", ok, logs.String())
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

// A run without ci-ok, or whose ci-ok did not run at the staging head, is incomplete: it cannot
// reach cause-based landing. The run's own private-names decides nothing either way.
func TestMergeBotStagingMissingGatesCannotBecomeAnUnrelatedFailureLanding(t *testing.T) {
	t.Parallel()
	for _, jobs := range [][]RunJob{
		{{Name: PrivateNamesCheck, Status: "completed", Conclusion: "success"}, {Name: "test-arm64 (1)", Status: "completed", Conclusion: "failure"}},
		{{Name: CIOKCheck, HeadSHA: "other", Status: "completed", Conclusion: "failure"}, {Name: "test-arm64 (1)", Status: "completed", Conclusion: "failure"}},
		{{Name: CIOKCheck, HeadSHA: "sha", Status: "completed", Conclusion: "skipped"}, {Name: PrivateNamesCheck, Status: "completed", Conclusion: "failure"}},
	} {
		if got := judgeRun(jobs, "sha"); got != RunIncomplete {
			t.Fatalf("missing mandatory work can reach cause-based landing: %s", got)
		}
	}
	// The control: ci-ok at the head decides, and a failed private-names beside it does not.
	if got := judgeRun([]RunJob{{Name: CIOKCheck, HeadSHA: "sha", Status: "completed", Conclusion: "success"},
		{Name: PrivateNamesCheck, Status: "completed", Conclusion: "failure"}}, "sha"); got != RunGreen {
		t.Fatalf("a green ci-ok beside a failed private-names = %s, want green", got)
	}
}

type stagingRequestTestTokens struct{}

func (stagingRequestTestTokens) ContentsWriteToken(context.Context, string) (string, error) {
	return "contents-write", nil
}
func (stagingRequestTestTokens) WorkflowsWriteToken(context.Context, string) (string, error) {
	return "workflows-write", nil
}
func (stagingRequestTestTokens) FetchToken(context.Context, string) (string, error) {
	return "contents-read", nil
}
func (stagingRequestTestTokens) StagingGranted(context.Context, string, ...string) error { return nil }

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
			request, ok := b.stagingRequest(t.Context(), Staging{Repo: "acme/widgets", BaseSHA: "base", Members: tc.members}, false, &causeCache{})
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

// stagingChangeReads answers each member's change from changes, or err, and counts the reads.
type stagingChangeReads struct {
	StagingReads
	changes map[int]MemberChange
	err     error
	reads   int
}

func (r *stagingChangeReads) Changes(_ context.Context, _ string, number int, _ string) (MemberChange, error) {
	r.reads++
	return r.changes[number], r.err
}

// GitHub refuses an App's push that adds, changes or removes a file under .github/workflows/
// unless its token holds Workflows write. So a staging push's token asks for it exactly when a
// member's pull request touches such a file, or lists its files cut short or not at all, which
// cannot show it does not; a build, which pushes nothing, never asks for it and reads no member's
// change. The two requests of one step read each member's change once.
func TestMergeBotStagingPushTokenHoldsWorkflowsWriteForAWorkflowChange(t *testing.T) {
	t.Parallel()
	members := []Member{{Number: 1, Head: "one"}, {Number: 2, Head: "two"}}
	plain := MemberChange{Number: 1, Files: []string{"main.go", ".github/actions/setup/action.yml", ".github/workflows.md"}}
	for _, tc := range []struct {
		name   string
		push   bool
		second MemberChange
		err    error
		ok     bool
		token  string
		reads  int
	}{
		{name: "a push of no workflow change", push: true, second: MemberChange{Number: 2, Files: []string{"docs/a.md"}}, ok: true, token: "contents-write", reads: 2},
		{name: "a push of a changed workflow", push: true, second: MemberChange{Number: 2, Files: []string{".github/workflows/ci.yaml"}}, ok: true, token: "workflows-write", reads: 2},
		{name: "a push of a removed workflow", push: true, second: MemberChange{Number: 2, Removed: []string{".github/workflows/old.yaml"}}, ok: true, token: "workflows-write", reads: 2},
		{name: "a push of a workflow in a subdirectory", push: true, second: MemberChange{Number: 2, Files: []string{".github/workflows/reusable/build.yaml"}, Added: []string{".github/workflows/reusable/build.yaml"}}, ok: true, token: "workflows-write", reads: 2},
		{name: "a push of a list cut short", push: true, second: MemberChange{Number: 2, Truncated: true}, ok: true, token: "workflows-write", reads: 2},
		{name: "a push whose changes are unread", push: true, err: errors.New("GitHub answered 502"), ok: true, token: "workflows-write", reads: 1},
		{name: "a build of a changed workflow", second: MemberChange{Number: 2, Files: []string{".github/workflows/ci.yaml"}}, ok: true, token: "contents-write"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reads := &stagingChangeReads{changes: map[int]MemberChange{1: plain, 2: tc.second}, err: tc.err}
			b := Bot{Tokens: stagingRequestTestTokens{}, StagingGitHub: reads}
			cache := &causeCache{}
			s := Staging{Repo: "acme/widgets", BaseSHA: "base", Members: members}
			request, ok := b.stagingRequest(t.Context(), s, tc.push, cache)
			if ok != tc.ok || request.Token != tc.token {
				t.Fatalf("staging request accepted=%t with token %q, want %t with %q", ok, request.Token, tc.ok, tc.token)
			}
			if reads.reads != tc.reads {
				t.Errorf("the request read %d member changes, want %d", reads.reads, tc.reads)
			}
			if ok && tc.push {
				// An unread change is read again; a read change is not.
				want := tc.reads
				if tc.err != nil {
					want += tc.reads
				}
				if again, _ := b.stagingRequest(t.Context(), s, true, cache); again.Token != tc.token || reads.reads != want {
					t.Errorf("a second push request of the step took %q after %d reads, want %q after %d", again.Token, reads.reads, tc.token, want)
				}
			}
		})
	}
}

// judgeRun reads ci.yaml's verdict on a merge-bot staging push run: its ci-ok at the staging head.
// The run's private-names decides nothing, and the retired routes' gate names are no verdict.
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
		{"push run gates", []RunJob{job(CIOKCheck, "success"), job(PrivateNamesCheck, "success"), job("test-arm64 (1)", "success")}, RunGreen},
		{"ci-ok alone", []RunJob{job(CIOKCheck, "success")}, RunGreen},
		{"failed private names", []RunJob{job(CIOKCheck, "success"), job(PrivateNamesCheck, "failure")}, RunGreen},
		{"failed ci-ok", []RunJob{job(CIOKCheck, "failure"), job(PrivateNamesCheck, "success")}, RunRed},
		{"dispatch gates", []RunJob{job("ci-ok (dispatch)", "success"), job("private-names (dispatch)", "success")}, RunIncomplete},
		{"push-mode gates", []RunJob{job("ci-ok (staging)", "success"), job("private-names (staging)", "success")}, RunIncomplete},
		{"ci-ok at another head", []RunJob{at("other"), job(PrivateNamesCheck, "success")}, RunIncomplete},
		{"ci-ok with no head", []RunJob{at(""), job(PrivateNamesCheck, "success")}, RunIncomplete},
		{"two ci-ok jobs", []RunJob{job(CIOKCheck, "success"), job(CIOKCheck, "success")}, RunIncomplete},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := judgeRun(tc.jobs, "sha"); got != tc.want {
				t.Fatalf("judgeRun = %s, want %s", got, tc.want)
			}
		})
	}
}

func TestStagingSetupRecognizesGraphCIStepIdentities(t *testing.T) {
	for _, name := range []string{
		"Download this run's selection", "Pull the test container images",
		"Run ./.github/actions/install-codex", "Run ./.github/actions/install-model-tools",
		"Run ./.github/actions/install-tmux", "Run ./.github/actions/install-zsh",
		"Run docker/setup-buildx-action",
		"Set up Bazel and bazel-diff", "Generate en_US.UTF-8 where the runner lacks it",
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
