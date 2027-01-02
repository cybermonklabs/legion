package mergebot

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/cievents"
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

// receiptWaitDatabase is the database of a results read in the event serving mode that waits on
// the receipt coverage wake alone: the read carries its receipt read start, so it asks nothing.
type receiptWaitDatabase struct{ t *testing.T }

func (d receiptWaitDatabase) Query(context.Context, string, ...any) (pgx.Rows, error) {
	d.t.Error("a receipt coverage wait with a read start and a wake queried the database")
	return nil, errors.New("no database")
}

func (d receiptWaitDatabase) QueryRow(context.Context, string, ...any) pgx.Row {
	d.t.Error("a receipt coverage wait with a read start and a wake queried the database")
	return receiptWaitRow{}
}

type receiptWaitRow struct{}

func (receiptWaitRow) Scan(...any) error { return errors.New("no database") }

// readAtReceiptBoundary is one results read under ctx, as DeriveCIResults makes it in the event
// serving mode: it takes the database clock now and keeps the start that ctx shares. It returns
// whether receipt coverage held and how long the read waited for it.
func readAtReceiptBoundary(t *testing.T, ctx context.Context, wake *cievents.ReceiptCoverageWake) (bool, time.Duration) {
	t.Helper()
	began := time.Now()
	started := WindowReceiptReadStart(ctx, began)
	_, covered, err := cievents.NewServingReader(receiptWaitDatabase{t}, wake).AtReceiptBoundary(cievents.WithReceiptReadStart(ctx, started))
	if err != nil {
		t.Fatalf("read at the receipt boundary: %v", err)
	}
	return covered, time.Since(began)
}

// A merge-window pass reads results in waves (takesAtOnce reads at a time). In the event serving
// mode the reads of one pass share one receipt read start and one bound on the wait for receipt
// coverage. Where no fetch comes, the first wave waits the whole bound, and a later wave takes one
// look at the latest fetch and does not wait again; a fetch that came after the bound still covers
// it. A read outside a judgement waits its own bound.
//
// Fails where each wave of a pass waits its own bound: two waves then wait the bound twice.
func TestAPassWaitsForReceiptCoverageOnce(t *testing.T) {
	t.Parallel()
	pass := func(ctx context.Context) context.Context {
		return View{}.PassReads(ctx, mergewindow.Snapshot{EventCIEvidence: true})
	}
	alone := func(ctx context.Context) context.Context { return ctx }
	for _, tc := range []struct {
		name      string
		reads     func(context.Context) context.Context
		fetch     bool
		waitAgain bool
	}{
		{name: "one pass, no fetch", reads: pass},
		{name: "one pass, a fetch after the bound", reads: pass, fetch: true},
		{name: "reads outside a judgement, no fetch", reads: alone, waitAgain: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				wake := &cievents.ReceiptCoverageWake{}
				ctx := tc.reads(t.Context())
				began := time.Now()
				covered, first := readAtReceiptBoundary(t, ctx, wake)
				if covered || first <= 0 {
					t.Fatalf("with no fetch the first wave read covered=%t after %v; want not covered after the bound", covered, first)
				}
				if tc.fetch {
					at := time.Now()
					payload, err := json.Marshal(map[string]any{"stream_epoch": 1, "consumer_created": 1,
						"covered_through_seq": 1, "covered_at": at, "last_receipt_fetch_at": at})
					if err != nil {
						t.Fatal(err)
					}
					wake.Observe(string(payload))
				}
				covered, second := readAtReceiptBoundary(t, ctx, wake)
				want := time.Duration(0)
				if tc.waitAgain {
					want = first
				}
				if covered != tc.fetch || second != want {
					t.Fatalf("the second wave read covered=%t after %v (both waves %v); want covered=%t after %v",
						covered, second, time.Since(began), tc.fetch, want)
				}
			})
		})
	}
}
