package mergebot_test

import (
	"context"
	"log/slog"
	"reflect"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/logtest"
)

// The bot hands the gate a pull request's checks as the window's snapshot holds them at
// ChecksHead: the failed, running and strictly successful names the gate answers a check CI proves
// from, and the contexts of the commit statuses there, which the gate reads to fail closed on a
// name a status shares; the window's passed list is no evidence of the gate's. The pull request's
// head moved past ChecksHead here, so a copy that names the head row's head as the evidence's head
// fails, as does one that drops the statuses.
func TestSnapshotChecksOfCopiesTheChecksAtTheHead(t *testing.T) {
	t.Parallel()
	pr := mergewindow.PullRequest{Number: 7, Head: "head-new", ChecksHead: "head-old",
		FailedChecks: []string{"lint"}, PassedChecks: []string{"ci-ok", "optional"}, RunningChecks: []string{"slow"},
		SuccessfulChecks: []string{"ci-ok"}, StatusContexts: []string{"deploy/preview"}}
	want := mergebot.SnapshotChecks{Head: "head-old", Failed: []string{"lint"}, Running: []string{"slow"},
		Successful: []string{"ci-ok"}, Statuses: []string{"deploy/preview"}}
	if got := mergebot.SnapshotChecksOf(pr); !reflect.DeepEqual(got, want) {
		t.Fatalf("SnapshotChecksOf = %+v, want %+v", got, want)
	}
}

// Each step that reads issues' results writes one line of what it read: #1 and #2 of ACME-1, whose
// read selects twelve heads of a check CI proves, and #3 of ACME-2, which has none, are three
// reads, two of them of such a check, for 24 heads in all. A step that drains two judgements of
// the repository reads each pull request twice and still writes one line, of both judgements'
// reads. A step that reads no issue's results, here of pull requests with no issue, writes no line.
func TestTheBotWritesOneLineOfTheIssuesResultsEachStepRead(t *testing.T) {
	t.Parallel()
	const line = "dispatch: merge bot: read the issues' results"
	step := func(t *testing.T, prs []mergewindow.PullRequest, judgements int) []map[string]any {
		t.Helper()
		var records logtest.Recorder
		bot := &mergebot.Bot{Modes: mergebot.Modes{botRepo: mergebot.ModePrint}, GroupSizes: mergebot.GroupSizes{botRepo: 4}, Store: &modeStepStore{},
			GitHub: newFakeReads(t), Now: func() time.Time { return botPassAt }, Log: slog.New(&records),
			Results: func(_ context.Context, issue, _, _, _ string, _ int, _ mergebot.SnapshotChecks) (mergebot.IssueResults, error) {
				if issue == "ACME-1" {
					return mergebot.IssueResults{Read: true, CIHeads: 12}, nil
				}
				return mergebot.IssueResults{Read: true}, nil
			}}
		for judgement := range judgements {
			in := botInput(prs, 4)
			in.Evaluation.Judgement = int64(judgement + 1)
			bot.OnEvaluation(t.Context(), botRepo, in.Snapshot, in.Evaluation)
		}
		bot.Step(t.Context())
		var lines []map[string]any
		for _, record := range records.Records() {
			if record.Message != line {
				continue
			}
			attrs := map[string]any{}
			record.Attrs(func(attr slog.Attr) bool {
				attrs[attr.Key] = attr.Value.Any()
				return true
			})
			lines = append(lines, attrs)
		}
		return lines
	}
	threeReads := func() []mergewindow.PullRequest {
		var prs []mergewindow.PullRequest
		for number, issue := range map[int]string{1: "ACME-1", 2: "ACME-1", 3: "ACME-2"} {
			pr := readyPull(number, 1)
			pr.Rank.IssueKey = issue
			prs = append(prs, pr)
		}
		return prs
	}
	t.Run("a step that read three", func(t *testing.T) {
		t.Parallel()
		want := []map[string]any{{"repo": botRepo, "reads": int64(3), "failed": int64(0), "ci_reads": int64(2), "ci_heads": int64(24), "issues": "ACME-1:2,ACME-2:1"}}
		if got := step(t, threeReads(), 1); !reflect.DeepEqual(got, want) {
			t.Fatalf("the step logged %v, want %v", got, want)
		}
	})
	t.Run("a step that drained two judgements", func(t *testing.T) {
		t.Parallel()
		want := []map[string]any{{"repo": botRepo, "reads": int64(6), "failed": int64(0), "ci_reads": int64(4), "ci_heads": int64(48), "issues": "ACME-1:4,ACME-2:2"}}
		if got := step(t, threeReads(), 2); !reflect.DeepEqual(got, want) {
			t.Fatalf("the step that drained two judgements logged %v, want one line of both: %v", got, want)
		}
	})
	t.Run("a step that read nothing", func(t *testing.T) {
		t.Parallel()
		pr := readyPull(1, 1)
		pr.Rank.HasIssue, pr.Rank.IssueKey = false, ""
		if got := step(t, []mergewindow.PullRequest{pr}, 1); len(got) != 0 {
			t.Fatalf("a step that read no issue's results logged %v; want no line", got)
		}
	})
}
