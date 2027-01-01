package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/logtest"
)

type windowTestFeed struct {
	stream   WindowStream
	consumer WindowConsumer
	err      error
}

func (f *windowTestFeed) Stream(context.Context) (WindowStream, error)     { return f.stream, f.err }
func (f *windowTestFeed) Consumer(context.Context) (WindowConsumer, error) { return f.consumer, f.err }

func caughtUpFeed() *windowTestFeed {
	return &windowTestFeed{stream: WindowStream{ID: "stream-1", LastSeq: 10, MaxAge: 72 * time.Hour}, consumer: WindowConsumer{Bound: true, AckFloor: 10}}
}

func windowReadAt(t *testing.T, ctx context.Context, pool *store.Pool) (readAt, complete time.Time) {
	t.Helper()
	if err := pool.QueryRow(ctx, `select read_at, complete_read_at from merge_window_repositories where repo = 'acme/widgets'`).Scan(&readAt, &complete); err != nil {
		t.Fatalf("read acme/widgets' read times: %v", err)
	}
	return readAt, complete
}

// The repair pass stamps a repository's read_at, the time the window's state is current as of,
// with the pass's start, only where the delivery durable is bound and its acknowledgement floor has
// reached the stream's last sequence at that start (every event published before it applied) and
// every read the repository owed was made. A floor one short of that sequence stamps nothing,
// however briefly the durable lags, and has the next pass read the repository whole
// (windowLeftEvents), which stamps read_at whatever the durable says; a floor past it stamps, though
// more messages came since, which no empty queue at one instant could show. More owed than the
// bound (windowRepairReads) reads the bound, the longest owed first, and stamps nothing.
func TestTheRepairPassStampsReadAtOnlyWhileTheWindowsEventsAreCaughtUp(t *testing.T) {
	t.Parallel()
	r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
	ctx := t.Context()
	feed := caughtUpFeed()
	r.WithEventFeed(feed)
	if err := r.Repair(ctx); err != nil {
		t.Fatalf("the cold start: %v", err)
	}
	cold, complete := windowReadAt(t, ctx, r.pool)
	if !cold.Equal(complete) {
		t.Fatalf("control: the cold start stamped read_at %s and complete_read_at %s, want one time", cold, complete)
	}

	feed.consumer.AckFloor, feed.consumer.Pending = feed.stream.LastSeq-1, 1
	if err := r.Repair(ctx); err != nil {
		t.Fatalf("the repair pass while the events lag: %v", err)
	}
	if lagging, _ := windowReadAt(t, ctx, r.pool); !lagging.Equal(cold) {
		t.Errorf("read_at after a pass whose durable had not reached the stream's last sequence = %s, want it left at %s", lagging, cold)
	}

	feed.consumer.AckFloor, feed.consumer.Pending = feed.stream.LastSeq+5, 0
	lists := windowGitHubReadsOf(fake).lists
	if err := r.Repair(ctx); err != nil {
		t.Fatalf("the pass after the lag: %v", err)
	}
	whole, complete := windowReadAt(t, ctx, r.pool)
	if read := windowGitHubReadsOf(fake).lists - lists; read != 1 || !whole.After(cold) || !whole.Equal(complete) {
		t.Errorf("the pass after a pass whose durable lagged read the list %d times and left read_at %s and complete_read_at %s; want one complete read past %s that stamps both",
			read, whole, complete, cold)
	}

	if err := r.Repair(ctx); err != nil {
		t.Fatalf("the repair pass caught up: %v", err)
	}
	current, stillComplete := windowReadAt(t, ctx, r.pool)
	if !current.After(whole) || !stillComplete.Equal(complete) {
		t.Errorf("after a caught-up pass read_at = %s and complete_read_at = %s, want read_at past %s and the complete read left at %s",
			current, stillComplete, whole, complete)
	}

	fake.mu.Lock()
	for n := 100; n < 145; n++ {
		fake.direct[n] = windowTestPull(n, "main")
	}
	direct := fake.directReads
	fake.mu.Unlock()
	for n := 100; n < 145; n++ {
		if err := oweWindowRepair(ctx, r.pool, "acme/widgets", n, windowRepairMarker); err != nil {
			t.Fatal(err)
		}
	}
	if err := r.Repair(ctx); err != nil {
		t.Fatalf("the repair pass with more owed than its bound: %v", err)
	}
	var owed int
	if err := r.pool.QueryRow(ctx, `select count(*) from merge_window_repairs where repo = 'acme/widgets'`).Scan(&owed); err != nil {
		t.Fatal(err)
	}
	fake.mu.Lock()
	queries := fake.directReads - direct
	fake.mu.Unlock()
	if owed != 5 || queries != 2 {
		t.Errorf("after a pass with 45 markers: %d still owed and %d direct queries, want 5 left and 2 queries", owed, queries)
	}
	var stateDebt int
	if err := r.pool.QueryRow(ctx, `
		select count(*) from pull_request_window_facts
		where repo = 'acme/widgets' and number between 100 and 144 and $1 = any(unread)`,
		mergewindow.UnreadState).Scan(&stateDebt); err != nil {
		t.Fatal(err)
	}
	if stateDebt != 40 {
		t.Errorf("after the marker reads, %d pull requests still owe a separate state read, want 40", stateDebt)
	}
	if bounded, _ := windowReadAt(t, ctx, r.pool); !bounded.Equal(current) {
		t.Errorf("read_at after a pass that left reads owed = %s, want it left at %s", bounded, current)
	}
}

func TestRepositoryReadDeadlinePromotesARepairToACompleteRead(t *testing.T) {
	t.Parallel()
	r, fake, _ := windowRepairTestRig(t)
	ctx := t.Context()
	if _, err := r.pool.Exec(ctx, `
		update merge_window_repositories set read_at = clock_timestamp() - interval '5 minutes 45 seconds'
		where repo = 'acme/widgets'`); err != nil {
		t.Fatal(err)
	}
	before := windowGitHubReadsOf(fake)
	if err := r.Repair(ctx); err != nil {
		t.Fatalf("repair at 5m45s: %v", err)
	}
	if got, want := windowGitHubReadsOf(fake), (windowGitHubReads{lists: before.lists, queues: before.queues + 1, direct: before.direct}); got != want {
		t.Errorf("repair at 5m45s reached GitHub %+v in all, want %+v", got, want)
	}
	_, recent := windowReadAt(t, ctx, r.pool)
	if _, err := r.pool.Exec(ctx, `
		update merge_window_repositories set read_at = clock_timestamp() - interval '6 minutes 15 seconds'
		where repo = 'acme/widgets'`); err != nil {
		t.Fatal(err)
	}
	if err := oweWindowRepair(ctx, r.pool, "acme/widgets", 7, windowRepairMarker); err != nil {
		t.Fatal(err)
	}
	if got, want := windowRepairNumbers(t, r), []int{7}; !slices.Equal(got, want) {
		t.Fatalf("before the complete read, repairs = %v, want the marker for #7", got)
	}
	fake.mu.Lock()
	fake.pulls[0]["mergeable"] = "MERGEABLE"
	fake.direct[7] = fake.pulls[0]
	fake.mu.Unlock()

	before = windowGitHubReadsOf(fake)
	if err := r.Repair(ctx); err != nil {
		t.Fatalf("repair at 6m15s: %v", err)
	}
	if got, want := windowGitHubReadsOf(fake), (windowGitHubReads{lists: before.lists + 1, queues: before.queues + 1, direct: before.direct}); got != want {
		t.Errorf("repair at 6m15s reached GitHub %+v in all, want %+v", got, want)
	}
	if after, complete := windowReadAt(t, ctx, r.pool); !complete.After(recent) || !after.Equal(complete) {
		t.Errorf("repair at 6m15s recorded read_at=%v complete_read_at=%v, want a complete observation newer than %v", after, complete, recent)
	}
	if head := windowMergeableOf(t, r, 7); head != "head-7" {
		t.Errorf("complete read stored mergeability for %q, want head-7", head)
	}
	if got := windowRepairNumbers(t, r); len(got) != 0 {
		t.Errorf("complete read left repairs %v after saving #7's facts, want none", got)
	}
}

func TestBoundedReadRetiresOnlyProvedMergeabilityRepairs(t *testing.T) {
	t.Parallel()
	r, fake, _ := windowRepairTestRig(t)
	ctx := t.Context()
	readAt, complete := windowReadAt(t, ctx, r.pool)
	const first, unknown, refused, last = 100, 101, 120, 121
	for n := first; n <= last; n++ {
		pull := seedWindowRepairFreshnessPull(t, r, n, false)
		pull["mergeable"] = "MERGEABLE"
		if n == unknown {
			pull["mergeable"] = "UNKNOWN"
		}
		fake.mu.Lock()
		fake.direct[n] = pull
		fake.mu.Unlock()
	}
	if _, err := r.pool.Exec(ctx, `
		update pull_request_window_facts set conflicting_head = head_sha, conflicting_base_ref = 'main',
			mergeable_read_at = clock_timestamp() - interval '1 minute'
		where repo = 'acme/widgets' and number = $1`, unknown); err != nil {
		t.Fatal(err)
	}
	fake.mu.Lock()
	fake.nodeRefused = map[int]string{refused: "."}
	fake.mu.Unlock()

	requirePass := func(stage string, direct int, fresh bool, owed ...int) {
		t.Helper()
		before := windowGitHubReadsOf(fake)
		if err := r.Repair(ctx); err != nil {
			t.Fatalf("%s: %v", stage, err)
		}
		if got, want := windowGitHubReadsOf(fake), (windowGitHubReads{lists: before.lists, queues: before.queues + 1, direct: before.direct + direct}); got != want {
			t.Errorf("%s reached GitHub %+v in all, want %+v", stage, got, want)
		}
		if got := windowRepairNumbers(t, r); !slices.Equal(got, owed) {
			t.Errorf("%s left repairs %v, want %v", stage, got, owed)
		}
		after, stillComplete := windowReadAt(t, ctx, r.pool)
		if fresh && !after.After(readAt) || !fresh && !after.Equal(readAt) || !stillComplete.Equal(complete) {
			t.Errorf("%s recorded read_at=%v complete_read_at=%v, want advancement=%t from read_at=%v with complete_read_at=%v",
				stage, after, stillComplete, fresh, readAt, complete)
		}
	}
	requirePass("one refusal in the second batch", 2, false, unknown, refused)

	fake.mu.Lock()
	fake.nodeRefused = nil
	fake.mu.Unlock()
	requirePass("the refusal is gone and the unknown answer remains", 1, false, unknown)

	fake.mu.Lock()
	fake.direct[unknown]["mergeable"] = "CONFLICTING"
	fake.mu.Unlock()
	requirePass("both answers are known", 1, true)
}

func TestBoundedReadKeepsMarkerAfterSameHeadRetarget(t *testing.T) {
	t.Parallel()
	r, fake, _ := windowRepairTestRig(t)
	ctx := t.Context()
	pull := seedWindowRepairFreshnessPull(t, r, 100, false)
	pull["mergeable"] = "MERGEABLE"
	if err := oweWindowRepair(ctx, r.pool, "acme/widgets", 100, windowRepairMarker); err != nil {
		t.Fatal(err)
	}
	before, complete := windowReadAt(t, ctx, r.pool)
	fake.mu.Lock()
	fake.direct[100] = pull
	fake.rest[100] = windowRESTPullAt(100, "the work", "release", "head-100")
	fake.beforeDirect = sync.OnceFunc(func() {
		head := PullRequestHead{Repo: "acme/widgets", Number: 100, HeadSHA: "head-100", HeadRef: "branch-100", BaseRef: "release", State: "open"}
		if err := UpsertPullRequestHead(ctx, r.pool, nil, head); err != nil {
			t.Errorf("retarget #100 during the direct read: %v", err)
		}
	})
	fake.mu.Unlock()

	if err := r.Repair(ctx); err != nil {
		t.Fatalf("bounded repair after retarget: %v", err)
	}
	if head := readHead(t, ctx, r.pool, "acme/widgets", 100); head.HeadSHA != "head-100" || head.BaseRef != "release" {
		t.Fatalf("the retarget left #100 at %s on %s, want head-100 on release", head.HeadSHA, head.BaseRef)
	}
	if got := windowRepairNumbers(t, r); !slices.Equal(got, []int{100}) {
		t.Errorf("bounded repair left %v, want #100's marker still owed", got)
	}
	if after, stillComplete := windowReadAt(t, ctx, r.pool); !after.Equal(before) || !stillComplete.Equal(complete) {
		t.Errorf("bounded repair recorded read_at=%v complete_read_at=%v, want the previous %v and %v", after, stillComplete, before, complete)
	}
}

func TestReadsKeepMergeabilityRepairAfterBasePush(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"bounded", "complete"} {
		t.Run(mode, func(t *testing.T) {
			r, fake, in := windowRepairTestRig(t)
			ctx := t.Context()
			pull := seedWindowRepairFreshnessPull(t, r, 100, true)
			pull["mergeable"], pull["baseRefOid"] = "MERGEABLE", "base"
			pull["baseRef"] = map[string]any{"target": map[string]any{"oid": "base"}}
			push := windowBodyEnvelope(t, "push-during-read", "push.branch.main", "push", windowPushBody("base", "base-2", "a.go"))
			move := sync.OnceFunc(func() {
				if _, err := in.route(ctx, nil, push); err != nil {
					t.Errorf("apply the push during the pull request read: %v", err)
				}
			})
			read := r.Repair
			fake.mu.Lock()
			fake.direct[100], fake.pulls = pull, []map[string]any{pull}
			if mode == "complete" {
				fake.beforeList, read = move, r.Pass
			} else {
				fake.beforeDirect = move
			}
			fake.mu.Unlock()

			if err := read(ctx); err != nil {
				t.Fatalf("read across the base push: %v", err)
			}
			var base string
			if err := r.pool.QueryRow(ctx, `select base_sha from merge_window_repositories where repo = 'acme/widgets'`).Scan(&base); err != nil || base != "base-2" {
				t.Fatalf("stored base commit after the push = %q, err %v, want base-2", base, err)
			}
			if got := windowRepairNumbers(t, r); !slices.Equal(got, []int{100}) {
				t.Errorf("read left repairs %v after main moved, want #100's mergeability still owed", got)
			}
		})
	}
}

func TestReadsKeepMergeabilityRepairAfterStackBaseForcePush(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"bounded", "complete"} {
		t.Run(mode, func(t *testing.T) {
			r, fake, _ := windowRepairTestRig(t)
			ctx := t.Context()
			seedWindowHead(t, ctx, r.pool, "acme/widgets", 100, "stack-lower")
			recordWindowPayload(t, ctx, r.pool, map[string]any{
				"kind": "pr", "action": "opened", "number": "100", "head_sha": "head-100",
				"draft": "false", "base_ref": "stack-lower", "state": "open",
				"stack_read": "true", "stack_number": "17", "stack_base_ref": "main",
			})
			if err := oweWindowRepair(ctx, r.pool, "acme/widgets", 100, windowRepairMergeable); err != nil {
				t.Fatal(err)
			}
			pull := windowTestPull(100, "stack-lower")
			pull["mergeable"] = "MERGEABLE"
			pull["stack"] = map[string]any{"number": 17, "baseRefName": "main"}
			move := sync.OnceFunc(func() {
				if _, err := RecordWindowEnvelope(ctx, r.pool, []string{"acme/widgets"},
					`{"kind":"push","repo":"acme/widgets","ref":"refs/heads/stack-lower","before":"old-lower","after":"new-lower","forced":"true"}`); err != nil {
					t.Errorf("record force push during read: %v", err)
				}
			})
			read := r.Repair
			fake.mu.Lock()
			fake.direct[100] = pull
			fake.rest[100] = windowRESTPullAt(100, "the work", "stack-lower", "head-100")
			if mode == "complete" {
				fake.pulls, fake.beforeList, read = []map[string]any{pull}, move, r.Pass
			} else {
				fake.beforeDirect = move
			}
			fake.mu.Unlock()

			if err := read(ctx); err != nil {
				t.Fatalf("read across the stack base push: %v", err)
			}
			var observed, invalidated time.Time
			if err := r.pool.QueryRow(ctx, `
				select f.mergeable_read_at, b.invalidated_at
				from pull_request_window_facts f join merge_window_base_force_pushes b
					on b.repo = f.repo and b.base_ref = f.mergeable_base_ref
				where f.repo = 'acme/widgets' and f.number = 100 and f.mergeable_head = 'head-100'
					and b.base_ref = 'stack-lower'`).Scan(&observed, &invalidated); err != nil || !observed.Before(invalidated) {
				t.Fatalf("expected an answer at head-100 read before its stack-base invalidation, got %s and %s, err %v", observed, invalidated, err)
			}
			if got := windowRepairNumbers(t, r); !slices.Equal(got, []int{100}) {
				t.Fatalf("read across the stack-base force push left repairs %v, want #100 still owed", got)
			}
			if err := read(ctx); err != nil {
				t.Fatalf("read the stack after its base push: %v", err)
			}
			if got := windowRepairNumbers(t, r); len(got) != 0 {
				t.Errorf("read after the stack-base force push left repairs %v, want none", got)
			}
		})
	}
}

func TestCompleteReadRetiresMergeabilityRepairs(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"approved", "unapproved"} {
		t.Run(mode, func(t *testing.T) {
			r, fake, _ := windowRepairTestRig(t)
			ctx := t.Context()
			const first, last = 100, 144
			for n := first; n <= last; n++ {
				pull := seedWindowRepairFreshnessPull(t, r, n, mode == "approved")
				pull["mergeable"] = "MERGEABLE"
				if n%2 != 0 {
					pull["mergeable"] = "CONFLICTING"
				}
				fake.mu.Lock()
				fake.pulls = append(fake.pulls, pull)
				fake.direct[n] = pull
				fake.mu.Unlock()
			}
			if owed := windowRepairNumbers(t, r); len(owed) != 45 {
				t.Fatalf("seeded %d repairs, want 45", len(owed))
			}

			before := windowGitHubReadsOf(fake)
			if err := r.Pass(ctx); err != nil {
				t.Fatalf("complete read: %v", err)
			}
			readAt, complete := windowReadAt(t, ctx, r.pool)
			if got := windowGitHubReadsOf(fake); got.lists != before.lists+1 || got.direct != before.direct || !readAt.Equal(complete) {
				t.Fatalf("complete read recorded read_at=%v complete_read_at=%v and reached GitHub %+v (before %+v), want one list read and no direct reads", readAt, complete, got, before)
			}
			var mergeable, conflicting int
			if err := r.pool.QueryRow(ctx, `
				select count(*) filter (where mergeable_head = head_sha and mergeable_base_ref = 'main'),
					count(*) filter (where conflicting_head = head_sha and conflicting_base_ref = 'main')
				from pull_request_window_facts where repo = 'acme/widgets' and number between $1 and $2
					and mergeable_read_at >= $3`, first, last, complete).Scan(&mergeable, &conflicting); err != nil {
				t.Fatal(err)
			}
			if mergeable != 23 || conflicting != 22 {
				t.Errorf("complete read recorded %d mergeable and %d conflicting heads, want 23 and 22", mergeable, conflicting)
			}
			if owed := windowRepairNumbers(t, r); len(owed) != 0 {
				t.Errorf("complete read left %d pull requests owing repair, want none", len(owed))
			}

			before = windowGitHubReadsOf(fake)
			if err := r.Repair(ctx); err != nil {
				t.Fatalf("bounded read: %v", err)
			}
			if got, want := windowGitHubReadsOf(fake), (windowGitHubReads{lists: before.lists, queues: before.queues + 1, direct: before.direct}); got != want {
				t.Errorf("bounded read reached GitHub %+v in all, want %+v", got, want)
			}
			if after, stillComplete := windowReadAt(t, ctx, r.pool); !after.After(readAt) || !stillComplete.Equal(complete) {
				t.Errorf("bounded read recorded read_at=%v complete_read_at=%v, want a later read_at and the same complete_read_at=%v", after, stillComplete, complete)
			}
		})
	}
}

func TestCompleteReadRetiresMergeabilityDebtAfterReadinessInvalidation(t *testing.T) {
	t.Parallel()
	r, fake, in := windowRepairTestRig(t)
	ctx := t.Context()
	pull := seedWindowRepairFreshnessPull(t, r, 100, false)
	pull["mergeable"] = "MERGEABLE"
	fake.mu.Lock()
	fake.pulls = append(fake.pulls, pull)
	fake.mu.Unlock()
	event := windowBodyEnvelope(t, "review-requested-100", "pr.100", "pull_request",
		windowPullRequestBody("review_requested", 100, "head-100", windowTestStart.Format(time.RFC3339), 1, 1, 0))
	if _, err := in.route(ctx, nil, event); err != nil {
		t.Fatalf("record the review request: %v", err)
	}
	var invalidated bool
	if err := r.pool.QueryRow(ctx, `
		select coalesce(f.github_readiness_invalidated_at >= d.owed_at, false)
		from pull_request_window_facts f join merge_window_repairs d using (repo, number)
		where f.repo = 'acme/widgets' and f.number = 100`).Scan(&invalidated); err != nil || !invalidated {
		t.Fatalf("expected an ordinary readiness invalidation at or after the debt generation, got %t, %v", invalidated, err)
	}
	if err := r.Pass(ctx); err != nil {
		t.Fatalf("complete read: %v", err)
	}
	if got := windowRepairNumbers(t, r); len(got) != 0 {
		t.Errorf("complete read left repairs %v after it answered #100's mergeability, want none", got)
	}
}

func TestCompleteReadEndsRepairsWrittenByAnOlderIntake(t *testing.T) {
	t.Parallel()
	r, fake, _ := windowRepairTestRig(t)
	ctx := t.Context()
	for n := 100; n <= 102; n++ {
		pull := seedWindowRepairFreshnessPull(t, r, n, false)
		pull["mergeable"] = "MERGEABLE"
		fake.mu.Lock()
		fake.pulls = append(fake.pulls, pull)
		fake.direct[n] = pull
		fake.mu.Unlock()
	}
	if _, err := r.pool.Exec(ctx, `delete from merge_window_repairs where repo = 'acme/widgets' and number = 102`); err != nil {
		t.Fatal(err)
	}
	if _, err := r.pool.Exec(ctx, `
		insert into merge_window_repairs (repo, number, reason, owed_at)
		values ('acme/widgets', 100, 'marker', clock_timestamp()), ('acme/widgets', 101, 'not_applied', clock_timestamp()),
			('acme/widgets', 102, 'mergeable', clock_timestamp())
		on conflict (repo, number) do update set owed_at = merge_window_repairs.owed_at + interval '1 microsecond'`); err != nil {
		t.Fatal(err)
	}
	if err := oweWindowRepair(ctx, r.pool, "acme/widgets", 101, windowRepairMergeable); err != nil {
		t.Fatal(err)
	}
	if err := r.Pass(ctx); err != nil {
		t.Fatalf("complete read: %v", err)
	}
	if got := windowRepairNumbers(t, r); len(got) != 0 {
		t.Errorf("complete read left repairs %v, want none: it reads whole each unapproved pull request an older intake's debt names", got)
	}
	before := windowGitHubReadsOf(fake)
	if err := r.Repair(ctx); err != nil {
		t.Fatalf("bounded read: %v", err)
	}
	if got, want := windowGitHubReadsOf(fake), (windowGitHubReads{lists: before.lists, queues: before.queues + 1, direct: before.direct}); got != want {
		t.Errorf("bounded read reached GitHub %+v in all, want %+v", got, want)
	}
}

func TestBoundedReadKeepsOlderRepairWhenStackIsRefused(t *testing.T) {
	t.Parallel()
	r, fake, _ := windowRepairTestRig(t)
	ctx := t.Context()
	pull := seedWindowRepairFreshnessPull(t, r, 100, false)
	pull["mergeable"] = "MERGEABLE"
	if _, err := r.pool.Exec(ctx, `
		insert into merge_window_repairs (repo, number, reason, owed_at)
		values ('acme/widgets', 100, 'marker', clock_timestamp())
		on conflict (repo, number) do update set owed_at = merge_window_repairs.owed_at + interval '1 microsecond'`); err != nil {
		t.Fatal(err)
	}
	fake.mu.Lock()
	fake.reply = func(w http.ResponseWriter, _, query string) bool {
		if !strings.Contains(query, "pullRequest(number:$n0)") {
			return false
		}
		mustEncode(t, w, map[string]any{
			"data": map[string]any{
				"repository": map[string]any{"nameWithOwner": "acme/widgets", "p0": pull},
				"rateLimit":  map[string]any{"cost": 1},
			},
			"errors": []any{fake.refusal("repository", "p0", "stack")},
		})
		return true
	}
	fake.mu.Unlock()

	if err := r.Repair(ctx); err != nil {
		t.Fatalf("bounded repair with a refused stack: %v", err)
	}
	var stackUnread bool
	if err := r.pool.QueryRow(ctx, `
		select $1 = any(unread) from pull_request_window_facts where repo = 'acme/widgets' and number = 100`,
		mergewindow.UnreadStack).Scan(&stackUnread); err != nil || !stackUnread {
		t.Fatalf("after the partial direct answer stack unread = %t, err %v, want true", stackUnread, err)
	}
	if head := windowMergeableOf(t, r, 100); head != "head-100" {
		t.Fatalf("the direct read stored mergeability for %q, want head-100", head)
	}
	if got := windowRepairNumbers(t, r); !slices.Equal(got, []int{100}) {
		t.Errorf("bounded repair left %v, want #100's older repair still owed", got)
	}
}

func TestCompleteReadKeepsUnprovenMergeabilityRepairs(t *testing.T) {
	t.Parallel()
	r, fake, _ := windowRepairTestRig(t)
	ctx := t.Context()
	const (
		unknown   = 100
		absent    = 101
		wrongHead = 102
		wrongBase = 103
		opaque    = 104
		renewed   = 105
		fenced    = 106
		noState   = 107
		proven    = 108
	)
	for n := unknown; n <= proven; n++ {
		pull := seedWindowRepairFreshnessPull(t, r, n, n == unknown || n == fenced)
		pull["mergeable"] = "MERGEABLE"
		switch n {
		case unknown, opaque:
			pull["mergeable"] = "UNKNOWN"
		case wrongHead:
			pull["headRefOid"] = "old-head"
		case wrongBase:
			pull["baseRefName"] = "old-base"
		case noState:
			delete(pull, "state")
		}
		if n != absent {
			fake.mu.Lock()
			fake.pulls = append(fake.pulls, pull)
			fake.mu.Unlock()
		}
	}
	if _, err := r.pool.Exec(ctx, `
		update pull_request_window_facts set conflicting_head = head_sha, conflicting_base_ref = 'main',
			mergeable_read_at = clock_timestamp() - interval '1 minute'
		where repo = 'acme/widgets' and number = $1`, unknown); err != nil {
		t.Fatal(err)
	}
	if err := oweWindowRepair(ctx, r.pool, "acme/widgets", opaque, windowRepairMarker); err != nil {
		t.Fatal(err)
	}
	var originalGeneration time.Time
	if err := r.pool.QueryRow(ctx, `
		select owed_at from merge_window_repairs
		where repo = 'acme/widgets' and number = $1`, renewed).Scan(&originalGeneration); err != nil {
		t.Fatal(err)
	}
	fake.mu.Lock()
	fake.beforeList = sync.OnceFunc(func() {
		if err := oweWindowRepair(ctx, r.pool, "acme/widgets", renewed, windowRepairMergeable); err != nil {
			t.Errorf("renew repair during the complete read: %v", err)
		}
		if _, err := RecordWindowEnvelope(ctx, r.pool, []string{"acme/widgets"}, fmt.Sprintf(
			`{"kind":"pr","action":"labeled","repo":"acme/widgets","number":"%d","head_sha":"head-%d","draft":"false","base_ref":"main","state":"open","stack_read":"true"}`,
			fenced, fenced)); err != nil {
			t.Errorf("fence the pull request read with an event: %v", err)
		}
	})
	fake.mu.Unlock()

	if err := r.Pass(ctx); err != nil {
		t.Fatalf("complete read: %v", err)
	}
	_, complete := windowReadAt(t, ctx, r.pool)
	var reason string
	var pureProof *time.Time
	if err := r.pool.QueryRow(ctx, `select reason, mergeability_owed_at from merge_window_repairs where repo = 'acme/widgets' and number = $1`, opaque).
		Scan(&reason, &pureProof); err != nil || reason != "mergeable" || pureProof != nil {
		t.Errorf("mixed repair after the complete read has reason %q, proof %v, err %v, want retained mergeability debt with no list proof", reason, pureProof, err)
	}
	var generation time.Time
	if err := r.pool.QueryRow(ctx, `select owed_at from merge_window_repairs where repo = 'acme/widgets' and number = $1`, renewed).Scan(&generation); err != nil {
		t.Errorf("read the renewed repair: %v", err)
	} else if !generation.After(originalGeneration) || !generation.Before(complete) {
		t.Errorf("renewed repair generation = %v, want it between the original %v and complete read start %v", generation, originalGeneration, complete)
	}
	if got, want := windowRepairNumbers(t, r), []int{unknown, absent, wrongHead, wrongBase, opaque, renewed, fenced, noState}; !slices.Equal(got, want) {
		t.Errorf("repairs left after the complete read = %v, want %v", got, want)
	}
}

func TestPartialCompleteReadRetiresProvedRepairsWithoutAdvancingFreshness(t *testing.T) {
	t.Parallel()
	r, fake, _ := windowRepairTestRig(t)
	ctx := t.Context()
	answered := seedWindowRepairFreshnessPull(t, r, 100, false)
	answered["mergeable"] = "MERGEABLE"
	refused := seedWindowRepairFreshnessPull(t, r, 101, false)
	before, complete := windowReadAt(t, ctx, r.pool)
	fake.mu.Lock()
	fake.pulls = []map[string]any{answered, refused}
	fake.nodeRefused = map[int]string{101: "."}
	fake.mu.Unlock()

	if err := r.Pass(ctx); err == nil || !strings.Contains(err.Error(), "Resource not accessible by integration") {
		t.Fatalf("complete read reported %v, want the pull request refusal", err)
	}
	if head := windowMergeableOf(t, r, 100); head != "head-100" {
		t.Fatalf("the complete read stored mergeability for %q, want head-100", head)
	}
	if got := windowRepairNumbers(t, r); !slices.Equal(got, []int{101}) {
		t.Errorf("partial complete read left repairs %v, want only the refused #101", got)
	}
	if after, stillComplete := windowReadAt(t, ctx, r.pool); !after.Equal(before) || !stillComplete.Equal(complete) {
		t.Errorf("partial complete read recorded read_at=%v complete_read_at=%v, want the previous %v and %v", after, stillComplete, before, complete)
	}
}

func seedWindowRepairFreshnessPull(t *testing.T, r *WindowReconcile, number int, approved bool) map[string]any {
	t.Helper()
	ctx := t.Context()
	seedWindowHead(t, ctx, r.pool, "acme/widgets", number, "main")
	if _, err := RecordWindowEnvelope(ctx, r.pool, []string{"acme/widgets"}, fmt.Sprintf(
		`{"kind":"pr","action":"opened","repo":"acme/widgets","number":"%d","head_sha":"head-%d","draft":"false","base_ref":"main","state":"open","stack_read":"true"}`,
		number, number)); err != nil {
		t.Fatal(err)
	}
	if err := oweWindowRepair(ctx, r.pool, "acme/widgets", number, windowRepairMergeable); err != nil {
		t.Fatal(err)
	}
	pull := windowTestPull(number, "main")
	if !approved {
		pull["latestOpinionatedReviews"].(map[string]any)["nodes"] = []any{}
	}
	return pull
}

func windowRepairNumbers(t *testing.T, r *WindowReconcile) []int {
	t.Helper()
	var numbers []int
	if err := r.pool.QueryRow(t.Context(), `
		select coalesce(array_agg(number order by number), '{}') from merge_window_repairs where repo = 'acme/widgets'`).Scan(&numbers); err != nil {
		t.Fatal(err)
	}
	return numbers
}

// The caught-up rule over each state of the delivery durable, as a WindowEventFeed answers it (the
// real durable's reading is TestTheWindowsEventsCountAsAppliedWhereTheDurableHoldsNothing): the
// window's events count as applied where the delivery durable is bound and the stream holds
// nothing for it, undelivered or unacknowledged, even where its acknowledgement floor lies below
// the stream's last sequence: the floor moves only when a message the durable's filters take
// arrives, and ENVOY_NOTIFICATIONS carries the agent, Dispatch, Slack and CI subjects its filters
// leave out, so one message of another lane after the last window event leaves a caught-up durable
// below that sequence for as long as the lane is quiet. Measured on the build cluster (run
// 20261220T220830Z-134c80c33b70-701d): after one notifications.dispatch.* message, the stream's
// last sequence 2, the durable's floor 1, nothing pending or unacknowledged. A repair pass then
// stamps the repository read. A durable with a message still pending, or one unacknowledged, below
// the stream's last sequence stamps nothing, and neither does one no holder is bound to.
//
// Fails where the floor alone decides: the pass stamps no read_at.
func TestTheCaughtUpRuleReadsEachStateOfTheDurable(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		consumer WindowConsumer
		stamps   bool
	}{
		{"a message of another lane after the last window event", WindowConsumer{Bound: true, AckFloor: 1}, true},
		{"the floor at the stream's last sequence", WindowConsumer{Bound: true, AckFloor: 10}, true},
		{"a message of the window's own still pending", WindowConsumer{Bound: true, AckFloor: 1, Pending: 1}, false},
		{"a message delivered and unacknowledged", WindowConsumer{Bound: true, AckFloor: 1, AckPending: 1}, false},
		{"no holder bound", WindowConsumer{AckFloor: 10}, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r, _ := newWindowTestReconcile(t, &windowTestCI{present: true})
			ctx := t.Context()
			feed := caughtUpFeed()
			r.WithEventFeed(feed)
			if err := r.Repair(ctx); err != nil {
				t.Fatalf("the cold start: %v", err)
			}
			cold, _ := windowReadAt(t, ctx, r.pool)
			feed.consumer = row.consumer
			if err := r.Repair(ctx); err != nil {
				t.Fatalf("the repair pass: %v", err)
			}
			stamped, _ := windowReadAt(t, ctx, r.pool)
			if stamped.After(cold) != row.stamps {
				t.Errorf("with %+v the pass left read_at at %s and the cold start stamped %s; want stamped = %t", row.consumer, stamped, cold, row.stamps)
			}
		})
	}
}

func windowUncounted(t *testing.T, logs *logtest.Buffer) [][]string {
	t.Helper()
	var left [][]string
	for line := range strings.Lines(logs.Lines("dispatch: merge window repository repair")) {
		var logged struct {
			Uncounted *[]string `json:"uncounted"`
		}
		if err := json.Unmarshal([]byte(line), &logged); err != nil {
			t.Fatalf("decode the line %q: %v", line, err)
		}
		if logged.Uncounted == nil {
			t.Fatalf("the line %q has no uncounted field", line)
		}
		left = append(left, *logged.Uncounted)
	}
	return left
}

func windowOwed(t *testing.T, ctx context.Context, pool *store.Pool) []int {
	t.Helper()
	var owed []int
	if err := pool.QueryRow(ctx, `select coalesce(array_agg(number order by number), '{}') from merge_window_repairs where repo = 'acme/widgets'`).Scan(&owed); err != nil {
		t.Fatalf("read acme/widgets' owed repairs: %v", err)
	}
	return owed
}

func oweListedWindowRepairs(t *testing.T, r *WindowReconcile, fake *windowTestGitHub, reason string, numbers ...int) {
	t.Helper()
	fake.mu.Lock()
	for _, n := range numbers {
		fake.pulls = append(fake.pulls, windowTestPull(n, "main"))
		fake.direct[n] = windowTestPull(n, "main")
	}
	fake.mu.Unlock()
	for _, n := range numbers {
		seedWindowHead(t, t.Context(), r.pool, "acme/widgets", n, "main")
		if err := oweWindowRepair(t.Context(), r.pool, "acme/widgets", n, reason); err != nil {
			t.Fatal(err)
		}
	}
}

func oweWindowRepairsPastTheBound(t *testing.T, r *WindowReconcile, fake *windowTestGitHub, reason string) {
	t.Helper()
	var numbers []int
	for n := 100; n < 100+2*windowRepairReads+5; n++ {
		numbers = append(numbers, n)
	}
	oweListedWindowRepairs(t, r, fake, reason, numbers...)
}

func oweWindowSlowReconcile(t *testing.T, ctx context.Context, pool *store.Pool) {
	t.Helper()
	if _, err := pool.Exec(ctx, `update merge_window_repositories set complete_read_at = clock_timestamp() - $1::interval where repo = 'acme/widgets'`,
		61*time.Minute); err != nil {
		t.Fatal(err)
	}
}

// A complete read ends the repairs owed before it began whose pull requests it read, so they do
// not pile up past the most one repair pass reads (windowRepairReads) and keep every partial read
// from moving read_at: #100 to #104 are owed, #104's for its mergeable answer, which GitHub gives,
// and the slow reconcile's complete read lists and reads each of them and leaves none owed. The
// pass after reads none of them again, and moves read_at with its start, since it owed nothing.
//
// Fails where only a repair pass's own reads end repairs: the complete read leaves all five owed,
// and the pass after reads them directly.
func TestACompleteReadEndsTheRepairsItRead(t *testing.T) {
	t.Parallel()
	r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
	ctx := t.Context()
	r.WithEventFeed(caughtUpFeed())
	if err := r.Repair(ctx); err != nil {
		t.Fatalf("the cold start: %v", err)
	}
	oweListedWindowRepairs(t, r, fake, windowRepairMarker, 100, 101, 102, 103)
	oweListedWindowRepairs(t, r, fake, windowRepairMergeable, 104)
	fake.mu.Lock()
	fake.pulls[len(fake.pulls)-1]["mergeable"] = "MERGEABLE"
	fake.mu.Unlock()
	oweWindowSlowReconcile(t, ctx, r.pool)
	before := windowGitHubReadsOf(fake)
	if err := r.Repair(ctx); err != nil {
		t.Fatalf("the slow reconcile: %v", err)
	}
	if lists := windowGitHubReadsOf(fake).lists - before.lists; lists != 1 {
		t.Fatalf("control: the slow reconcile read the list %d times, want once", lists)
	}
	if owed := windowOwed(t, ctx, r.pool); len(owed) != 0 {
		t.Errorf("after the complete read the repairs of %v are still owed, want none", owed)
	}
	read, complete := windowReadAt(t, ctx, r.pool)

	var logs logtest.Buffer
	r.logger = slog.New(slog.NewJSONHandler(&logs, nil))
	before = windowGitHubReadsOf(fake)
	if err := r.Repair(ctx); err != nil {
		t.Fatalf("the pass after the complete read: %v", err)
	}
	if got := windowGitHubReadsOf(fake); got.lists != before.lists || got.direct != before.direct {
		t.Errorf("the pass after the complete read made %d list reads and %d direct reads, want none",
			got.lists-before.lists, got.direct-before.direct)
	}
	if readAt, stillComplete := windowReadAt(t, ctx, r.pool); !readAt.After(read) || !stillComplete.Equal(complete) {
		t.Errorf("after the pass read_at = %s and complete_read_at = %s, want read_at past %s and the complete read left at %s",
			readAt, stillComplete, read, complete)
	}
	if left := windowUncounted(t, &logs); !slices.EqualFunc(left, [][]string{{}}, slices.Equal[[]string]) {
		t.Errorf("the partial read logged uncounted %q, want one line with no reason", left)
	}
}

// A complete read leaves owed each repair it cannot show it read: #100's, owed again while the
// read lists the open pull requests, as an event the list may predate owes it; and those owed for a
// mergeable answer, which GitHub gives as UNKNOWN: #101's, a pull request with no approval in a
// repository not WithEveryPullRequest's, which the read reads whole and asks again; #102's, owed
// for a marker after; #103's, owed for a marker before; and #104's, which conflicts at its head on
// the base it had before.
//
// Control: holds where no complete read ends a repair. Fails where a complete read ends a repair
// owed again during it, one of a pull request it did not read (no mergeable_read_at bound), or a
// mergeable repair it did not answer: #102's where the last reason owed counts, #103's where the
// first does, and #104's where a conflict on another base counts as an answer.
func TestACompleteReadLeavesOwedTheRepairsItCannotShowRead(t *testing.T) {
	t.Parallel()
	r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
	r.clock = &passedSleeps{Clock: r.clock}
	ctx := t.Context()
	r.WithEventFeed(caughtUpFeed())
	if err := r.Repair(ctx); err != nil {
		t.Fatalf("the cold start: %v", err)
	}
	unapproved, retargeted := windowTestUnapprovedPull(101, "main", "head-101"), windowTestPull(104, "release")
	retargeted["mergeable"] = "CONFLICTING"
	fake.mu.Lock()
	fake.pulls = append(fake.pulls, unapproved)
	fake.direct[101], fake.direct[104] = unapproved, retargeted
	fake.mu.Unlock()
	seedWindowHead(t, ctx, r.pool, "acme/widgets", 104, "release")
	for n, reason := range map[int]string{101: windowRepairMarker, 104: windowRepairMergeable} {
		if err := oweWindowRepair(ctx, r.pool, "acme/widgets", n, reason); err != nil {
			t.Fatal(err)
		}
	}
	if owed, want := windowOwed(t, ctx, r.pool), []int{101, 104}; !slices.Equal(owed, want) {
		t.Fatalf("control: before the partial read, repairs = %v, want %v", owed, want)
	}
	if err := r.Repair(ctx); err != nil {
		t.Fatalf("the pass that reads #101 and #104: %v", err)
	}
	if owed := windowOwed(t, ctx, r.pool); len(owed) != 0 {
		t.Fatalf("control: after a partial read of #101 and #104 the repairs of %v are owed, want none", owed)
	}
	var conflictHead, conflictBase string
	if err := r.pool.QueryRow(ctx, `
		select conflicting_head, conflicting_base_ref from pull_request_window_facts
		where repo = 'acme/widgets' and number = 104`).Scan(&conflictHead, &conflictBase); err != nil {
		t.Fatalf("control: read #104's saved conflict: %v", err)
	}
	if conflictHead != "head-104" || conflictBase != "release" {
		t.Fatalf("control: #104's saved conflict is %s on %s, want head-104 on release", conflictHead, conflictBase)
	}

	oweListedWindowRepairs(t, r, fake, windowRepairMarker, 100, 103)
	oweListedWindowRepairs(t, r, fake, windowRepairMergeable, 102, 104)
	for n, reason := range map[int]string{101: windowRepairMergeable, 102: windowRepairMarker, 103: windowRepairMergeable} {
		if err := oweWindowRepair(ctx, r.pool, "acme/widgets", n, reason); err != nil {
			t.Fatal(err)
		}
	}
	fake.mu.Lock()
	for _, pull := range fake.pulls {
		pull["mergeable"] = "UNKNOWN"
	}
	fake.beforeList = sync.OnceFunc(func() {
		if err := oweWindowRepair(ctx, r.pool, "acme/widgets", 100, windowRepairMarker); err != nil {
			t.Error(err)
		}
	})
	fake.mu.Unlock()
	oweWindowSlowReconcile(t, ctx, r.pool)
	lists := windowGitHubReadsOf(fake).lists
	if err := r.Repair(ctx); err != nil {
		t.Fatalf("the slow reconcile: %v", err)
	}
	if read := windowGitHubReadsOf(fake).lists - lists; read != 1 {
		t.Fatalf("control: the slow reconcile read the list %d times, want once", read)
	}
	if owed, want := windowOwed(t, ctx, r.pool), []int{100, 101, 102, 103, 104}; !slices.Equal(owed, want) {
		t.Errorf("after the complete read the repairs of %v are owed, want those of %v", owed, want)
	}
}

// A complete read ends the repair of a pull request with no approval, in a repository not
// WithEveryPullRequest's, that the list's mergeable answer alone cannot end: it reads that pull
// request whole, as a repair pass reads it. #100 and #101 are owed their mergeable answers and then
// a marker, so neither holds the mark of a mergeability-only debt (mergeability_owed_at), and the
// list answers #100 as a draft in stack 3 on main, with bob's request for changes. The complete
// read stores those facts of #100 and ends its repair, and keeps #101's, owed again while the read
// lists the open pull requests. Once #100 is approved, the next complete read, or the refresh its
// review event wakes, stores GitHub's new mergeable answer, the approval, the draft flag and the
// stack at #100's head, with nothing unread.
//
// Fails where a complete read passes over each unapproved pull request whose repair has no such
// mark: #100's repair stays owed. Fails where it ends that repair on the list's mergeable answer
// alone: #100's draft flag, stack and reviews stay the ones its opened event gave.
func TestACompleteReadEndsTheRepairOfAnUnapprovedPullRequest(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		approve func(t *testing.T, r *WindowReconcile, fake *windowTestGitHub, approved map[string]any) error
	}{
		{"a complete read", func(t *testing.T, r *WindowReconcile, fake *windowTestGitHub, approved map[string]any) error {
			fake.mu.Lock()
			fake.pulls[slices.IndexFunc(fake.pulls, func(p map[string]any) bool { return p["number"] == 100 })] = approved
			fake.mu.Unlock()
			return r.Pass(t.Context())
		}},
		{"a review event", func(t *testing.T, r *WindowReconcile, fake *windowTestGitHub, approved map[string]any) error {
			recordWindowApproval(t, r, "alice", 100, 100)
			fake.mu.Lock()
			fake.direct[100] = approved
			fake.mu.Unlock()
			return r.Refresh(t.Context())
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r, fake, _ := windowRepairTestRig(t)
			ctx := t.Context()
			for _, n := range []int{100, 101} {
				pull := seedWindowRepairFreshnessPull(t, r, n, false)
				pull["mergeable"], pull["isDraft"] = "MERGEABLE", n == 100
				if n == 100 {
					pull["stack"] = map[string]any{"number": 3, "baseRefName": "main"}
					pull["latestOpinionatedReviews"].(map[string]any)["nodes"] = []any{map[string]any{"databaseId": 1001, "state": "CHANGES_REQUESTED",
						"submittedAt": "2026-01-01T00:00:00Z", "author": map[string]any{"login": "bob"}, "commit": map[string]any{"oid": "head-100"}}}
				}
				if err := oweWindowRepair(ctx, r.pool, "acme/widgets", n, windowRepairMarker); err != nil {
					t.Fatal(err)
				}
				fake.mu.Lock()
				fake.pulls = append(fake.pulls, pull)
				fake.mu.Unlock()
			}
			var unmarked []int
			if err := r.pool.QueryRow(ctx, `
				select coalesce(array_agg(number order by number), '{}') from merge_window_repairs
				where repo = 'acme/widgets' and reason = $1 and mergeability_owed_at is null`, windowRepairMergeable).Scan(&unmarked); err != nil || !slices.Equal(unmarked, []int{100, 101}) {
				t.Fatalf("control: the mergeable repairs with no mark are of %v (%v), want #100's and #101's", unmarked, err)
			}
			fake.mu.Lock()
			fake.beforeList = sync.OnceFunc(func() {
				if err := oweWindowRepair(ctx, r.pool, "acme/widgets", 101, windowRepairMarker); err != nil {
					t.Errorf("owe #101 again during the complete read: %v", err)
				}
			})
			fake.mu.Unlock()
			if err := r.Pass(ctx); err != nil {
				t.Fatalf("complete read: %v", err)
			}
			owed := windowRepairNumbers(t, r)
			if !slices.Equal(owed, []int{101}) {
				t.Errorf("after the complete read the repairs of %v are owed, want only #101's, owed again during the read", owed)
			}
			if got, want := windowFactsLine(t, r, 100), "head=head-100 draft=true stack=3@main reviews=[bob CHANGES_REQUESTED]"; !slices.Contains(owed, 100) && got != want {
				t.Errorf("the complete read ended #100's repair with its facts at %s, want the list's answer %s", got, want)
			}

			approved := windowTestPull(100, "main")
			approved["mergeable"] = "CONFLICTING"
			if err := row.approve(t, r, fake, approved); err != nil {
				t.Fatalf("the read after #100's approval: %v", err)
			}
			var facts string
			if err := r.pool.QueryRow(ctx, `
				select 'head=' || head_sha || ' draft=' || coalesce(draft::text, 'unread')
					|| ' conflicting=' || coalesce(conflicting_head, '-') || '@' || coalesce(conflicting_base_ref, '-')
					|| ' stack=' || coalesce(stack_head, '-') || ' unread=[' || coalesce(array_to_string(unread, ' '), '') || ']'
				from pull_request_window_facts where repo = 'acme/widgets' and number = 100`).Scan(&facts); err != nil {
				t.Fatalf("read #100's facts: %v", err)
			}
			if want := "head=head-100 draft=false conflicting=head-100@main stack=head-100 unread=[]"; facts != want {
				t.Errorf("#100's facts after its approval = %s, want %s", facts, want)
			}
			if got := windowReviewLines(t, r); !slices.Contains(got, "#100 alice APPROVED") {
				t.Errorf("ReadWindow's reviews after #100's approval = %q, want alice's approval of #100", got)
			}
		})
	}
}

// A complete read passes over a pull request with no approval whose repair is owed for more than
// its mergeable answer where Dispatch holds a review of it, from a review event applied before the
// read, that the list's answer predates, and the same pass reads that pull request directly: alice's
// approval of #100, or bob's request for changes, which no writers-only read has confirmed. The
// direct read keeps the review, confirms it, and ends the repair. Where GitHub refuses that direct
// read, the review stays unconfirmed and the repair stays owed. Once a direct read has confirmed
// bob's request for changes, the next complete read no longer reads #100 directly, as it still does
// for alice's approval.
//
// Fails where the complete read writes the list's older answer over the review: the review is gone,
// no direct read is made, and the repair ends. Fails where the pass reads a pull request with an
// unconfirmed request for changes neither from the list nor directly: no direct read is made, the
// review stays unconfirmed and the repair stays owed.
func TestACompleteReadPassesOverAReviewTheListPredates(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		reviewer string
		state    string
		refused  bool
		owed     []int
		again    int
	}{
		{"an approval read directly", "alice", "APPROVED", false, []int{}, 1},
		{"an approval whose direct read fails", "alice", "APPROVED", true, []int{100}, 0},
		{"a request for changes read directly", "bob", "CHANGES_REQUESTED", false, []int{}, 0},
		{"a request for changes whose direct read fails", "bob", "CHANGES_REQUESTED", true, []int{100}, 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r, fake, _ := windowRepairTestRig(t)
			ctx := t.Context()
			older := seedWindowRepairFreshnessPull(t, r, 100, false)
			older["mergeable"] = "MERGEABLE"
			if err := oweWindowRepair(ctx, r.pool, "acme/widgets", 100, windowRepairMarker); err != nil {
				t.Fatal(err)
			}
			if _, err := RecordWindowEnvelope(ctx, r.pool, []string{"acme/widgets"}, fmt.Sprintf(
				`{"kind":"review","action":"submitted","repo":"acme/widgets","number":"100","head_sha":"head-100","author":%q,"review_id":"1001","state":%q,"commit_id":"head-100","submitted_at":"2026-01-01T00:41:00Z"}`,
				row.reviewer, strings.ToLower(row.state))); err != nil {
				t.Fatal(err)
			}
			current := windowTestPull(100, "main")
			current["mergeable"] = "MERGEABLE"
			current["latestOpinionatedReviews"].(map[string]any)["nodes"] = []any{map[string]any{"databaseId": 1001, "state": row.state,
				"submittedAt": "2026-01-01T00:41:00Z", "author": map[string]any{"login": row.reviewer}, "commit": map[string]any{"oid": "head-100"}}}
			fake.mu.Lock()
			fake.pulls = append(fake.pulls, older)
			fake.direct[100], fake.directRefused = current, row.refused
			fake.mu.Unlock()
			directReads := func() int {
				fake.mu.Lock()
				defer fake.mu.Unlock()
				return fake.initialReads[100]
			}
			before := directReads()
			if err := r.Pass(ctx); row.refused != (err != nil) {
				t.Errorf("complete read with the direct read refused=%t returned %v", row.refused, err)
			}
			facts := fmt.Sprintf("head=head-100 draft=false stack=-@- reviews=[%s %s]", row.reviewer, row.state)
			if got := windowFactsLine(t, r, 100); got != facts {
				t.Errorf("after the complete read #100's facts are at %s, want %s", got, facts)
			}
			if direct := directReads() - before; direct != 1 {
				t.Errorf("the complete read read #100 directly %d times, want once", direct)
			}
			var confirmed bool
			if err := r.pool.QueryRow(ctx, `select coalesce(bool_and(write_access), false) from pull_request_reviews where repo = 'acme/widgets' and number = 100`).
				Scan(&confirmed); err != nil {
				t.Fatal(err)
			}
			if confirmed == row.refused {
				t.Errorf("after the complete read %s's review of #100 is confirmed by a writers-only read: %t, want %t", row.reviewer, confirmed, !row.refused)
			}
			if owed := windowRepairNumbers(t, r); !slices.Equal(owed, row.owed) {
				t.Errorf("after the complete read the repairs of %v are owed, want %v", owed, row.owed)
			}
			if row.refused {
				return
			}

			before = directReads()
			if err := r.Pass(ctx); err != nil {
				t.Fatalf("the next complete read: %v", err)
			}
			if direct := directReads() - before; direct != row.again {
				t.Errorf("the next complete read read #100 directly %d times, want %d", direct, row.again)
			}
			if got := windowFactsLine(t, r, 100); got != facts {
				t.Errorf("after the next complete read #100's facts are at %s, want %s", got, facts)
			}
		})
	}
}

// A complete read passes over a pull request with no approval whose repair is owed for more than
// its mergeable answer where the list's answer is older than the last event Dispatch applied to
// it (event_at): #100 is converted to a draft at 12:00, and the list still answers it as it was
// at 11:00, ready for review. The read keeps the event's draft flag and the repair. Once the list
// answers #100 as it was at 12:00, the next complete read stores that answer and ends the repair.
//
// Fails where the complete read writes the list's older answer over the event: #100's draft flag
// is the list's and its repair ends. Fails where a complete read passes over each unapproved pull
// request: #100's repair stays owed after the list catches up.
func TestACompleteReadPassesOverAListAnswerOlderThanAnEvent(t *testing.T) {
	t.Parallel()
	r, fake, _ := windowRepairTestRig(t)
	ctx := t.Context()
	pull := seedWindowRepairFreshnessPull(t, r, 100, false)
	if err := oweWindowRepair(ctx, r.pool, "acme/widgets", 100, windowRepairMarker); err != nil {
		t.Fatal(err)
	}
	if _, err := RecordWindowEnvelope(ctx, r.pool, []string{"acme/widgets"},
		`{"kind":"pr","action":"converted_to_draft","repo":"acme/widgets","number":"100","head_sha":"head-100","draft":"true","base_ref":"main","state":"open","stack_read":"true","updated_at":"2026-12-31T12:00:00Z"}`); err != nil {
		t.Fatal(err)
	}
	pull["mergeable"], pull["updatedAt"] = "MERGEABLE", "2026-12-31T11:00:00Z"
	fake.mu.Lock()
	fake.pulls = append(fake.pulls, pull)
	fake.mu.Unlock()
	if err := r.Pass(ctx); err != nil {
		t.Fatalf("complete read: %v", err)
	}
	if got := windowHeadAndDraft(t, ctx, r.pool, 100); got != "head=head-100 draft=true" {
		t.Errorf("after the complete read of an older answer #100's facts are at %s, want the event's head=head-100 draft=true", got)
	}
	if owed := windowRepairNumbers(t, r); !slices.Equal(owed, []int{100}) {
		t.Errorf("after the complete read of an older answer the repairs of %v are owed, want #100's", owed)
	}

	fake.mu.Lock()
	pull["isDraft"], pull["updatedAt"] = true, "2026-12-31T12:00:00Z"
	fake.mu.Unlock()
	if err := r.Pass(ctx); err != nil {
		t.Fatalf("complete read after the list caught up: %v", err)
	}
	if owed := windowRepairNumbers(t, r); len(owed) != 0 {
		t.Errorf("after the list caught up the complete read left the repairs of %v owed, want none", owed)
	}
}

// A definite mergeable answer alone does not end a repair owed for more than it: #100, with no
// approval, is owed its mergeable answer and then a marker, and the list answers it MERGEABLE
// while GitHub refuses its stack. The complete read stores the answer, marks the stack unread and
// keeps the repair.
//
// Fails where a complete read ends such a repair on its mergeable answer: #100's repair ends.
func TestACompleteReadKeepsTheRepairOfAStackItLeavesUnread(t *testing.T) {
	t.Parallel()
	r, fake, _ := windowRepairTestRig(t)
	ctx := t.Context()
	pull := seedWindowRepairFreshnessPull(t, r, 100, false)
	pull["mergeable"] = "MERGEABLE"
	if err := oweWindowRepair(ctx, r.pool, "acme/widgets", 100, windowRepairMarker); err != nil {
		t.Fatal(err)
	}
	fake.mu.Lock()
	fake.pulls, fake.stackRefused = append([]map[string]any{pull}, fake.pulls...), true
	fake.mu.Unlock()
	if err := r.Pass(ctx); err != nil {
		t.Fatalf("complete read with #100's stack refused: %v", err)
	}
	var stackUnread bool
	if err := r.pool.QueryRow(ctx, `select $1 = any(unread) from pull_request_window_facts where repo = 'acme/widgets' and number = 100`,
		mergewindow.UnreadStack).Scan(&stackUnread); err != nil || !stackUnread || windowMergeableOf(t, r, 100) != "head-100" {
		t.Fatalf("control: after the complete read #100's stack unread = %t (%v) and its mergeable answer is at %s, want the stack unread and the answer at head-100",
			stackUnread, err, windowMergeableOf(t, r, 100))
	}
	if owed := windowRepairNumbers(t, r); !slices.Equal(owed, []int{100}) {
		t.Errorf("the complete read left the repairs of %v owed, want #100's: its stack is unread", owed)
	}
}

func windowFactsLine(t *testing.T, r *WindowReconcile, number int) string {
	t.Helper()
	var line string
	if err := r.pool.QueryRow(t.Context(), `
		select 'head=' || f.head_sha || ' draft=' || coalesce(f.draft::text, 'unread')
			|| ' stack=' || coalesce(f.stack_number::text, '-') || '@' || coalesce(f.stack_base_ref, '-')
			|| ' reviews=[' || coalesce((select string_agg(v.reviewer || ' ' || v.state, ' ' order by v.reviewer)
				from pull_request_reviews v where v.repo = f.repo and v.number = f.number), '') || ']'
		from pull_request_window_facts f where f.repo = 'acme/widgets' and f.number = $1`, number).Scan(&line); err != nil {
		t.Fatalf("read the window facts of #%d: %v", number, err)
	}
	return line
}

// A partial read that leaves read_at for what a complete read makes up brings the slow
// reconcile's complete read forward to the next pass (repair_passes at windowColdReadPeriods-1,
// windowColdStartOwed), and that read renews read_at with its start: more pull requests owed than
// one pass reads (windowRepairReads), with or without a repair read that fails, or the delivery
// durable behind at the repository's turn. A repository whose reads work then keeps a read_at no
// older than about two periods and does not give way as a whole (mergewindow.GitHubReadBound),
// also where GitHub leaves every mergeable answer unknown, so that the complete read ends no
// repair. The pass after a complete read that ended them is partial again and moves read_at. Each
// partial read's line lists why it left read_at (uncounted). Controls: a repair read that fails,
// alone, leaves read_at at each of three passes and brings no complete read forward, so a
// repository whose GitHub reads fail still gives way; and a durable behind at the pass's start that
// has caught up before the pass asks it leaves nothing uncounted.
//
// Fails where only the slow reconcile and a gap bring a complete read: the second pass, with more
// than one bound still owed or the durable still behind, reads no list and leaves read_at. Fails
// for more owed and a failed read where the failure hides the bound: the same.
func TestAnUncountedPartialReadOwesTheNextPassACompleteRead(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name      string
		prepare   func(t *testing.T, r *WindowReconcile, fake *windowTestGitHub, feed *windowTestFeed)
		lists     []int
		moves     []bool
		uncounted [][]string
	}{
		{"more owed than one pass reads", func(t *testing.T, r *WindowReconcile, fake *windowTestGitHub, _ *windowTestFeed) {
			oweWindowRepairsPastTheBound(t, r, fake, windowRepairMarker)
		}, []int{0, 1, 0}, []bool{false, true, true}, [][]string{{"repairs_past_bound"}, {}}},
		{"more owed than one pass reads, none of them answered", func(t *testing.T, r *WindowReconcile, fake *windowTestGitHub, _ *windowTestFeed) {
			oweWindowRepairsPastTheBound(t, r, fake, windowRepairMergeable)
		}, []int{0, 1, 0, 1}, []bool{false, true, false, true}, [][]string{{"repairs_past_bound"}, {"repairs_past_bound"}}},
		{"more owed than one pass reads, and a repair read failed", func(t *testing.T, r *WindowReconcile, fake *windowTestGitHub, _ *windowTestFeed) {
			oweWindowRepairsPastTheBound(t, r, fake, windowRepairMarker)
			fake.mu.Lock()
			fake.refuseDirectReads = 1
			fake.mu.Unlock()
		}, []int{0, 1, 0}, []bool{false, true, true}, [][]string{{"repairs_past_bound", "repair_read_failed"}, {}}},
		{"the delivery durable behind at the repository's turn", func(_ *testing.T, _ *WindowReconcile, _ *windowTestGitHub, feed *windowTestFeed) {
			feed.consumer.AckFloor, feed.consumer.Pending = feed.stream.LastSeq-1, 1
		}, []int{0, 1, 0}, []bool{false, true, true}, [][]string{{"events_behind"}, {}}},
		{"control: the durable catches up before the pass asks it", func(t *testing.T, r *WindowReconcile, fake *windowTestGitHub, feed *windowTestFeed) {
			oweListedWindowRepairs(t, r, fake, windowRepairMarker, 100)
			healthy := feed.consumer
			feed.consumer.AckFloor, feed.consumer.Pending = feed.stream.LastSeq-1, 1
			fake.mu.Lock()
			fake.beforeDirect = func() { feed.consumer = healthy }
			fake.mu.Unlock()
		}, []int{0, 0, 0}, []bool{true, true, true}, [][]string{{}, {}, {}}},
		{"control: a repair read failed, alone", func(t *testing.T, r *WindowReconcile, fake *windowTestGitHub, _ *windowTestFeed) {
			oweListedWindowRepairs(t, r, fake, windowRepairMarker, 100)
			fake.mu.Lock()
			fake.directRefused = true
			fake.mu.Unlock()
		}, []int{0, 0, 0}, []bool{false, false, false}, [][]string{{"repair_read_failed"}, {"repair_read_failed"}, {"repair_read_failed"}}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
			ctx := t.Context()
			feed := caughtUpFeed()
			r.WithEventFeed(feed)
			if err := r.Repair(ctx); err != nil {
				t.Fatalf("the cold start: %v", err)
			}
			prior, _ := windowReadAt(t, ctx, r.pool)
			healthy := feed.consumer
			row.prepare(t, r, fake, feed)
			var logs logtest.Buffer
			r.logger = slog.New(slog.NewJSONHandler(&logs, nil))
			for pass := range row.lists {
				before := windowGitHubReadsOf(fake).lists
				if err := r.Repair(ctx); err != nil {
					t.Fatalf("repair pass %d: %v", pass+1, err)
				}
				if pass == 1 {
					feed.consumer = healthy
				}
				lists := windowGitHubReadsOf(fake).lists - before
				readAt, complete := windowReadAt(t, ctx, r.pool)
				moved := readAt.After(prior)
				if lists != row.lists[pass] || moved != row.moves[pass] || lists > 0 && !readAt.Equal(complete) {
					t.Errorf("pass %d made %d list reads and moved read_at %t (read_at %s, complete read %s); want %d list reads and moved %t, a complete read to its own start",
						pass+1, lists, moved, readAt, complete, row.lists[pass], row.moves[pass])
				}
				prior = readAt
			}
			if left := windowUncounted(t, &logs); !slices.EqualFunc(left, row.uncounted, slices.Equal[[]string]) {
				t.Errorf("the partial reads logged uncounted %q, want %q", left, row.uncounted)
			}
		})
	}
}

// Three repair passes five minutes apart retry the unread CODEOWNERS file without bringing
// forward a complete read. On the second pass the durable is also behind. The observation
// becomes fifteen minutes old while the file is refused. A later partial pass reads the file
// and renews the observation.
func TestAnUnreadCodeOwnersFileBringsNoCompleteReadForward(t *testing.T) {
	t.Parallel()
	g := &codeOwnersGitHub{rules: []any{codeOwnersRule(map[string]any{"required_approving_review_count": 1, "require_code_owner_review": true})},
		codeOwners: map[string]string{".github/CODEOWNERS": "skills/ @sjawhar\n"}, codeOwnersRefused: true}
	r := newCodeOwnersReconcile(t, g)
	ctx := t.Context()
	feed := caughtUpFeed()
	r.WithEventFeed(feed)
	if err := r.Repair(ctx); err != nil {
		t.Fatalf("the cold start: %v", err)
	}
	cold, complete := windowReadAt(t, ctx, r.pool)
	var logs logtest.Buffer
	r.logger = slog.New(slog.NewJSONHandler(&logs, nil))
	for pass := range 3 {
		// The reconciler compares persisted timestamps with the database clock.
		if _, err := r.pool.Exec(ctx, `
			update merge_window_repositories
			set read_at = read_at - interval '5 minutes', complete_read_at = complete_read_at - interval '5 minutes'
			where repo = 'acme/widgets'`); err != nil {
			t.Fatal(err)
		}
		cold = cold.Add(-5 * time.Minute)
		complete = complete.Add(-5 * time.Minute)
		feed.consumer = caughtUpFeed().consumer
		if pass == 1 {
			feed.consumer.AckFloor, feed.consumer.Pending = feed.stream.LastSeq-1, 1
		}
		if err := r.Repair(ctx); err != nil {
			t.Fatalf("repair pass %d with the file refused: %v", pass+1, err)
		}
		if readAt, completeAt := windowReadAt(t, ctx, r.pool); !readAt.Equal(cold) || !completeAt.Equal(complete) {
			t.Errorf("pass %d with the file refused left read_at %s and complete_read_at %s, want the unchanged observations aged to %s and %s", pass+1, readAt, completeAt, cold, complete)
		}
	}
	g.mu.Lock()
	g.codeOwnersRefused = false
	g.mu.Unlock()
	if err := r.Repair(ctx); err != nil {
		t.Fatalf("the pass that reads the file: %v", err)
	}
	if readAt, completeAt := windowReadAt(t, ctx, r.pool); !readAt.After(cold) || !completeAt.Equal(complete) {
		t.Errorf("the pass that read the file left read_at %s and complete_read_at %s, want read_at past %s and the complete read left at %s", readAt, completeAt, cold, complete)
	}
	if left, want := windowUncounted(t, &logs), [][]string{{"codeowners_unread"}, {"codeowners_unread", "events_behind"}, {"codeowners_unread"}, {}}; !slices.EqualFunc(left, want, slices.Equal[[]string]) {
		t.Errorf("the partial reads logged uncounted %q, want %q", left, want)
	}
}

func TestACompleteScanWithUnreadCodeOwnersKeepsObservation(t *testing.T) {
	t.Parallel()
	g := &codeOwnersGitHub{rules: []any{codeOwnersRule(map[string]any{"required_approving_review_count": 1, "require_code_owner_review": true})},
		codeOwners: map[string]string{".github/CODEOWNERS": "skills/ @sjawhar\n"}}
	r := newCodeOwnersReconcile(t, g)
	ctx := t.Context()
	r.WithEventFeed(caughtUpFeed())
	if err := r.Repair(ctx); err != nil {
		t.Fatalf("read the repository with the file available: %v", err)
	}
	read, complete := windowReadAt(t, ctx, r.pool)
	g.mu.Lock()
	g.codeOwnersRefused = true
	before := g.codeOwnersReads
	g.mu.Unlock()
	if err := r.Pass(ctx); err != nil {
		t.Fatalf("explicit complete scan with the file refused: %v", err)
	}
	afterRead, afterComplete := windowReadAt(t, ctx, r.pool)
	if !afterRead.Equal(read) || !afterComplete.After(complete) {
		t.Errorf("complete scan left read_at %s and complete_read_at %s, want read_at still %s and complete_read_at after %s",
			afterRead, afterComplete, read, complete)
	}
	if err := r.Repair(ctx); err != nil {
		t.Fatalf("the next repair with the file still refused: %v", err)
	}
	if gotRead, gotComplete := windowReadAt(t, ctx, r.pool); !gotRead.Equal(read) || !gotComplete.Equal(afterComplete) {
		t.Errorf("partial retry left read_at %s and complete_read_at %s, want %s and %s",
			gotRead, gotComplete, read, afterComplete)
	}
	g.mu.Lock()
	reads := g.codeOwnersReads - before
	g.mu.Unlock()
	if reads != 2 {
		t.Errorf("the complete scan and partial retry made %d CODEOWNERS reads, want one each", reads)
	}
}

// A complete read that does not get the CODEOWNERS file of its base leaves read_at, as a partial
// read does, so a repository whose file GitHub refuses gives way once read_at is older than
// mergewindow.GitHubReadBound and stays given way until GitHub gives the file. A complete read that
// renewed read_at without the file turned every head waiting for its code owners from that success
// back to Not judged, and the next partial reads gave way again: a head whose code owners stayed
// unread flipped between a failure and a success. The file is owed from then on, so the repair
// passes after it ask for the file again and leave read_at too: those that still read whole after
// the base move, and the first after them that reads only what is owed. A refused read at a base
// whose file is already stored leaves read_at too, as
// TestACompleteScanWithUnreadCodeOwnersKeepsObservation checks.
//
// Fails where a complete read renews read_at without the file of its base, or where a repair pass
// that does not read whole owes no file and renews read_at.
func TestACompleteReadWithoutTheCodeOwnersFileOfItsBaseLeavesReadAt(t *testing.T) {
	t.Parallel()
	g := &codeOwnersGitHub{rules: []any{codeOwnersRule(map[string]any{"required_approving_review_count": 1, "require_code_owner_review": true})},
		codeOwners: map[string]string{".github/CODEOWNERS": "skills/ @sjawhar\n"}}
	r := newCodeOwnersReconcile(t, g)
	ctx := t.Context()
	feed := caughtUpFeed()
	r.WithEventFeed(feed)
	pass := func(name string, whole, refused bool, base string) (time.Time, time.Time) {
		t.Helper()
		g.mu.Lock()
		g.codeOwnersRefused, g.base = refused, base
		g.mu.Unlock()
		run := r.Repair
		if whole {
			run = r.Pass
		}
		feed.consumer = caughtUpFeed().consumer
		if err := run(ctx); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		return windowReadAt(t, ctx, r.pool)
	}
	read, _ := pass("the complete read that gets the file", true, false, "base")
	readAt, completeAt := pass("the complete read refused at a new base", true, true, "base-2")
	if !readAt.Equal(read) || !completeAt.After(read) {
		t.Errorf("the complete read refused the file of a new base left read_at %s and complete_read_at %s, want read_at kept at %s and the complete read recorded", readAt, completeAt, read)
	}
	quiet := false
	for i := 1; i <= windowUnknownReads+2 && !quiet; i++ {
		g.mu.Lock()
		asked := g.codeOwnersReads
		g.mu.Unlock()
		readAt, complete := pass(fmt.Sprintf("repair pass %d after it, refused too", i), false, true, "base-2")
		g.mu.Lock()
		asked = g.codeOwnersReads - asked
		g.mu.Unlock()
		quiet = !complete.After(completeAt)
		if !readAt.Equal(read) || asked != 1 {
			t.Errorf("repair pass %d after the refused complete read (whole %t) left read_at %s and asked for the file %d times; want read_at kept at %s and the file asked for once",
				i, !quiet, readAt, asked, read)
		}
		completeAt = complete
	}
	if !quiet {
		t.Errorf("every repair pass after the refused complete read read whole; want one that reads only what is owed")
	}
	if readAt, _ := pass("the complete read that gets the new base's file", true, false, "base-2"); !readAt.After(read) {
		t.Errorf("control: the complete read that got the file left read_at %s, want it past %s", readAt, read)
	}
}

// The first complete read of a repository that does not get its CODEOWNERS file records read_at at
// the time the evaluator began to watch the repository, where it did, as it records no read: the
// evaluator gives way for a repository with no read once that time is older than
// mergewindow.GitHubReadBound, and a first read that cannot judge code owners does not end that.
//
// Fails where the first read records its own start as read_at: the window that already gave way
// waits for the code owners again.
func TestAFirstReadWithoutTheCodeOwnersFileKeepsTheWatchedTime(t *testing.T) {
	t.Parallel()
	g := &codeOwnersGitHub{rules: []any{codeOwnersRule(map[string]any{"required_approving_review_count": 1, "require_code_owner_review": true})},
		codeOwners: map[string]string{".github/CODEOWNERS": "skills/ @sjawhar\n"}, codeOwnersRefused: true}
	r := newCodeOwnersReconcile(t, g)
	ctx := t.Context()
	r.WithEventFeed(caughtUpFeed())
	var watched time.Time
	if err := r.pool.QueryRow(ctx, `insert into merge_window_passes (repo, watched_at) values ('acme/widgets', clock_timestamp() - interval '20 minutes')
		returning watched_at`).Scan(&watched); err != nil {
		t.Fatal(err)
	}
	if err := r.Pass(ctx); err != nil {
		t.Fatalf("the first complete read: %v", err)
	}
	if readAt, _ := windowReadAt(t, ctx, r.pool); !readAt.Equal(watched) {
		t.Errorf("the first complete read, refused the file, recorded read_at %s, want the watched time %s", readAt, watched)
	}
}

// A repair pass that first finds the rules asking for code owners owes the CODEOWNERS file, though
// no read before it was refused the file: a complete read that a spent rate limit ends records
// nothing, so a repair pass at the same tip can be the first to record the rule. While the file
// stays unread the pass leaves read_at, so the window gives way after mergewindow.GitHubReadBound.
//
// Fails where the repair pass records the rule with the file not owed: it asks for no file and
// renews read_at.
func TestARepairThatFirstFindsTheCodeOwnersRuleOwesTheFile(t *testing.T) {
	t.Parallel()
	g := &codeOwnersGitHub{rules: []any{codeOwnersRule(map[string]any{"required_approving_review_count": 1})},
		codeOwners: map[string]string{".github/CODEOWNERS": "skills/ @sjawhar\n"}}
	r := newCodeOwnersReconcile(t, g)
	ctx := t.Context()
	feed := caughtUpFeed()
	r.WithEventFeed(feed)
	if err := r.Pass(ctx); err != nil {
		t.Fatalf("the complete read before the rule: %v", err)
	}
	read, _ := windowReadAt(t, ctx, r.pool)
	repair := func(name string, refused bool) (time.Time, int) {
		t.Helper()
		g.mu.Lock()
		g.rules = []any{codeOwnersRule(map[string]any{"required_approving_review_count": 1, "require_code_owner_review": true})}
		g.codeOwnersRefused = refused
		asked := g.codeOwnersReads
		g.mu.Unlock()
		feed.consumer = caughtUpFeed().consumer
		if err := r.Repair(ctx); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		readAt, _ := windowReadAt(t, ctx, r.pool)
		g.mu.Lock()
		defer g.mu.Unlock()
		return readAt, g.codeOwnersReads - asked
	}
	if readAt, asked := repair("the repair pass that first finds the rule, refused the file", true); !readAt.Equal(read) || asked != 1 {
		t.Errorf("the repair pass that first found the code-owner rule, refused the file, left read_at %s and asked for the file %d times; want read_at kept at %s and the file asked for once", readAt, asked, read)
	}
	if readAt, asked := repair("the repair pass that gets the file", false); !readAt.After(read) || asked != 1 {
		t.Errorf("control: the repair pass that got the owed file left read_at %s and asked for it %d times; want read_at past %s and the file asked for once", readAt, asked, read)
	}
}

// A push that Dispatch applies to the default branch while a pass reads the repository leaves the
// pass's read of the CODEOWNERS file counted where the push says it does not touch the file: the
// file at the tip GitHub answered is then the file at the tip the push stored, so the pass stores it
// for the tip GitHub answered and renews read_at. A raced pass whose read GitHub refuses keeps that
// file and leaves read_at.
// A push that may change the file, one that touches it or one that does not say, makes a
// pass that read the file leave read_at, and the next pass asks again. A push to the default branch
// makes the next pass a complete read, the long one, so where commits land as often as passes run,
// passes that counted no read with any push in them would leave read_at behind
// mergewindow.GitHubReadBound, and the whole repository would give way.
//
// Fails where every push applied during a pass makes its read not count: the passes raced by
// ordinary pushes leave read_at. Fails too where no push does: a pass that read the file while a
// push that may change it landed renews read_at. Fails too where a raced pass whose read GitHub
// refused replaces the stored file with an unread one.
func TestAPushDuringAPassLeavesReadAtOnlyWhereItMayChangeTheCodeOwnersFile(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, owed    string
		raced, renews bool
	}{
		{name: "control: an ordinary push between the passes", owed: `,"code_owners_owed":"false"`, renews: true},
		{name: "an ordinary push during each pass", owed: `,"code_owners_owed":"false"`, raced: true, renews: true},
		{name: "a push that touches CODEOWNERS during each pass", owed: `,"code_owners_owed":"true"`, raced: true},
		{name: "a push that does not say whether it touches CODEOWNERS during each pass", raced: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			g := &codeOwnersGitHub{rules: []any{codeOwnersRule(map[string]any{"required_approving_review_count": 1, "require_code_owner_review": true})},
				codeOwners: map[string]string{".github/CODEOWNERS": "skills/ @sjawhar\n"}}
			r := newCodeOwnersReconcile(t, g)
			ctx := t.Context()
			feed := caughtUpFeed()
			r.WithEventFeed(feed)
			push := func(before, after string) {
				wrote, err := RecordWindowEnvelope(ctx, r.pool, []string{"acme/widgets"}, fmt.Sprintf(
					`{"kind":"push","repo":"acme/widgets","ref":"refs/heads/main","before":%q,"after":%q,"forced":"false"%s}`, before, after, row.owed))
				if err != nil || !wrote {
					t.Errorf("record the push of main from %s to %s: wrote %t, %v", before, after, wrote, err)
				}
			}
			if err := r.Pass(ctx); err != nil {
				t.Fatalf("the first complete read: %v", err)
			}
			last, _ := windowReadAt(t, ctx, r.pool)
			tip, readPasses, storedTag := "base", 0, ""
			for i := 2; i <= 7; i++ {
				from, next := tip, fmt.Sprintf("base-%d", i)
				if !row.raced {
					push(from, next)
				}
				var once sync.Once
				answered := next
				if row.raced {
					answered = from
				}
				g.mu.Lock()
				g.base, g.slowQuery = next, nil
				if row.raced {
					g.base = from
					g.slowQuery = func(_, query string) {
						if strings.Contains(query, "mergeQueue") {
							once.Do(func() { push(from, next) })
						}
					}
				}
				reads := g.codeOwnersReads
				g.mu.Unlock()
				feed.consumer = caughtUpFeed().consumer
				if err := r.Repair(ctx); err != nil {
					t.Fatalf("the pass with main pushed to %s: %v", next, err)
				}
				tip = next
				var stored string
				if err := r.pool.QueryRow(ctx, `select base_sha from merge_window_repositories where repo = 'acme/widgets'`).Scan(&stored); err != nil {
					t.Fatal(err)
				}
				if stored != next {
					t.Fatalf("the pass with main pushed to %s left the stored tip %s; want the push applied", next, stored)
				}
				g.mu.Lock()
				read := g.codeOwnersReads > reads
				g.mu.Unlock()
				if read {
					readPasses++
					var storedFor string
					if err := r.pool.QueryRow(ctx, `select base_sha from merge_window_code_owners where repo = 'acme/widgets'`).Scan(&storedFor); err != nil {
						t.Fatal(err)
					}
					if row.renews && storedFor != answered {
						t.Errorf("the pass with main pushed to %s stored the CODEOWNERS file for %s; want it for %s, the tip GitHub answered", next, storedFor, answered)
					}
					storedTag = storedFor
				}
				switch readAt, _ := windowReadAt(t, ctx, r.pool); {
				case row.renews && !readAt.After(last):
					t.Errorf("the pass with main pushed to %s left read_at at %s, though GitHub answered every read; want it renewed", next, readAt)
				case !row.renews && read && readAt.After(last):
					t.Errorf("the pass that read the CODEOWNERS file while a push that may change it moved main to %s renewed read_at to %s; want it left at %s", next, readAt, last)
				default:
					last = readAt
				}
				time.Sleep(time.Millisecond)
			}
			if readPasses == 0 {
				t.Errorf("no pass read the CODEOWNERS file; want the passes after the pushes to read it")
			}
			if row.raced && row.renews {
				var once sync.Once
				from := tip
				g.mu.Lock()
				g.base, g.codeOwnersRefused = from, true
				g.slowQuery = func(_, query string) {
					if strings.Contains(query, "mergeQueue") {
						once.Do(func() { push(from, "base-8") })
					}
				}
				g.mu.Unlock()
				feed.consumer = caughtUpFeed().consumer
				if err := r.Repair(ctx); err != nil {
					t.Fatalf("the pass whose read GitHub refused: %v", err)
				}
				var storedFor, content, unread string
				if err := r.pool.QueryRow(ctx, `select base_sha, content, unread from merge_window_code_owners where repo = 'acme/widgets'`).Scan(&storedFor, &content, &unread); err != nil {
					t.Fatal(err)
				}
				readAt, _ := windowReadAt(t, ctx, r.pool)
				if storedFor != storedTag || content != "skills/ @sjawhar\n" || unread != "" || readAt.After(last) {
					t.Errorf("after the raced pass whose read GitHub refused, the stored file is %q for %s, unread %q, and read_at %s (was %s); want the file of %s kept and read_at left",
						content, storedFor, unread, readAt, last, storedTag)
				}
				tip = "base-8"
			}
			g.mu.Lock()
			g.codeOwnersRefused = false
			g.slowQuery, g.base = nil, tip
			g.mu.Unlock()
			feed.consumer = caughtUpFeed().consumer
			if err := r.Repair(ctx); err != nil {
				t.Fatalf("the last pass, with no push during it: %v", err)
			}
			if readAt, _ := windowReadAt(t, ctx, r.pool); !readAt.After(last) {
				t.Errorf("control: the last pass, with no push during it, left read_at at %s; want it past %s", readAt, last)
			}
		})
	}
}

// The window does not follow the CODEOWNERS file while the rules ask for no code owner: a complete
// read then counts with no file read and ends the file's owed read. So a pass that finds the
// code-owner rule again and stores no file keeps the file a pass stored while the rule was on
// before only where it is the file of the tip the repository keeps. Where a push that may change
// the file moves the branch on during that pass, the pass stores no file, and each pull request
// that needs a code owner is Not judged until a pass reads the file. Where that push returns the
// branch to the tip of the stored file, the file stays.
//
// Fails where the file of the earlier period stays beside another tip: it judges those pull
// requests by a file that the commits since may have changed. Fails too where the pass drops the
// file of the tip it keeps.
func TestAPassThatFindsTheCodeOwnerRuleAgainKeepsNoFileOfAnotherTip(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, raced string // raced is the tip a push moves main to during the pass that finds the rule again
		kept        bool
	}{
		{name: "a push moves main on to a new tip", raced: "base-3"},
		{name: "a push returns main to the tip of the stored file", raced: "base", kept: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			on := codeOwnersRule(map[string]any{"required_approving_review_count": 1, "require_code_owner_review": true})
			g := &codeOwnersGitHub{rules: []any{on}, codeOwners: map[string]string{".github/CODEOWNERS": "skills/ @sjawhar\n"}}
			r := newCodeOwnersReconcile(t, g)
			ctx := t.Context()
			feed := caughtUpFeed()
			r.WithEventFeed(feed)
			push := func(before, after string) {
				wrote, err := RecordWindowEnvelope(ctx, r.pool, []string{"acme/widgets"}, fmt.Sprintf(
					`{"kind":"push","repo":"acme/widgets","ref":"refs/heads/main","before":%q,"after":%q,"forced":"false","code_owners_owed":"true"}`, before, after))
				if err != nil || !wrote {
					t.Errorf("record the push of main from %s to %s: wrote %t, %v", before, after, wrote, err)
				}
			}
			repair := func(name string) {
				t.Helper()
				feed.consumer = caughtUpFeed().consumer
				if err := r.Repair(ctx); err != nil {
					t.Fatalf("%s: %v", name, err)
				}
			}
			if err := r.Pass(ctx); err != nil {
				t.Fatalf("the complete read while the rule asks for code owners: %v", err)
			}
			push("base", "base-2")
			g.mu.Lock()
			g.rules = []any{codeOwnersRule(map[string]any{"required_approving_review_count": 1})}
			g.base, g.codeOwners = "base-2", map[string]string{".github/CODEOWNERS": "README.md @sjawhar\n"}
			g.mu.Unlock()
			repair("the pass that finds no code-owner rule")
			var stored string
			if err := r.pool.QueryRow(ctx, `select base_sha from merge_window_code_owners where repo = 'acme/widgets'`).Scan(&stored); err != nil || stored != "base" {
				t.Fatalf("before the rule is found again, the stored CODEOWNERS file is of %q (%v); want the file of base, stored while the rule was on", stored, err)
			}
			var once sync.Once
			g.mu.Lock()
			g.rules = []any{on}
			g.slowQuery = func(_, query string) {
				if strings.Contains(query, "mergeQueue") {
					once.Do(func() { push("base-2", row.raced) })
				}
			}
			g.mu.Unlock()
			repair("the pass that finds the rule again, raced by a push that may change the file")
			read, err := ReadWindow(ctx, r.pool, "acme/widgets")
			if err != nil {
				t.Fatal(err)
			}
			switch owners := read.CodeOwners; {
			case row.kept && (owners == nil || owners.Content != "skills/ @sjawhar\n" || owners.Unread != ""):
				t.Errorf("after the push returned main to base during the pass, the window holds the file %+v; want the file of base kept", owners)
			case !row.kept && owners != nil:
				t.Errorf("after the pass that found the code-owner rule again stored no file, the window holds the file %+v; want none, so code owners are Not judged", *owners)
			}
			if row.kept {
				return
			}
			g.mu.Lock()
			g.slowQuery, g.base = nil, row.raced
			g.mu.Unlock()
			repair("the next pass")
			var base, content, unread string
			if err := r.pool.QueryRow(ctx, `select base_sha, content, unread from merge_window_code_owners where repo = 'acme/widgets'`).Scan(&base, &content, &unread); err != nil {
				t.Fatalf("control: the next pass stored no CODEOWNERS file: %v", err)
			}
			if base != row.raced || content != "README.md @sjawhar\n" || unread != "" {
				t.Errorf("control: the next pass stored the file %q at %s, unread %q; want README.md @sjawhar at %s", content, base, unread, row.raced)
			}
		})
	}
}

// A pass that cannot read the stream leaves read_at, since it cannot tell which events are
// applied, and has the next pass read the repository whole. A complete read brought forward that
// fails leaves read_at and stays owed: the pass after it reads whole too, renews read_at and ends
// the repairs owed.
//
// Fails where only the slow reconcile and a gap bring a complete read: neither pass after the
// unread stream reads the list.
func TestACompleteReadBroughtForwardStaysOwedUntilOneSucceeds(t *testing.T) {
	t.Parallel()
	r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
	ctx := t.Context()
	feed := caughtUpFeed()
	r.WithEventFeed(feed)
	if err := r.Repair(ctx); err != nil {
		t.Fatalf("the cold start: %v", err)
	}
	cold, _ := windowReadAt(t, ctx, r.pool)
	var logs logtest.Buffer
	r.logger = slog.New(slog.NewJSONHandler(&logs, nil))
	feed.err = errors.New("no stream")
	if err := r.Repair(ctx); err == nil {
		t.Fatal("control: a pass that cannot read the stream returned no error")
	}
	feed.err = nil
	if left, want := windowUncounted(t, &logs), [][]string{{"events_behind"}}; !slices.EqualFunc(left, want, slices.Equal[[]string]) {
		t.Errorf("the pass without the stream logged uncounted %q, want %q", left, want)
	}

	oweListedWindowRepairs(t, r, fake, windowRepairMarker, 100)
	fake.mu.Lock()
	fake.failListOf = "acme/widgets"
	fake.mu.Unlock()
	if err := r.Repair(ctx); err == nil {
		t.Error("the pass after the unread stream returned no error with the list refused, so it did not read the repository whole")
	}
	if readAt, _ := windowReadAt(t, ctx, r.pool); !readAt.Equal(cold) {
		t.Errorf("read_at after a pass without the stream and a failed complete read = %s, want the cold start's %s", readAt, cold)
	}

	fake.mu.Lock()
	fake.failListOf = ""
	fake.mu.Unlock()
	if err := r.Repair(ctx); err != nil {
		t.Fatalf("the pass once GitHub answers the list: %v", err)
	}
	if readAt, complete := windowReadAt(t, ctx, r.pool); !readAt.After(cold) || !readAt.Equal(complete) {
		t.Errorf("the pass once GitHub answers the list left read_at %s and complete_read_at %s, want a complete read past %s", readAt, complete, cold)
	}
	if owed := windowOwed(t, ctx, r.pool); len(owed) != 0 {
		t.Errorf("after the complete read the repairs of %v are still owed, want none", owed)
	}
}

// A complete read after a push moved the base that leaves a pull request outside draft with no mergeable
// answer, GitHub still computing the merges, owes another complete read: the merge bot takes a
// pull request only where GitHub reads it mergeable at its head, and an UNKNOWN keeps no answer.
// The next pass reads the repository whole again, and goes on while the answers are missing, at
// most windowUnknownReads passes in a row at that base; once GitHub answers, no pass reads it whole
// again. A read at no base move owes none: a pull request GitHub leaves unanswered then is one more
// reads cannot help. The run counts for its base, so a second base move, its pull request still
// unanswered after the first run used its reads, gets a run of its own.
//
// Fails where an unknown answer owes nothing: the pass after the first reads no list. Fails where
// the run does not count for its base: the second base move gets no retries.
func TestAnUnknownMergeableAnswerOwesAnotherCompleteRead(t *testing.T) {
	t.Parallel()
	r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
	ctx := t.Context()
	r.WithEventFeed(caughtUpFeed())
	fake.mu.Lock()
	fake.pulls = []map[string]any{windowTestPull(7, "main")}
	fake.direct[7] = windowTestPull(7, "main")
	fake.pulls[0]["mergeable"] = "UNKNOWN"
	fake.mu.Unlock()
	if err := r.Repair(ctx); err != nil {
		t.Fatalf("the cold start: %v", err)
	}
	run := func(move string, moveBase func()) {
		t.Helper()
		moveBase()
		before := windowGitHubReadsOf(fake).lists
		if err := r.Repair(ctx); err != nil {
			t.Fatalf("%s: the read after the base move: %v", move, err)
		}
		lists := windowGitHubReadsOf(fake).lists
		if lists != before+1 {
			t.Fatalf("%s: the pass after the base move read the list %d times, want once", move, lists-before)
		}
		for pass := 1; pass <= windowUnknownReads; pass++ {
			if err := r.Repair(ctx); err != nil {
				t.Fatalf("%s: the pass after %d unknown answers: %v", move, pass, err)
			}
			if got, want := windowGitHubReadsOf(fake).lists, lists+pass; got != want {
				t.Fatalf("%s: after %d passes the window read the list %d times, want %d: each unknown answer owes another complete read", move, pass, got, want)
			}
		}
		if err := r.Repair(ctx); err != nil {
			t.Fatalf("%s: the pass past the bound: %v", move, err)
		}
		if got, want := windowGitHubReadsOf(fake).lists, lists+windowUnknownReads; got != want {
			t.Errorf("%s: past %d unknown reads in a row the window read the list %d times, want %d: the reads are bounded", move, windowUnknownReads, got, want)
		}
	}
	run("the first base move, a push event's", func() {
		if _, err := r.pool.Exec(ctx, `update merge_window_repositories set base_moved_at = clock_timestamp() where repo = 'acme/widgets'`); err != nil {
			t.Fatal(err)
		}
	})
	run("the second base move, found by the queue read", func() {
		fake.mu.Lock()
		fake.base = "base-2"
		fake.mu.Unlock()
	})

	fake.mu.Lock()
	fake.pulls[0]["mergeable"] = "MERGEABLE"
	fake.mu.Unlock()
	if _, err := r.pool.Exec(ctx, `update merge_window_repositories set mergeable_unknown_reads = 1 where repo = 'acme/widgets'`); err != nil {
		t.Fatal(err)
	}
	if err := r.Repair(ctx); err != nil {
		t.Fatalf("the pass that answers: %v", err)
	}
	answered := windowGitHubReadsOf(fake).lists
	if err := r.Repair(ctx); err != nil {
		t.Fatalf("the pass after the answer: %v", err)
	}
	if got := windowGitHubReadsOf(fake).lists; got != answered {
		t.Errorf("after GitHub answered MERGEABLE the next pass read the list %d more times, want none", got-answered)
	}
}

// Each way events of the window's stream can be lost before the window applies them records a gap,
// and a gap owes each repository a cold start, a complete read, at the next repair pass, once: the
// stream created again (its identity, bus.StreamIDMetadataKey, changed); the delivery durable
// created again at the stream's next message with no start of its own while the window holds
// events it applied (Intake.recordTipCreateGap); the durable not caught up for the stream's MaxAge
// less windowGapAgeMargin; and an envelope of the repository that does not decode. A loss no gap
// records is bounded by the slow reconcile: a repository whose last complete read began more than
// an hour ago, by the database's clock, owes one too (windowColdReadAge). The pass after the cold
// start, the loss over, makes no complete read. Negative control: the same passes with nothing lost
// read no list.
func TestEachLossOfTheWindowsEventsOwesAColdStart(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		gaps int
		lose func(t *testing.T, r *WindowReconcile, feed *windowTestFeed)
	}{
		{"nothing lost", 0, func(*testing.T, *WindowReconcile, *windowTestFeed) {}},
		{"the stream created again", 1, func(_ *testing.T, _ *WindowReconcile, feed *windowTestFeed) {
			feed.stream.ID = "stream-2"
		}},
		{"the durable created at the stream's next message", 1, func(t *testing.T, r *WindowReconcile, _ *windowTestFeed) {
			if _, err := r.pool.Exec(t.Context(), `insert into merge_window_event_positions (repo, stream_seq, applied_at) values ('acme/widgets', 41, clock_timestamp())`); err != nil {
				t.Fatal(err)
			}
			in := &Intake{pool: r.pool, windowRepos: []string{"acme/widgets"}, heldDurable: heldDurable{tuning: tuningFor(t)}}
			if err := in.recordTipCreateGap(t.Context()); err != nil {
				t.Fatalf("record the gap of a durable created at the tip: %v", err)
			}
		}},
		{"an outage past the stream's MaxAge", 1, func(t *testing.T, r *WindowReconcile, feed *windowTestFeed) {
			feed.consumer.AckFloor, feed.consumer.Pending = 0, 1
			if _, err := r.pool.Exec(t.Context(), `update merge_window_event_stream set caught_up_at = clock_timestamp() - interval '72 hours'`); err != nil {
				t.Fatal(err)
			}
		}},
		{"an envelope that does not decode", 1, func(t *testing.T, r *WindowReconcile, _ *windowTestFeed) {
			in := &Intake{pool: r.pool, windowRepos: []string{"acme/widgets"}, heldDurable: heldDurable{tuning: tuningFor(t)}}
			if err := in.windowUndecodable(t.Context(), "notifications.github.acme.widgets.pr.7", errors.New("not JSON")); err != nil {
				t.Fatalf("record the gap of an envelope that does not decode: %v", err)
			}
		}},
		{"an hour since the last complete read", 0, func(t *testing.T, r *WindowReconcile, _ *windowTestFeed) {
			oweWindowSlowReconcile(t, t.Context(), r.pool)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
			ctx := t.Context()
			feed := caughtUpFeed()
			r.WithEventFeed(feed)
			if err := r.Repair(ctx); err != nil {
				t.Fatalf("the cold start: %v", err)
			}
			if err := r.Repair(ctx); err != nil {
				t.Fatalf("the pass that records the stream's state: %v", err)
			}
			lists := windowGitHubReadsOf(fake).lists
			healthy := feed.consumer
			gaps := func() (n int) {
				if err := r.pool.QueryRow(ctx, `select count(*) from merge_window_event_gaps`).Scan(&n); err != nil {
					t.Fatalf("count the gaps: %v", err)
				}
				return n
			}
			before := gaps()
			row.lose(t, r, feed)
			if err := r.Repair(ctx); err != nil {
				t.Fatalf("the pass after %s: %v", row.name, err)
			}
			if recorded := gaps() - before; recorded != row.gaps {
				t.Errorf("after %s the window recorded %d gaps, want %d", row.name, recorded, row.gaps)
			}
			feed.consumer = healthy
			if err := r.Repair(ctx); err != nil {
				t.Fatalf("the pass after that: %v", err)
			}
			want := lists + 1
			if row.name == "nothing lost" {
				want = lists
			}
			if got := windowGitHubReadsOf(fake).lists; got != want {
				t.Errorf("after %s the two passes read the list %d times, want %d", row.name, got-lists, want-lists)
			}
		})
	}
}

// A push to the base owes the CODEOWNERS file a read only where its body shows a commit touched a
// path GitHub reads the file at, or says too little to tell: a forced push, a created or deleted
// branch, no commit list, one as long as GitHub lists at most, and a commit that names no paths.
func TestAPushOwesTheCodeOwnersFileOnlyWhereItMayHaveChangedIt(t *testing.T) {
	t.Parallel()
	commit := func(paths ...string) map[string]any {
		return map[string]any{"added": []any{}, "removed": []any{}, "modified": paths}
	}
	for _, row := range []struct {
		name string
		edit func(map[string]any)
		owes bool
	}{
		{"a commit elsewhere", func(map[string]any) {}, false},
		{"a commit of .github/CODEOWNERS", func(b map[string]any) { b["commits"] = []any{commit("a.go"), commit(".github/CODEOWNERS")} }, true},
		{"a commit of docs/CODEOWNERS", func(b map[string]any) { b["commits"] = []any{commit("docs/CODEOWNERS")} }, true},
		{"a forced push", func(b map[string]any) { b["forced"] = true }, true},
		{"a created branch", func(b map[string]any) { b["created"] = true }, true},
		{"no commit", func(b map[string]any) { b["commits"] = []any{} }, true},
		{"as many commits as GitHub lists", func(b map[string]any) {
			commits := make([]any, windowPushCommitsWhole)
			for i := range commits {
				commits[i] = commit("a.go")
			}
			b["commits"] = commits
		}, true},
		{"a commit that names no paths", func(b map[string]any) { b["commits"] = []any{map[string]any{"id": "c"}} }, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			body := windowPushBody("base", "base-2", "a.go")
			row.edit(body)
			source, err := windowSourceOf([]string{"acme/widgets"}, windowBodyEnvelope(t, "d", "push.branch.main", "push", body), nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			if got := source.p["code_owners_owed"]; got != fmt.Sprint(row.owes) {
				t.Errorf("code_owners_owed = %q, want %t", got, row.owes)
			}
		})
	}
}
