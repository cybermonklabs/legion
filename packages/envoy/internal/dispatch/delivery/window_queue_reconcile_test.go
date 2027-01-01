package delivery

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/duty/dutytest"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func windowQueueBasis(t *testing.T, r *WindowReconcile, n int) string {
	t.Helper()
	facts := windowFactsOf(t, r, n).Facts
	ready := mergewindow.Ready(mergewindow.PullRequest{Number: n, Head: fmt.Sprintf("head-%d", n), FactsHead: facts.HeadSHA, Queued: facts.Queued, Unread: facts.Unread}, []string{"ci-ok"}, mergewindow.ApprovalCheck{})
	return fmt.Sprintf("queued=%t unread=%t basis=%q", facts.Queued, slices.Contains(facts.Unread, mergewindow.UnreadQueue), ready.Basis)
}

type windowFormerHolder struct {
	done    chan struct{}
	release func()
	ran     bool
	err     error
	cause   error
}

func loseWindowLease(t *testing.T, r *WindowReconcile, lease duty.Leases, entered <-chan struct{}, release func(), read func(context.Context) error) *windowFormerHolder {
	t.Helper()
	former := &windowFormerHolder{done: make(chan struct{}), release: release}
	go func() {
		defer close(former.done)
		former.ran = duty.ExclusiveFenced(context.Background(), r.logger, lease, windowReconcileLease, time.Time{}, 0, func(ctx context.Context) {
			former.err = read(ctx)
			former.cause = context.Cause(ctx)
		})
	}()
	t.Cleanup(func() {
		release()
		<-former.done
	})
	testwait.Receive(t, "the former holder's read", entered)
	dutytest.LoseLease(t, r.pool, windowReconcileLease)
	return former
}

func (former *windowFormerHolder) refused(t *testing.T) {
	t.Helper()
	former.release()
	testwait.Receive(t, "the former holder's pass", former.done)
	if former.ran || !errors.Is(former.cause, duty.ErrFenced) {
		t.Fatalf("the former holder's pass ran %t, ended by %v and answered %v; want it ended by its refused write (%v)",
			former.ran, former.cause, former.err, duty.ErrFenced)
	}
}

func windowSuccessor(t *testing.T, r *WindowReconcile, lease duty.Leases, read func(context.Context) error) error {
	t.Helper()
	var err error
	if !duty.ExclusiveFenced(t.Context(), r.logger, lease, windowReconcileLease, time.Time{}, 0, func(ctx context.Context) { err = read(ctx) }) {
		t.Fatal("the successor did not take the lease its former holder lost")
	}
	return err
}

func windowLeases(t *testing.T, r *WindowReconcile) (former, successor duty.Leases) {
	t.Helper()
	return storetest.Leases(t, r.pool), storetest.Leases(t, r.pool)
}

func TestAMergeWindowQueueReadOfAHolderThatLostItsLeaseIsRefused(t *testing.T) {
	t.Parallel()
	for _, failed := range []bool{false, true} {
		name := "late answer"
		if failed {
			name = "late failure"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r, fake := newWindowTestReconcileWithoutRateLedger(t, &windowTestCI{present: true})
			ctx := t.Context()
			const repo = "acme/widgets"
			seedWindowHead(t, ctx, r.pool, repo, 8, "main")
			entry := func(n int) []any {
				return []any{map[string]any{
					"headCommit":  map[string]any{"oid": fmt.Sprintf("group-%d", n)},
					"pullRequest": map[string]any{"number": n, "headRefOid": fmt.Sprintf("head-%d", n)},
				}}
			}
			fake.mu.Lock()
			fake.queue = entry(7)
			fake.direct[8] = windowTestPull(8, "main")
			fake.mu.Unlock()
			if err := r.Pass(ctx); err != nil {
				t.Fatalf("record the initial queue: %v", err)
			}
			formerLease, successorLease := windowLeases(t, r)
			entered, release := make(chan struct{}), make(chan struct{})
			var held atomic.Bool
			fake.mu.Lock()
			fake.beforeQueue = func() {
				if held.CompareAndSwap(false, true) {
					close(entered)
					<-release
				}
			}
			fake.mu.Unlock()
			former := loseWindowLease(t, r, formerLease, entered, sync.OnceFunc(func() { close(release) }), r.Pass)

			fake.mu.Lock()
			fake.queue = entry(8)
			fake.mu.Unlock()
			successor := NewWindowReconcile(r.pool, r.github, r.ci, r.repos, r.logger)
			successor.clock = clocktest.New(windowTestStart)
			if err := windowSuccessor(t, successor, successorLease, successor.Pass); err != nil {
				t.Fatalf("the successor's pass: %v", err)
			}
			latest, err := ReadWindow(ctx, r.pool, repo)
			if err != nil || latest.Repository == nil || !slices.Equal(latest.Repository.RequiredChecks, []string{"CodeQL", "ci-ok"}) {
				t.Fatalf("the successor's repository = %+v, %v; want the current checks", latest.Repository, err)
			}

			fake.mu.Lock()
			fake.queue, fake.queueRefused = entry(7), failed
			fake.mu.Unlock()
			former.refused(t)
			wantQueue := []mergewindow.QueueEntry{{Number: 8, Head: "head-8", Group: "group-8"}}
			if s, err := r.attributor.LoadWindowSnapshot(ctx, r.pool, repo, windowSnapshotNow(t, ctx, r.pool)); err != nil || !slices.Equal(s.Queue, wantQueue) {
				t.Fatalf("the queue record after the former holder's pass = %+v, %v; want the successor's alone, %+v", s.Queue, err, wantQueue)
			}
			if got, want := windowQueueBasis(t, r, 7), `queued=false unread=false basis=""`; got != want {
				t.Errorf("the PR that left the queue = %s, want %s", got, want)
			}
			if got, want := windowQueueBasis(t, r, 8), `queued=true unread=false basis="queued"`; got != want {
				t.Errorf("the PR that joined the queue = %s, want %s", got, want)
			}
			after, err := ReadWindow(ctx, r.pool, repo)
			if err != nil || after.Repository == nil {
				t.Fatalf("read the repository after the former holder's pass: %+v, %v", after.Repository, err)
			}
			got, want := after.Repository, latest.Repository
			if got.DefaultBranch != want.DefaultBranch || got.BaseSHA != want.BaseSHA ||
				!got.ReadAt.Equal(want.ReadAt) || !slices.Equal(got.RequiredChecks, want.RequiredChecks) {
				t.Fatalf("the former holder's pass changed the repository to %+v, want %+v", got, want)
			}
		})
	}
}

func TestARunOfAHolderThatLostItsLeaseKeepsItsSuccessorsQueue(t *testing.T) {
	t.Parallel()
	for _, refreshes := range []bool{false, true} {
		name := "its pass"
		if refreshes {
			name = "its refresh"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r, fake := newWindowTestReconcileWithoutRateLedger(t, &windowTestCI{present: true})
			ctx := t.Context()
			const repo = "acme/widgets"
			seedWindowHead(t, ctx, r.pool, repo, 8, "main")
			queued := func(n int) {
				fake.mu.Lock()
				defer fake.mu.Unlock()
				fake.queue = []any{map[string]any{
					"headCommit":  map[string]any{"oid": fmt.Sprintf("group-%d", n)},
					"pullRequest": map[string]any{"number": n, "headRefOid": fmt.Sprintf("head-%d", n)},
				}}
			}
			queued(7)
			entered, release := make(chan struct{}), make(chan struct{})
			t.Cleanup(sync.OnceFunc(func() { close(release) }))
			var held atomic.Bool
			hold := func() {
				fake.mu.Lock()
				defer fake.mu.Unlock()
				fake.direct[8] = windowTestPull(8, "main")
				fake.beforeQueue = func() {
					if held.CompareAndSwap(false, true) {
						close(entered)
						<-release
					}
				}
			}
			wake := make(chan struct{}, 1)
			if !refreshes {
				hold()
			}
			run := startWindowRun(t, r, wake)
			if refreshes {
				run.next(t, "the loop's wait after its boot pass")
				hold()
				if _, err := RecordWindowEnvelope(ctx, r.pool, []string{repo}, `{"kind":"pr","repo":"acme/widgets","number":"8","action":"enqueued","head_sha":"head-8"}`); err != nil {
					t.Fatal(err)
				}
				wake <- struct{}{}
				run.clock.Set(run.nextGap(t, "the loop's gap before the refresh the queue move wakes"))
			}
			testwait.Receive(t, "the former holder's queue read", entered)
			dutytest.LoseLease(t, r.pool, windowReconcileLease)

			queued(8)
			successor := NewWindowReconcile(r.pool, r.github, r.ci, r.repos, r.logger)
			successor.clock = clocktest.New(windowTestStart)
			if err := windowSuccessor(t, successor, storetest.Leases(t, r.pool), successor.Pass); err != nil {
				t.Fatalf("the successor's pass: %v", err)
			}
			queued(7)
			release <- struct{}{}
			run.next(t, "the loop's wait after the pass or refresh that lost its lease")
			want := []mergewindow.QueueEntry{{Number: 8, Head: "head-8", Group: "group-8"}}
			if s, err := r.attributor.LoadWindowSnapshot(ctx, r.pool, repo, windowSnapshotNow(t, ctx, r.pool)); err != nil || !slices.Equal(s.Queue, want) {
				t.Fatalf("the queue record after the former holder's late read = %+v, %v; want the successor's alone, %+v", s.Queue, err, want)
			}
		})
	}
}

func TestARepositoryReadOfAHolderThatLostItsLeaseKeepsItsSuccessorsRules(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r, fake := newWindowTestReconcileWithoutRateLedger(t, &windowTestCI{present: true})
	r.WithEventFeed(caughtUpFeed())
	if err := r.Repair(ctx); err != nil {
		t.Fatalf("the cold start: %v", err)
	}
	cold, _ := windowReadAt(t, ctx, r.pool)
	formerLease, successorLease := windowLeases(t, r)
	entered, release := make(chan struct{}), make(chan struct{})
	fake.mu.Lock()
	fake.beforeList = sync.OnceFunc(func() { close(entered); <-release })
	fake.mu.Unlock()
	former := loseWindowLease(t, r, formerLease, entered, sync.OnceFunc(func() { close(release) }), r.Pass)

	fake.mu.Lock()
	fake.reply = func(w http.ResponseWriter, path, _ string) bool {
		if path != "/repos/acme/widgets/rules/branches/main" {
			return false
		}
		mustEncode(t, w, []any{
			map[string]any{"type": "required_status_checks", "parameters": map[string]any{"required_status_checks": []any{map[string]any{"context": "successor-check"}}}},
			map[string]any{"type": "pull_request", "parameters": map[string]any{"required_approving_review_count": 2}},
		})
		return true
	}
	fake.mu.Unlock()
	lagging := caughtUpFeed()
	lagging.consumer.AckFloor, lagging.consumer.Pending = lagging.stream.LastSeq-1, 1
	successor := NewWindowReconcile(r.pool, r.github, r.ci, r.repos, r.logger).WithEventFeed(lagging)
	successor.clock = clocktest.New(windowTestStart)
	if err := windowSuccessor(t, successor, successorLease, successor.Repair); err != nil {
		t.Fatalf("the successor's repair pass: %v", err)
	}
	recorded := func() string {
		t.Helper()
		read, err := ReadWindow(ctx, r.pool, "acme/widgets")
		if err != nil || read.Repository == nil {
			t.Fatalf("read the repository: %+v, %v", read.Repository, err)
		}
		return fmt.Sprintf("checks=%v approvals=%d read_at_cold=%t",
			read.Repository.RequiredChecks, read.Repository.Reviews.Approvals, read.Repository.ReadAt.Equal(cold))
	}
	const want = "checks=[successor-check] approvals=2 read_at_cold=true"
	if got := recorded(); got != want {
		t.Fatalf("control: the successor's repair pass recorded %s, want %s", got, want)
	}

	former.refused(t)
	if got := recorded(); got != want {
		t.Fatalf("the repository after the former holder's late complete read = %s, want its successor's %s", got, want)
	}
}

func TestALateHeadRowReadOfAHolderThatLostItsLeaseKeepsItsSuccessorsStateMark(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r, fake := newWindowTestReconcileWithoutRateLedger(t, &windowTestCI{present: true})
	if err := r.Pass(ctx); err != nil {
		t.Fatalf("the first pass: %v", err)
	}
	formerLease, successorLease := windowLeases(t, r)
	entered, release := make(chan struct{}), make(chan struct{})
	var held atomic.Bool
	fake.mu.Lock()
	fake.pulls = []map[string]any{windowTestPullAt(7, "main", "head-7b")}
	fake.rest[7] = windowRESTPullAt(7, "an approved change", "main", "head-7b")
	fake.beforeREST = func() {
		if held.CompareAndSwap(false, true) {
			close(entered)
			<-release
		}
	}
	fake.mu.Unlock()
	former := loseWindowLease(t, r, formerLease, entered, sync.OnceFunc(func() { close(release) }), r.Pass)

	recordWindowApproval(t, r, "bob", 7, 70)
	successor := NewWindowReconcile(r.pool, r.github, r.ci, r.repos, r.logger)
	successor.clock = clocktest.New(windowTestStart)
	_ = windowSuccessor(t, successor, successorLease, successor.Refresh)
	marked := func() bool {
		t.Helper()
		return slices.Contains(windowFactsOf(t, r, 7).Facts.Unread, mergewindow.UnreadState)
	}
	if !marked() {
		t.Fatal("control: the successor's refresh, which GitHub answered no pull request #7, left #7's state read")
	}

	former.refused(t)
	if !marked() {
		t.Fatal("the former holder's late head row read cleared the state mark its successor's later read left")
	}
}

// Each write of a pull request's head row that the reconcile's head reads make writes nothing for a
// holder whose lease a successor took, and lands for the successor.
func TestAHeadRowWriteOfAHolderThatLostItsLeaseWritesNothing(t *testing.T) {
	t.Parallel()
	const repo, number = "acme/widgets", 7
	later := windowTestStart.Add(time.Hour)
	for name, write := range map[string]func(context.Context, *WindowReconcile) error{
		"the head": func(ctx context.Context, r *WindowReconcile) error {
			return UpsertPullRequestHead(ctx, r.pool, r.broker, PullRequestHead{
				Repo: repo, Number: number, HeadSHA: "head-7b", HeadRef: "topic-7", BaseRef: "main", State: "open", EventAt: &later,
			})
		},
		"the checked stamp": func(ctx context.Context, r *WindowReconcile) error {
			return MarkPullRequestHeadChecked(ctx, r.pool, repo, number, 0, later)
		},
		"the refused read's stamp": func(ctx context.Context, r *WindowReconcile) error {
			return stampRefusedWindowHead(ctx, r.pool, repo, number, 0, later)
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r, _ := newWindowTestReconcileWithoutRateLedger(t, &windowTestCI{present: true})
			if _, err := r.pool.Exec(t.Context(), `update pull_request_heads set checked_at = $1`, windowTestStart); err != nil {
				t.Fatal(err)
			}
			holder := func() context.Context {
				t.Helper()
				fence, err := duty.AdvanceGeneration(t.Context(), r.pool, windowReconcileLease)
				if err != nil {
					t.Fatal(err)
				}
				ctx, end := duty.WithFence(t.Context(), fence)
				t.Cleanup(end)
				return ctx
			}
			rows := func() string {
				t.Helper()
				var held string
				if err := r.pool.QueryRow(t.Context(), `
					select jsonb_build_object(
						'heads', (select jsonb_agg(to_jsonb(h) order by h.repo, h.number) from pull_request_heads h),
						'reads', (select jsonb_agg(to_jsonb(l) order by l.repo, l.number) from pull_request_link_reads l))::text`).Scan(&held); err != nil {
					t.Fatal(err)
				}
				return held
			}
			former, successor := holder(), holder()
			before := rows()
			if err := write(former, r); !errors.Is(err, duty.ErrFenced) {
				t.Errorf("the former holder's write answered %v, want %v", err, duty.ErrFenced)
			}
			if after := rows(); after != before {
				t.Errorf("the former holder's write left\n%s\nwant\n%s", after, before)
			}
			if err := write(successor, r); err != nil {
				t.Fatalf("the successor's write: %v", err)
			}
			if rows() == before {
				t.Error("control: the successor's write changed no row")
			}
		})
	}
}

// A refused queue read that a pull request event without a queue move landed during still marks
// the queued head's place unread: the event's write of the facts row says nothing of the queue.
func TestARefusedQueueReadAcrossALabelEventLeavesTheQueuedHeadUnread(t *testing.T) {
	t.Parallel()
	r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
	fake.mu.Lock()
	fake.queue = []any{queueEntryOf(7, "group-7")}
	fake.mu.Unlock()
	if err := r.Pass(t.Context()); err != nil {
		t.Fatalf("the first pass: %v", err)
	}
	if facts := windowFactsOf(t, r, 7).Facts; !facts.Queued || slices.Contains(facts.Unread, mergewindow.UnreadQueue) {
		t.Fatalf("control: #7 after the first pass is queued %t, unread %q; want it queued and its place read", facts.Queued, facts.Unread)
	}
	fake.mu.Lock()
	fake.queueRefused = true
	fake.beforeQueue = sync.OnceFunc(func() {
		if _, err := RecordWindowEnvelope(context.Background(), r.pool, []string{"acme/widgets"},
			`{"kind":"pr","action":"labeled","repo":"acme/widgets","number":"7","head_sha":"head-7","base_ref":"main"}`); err != nil {
			t.Error(err)
		}
	})
	fake.mu.Unlock()
	if err := r.Pass(t.Context()); err == nil {
		t.Fatal("the pass whose queue read GitHub refused answered no failure")
	}
	if facts := windowFactsOf(t, r, 7).Facts; !slices.Contains(facts.Unread, mergewindow.UnreadQueue) {
		t.Fatalf("#7 after the refused queue read is queued %t, unread %q; want its queue place unread", facts.Queued, facts.Unread)
	}
}

// A failed later page of a pull request's reviews, read while a pull request event without a review
// landed, still marks the reviews unread, though every approval the pull request holds is confirmed.
func TestAFailedReviewPageAcrossALabelEventLeavesTheReviewsUnread(t *testing.T) {
	t.Parallel()
	r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
	if err := r.Pass(t.Context()); err != nil {
		t.Fatalf("the first pass: %v", err)
	}
	var unconfirmed int
	if err := r.pool.QueryRow(t.Context(), `select count(*) from pull_request_reviews r where r.repo = 'acme/widgets' and r.number = 7 and `+unconfirmedReview).Scan(&unconfirmed); err != nil {
		t.Fatal(err)
	}
	if got := windowReviewLines(t, r); !slices.Equal(got, []string{"#7 alice APPROVED"}) || unconfirmed != 0 {
		t.Fatalf("control: #7's reviews after the first pass = %q with %d unconfirmed, want alice's approval alone, confirmed", got, unconfirmed)
	}
	fake.mu.Lock()
	fake.pulls[0]["latestOpinionatedReviews"].(map[string]any)["pageInfo"] = map[string]any{"hasNextPage": true, "endCursor": "page-1"}
	fake.reviewsRefused = true
	fake.beforeReviews = sync.OnceFunc(func() {
		if _, err := RecordWindowEnvelope(context.Background(), r.pool, []string{"acme/widgets"},
			`{"kind":"pr","action":"labeled","repo":"acme/widgets","number":"7","head_sha":"head-7","base_ref":"main"}`); err != nil {
			t.Error(err)
		}
	})
	fake.mu.Unlock()
	if err := r.Pass(t.Context()); err == nil {
		t.Fatal("the pass whose second page of #7's reviews GitHub refused answered no failure")
	}
	if facts := windowFactsOf(t, r, 7).Facts; !slices.Contains(facts.Unread, mergewindow.UnreadReviews) {
		t.Fatalf("#7 after the refused second page of its reviews is unread %q, want its reviews unread", facts.Unread)
	}
}

func TestAReconcileWriteDoesNotUndoANewerEvent(t *testing.T) {
	t.Parallel()
	r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
	seedApprovedSeven(t, t.Context(), r.pool, "head-7")
	entered, release := make(chan struct{}), make(chan struct{})
	fake.mu.Lock()
	fake.pulls = nil
	fake.beforeQueue = sync.OnceFunc(func() { close(entered); <-release })
	fake.mu.Unlock()
	done := make(chan error, 1)
	go func() { done <- r.Pass(t.Context()) }()
	testwait.Receive(t, "the queue read began", entered)
	if _, err := RecordWindowEnvelope(t.Context(), r.pool, []string{"acme/widgets"}, `{"kind":"pr","repo":"acme/widgets","number":"7","action":"enqueued","head_sha":"head-7"}`); err != nil {
		t.Fatal(err)
	}
	close(release)
	if err := testwait.Receive(t, "the pass ended", done); err != nil {
		t.Fatalf("Pass: %v", err)
	}
	if got, want := windowQueueBasis(t, r, 7), `queued=false unread=true basis=""`; got != want {
		t.Fatalf("the pass changed the queue observation to %s, want %s", got, want)
	}
}

func TestAReconciledRetargetInvalidatesTheLastQueuePlace(t *testing.T) {
	t.Parallel()
	for _, unread := range []bool{false, true} {
		t.Run(fmt.Sprintf("stack_unread=%t", unread), func(t *testing.T) {
			t.Parallel()
			r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
			fake.mu.Lock()
			fake.queue = []any{map[string]any{
				"headCommit":  map[string]any{"oid": "group-7"},
				"pullRequest": map[string]any{"number": 7, "headRefOid": "head-7"},
			}}
			fake.mu.Unlock()
			if err := r.Pass(t.Context()); err != nil {
				t.Fatal(err)
			}
			repo := windowRepo{full: "acme/widgets", owner: "acme", name: "widgets"}
			observe := func(base string, stackUnread bool) {
				t.Helper()
				started, err := r.windowClock(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				wrote, err := r.writePull(t.Context(), repo, windowGitHubPull{
					Number: 7, Head: "head-7", BaseRef: base, StackUnread: stackUnread,
				}, true, started, nil, false)
				if err != nil || !wrote {
					t.Fatalf("record the pull at base %q: wrote=%t, %v", base, wrote, err)
				}
			}
			observe("main", false)
			if got, want := windowQueueBasis(t, r, 7), `queued=true unread=false basis="queued"`; got != want {
				t.Fatalf("the current base lost its queue place: got %s, want %s", got, want)
			}
			observe("branch-8", unread)
			if got, want := windowQueueBasis(t, r, 7), `queued=true unread=true basis=""`; got != want {
				t.Fatalf("the previous base still grants readiness: got %s, want %s", got, want)
			}
		})
	}
}

func TestAQueueEntryWithNoPullRequestMarksTheQueuedRowsUnread(t *testing.T) {
	t.Parallel()
	r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
	seedWindowHead(t, t.Context(), r.pool, "acme/widgets", 8, "main")
	fake.mu.Lock()
	fake.pulls = append(fake.pulls, windowTestPull(8, "main"))
	queued := map[string]any{"headCommit": map[string]any{"oid": "group-9"}, "pullRequest": map[string]any{"number": 8, "headRefOid": "head-8"}}
	fake.queue = []any{queued}
	fake.mu.Unlock()
	if err := r.Pass(t.Context()); err != nil {
		t.Fatalf("initial queue read: %v", err)
	}
	fake.mu.Lock()
	fake.queue = []any{map[string]any{"headCommit": map[string]any{"oid": "group-9"}, "pullRequest": nil}}
	fake.mu.Unlock()
	if err := r.Pass(t.Context()); err != nil {
		t.Fatalf("a queue entry with no pull request failed the read of the repository: %v", err)
	}
	read, err := ReadWindow(t.Context(), r.pool, "acme/widgets")
	if err != nil || read.Repository == nil || !slices.Equal(read.MergeGroups, []string{"group-9"}) {
		t.Fatalf("after a partial queue: repository %+v, groups %v, %v; want the read recorded and group-9", read.Repository, read.MergeGroups, err)
	}
	facts := windowFactsOf(t, r, 8).Facts
	ready := mergewindow.Ready(mergewindow.PullRequest{Number: 8, Head: "head-8", FactsHead: facts.HeadSHA, Queued: facts.Queued, Unread: facts.Unread}, []string{"ci-ok"}, mergewindow.ApprovalCheck{})
	if !facts.Queued || !slices.Contains(facts.Unread, mergewindow.UnreadQueue) || ready.Ready || ready.Unread == "" {
		t.Fatalf("#8 after a partial queue read = %+v, Ready %+v; want prior membership unread and not ready", facts, ready)
	}
	fake.mu.Lock()
	fake.queue = []any{queued}
	fake.mu.Unlock()
	if err := r.Pass(t.Context()); err != nil {
		t.Fatalf("Pass: %v", err)
	}
	if got, want := factsRow(t, r, 8), "head=head-8 queued=true failed=[] checks=head-8 unread=[]"; got != want {
		t.Fatalf("#8 after a complete queue read confirms its queue place = %s, want %s", got, want)
	}
	fake.mu.Lock()
	fake.queue = nil
	fake.mu.Unlock()
	if err := r.Pass(t.Context()); err != nil {
		t.Fatalf("Pass: %v", err)
	}
	if windowFactsOf(t, r, 8).Facts.Queued {
		t.Fatal("a complete queue read with no entry left #8 queued")
	}
}

func TestADestroyedMergeGroupStaysDestroyed(t *testing.T) {
	t.Parallel()
	r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
	fake.mu.Lock()
	fake.queue = []any{map[string]any{"headCommit": map[string]any{"oid": "group-9"}, "pullRequest": map[string]any{"number": 7, "headRefOid": "head-7"}}}
	fake.beforeQueue = sync.OnceFunc(func() {
		if _, err := RecordWindowEnvelope(t.Context(), r.pool, []string{"acme/widgets"}, `{"kind":"merge_group","action":"destroyed","repo":"acme/widgets","head_sha":"group-9","head_ref":"queue","base_sha":"base"}`); err != nil {
			t.Error(err)
		}
	})
	fake.mu.Unlock()
	if err := r.Pass(t.Context()); err != nil {
		t.Fatalf("Pass: %v", err)
	}
	if read, err := ReadWindow(t.Context(), r.pool, "acme/widgets"); err != nil || len(read.MergeGroups) != 0 {
		t.Fatalf("the merge groups after a queue read that listed a group destroyed during it = %v, %v; want none", read.MergeGroups, err)
	}
}

// If this test fails because it is brittle, delete it.
func TestQueueRefreshReadsCurrentMembership(t *testing.T) {
	t.Parallel()
	const tied = "2026-11-29T12:53:35Z"
	move := func(action string) string {
		return fmt.Sprintf(`{"kind":"pr","repo":"acme/widgets","number":"7","action":%q,"head_sha":"head-7","base_ref":"main","draft":"false","updated_at":%q}`, action, tied)
	}
	record := func(t *testing.T, r *WindowReconcile, payloads ...string) {
		t.Helper()
		for _, payload := range payloads {
			if _, err := RecordWindowEnvelope(t.Context(), r.pool, []string{"acme/widgets"}, payload); err != nil {
				t.Fatal(err)
			}
		}
	}
	t.Run("tied moves replayed before the reconciliation", func(t *testing.T) {
		t.Parallel()
		r, _ := newWindowTestReconcile(t, &windowTestCI{present: true})
		seedApprovedSeven(t, t.Context(), r.pool, "head-7")
		record(t, r, move("enqueued"), move("dequeued"), move("enqueued"))
		if got, want := windowQueueBasis(t, r, 7), `queued=false unread=true basis=""`; got != want {
			t.Fatalf("#7 after tied queue moves and no read = %s, want %s", got, want)
		}
		if err := r.Pass(t.Context()); err != nil {
			t.Fatalf("Pass: %v", err)
		}
		if got, want := windowQueueBasis(t, r, 7), `queued=false unread=false basis=""`; got != want {
			t.Fatalf("#7 after a queue read that holds no entry = %s, want %s", got, want)
		}
	})
	t.Run("a tied move replayed after the reconciliation", func(t *testing.T) {
		t.Parallel()
		r, _ := newWindowTestReconcile(t, &windowTestCI{present: true})
		if err := r.Pass(t.Context()); err != nil {
			t.Fatalf("Pass: %v", err)
		}
		record(t, r, move("enqueued"))
		if got, want := windowQueueBasis(t, r, 7), `queued=false unread=true basis=""`; got != want {
			t.Fatalf("#7 after an enqueue replayed after the read = %s, want %s", got, want)
		}
	})
	t.Run("a move during a queue read needs another read", func(t *testing.T) {
		t.Parallel()
		r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
		ctx := t.Context()
		run, boot, readAt := startWokenWindowRun(t, r)
		entered, release := make(chan struct{}), make(chan struct{})
		fake.mu.Lock()
		fake.queue = []any{map[string]any{"pullRequest": map[string]any{"number": 7, "headRefOid": "head-7"}, "headCommit": map[string]any{"oid": "group-7"}}}
		fake.beforeQueue = func() {
			select {
			case entered <- struct{}{}:
			case <-ctx.Done():
				return
			}
			select {
			case <-release:
			case <-ctx.Done():
			}
		}
		fake.mu.Unlock()
		waitForRead := func() {
			t.Helper()
			select {
			case <-entered:
			case <-testwait.Context(t).Done():
				t.Fatal("no queue read followed the committed queue move")
			}
		}
		record(t, r, move("enqueued"))
		run.clock.Set(run.nextGap(t, "the loop's gap before the refresh the queue move wakes"))
		waitForRead()
		record(t, r, move("dequeued"))
		release <- struct{}{}
		run.clock.Set(run.nextGap(t, "the loop's gap before the refresh the second move wakes"))
		waitForRead()
		if got, want := windowQueueBasis(t, r, 7), `queued=false unread=true basis=""`; got != want {
			t.Fatalf("read predating the second move recorded %s, want %s", got, want)
		}
		release <- struct{}{}
		testwait.Until(t, "the queue read following the second move", func() (string, bool) {
			basis := windowQueueBasis(t, r, 7)
			return basis, basis == `queued=true unread=false basis="queued"`
		})
		if at, _ := readAt(); !at.Equal(boot) {
			t.Fatalf("a queue move repeated the full reconcile: %s became %s", boot, at)
		}
	})
	t.Run("a refusal retains the observation and a successful read releases the retry", func(t *testing.T) {
		t.Parallel()
		r, fake := newWindowTestReconcile(t, &windowTestCI{})
		ctx := t.Context()
		fake.mu.Lock()
		fake.pulls = nil
		pull := windowTestPull(7, "main")
		pull["latestOpinionatedReviews"] = map[string]any{
			"pageInfo": map[string]any{"hasNextPage": false},
			"nodes":    []any{},
		}
		fake.direct[7] = pull
		fake.queue = []any{map[string]any{"pullRequest": map[string]any{"number": 7, "headRefOid": "head-7"}, "headCommit": map[string]any{"oid": "group-7"}}}
		fake.mu.Unlock()
		record(t, r, move("enqueued"))
		if err := r.Refresh(ctx); err != nil {
			t.Fatal(err)
		}
		if got, want := windowQueueBasis(t, r, 7), `queued=true unread=false basis="queued"`; got != want {
			t.Fatalf("initial queue read = %s, want %s", got, want)
		}
		fake.mu.Lock()
		fake.queue, fake.queueRefused = nil, true
		fake.mu.Unlock()
		record(t, r, move("dequeued"))
		if err := r.Refresh(ctx); err == nil {
			t.Fatal("a refused queue read returned success")
		}
		const pending = `queued=true unread=true basis=""`
		if got := windowQueueBasis(t, r, 7); got != pending {
			t.Fatalf("refused queue read = %s, want %s", got, pending)
		}
		fake.mu.Lock()
		reads := fake.queueReads
		fake.mu.Unlock()
		if err := r.Refresh(ctx); err != nil {
			t.Fatalf("wake during retry delay: %v", err)
		}
		fake.mu.Lock()
		if got := fake.queueReads; got != reads {
			fake.mu.Unlock()
			t.Fatalf("wake during retry delay made %d queue reads, want %d", got, reads)
		}
		fake.queueRefused = false
		fake.beforeQueue = func() {
			if _, err := RecordWindowEnvelope(ctx, r.pool, []string{"acme/widgets"}, move("dequeued")); err != nil {
				t.Errorf("record move while the read is in flight: %v", err)
			}
		}
		fake.mu.Unlock()
		if err := r.Pass(ctx); err != nil {
			t.Fatal(err)
		}
		if got := windowQueueBasis(t, r, 7); got != pending {
			t.Fatalf("read that began before the new queue move = %s, want %s", got, pending)
		}
		fake.mu.Lock()
		fake.beforeQueue = nil
		fake.mu.Unlock()
		if err := r.Refresh(ctx); err != nil {
			t.Fatal(err)
		}
		fake.mu.Lock()
		gotReads := fake.queueReads
		fake.mu.Unlock()
		if gotReads != reads+2 {
			t.Fatalf("complete pass and the following refresh made %d queue reads, want 2", gotReads-reads)
		}
		window, err := ReadWindow(ctx, r.pool, "acme/widgets")
		if err != nil {
			t.Fatal(err)
		}
		if len(window.PullRequests) != 0 {
			t.Fatalf("the departure should leave no verdict candidates, got %+v", window.PullRequests)
		}
	})
}

func TestAQueueRefreshFoldsItsMovesIntoOneRead(t *testing.T) {
	t.Parallel()
	r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
	const took = 1234 * time.Millisecond
	pace := newWindowPace(took)
	r.clock = pace
	fake.mu.Lock()
	fake.beforeQuery = pace.query
	fake.mu.Unlock()
	for _, move := range []string{
		`{"kind":"pr","repo":"acme/widgets","number":"7","action":"enqueued","head_sha":"head-7"}`,
		`{"kind":"pr","repo":"acme/widgets","number":"8","action":"dequeued","head_sha":"head-8"}`,
		`{"kind":"pr","repo":"acme/widgets","number":"9","action":"enqueued","head_sha":"head-9"}`,
		`{"kind":"pr","repo":"acme/widgets","number":"9","action":"synchronize","head_sha":"head-9b"}`,
	} {
		if _, err := RecordWindowEnvelope(t.Context(), r.pool, []string{"acme/widgets"}, move); err != nil {
			t.Fatal(err)
		}
	}
	var queries int
	var spent time.Duration
	for range 2 {
		n, refresh, err := pace.run(func() error { return r.Refresh(t.Context()) })
		if err != nil {
			t.Fatalf("Refresh: %v", err)
		}
		queries, spent = queries+n, spent+refresh
	}
	if armed := pace.Armed(); len(armed) != 0 {
		t.Fatalf("armed on the reconcile's clock after both refreshes = %v, want nothing", armed)
	}
	var waiting int
	if err := r.pool.QueryRow(t.Context(), `select count(*) from pull_request_window_facts where queue_request is not null`).Scan(&waiting); err != nil || waiting != 0 {
		t.Fatalf("%d rows still wait for a queue read (%v), want none", waiting, err)
	}
	fake.mu.Lock()
	reads, direct, reviews := fake.queueReads, fake.directReads, fake.reviewPages
	fake.mu.Unlock()
	if reads != 1 || direct != 0 || reviews != 0 || queries != 1 || spent != took {
		t.Fatalf("two refreshes after three moves read the queue %d times, %d direct pages and %d review pages, in %d queries taking %s; want one read of the queue, no other pages, and its one query's %s",
			reads, direct, reviews, queries, spent, took)
	}
}

func TestAnUnchangedQueueReadWakesNoEvaluator(t *testing.T) {
	t.Parallel()
	r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
	seedWindowHead(t, t.Context(), r.pool, "acme/widgets", 8, "main")
	recordWindowPayload(t, t.Context(), r.pool, map[string]any{"kind": "pr", "action": "labeled", "number": "8", "head_sha": "head-8", "base_ref": "main", "draft": "false"})
	fake.mu.Lock()
	fake.queue = []any{map[string]any{"headCommit": map[string]any{"oid": "group-7"}, "pullRequest": map[string]any{"number": 7, "headRefOid": "head-7"}}}
	fake.mu.Unlock()
	repo, err := settingRepo("acme/widgets")
	if err != nil {
		t.Fatal(err)
	}
	for _, read := range []struct {
		name  string
		heard bool
	}{{"the first read, which queues #7", true}, {"a second read of the same queue", false}} {
		conn := listenConn(t, t.Context(), r.pool, mergewindow.MergeWindowChannel)
		if _, err := r.readQueue(t.Context(), repo, &windowPassCost{}); err != nil {
			t.Fatalf("%s: %v", read.name, err)
		}
		requireNotifiedBeforeMarker(t, t.Context(), r.pool, conn, mergewindow.MergeWindowChannel, read.name, read.heard)
	}
}

// If this test fails because it is brittle, delete it.
func TestAQueueReadRecordsTheQueueInOrder(t *testing.T) {
	t.Parallel()
	r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
	seedApprovedSeven(t, t.Context(), r.pool, "head-7")
	seedWindowHead(t, t.Context(), r.pool, "acme/widgets", 8, "main")
	fake.mu.Lock()
	fake.pulls = append(fake.pulls, windowTestPull(8, "main"))
	fake.mu.Unlock()
	snapshot := func(step string) mergewindow.Snapshot {
		t.Helper()
		s, err := windowAttributor().LoadWindowSnapshot(t.Context(), r.pool, "acme/widgets", windowSnapshotNow(t, t.Context(), r.pool))
		if err != nil {
			t.Fatalf("%s: %v", step, err)
		}
		return s
	}
	if s := snapshot("before any read"); s.QueueUnread != "the merge queue of acme/widgets" || len(s.Queue) != 0 {
		t.Fatalf("before any read the queue is %+v, unread %q; want it not read", s.Queue, s.QueueUnread)
	}
	posted := func(head, conclusion, title string) {
		t.Helper()
		if _, err := r.pool.Exec(t.Context(), `
			insert into check_run_verdicts (repo, head_sha, check_name, check_run_id, conclusion, title, summary_sha256, posted_at)
			values ('acme/widgets', $1, 'merge-window', 1, $2, $3, '', now())
			on conflict (repo, head_sha, check_name) do update set conclusion = excluded.conclusion, title = excluded.title`, head, conclusion, title); err != nil {
			t.Fatal(err)
		}
	}
	posted("head-7", "success", "No ready pull request of higher delivery rank conflicts with #7")
	if _, err := r.pool.Exec(t.Context(), `
		insert into check_run_verdicts (repo, head_sha, check_name, check_run_id, conclusion, title, summary_sha256, posted_at)
		values ('acme/widgets', 'head-7', 'Merge order', 2, 'failure', 'another check, which holds no queue', '', now())`); err != nil {
		t.Fatal(err)
	}
	posted("head-8", "failure", "Held by #7")
	read := func(step string, entries ...any) []mergewindow.QueueEntry {
		t.Helper()
		fake.mu.Lock()
		fake.queue = entries
		fake.mu.Unlock()
		if err := r.Pass(t.Context()); err != nil {
			t.Fatalf("%s: %v", step, err)
		}
		s := snapshot(step)
		if s.QueueUnread != "" {
			t.Fatalf("%s: the queue is not read: %q", step, s.QueueUnread)
		}
		return s.Queue
	}
	entry := func(group any, number int, head, state string, position int) map[string]any {
		pull := any(nil)
		if number != 0 {
			pull = map[string]any{"number": number, "headRefOid": head}
		}
		return map[string]any{"headCommit": group, "pullRequest": pull, "state": state, "position": position}
	}
	first := read("the first read",
		entry(map[string]any{"oid": "group-7"}, 7, "head-7", "AWAITING_CHECKS", 1), entry(nil, 8, "head-8", "QUEUED", 2), entry(map[string]any{"oid": "group-x"}, 0, "", "MERGEABLE", 3))
	want := []mergewindow.QueueEntry{
		{Number: 7, Position: 1, Head: "head-7", Group: "group-7", State: "AWAITING_CHECKS"},
		{Number: 8, Position: 2, Head: "head-8", State: "QUEUED", AgainstHeld: true},
		{Position: 3, Group: "group-x", State: "MERGEABLE"},
	}
	if !slices.Equal(first, want) {
		t.Fatalf("the first read recorded %+v, want %+v", first, want)
	}
	posted("head-8", "success", "In the merge queue: #8 lands")
	if again := read("a read after the window posts #8's queued success",
		entry(map[string]any{"oid": "group-7"}, 7, "head-7", "AWAITING_CHECKS", 1), entry(map[string]any{"oid": "group-8"}, 8, "head-8", "AWAITING_CHECKS", 2)); !slices.Equal(again,
		[]mergewindow.QueueEntry{{Number: 7, Position: 1, Head: "head-7", Group: "group-7", State: "AWAITING_CHECKS"}, {Number: 8, Position: 2, Head: "head-8", Group: "group-8", State: "AWAITING_CHECKS", AgainstHeld: true}}) {
		t.Fatalf("a later read recorded %+v; want #8 still put in against a held verdict, its group built", again)
	}
	for _, row := range []struct {
		head, conclusion, title string
		againstHeld             bool
	}{
		{"head-9", "action_required", "Not judged: the checks of #8", false},
		{"head-10", "failure", "Not judged: the code owners of #8", false},
		{"head-11", "failure", "Could not judge: the merge queue", false},
		{"head-12", "success", "Could not judge, holds nothing: GitHub is unread", false},
		{"head-13", "failure", "Waiting for the queue cap: #8 waits for a place in a queue capped at 1", true},
	} {
		posted(row.head, row.conclusion, row.title)
		got := read("a read of #8 at a new head", entry(nil, 8, row.head, "QUEUED", 1))
		want := []mergewindow.QueueEntry{{Number: 8, Position: 1, Head: row.head, State: "QUEUED", AgainstHeld: row.againstHeld}}
		if !slices.Equal(got, want) {
			t.Errorf("#8 entered at %s with %s %q: recorded %+v, want %+v", row.head, row.conclusion, row.title, got, want)
		}
	}
	if empty := read("a read of an empty queue"); len(empty) != 0 {
		t.Fatalf("an empty queue recorded %+v", empty)
	}
	s := snapshot("the approval")
	if k := slices.IndexFunc(s.PullRequests, func(p mergewindow.PullRequest) bool { return p.Number == 7 }); k < 0 ||
		len(s.PullRequests[k].Approvals) != 1 || !s.PullRequests[k].Approvals[0].At.Equal(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)) {
		t.Fatalf("#7's approvals in the snapshot = %+v, want alice's dated 2026-01-01", s.PullRequests)
	}
}

func TestAnEntryTheLastReadHeldKeepsItsHeldMarkBesideANewEntryAtItsHead(t *testing.T) {
	t.Parallel()
	r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
	read := func(step string, numbers ...int) []mergewindow.QueueEntry {
		t.Helper()
		queue := make([]any, len(numbers))
		for k, n := range numbers {
			queue[k] = map[string]any{"headCommit": nil, "pullRequest": map[string]any{"number": n, "headRefOid": "head-7"}, "state": "QUEUED", "position": k + 1}
		}
		fake.mu.Lock()
		fake.queue = queue
		fake.mu.Unlock()
		if err := r.Pass(t.Context()); err != nil {
			t.Fatalf("%s: %v", step, err)
		}
		s, err := windowAttributor().LoadWindowSnapshot(t.Context(), r.pool, "acme/widgets", windowSnapshotNow(t, t.Context(), r.pool))
		if err != nil || s.QueueUnread != "" {
			t.Fatalf("%s: the queue %+v, unread %q, %v; want it read", step, s.Queue, s.QueueUnread, err)
		}
		return s.Queue
	}
	if first := read("the read that finds #7", 7); !slices.Equal(first, []mergewindow.QueueEntry{{Number: 7, Position: 1, Head: "head-7", State: "QUEUED"}}) {
		t.Fatalf("the first read recorded %+v, want #7 put in against no held verdict", first)
	}
	if _, err := r.pool.Exec(t.Context(), `
		insert into check_run_verdicts (repo, head_sha, check_name, check_run_id, conclusion, title, summary_sha256, posted_at)
		values ('acme/widgets', 'head-7', 'merge-window', 1, 'failure', '', '', now())`); err != nil {
		t.Fatal(err)
	}
	want := []mergewindow.QueueEntry{
		{Number: 7, Position: 1, Head: "head-7", State: "QUEUED"},
		{Number: 8, Position: 2, Head: "head-7", State: "QUEUED", AgainstHeld: true},
	}
	if got := read("the read that finds #8 at #7's head", 7, 8); !slices.Equal(got, want) {
		t.Fatalf("a read that finds #8 new at #7's head, whose check is now a failure, recorded %+v; want %+v: #7 still put in against no held verdict, #8 against one", got, want)
	}
}

type tornRead struct {
	*store.Pool
	torn func()
	once sync.Once
}

func (r *tornRead) before(sql string) {
	if strings.Contains(sql, "from merge_bot_queue_reads") {
		r.once.Do(r.torn)
	}
}

func (r *tornRead) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	r.before(sql)
	return r.Pool.Query(ctx, sql, args...)
}

func (r *tornRead) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	r.before(sql)
	return r.Pool.QueryRow(ctx, sql, args...)
}

func (r *tornRead) Snapshot(ctx context.Context) (pgx.Tx, error) {
	tx, err := r.Pool.Snapshot(ctx)
	if err != nil {
		return nil, err
	}
	return &tornTx{Tx: tx, read: r}, nil
}

type tornTx struct {
	pgx.Tx
	read *tornRead
}

func (t *tornTx) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	t.read.before(sql)
	return t.Tx.Query(ctx, sql, args...)
}

func (t *tornTx) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	t.read.before(sql)
	return t.Tx.QueryRow(ctx, sql, args...)
}

func TestLoadWindowSnapshotReadsTheFactsAndTheQueueAsOneSnapshot(t *testing.T) {
	t.Parallel()
	r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
	seedApprovedSeven(t, t.Context(), r.pool, "head-7")
	fake.mu.Lock()
	fake.queue = []any{map[string]any{"headCommit": map[string]any{"oid": "group-7"}, "pullRequest": map[string]any{"number": 7, "headRefOid": "head-7"},
		"position": 1, "state": "AWAITING_CHECKS"}}
	fake.mu.Unlock()
	if err := r.Pass(t.Context()); err != nil {
		t.Fatal(err)
	}
	db := &tornRead{Pool: r.pool, torn: func() {
		ctx := context.Background()
		tx, err := r.pool.Begin(ctx)
		if err != nil {
			t.Error(err)
			return
		}
		defer tx.Rollback(ctx)
		if _, err := tx.Exec(ctx, `update pull_request_window_facts set queued = false, queue_head = '' where repo = 'acme/widgets' and number = 7`); err != nil {
			t.Error(err)
			return
		}
		if _, err := tx.Exec(ctx, `update merge_window_queues set entries = '[]' where repo = 'acme/widgets'`); err != nil {
			t.Error(err)
			return
		}
		if err := tx.Commit(ctx); err != nil {
			t.Error(err)
		}
	}}
	queued := func(s mergewindow.Snapshot) bool {
		k := slices.IndexFunc(s.PullRequests, func(p mergewindow.PullRequest) bool { return p.Number == 7 })
		return k >= 0 && s.PullRequests[k].Queued
	}
	s, err := windowAttributor().LoadWindowSnapshot(t.Context(), db, "acme/widgets", windowSnapshotNow(t, t.Context(), r.pool))
	if err != nil {
		t.Fatal(err)
	}
	if s.QueueUnread != "" || !queued(s) || len(s.Queue) != 1 {
		t.Fatalf("a queue read that committed between the snapshot's reads left QueueUnread %q, #7 queued %t, queue %+v; want the queue as it was, whole and read", s.QueueUnread, queued(s), s.Queue)
	}
	if s, err = windowAttributor().LoadWindowSnapshot(t.Context(), r.pool, "acme/widgets", windowSnapshotNow(t, t.Context(), r.pool)); err != nil || s.QueueUnread != "" || queued(s) || len(s.Queue) != 0 {
		t.Fatalf("the next snapshot = QueueUnread %q, #7 queued %t, queue %+v, %v; want the queue as that read left it", s.QueueUnread, queued(s), s.Queue, err)
	}
}
