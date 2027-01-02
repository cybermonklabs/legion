package mergebot

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
)

// ReceiptReadStarts counts the receipt read starts of the results reads of a test. Each read takes
// a later database clock reading of its own, as DeriveCIResults does, and keeps the start that its
// context shares (WindowReceiptReadStart). In the event serving mode, each distinct start is one
// wait for receipt coverage (cievents.WithReceiptReadStart).
type ReceiptReadStarts struct {
	mu     sync.Mutex
	reads  int
	starts map[time.Time]bool
}

// Read is one results read under ctx.
func (c *ReceiptReadStarts) Read(ctx context.Context) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.reads++
	started := time.Date(2027, 1, 2, 0, 0, 0, 0, time.UTC).Add(time.Duration(c.reads) * time.Second)
	if c.starts == nil {
		c.starts = map[time.Time]bool{}
	}
	c.starts[WindowReceiptReadStart(ctx, started)] = true
}

// Counted is the number of reads and the number of distinct starts that they used.
func (c *ReceiptReadStarts) Counted() (reads, starts int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.reads, len(c.starts)
}

// A staging's conclusion reads the issue results of each member. In the event serving mode these
// reads share one receipt read start, so the conclusion waits for receipt coverage once for the
// group and not once for each member. In the legacy serving mode the reads read no receipts, and
// each read keeps its own start.
//
// Fails where the conclusion gives its reads no shared start: each member then waits again.
func TestStagingConclusionSharesOneReceiptReadStart(t *testing.T) {
	t.Parallel()
	const repo, members = "cybermonklabs/legion", 4
	for _, event := range []bool{true, false} {
		t.Run(fmt.Sprintf("event=%t", event), func(t *testing.T) {
			t.Parallel()
			var starts ReceiptReadStarts
			b := &Bot{Modes: Modes{repo: ModePrint}, Stagings: windowInputOnly{},
				Results: func(ctx context.Context, _, _, _, _ string, _ int) (IssueResults, error) {
					starts.Read(ctx)
					return IssueResults{Read: true}, nil
				}}
			at := time.Now()
			snapshot := mergewindow.Snapshot{Repo: repo, DefaultBranch: "main", BaseSHA: "base", GitHubReadinessCompleteAt: &at, EventCIEvidence: event}
			evaluation := mergewindow.Evaluation{Judgement: 1, PassAt: at, InputFingerprint: "input"}
			s := Staging{Repo: repo}
			for n := 1; n <= members; n++ {
				head := fmt.Sprintf("head-%d", n)
				pr := mergewindow.PullRequest{Number: n, Head: head, BaseRef: "main",
					Rank: mergewindow.DeliveryRank{Known: true, HasIssue: true, IssueKey: fmt.Sprintf("ACME-%d", n)}}
				mergewindowtest.SetGitHubInputs(&pr, "base")
				snapshot.PullRequests = append(snapshot.PullRequests, pr)
				evaluation.Admissions = append(evaluation.Admissions, mergewindow.Admission{Number: n, Head: head, Kind: mergewindow.Free})
				s.Members = append(s.Members, Member{Number: n, Head: head})
			}
			StagingEvaluationForTest(b, repo, snapshot, evaluation)
			notReady, ready, _, _ := b.notReadyAtConclusion(t.Context(), s, 7)
			want := members
			if event {
				want = 1
			}
			if reads, distinct := starts.Counted(); reads != members || distinct != want {
				t.Fatalf("the conclusion of %d members read results %d times with %d receipt read starts; want %d reads and %d starts (ready %t, not ready %+v)",
					members, reads, distinct, members, want, ready, notReady)
			}
		})
	}
}
