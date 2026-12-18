package mergebot_test

import (
	"context"
	"errors"
	"log/slog"
	"reflect"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/logtest"
)

// Each step that reads issues' results writes one line of what it read: #1 and #2 of ACME-1, whose
// read selects twelve heads of a check CI proves, and #3 of ACME-2, which has none, are three
// reads, two of them of such a check, for 24 heads in all. A step that drains two judgements of
// the repository reads each pull request twice and still writes one line, of both judgements'
// reads. A read of ACME-2 that fails after its read at the head selected five heads is a failed
// read whose heads count, since a read that lists check runs had listed them before it failed; one
// that fails with no heads, as within the read at the head, is a failed read and no read of such a
// check. A step that reads no issue's results, here of pull requests with no issue, writes no line.
func TestTheBotWritesOneLineOfTheIssuesResultsEachStepRead(t *testing.T) {
	t.Parallel()
	const line = "dispatch: merge bot: read the issues' results"
	// step steps a bot whose read of ACME-1 selects twelve heads and whose read of ACME-2 answers
	// acme2 and acme2Err.
	step := func(t *testing.T, prs []mergewindow.PullRequest, judgements int, acme2 mergebot.IssueResults, acme2Err error) []map[string]any {
		t.Helper()
		var records logtest.Recorder
		bot := &mergebot.Bot{Modes: mergebot.Modes{botRepo: mergebot.ModePrint}, GroupSizes: mergebot.GroupSizes{botRepo: 4}, Store: &modeStepStore{},
			GitHub: newFakeReads(t), Now: func() time.Time { return botPassAt }, Log: slog.New(&records),
			Results: func(_ context.Context, issue, _, _, _ string, _ int, _ mergebot.SnapshotChecks) (mergebot.IssueResults, error) {
				if issue == "ACME-1" {
					return mergebot.IssueResults{Read: true, CIHeads: 12}, nil
				}
				return acme2, acme2Err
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
		if got := step(t, threeReads(), 1, mergebot.IssueResults{Read: true}, nil); !reflect.DeepEqual(got, want) {
			t.Fatalf("the step logged %v, want %v", got, want)
		}
	})
	t.Run("a step that drained two judgements", func(t *testing.T) {
		t.Parallel()
		want := []map[string]any{{"repo": botRepo, "reads": int64(6), "failed": int64(0), "ci_reads": int64(4), "ci_heads": int64(48), "issues": "ACME-1:4,ACME-2:2"}}
		if got := step(t, threeReads(), 2, mergebot.IssueResults{Read: true}, nil); !reflect.DeepEqual(got, want) {
			t.Fatalf("the step that drained two judgements logged %v, want one line of both: %v", got, want)
		}
	})
	t.Run("a step one of whose reads failed after its read at the head", func(t *testing.T) {
		t.Parallel()
		failed := errors.New("read acceptance carry of ACME-2: worker or base head is not known")
		want := []map[string]any{{"repo": botRepo, "reads": int64(3), "failed": int64(1), "ci_reads": int64(3), "ci_heads": int64(29), "issues": "ACME-1:2,ACME-2:1"}}
		if got := step(t, threeReads(), 1, mergebot.IssueResults{CIHeads: 5}, failed); !reflect.DeepEqual(got, want) {
			t.Fatalf("the step whose read of ACME-2 failed logged %v, want it counted failed with its five heads: %v", got, want)
		}
	})
	t.Run("a step one of whose reads failed with no heads", func(t *testing.T) {
		t.Parallel()
		failed := errors.New("read the checks of ACME-2: the read at the head failed")
		want := []map[string]any{{"repo": botRepo, "reads": int64(3), "failed": int64(1), "ci_reads": int64(2), "ci_heads": int64(24), "issues": "ACME-1:2,ACME-2:1"}}
		if got := step(t, threeReads(), 1, mergebot.IssueResults{}, failed); !reflect.DeepEqual(got, want) {
			t.Fatalf("the step whose read of ACME-2 failed with no heads logged %v, want it counted failed and no read of a check CI proves: %v", got, want)
		}
	})
	t.Run("a step that read nothing", func(t *testing.T) {
		t.Parallel()
		pr := readyPull(1, 1)
		pr.Rank.HasIssue, pr.Rank.IssueKey = false, ""
		if got := step(t, []mergewindow.PullRequest{pr}, 1, mergebot.IssueResults{Read: true}, nil); len(got) != 0 {
			t.Fatalf("a step that read no issue's results logged %v; want no line", got)
		}
	})
}
