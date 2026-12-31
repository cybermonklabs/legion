//go:build testhooks

package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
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
// reached the stream's last sequence at that start (every event published before it applied): the
// window then gives way (mergewindow.GitHubReadBound) while its events stall. A floor one short of
// that sequence stamps nothing, however briefly the durable lags, and has the next pass read the
// repository whole (windowLeftEvents), which stamps read_at whatever the durable says; a floor past
// it stamps, though more messages came since, which no empty queue at one instant could show. More
// owed than the bound (windowRepairReads) reads the bound, the longest owed first, and still stamps:
// a read still owed makes only its own pull request unread, once it has been owed for longer than
// the bound (mergewindow.PullRequest.ReadOwedSince). A marker ends only for a pull request read whole
// (cost.readWholly), its head row settled, so no marker the pass ends leaves a state read owed.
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
	for n := 100; n < 100+windowRepairReads+5; n++ {
		seedWindowHead(t, ctx, r.pool, "acme/widgets", n, "main")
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
	if stateDebt != 0 {
		t.Errorf("after the marker reads, %d pull requests still owe a separate state read, want none: each marker ended only with a whole read, its head row stored", stateDebt)
	}
	if bounded, _ := windowReadAt(t, ctx, r.pool); !bounded.After(current) {
		t.Errorf("read_at after a caught-up pass that left reads owed = %s, want it past %s", bounded, current)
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

func TestBoundedReadKeepsMarkerAfterSameHeadRetarget(t *testing.T) {
	t.Parallel()
	r, fake, _ := windowRepairTestRig(t)
	ctx := t.Context()
	pull := seedWindowRepairFreshnessPull(t, r, 100)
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
	if after, stillComplete := windowReadAt(t, ctx, r.pool); !after.After(before) || !stillComplete.Equal(complete) {
		t.Errorf("bounded repair recorded read_at=%v complete_read_at=%v, want read_at past %v, since the events are caught up, and complete_read_at %v", after, stillComplete, before, complete)
	}
}

func TestReadsKeepARepairAfterBasePush(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"bounded", "complete"} {
		t.Run(mode, func(t *testing.T) {
			r, fake, in := windowRepairTestRig(t)
			ctx := t.Context()
			pull := seedWindowRepairFreshnessPull(t, r, 100)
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
				t.Errorf("read left repairs %v after main moved, want #100's repair still owed", got)
			}
		})
	}
}

func TestReadsKeepARepairAfterStackBaseForcePush(t *testing.T) {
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
			if err := oweWindowRepair(ctx, r.pool, "acme/widgets", 100, windowRepairMarker); err != nil {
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

// A complete read ends the repairs that the release before this one wrote, as it ends this
// release's, where it reads their pull requests whole: #100, #101 and #102 have no approval. The
// release before writes over #100's and #101's repairs, which this release owes (its upsert owes
// each a microsecond later and keeps its reason), and this release owes #101's again. #102's
// repair is a row only the release before wrote, with the reason "mergeable" (read_owed false),
// which makes no pull request unread but which a read still ends. The complete read reads the
// three whole from the list and ends each repair, and the repair pass after it reads none of them
// directly.
//
// Fails where the complete read passes over each pull request with no approval: the three repairs
// stay owed.
func TestCompleteReadEndsRepairsWrittenByAnOlderIntake(t *testing.T) {
	t.Parallel()
	r, fake, _ := windowRepairTestRig(t)
	ctx := t.Context()
	for n := 100; n <= 102; n++ {
		pull := seedWindowRepairFreshnessPull(t, r, n)
		pull["mergeable"], pull["reviewDecision"] = "MERGEABLE", "REVIEW_REQUIRED"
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
	if err := oweWindowRepair(ctx, r.pool, "acme/widgets", 101, windowRepairMarker); err != nil {
		t.Fatal(err)
	}
	var rows []string
	if err := r.pool.QueryRow(ctx, `
		select array_agg(number || ' ' || reason || ' ' || read_owed order by number) from merge_window_repairs
		where repo = 'acme/widgets'`).Scan(&rows); err != nil || !slices.Equal(rows, []string{"100 marker true", "101 marker true", "102 mergeable false"}) {
		t.Fatalf("control: the repair rows before the complete read are %q (%v), want #100's and #101's owed by this release and #102's by the release before alone", rows, err)
	}
	if err := r.Pass(ctx); err != nil {
		t.Fatalf("complete read: %v", err)
	}
	if got := windowRepairNumbers(t, r); len(got) != 0 {
		t.Errorf("complete read left repairs %v, want none: it reads whole each pull request with no approval that a repair names", got)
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
	pull := seedWindowRepairFreshnessPull(t, r, 100)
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

// TestPartialCompleteReadRetiresProvedRepairsWithoutAdvancingFreshness: a complete read (Pass)
// that GitHub refuses for #101 still ends the repair of #100, which it read whole, and leaves #101's
// owed. Pass reads none of the window's events, so it cannot tell that the delivery durable is caught
// up, and its failed read leaves read_at and complete_read_at where they were. The repair pass's
// failed complete read, which reads the events, moves read_at while they are caught up
// (TestAFailedReadOfACaughtUpRepositoryStillMovesReadAt).
func TestPartialCompleteReadRetiresProvedRepairsWithoutAdvancingFreshness(t *testing.T) {
	t.Parallel()
	r, fake, _ := windowRepairTestRig(t)
	ctx := t.Context()
	answered := seedWindowRepairFreshnessPull(t, r, 100)
	answered["mergeable"] = "MERGEABLE"
	refused := seedWindowRepairFreshnessPull(t, r, 101)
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
		t.Errorf("partial complete read recorded read_at=%v complete_read_at=%v, want the previous %v and %v: Pass reads no window events, so it cannot count them caught up", after, stillComplete, before, complete)
	}
}

func seedWindowRepairFreshnessPull(t *testing.T, r *WindowReconcile, number int) map[string]any {
	t.Helper()
	ctx := t.Context()
	seedWindowHead(t, ctx, r.pool, "acme/widgets", number, "main")
	if _, err := RecordWindowEnvelope(ctx, r.pool, []string{"acme/widgets"}, fmt.Sprintf(
		`{"kind":"pr","action":"opened","repo":"acme/widgets","number":"%d","head_sha":"head-%d","draft":"false","base_ref":"main","state":"open","stack_read":"true"}`,
		number, number)); err != nil {
		t.Fatal(err)
	}
	if err := oweWindowRepair(ctx, r.pool, "acme/widgets", number, windowRepairMarker); err != nil {
		t.Fatal(err)
	}
	return windowTestPull(number, "main")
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

func windowLeft(t *testing.T, logs *logtest.Buffer) [][]string {
	t.Helper()
	var left [][]string
	for line := range strings.Lines(logs.Lines("dispatch: merge window repository repair")) {
		var logged struct {
			Left *[]string `json:"left"`
		}
		if err := json.Unmarshal([]byte(line), &logged); err != nil {
			t.Fatalf("decode the line %q: %v", line, err)
		}
		if logged.Left == nil {
			t.Fatalf("the line %q has no left field", line)
		}
		left = append(left, *logged.Left)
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
// not pile up past the most one repair pass reads (windowRepairReads): #100 to #104 are owed, and
// the slow reconcile's complete read lists and reads each of them and leaves none owed. The pass
// after reads none of them again, and moves read_at with its start.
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
	oweListedWindowRepairs(t, r, fake, windowRepairMarker, 100, 101, 102, 103, 104)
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
	if left := windowLeft(t, &logs); !slices.EqualFunc(left, [][]string{{}}, slices.Equal[[]string]) {
		t.Errorf("the partial read logged left %q, want one line with nothing left", left)
	}
}

// A complete read leaves owed each repair it cannot show it read: #100's, owed again while the
// read lists the open pull requests, as an event the list may predate owes it. It ends #101's, a
// pull request GitHub reports as still requiring a review, in a repository not
// WithEveryPullRequest's, owed for a marker with no later event: it reads #101 whole from the
// list, as a repair pass reads it.
//
// Fails where a complete read ends a repair owed again during it: #100's repair ends. Fails where
// the list passes over each pull request with no approval: #101's repair stays owed.
func TestACompleteReadLeavesOwedTheRepairsItCannotShowRead(t *testing.T) {
	t.Parallel()
	r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
	ctx := t.Context()
	r.WithEventFeed(caughtUpFeed())
	if err := r.Repair(ctx); err != nil {
		t.Fatalf("the cold start: %v", err)
	}
	unapproved := windowTestUnapprovedPull(101, "main", "head-101")
	fake.mu.Lock()
	fake.pulls = append(fake.pulls, unapproved)
	fake.direct[101] = unapproved
	fake.mu.Unlock()
	seedWindowHead(t, ctx, r.pool, "acme/widgets", 101, "main")
	if err := oweWindowRepair(ctx, r.pool, "acme/widgets", 101, windowRepairMarker); err != nil {
		t.Fatal(err)
	}
	if owed, want := windowOwed(t, ctx, r.pool), []int{101}; !slices.Equal(owed, want) {
		t.Fatalf("control: before the partial read, repairs = %v, want %v", owed, want)
	}
	if err := r.Repair(ctx); err != nil {
		t.Fatalf("the pass that reads #101: %v", err)
	}
	if owed := windowOwed(t, ctx, r.pool); len(owed) != 0 {
		t.Fatalf("control: after a partial read of #101 the repairs of %v are owed, want none", owed)
	}

	oweListedWindowRepairs(t, r, fake, windowRepairMarker, 100)
	if err := oweWindowRepair(ctx, r.pool, "acme/widgets", 101, windowRepairMarker); err != nil {
		t.Fatal(err)
	}
	fake.mu.Lock()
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
	if owed, want := windowOwed(t, ctx, r.pool), []int{100}; !slices.Equal(owed, want) {
		t.Errorf("after the complete read the repairs of %v are owed, want only #100's, owed again during the read", owed)
	}
}

// A complete read ends the repair of a pull request with no approval, in a repository not
// WithEveryPullRequest's: it reads that pull request whole from the list, as a repair pass reads
// it. #100 and #101 are owed for a marker, and GitHub answers neither as approved. The list
// answers #100 as a draft in stack 3 on main, with the review decision CHANGES_REQUESTED. The
// complete read stores those facts of #100 and ends its repair, and keeps #101's, owed again while
// the read lists the open pull requests. Once the list answers #100 as approved and CONFLICTING,
// the next complete read stores that answer, the draft flag and the stack at #100's head, with
// nothing unread.
//
// Fails where a complete read passes over each pull request with no approval: #100's repair stays
// owed.
func TestACompleteReadEndsTheRepairOfAnUnapprovedPullRequest(t *testing.T) {
	t.Parallel()
	r, fake, _ := windowRepairTestRig(t)
	ctx := t.Context()
	for _, n := range []int{100, 101} {
		pull := seedWindowRepairFreshnessPull(t, r, n)
		pull["mergeable"], pull["isDraft"], pull["reviewDecision"] = "MERGEABLE", n == 100, "REVIEW_REQUIRED"
		if n == 100 {
			pull["stack"], pull["reviewDecision"] = map[string]any{"number": 3, "baseRefName": "main"}, "CHANGES_REQUESTED"
		}
		fake.mu.Lock()
		fake.pulls = append(fake.pulls, pull)
		fake.mu.Unlock()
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
	if got, want := windowFactsLine(t, r, 100), "head=head-100 draft=true stack=3@main review=CHANGES_REQUESTED"; !slices.Contains(owed, 100) && got != want {
		t.Errorf("the complete read ended #100's repair with its facts at %s, want the list's answer %s", got, want)
	}

	approved := windowTestPull(100, "main")
	approved["mergeable"] = "CONFLICTING"
	fake.mu.Lock()
	fake.pulls[slices.IndexFunc(fake.pulls, func(p map[string]any) bool { return p["number"] == 100 })] = approved
	fake.mu.Unlock()
	if err := r.Pass(ctx); err != nil {
		t.Fatalf("the complete read after #100's approval: %v", err)
	}
	var facts string
	if err := r.pool.QueryRow(ctx, `
		select 'head=' || head_sha || ' draft=' || coalesce(draft::text, 'unread')
			|| ' conflicting=' || coalesce(conflicting_head, '-') || '@' || coalesce(conflicting_base_ref, '-')
			|| ' stack=' || coalesce(stack_head, '-') || ' review=' || coalesce(review_decision, '-')
			|| ' unread=[' || coalesce(array_to_string(unread, ' '), '') || ']'
		from pull_request_window_facts where repo = 'acme/widgets' and number = 100`).Scan(&facts); err != nil {
		t.Fatalf("read #100's facts: %v", err)
	}
	if want := "head=head-100 draft=false conflicting=head-100@main stack=head-100 review=APPROVED unread=[]"; facts != want {
		t.Errorf("#100's facts after its approval = %s, want %s", facts, want)
	}
}

// A complete read passes over a pull request with no approval that owes a repair where the same
// pass reads it directly: #100 holds a place in the merge queue, which the pass's queue read
// stores before the list, and the list answers #100 as still requiring a review, while GitHub's
// direct answer is an approval. The list does not read #100; the direct read reads it once,
// stores the approval and ends the repair. Where GitHub refuses that direct read, #100's facts stay
// those its opened event gave and the repair stays owed.
//
// Fails where the complete read reads such a pull request whole from the list: it stores the
// list's REVIEW_REQUIRED, makes no direct read of #100, and ends the repair though GitHub refused
// the direct read.
func TestACompleteReadPassesOverAPullRequestTheSamePassReadsDirectly(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		refused bool
		facts   string
		owed    []int
	}{
		{"the direct read answers", false, "head=head-100 draft=false stack=-@- review=APPROVED", []int{}},
		{"GitHub refuses the direct read", true, "head=head-100 draft=false stack=-@- review=-", []int{100}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r, fake, _ := windowRepairTestRig(t)
			ctx := t.Context()
			listed := seedWindowRepairFreshnessPull(t, r, 100)
			listed["mergeable"], listed["reviewDecision"] = "MERGEABLE", "REVIEW_REQUIRED"
			current := windowTestPull(100, "main")
			current["mergeable"] = "MERGEABLE"
			fake.mu.Lock()
			fake.pulls = append(fake.pulls, listed)
			fake.queue = []any{queueEntryOf(100, "group-100")}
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
			var queued bool
			if err := r.pool.QueryRow(ctx, `select queued from pull_request_window_facts where repo = 'acme/widgets' and number = 100`).
				Scan(&queued); err != nil || !queued {
				t.Fatalf("control: after the complete read #100 is queued = %t (%v), want its queue place stored", queued, err)
			}
			if got := windowFactsLine(t, r, 100); got != row.facts {
				t.Errorf("after the complete read #100's facts are at %s, want %s", got, row.facts)
			}
			if direct := directReads() - before; direct != 1 {
				t.Errorf("the complete read read #100 directly %d times, want once", direct)
			}
			if owed := windowRepairNumbers(t, r); !slices.Equal(owed, row.owed) {
				t.Errorf("after the complete read the repairs of %v are owed, want %v", owed, row.owed)
			}
		})
	}
}

// A complete read passes over a pull request with no approval that owes a repair where the list's
// answer is older than the last event Dispatch applied to it (event_at): #100 is converted to a
// draft at 12:00, and the list still answers it as it was at 11:00, ready for review. The read
// keeps the event's draft flag and the repair. Once the list answers #100 as it was at 12:00, the
// next complete read stores that answer and ends the repair.
//
// Fails where the complete read writes the list's older answer over the event: #100's draft flag
// is the list's and its repair ends. Fails where a complete read passes over each pull request
// with no approval: #100's repair stays owed after the list catches up.
func TestACompleteReadPassesOverAListAnswerOlderThanAnEvent(t *testing.T) {
	t.Parallel()
	r, fake, _ := windowRepairTestRig(t)
	ctx := t.Context()
	pull := seedWindowRepairFreshnessPull(t, r, 100)
	if _, err := RecordWindowEnvelope(ctx, r.pool, []string{"acme/widgets"},
		`{"kind":"pr","action":"converted_to_draft","repo":"acme/widgets","number":"100","head_sha":"head-100","draft":"true","base_ref":"main","state":"open","stack_read":"true","updated_at":"2026-12-31T12:00:00Z"}`); err != nil {
		t.Fatal(err)
	}
	pull["mergeable"], pull["reviewDecision"], pull["updatedAt"] = "MERGEABLE", "REVIEW_REQUIRED", "2026-12-31T11:00:00Z"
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

// A complete read that reads whole a pull request with no approval keeps its repair where GitHub
// refuses its stack: #100, which GitHub answers as still requiring a review, is owed for a marker,
// and the list answers it MERGEABLE with its stack refused. The complete read stores the answer,
// marks the stack unread and keeps the repair.
//
// Fails where a complete read ends a repair whose stack it left unread: #100's repair ends.
func TestACompleteReadKeepsTheRepairOfAStackItLeavesUnread(t *testing.T) {
	t.Parallel()
	r, fake, _ := windowRepairTestRig(t)
	ctx := t.Context()
	pull := seedWindowRepairFreshnessPull(t, r, 100)
	pull["mergeable"], pull["reviewDecision"] = "MERGEABLE", "REVIEW_REQUIRED"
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
		select 'head=' || head_sha || ' draft=' || coalesce(draft::text, 'unread')
			|| ' stack=' || coalesce(stack_number::text, '-') || '@' || coalesce(stack_base_ref, '-')
			|| ' review=' || coalesce(review_decision, '-')
		from pull_request_window_facts where repo = 'acme/widgets' and number = $1`, number).Scan(&line); err != nil {
		t.Fatalf("read the window facts of #%d: %v", number, err)
	}
	return line
}

// A partial read that leaves work a complete read makes up brings the slow reconcile's complete
// read forward to the next pass (repair_passes at windowColdReadPeriods-1, windowColdStartOwed):
// more pull requests owed than one pass reads (windowRepairReads), with or without a repair read
// that fails, or the delivery durable behind at the repository's turn. Only the durable behind
// leaves read_at. A read still owed does not: it makes only its own pull request unread, once it
// has been owed for longer than mergewindow.GitHubReadBound. The complete read renews read_at with
// its start, and the pass after it is partial again and moves read_at. Each partial read's line
// lists what it left (left). Controls: a repair read that fails, alone, brings no complete read
// forward at any of three passes, each of which moves read_at; and a durable behind at the pass's
// start that has caught up before the pass asks it leaves nothing.
//
// Fails where only the slow reconcile and a gap bring a complete read: the second pass, with more
// than one bound still owed or the durable still behind, reads no list. Fails for more owed and a
// failed read where the failure hides the bound: the same.
func TestAPartialReadThatLeavesWorkOwesTheNextPassACompleteRead(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		prepare func(t *testing.T, r *WindowReconcile, fake *windowTestGitHub, feed *windowTestFeed)
		lists   []int
		moves   []bool
		left    [][]string
	}{
		{"more owed than one pass reads", func(t *testing.T, r *WindowReconcile, fake *windowTestGitHub, _ *windowTestFeed) {
			oweWindowRepairsPastTheBound(t, r, fake, windowRepairMarker)
		}, []int{0, 1, 0}, []bool{true, true, true}, [][]string{{windowLeftBound}, {}}},
		{"more owed than one pass reads, and a repair read failed", func(t *testing.T, r *WindowReconcile, fake *windowTestGitHub, _ *windowTestFeed) {
			oweWindowRepairsPastTheBound(t, r, fake, windowRepairMarker)
			fake.mu.Lock()
			fake.refuseDirectReads = 1
			fake.mu.Unlock()
		}, []int{0, 1, 0}, []bool{true, true, true}, [][]string{{windowLeftBound, windowLeftFailed}, {}}},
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
		}, []int{0, 0, 0}, []bool{true, true, true}, [][]string{{windowLeftFailed}, {windowLeftFailed}, {windowLeftFailed}}},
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
			if left := windowLeft(t, &logs); !slices.EqualFunc(left, row.left, slices.Equal[[]string]) {
				t.Errorf("the partial reads logged left %q, want %q", left, row.left)
			}
		})
	}
}

// A pass that cannot read the stream leaves read_at, since it cannot tell which events are
// applied, and has the next pass read the repository whole. A complete read brought forward that
// fails stays owed, but its durable is caught up, so it moves read_at and leaves complete_read_at:
// the pass after it reads whole too, renews both and ends the repairs owed.
//
// Fails where only the slow reconcile and a gap bring a complete read: neither pass after the
// unread stream reads the list. Fails where the failed complete read leaves read_at.
func TestACompleteReadBroughtForwardStaysOwedUntilOneSucceeds(t *testing.T) {
	t.Parallel()
	r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
	ctx := t.Context()
	feed := caughtUpFeed()
	r.WithEventFeed(feed)
	if err := r.Repair(ctx); err != nil {
		t.Fatalf("the cold start: %v", err)
	}
	cold, coldComplete := windowReadAt(t, ctx, r.pool)
	var logs logtest.Buffer
	r.logger = slog.New(slog.NewJSONHandler(&logs, nil))
	feed.err = errors.New("no stream")
	if err := r.Repair(ctx); err == nil {
		t.Fatal("control: a pass that cannot read the stream returned no error")
	}
	feed.err = nil
	if left, want := windowLeft(t, &logs), [][]string{{windowLeftEvents}}; !slices.EqualFunc(left, want, slices.Equal[[]string]) {
		t.Errorf("the pass without the stream logged left %q, want %q", left, want)
	}

	oweListedWindowRepairs(t, r, fake, windowRepairMarker, 100)
	fake.mu.Lock()
	fake.failListOf = "acme/widgets"
	fake.mu.Unlock()
	if err := r.Repair(ctx); err == nil {
		t.Error("the pass after the unread stream returned no error with the list refused, so it did not read the repository whole")
	}
	if readAt, complete := windowReadAt(t, ctx, r.pool); !readAt.After(cold) || !complete.Equal(coldComplete) {
		t.Errorf("after a pass without the stream and a failed complete read, the durable caught up, read_at = %s and complete_read_at = %s, want read_at past %s and complete_read_at left at %s",
			readAt, complete, cold, coldComplete)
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

// A repository whose events all applied, at a repair pass that owes more reads than its bound
// (windowRepairReads), is still read: the window does not give way, "GitHub not read since …", only
// because a pull request's owed read waits for the next pass. Seen in legion on 2026-12-30 (check
// run 162963642618 on #15268): passes from 01:47Z to 01:57Z each repaired, complete and caught up,
// and the window gave way at the bound after its last whole read. The row at 5 owed is the control.
// A read owed for longer than the bound is unread only for its own pull request, naming since
// when, beside 44 reads owed for less; a peer it might outrank carries that fact as a peer's.
func TestMoreOwedReadsThanTheRepairBoundDoNotMakeTheWindowGiveWay(t *testing.T) {
	t.Parallel()
	for _, owed := range []int{5, windowRepairReads + 5} {
		t.Run(fmt.Sprintf("%d owed", owed), func(t *testing.T) {
			t.Parallel()
			r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
			ctx := t.Context()
			r.WithEventFeed(caughtUpFeed())
			if err := r.Repair(ctx); err != nil {
				t.Fatalf("the cold start: %v", err)
			}
			if _, err := r.pool.Exec(ctx, `update merge_window_repositories
				set read_at = clock_timestamp() - $1::interval, github_readiness_complete_at = clock_timestamp()
				where repo = 'acme/widgets'`, mergewindow.GitHubReadBound+time.Minute); err != nil {
				t.Fatal(err)
			}
			fake.mu.Lock()
			for n := 100; n < 100+owed; n++ {
				fake.direct[n] = windowTestPull(n, "main")
			}
			fake.mu.Unlock()
			for n := 100; n < 100+owed; n++ {
				if err := oweWindowRepair(ctx, r.pool, "acme/widgets", n, windowRepairMarker); err != nil {
					t.Fatal(err)
				}
			}
			if err := r.Repair(ctx); err != nil {
				t.Fatalf("the repair pass with %d owed: %v", owed, err)
			}
			var now time.Time
			if err := r.pool.QueryRow(ctx, `select clock_timestamp()`).Scan(&now); err != nil {
				t.Fatal(err)
			}
			s, err := windowAttributor().LoadWindowSnapshot(ctx, r.pool, "acme/widgets", now)
			if err != nil {
				t.Fatal(err)
			}
			if s.GiveWay || strings.HasPrefix(s.Unread, "GitHub not read") {
				t.Fatalf("after a caught-up repair pass with %d owed the window gives way %t, unread %q", owed, s.GiveWay, s.Unread)
			}
		})
	}
	t.Run("one stale beside 44 fresh", func(t *testing.T) {
		t.Parallel()
		r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
		ctx := t.Context()
		r.WithEventFeed(caughtUpFeed())
		fake.mu.Lock()
		for n := 100; n < 145; n++ {
			fake.pulls = append(fake.pulls, windowTestPull(n, "main"))
		}
		fake.mu.Unlock()
		for n := 100; n < 145; n++ {
			seedWindowHead(t, ctx, r.pool, "acme/widgets", n, "main")
		}
		if err := r.Repair(ctx); err != nil {
			t.Fatalf("the cold start: %v", err)
		}
		for n := 100; n < 145; n++ {
			if err := oweWindowRepair(ctx, r.pool, "acme/widgets", n, windowRepairMarker); err != nil {
				t.Fatal(err)
			}
		}
		const stale = 120
		if _, err := r.pool.Exec(ctx, `update merge_window_repairs set owed_at = clock_timestamp() - $1::interval
			where repo = 'acme/widgets' and number = $2`, mergewindow.GitHubReadBound+time.Minute, stale); err != nil {
			t.Fatal(err)
		}
		var now time.Time
		if err := r.pool.QueryRow(ctx, `update merge_window_repositories set github_readiness_complete_at = clock_timestamp()
			where repo = 'acme/widgets' returning clock_timestamp()`).Scan(&now); err != nil {
			t.Fatal(err)
		}
		s, err := windowAttributor().LoadWindowSnapshot(ctx, r.pool, "acme/widgets", now)
		if err != nil {
			t.Fatal(err)
		}
		if s.GiveWay || s.Unread != "" {
			t.Fatalf("one stale owed read made the window give way %t, unread %q", s.GiveWay, s.Unread)
		}
		for _, p := range s.PullRequests {
			if (p.ReadOwedSince != nil) != (p.Number == stale) {
				t.Errorf("#%d has a read owed since %v; want only #%d past the bound", p.Number, p.ReadOwedSince, stale)
			}
		}
		own := fmt.Sprintf("the GitHub facts of #%d, not read since ", stale)
		judged := 0
		for _, h := range mergewindow.Evaluate(s, nil).Heads {
			for _, v := range h.PullRequests {
				if v.Number < 100 || v.Number >= 145 {
					continue
				}
				judged++
				for _, fact := range v.Unread {
					if strings.Contains(fact, "not read since") && !strings.HasPrefix(fact, own) {
						t.Errorf("#%d is unread for %q; want an owed read named only for #%d", v.Number, fact, stale)
					}
				}
				if v.Number == stale && (v.Kind != mergewindow.NotJudged ||
					!slices.ContainsFunc(v.Unread, func(fact string) bool { return strings.HasPrefix(fact, own) })) {
					t.Errorf("#%d is %v, unread %q; want Not judged for its owed read", v.Number, v.Kind, v.Unread)
				}
			}
		}
		if judged != 45 {
			t.Fatalf("the window judged %d of the 45 pull requests", judged)
		}
	})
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

// TestAFailedReadOfACaughtUpRepositoryStillMovesReadAt: a pass whose read of one pull request
// fails while the delivery durable is caught up still moves read_at with the pass's start. The
// window's events are applied, and the read still owed makes only its own pull request unread
// (mergewindow.PullRequest.ReadOwedSince): #100 stays owed where its own read fails, and
// complete_read_at stays, so a complete read brought forward stays owed and the next pass lists
// again. A complete read whose list answered #100 whole ends #100's repair though the read of
// retained #30 fails (completePullRequests ends the repairs the read proved before it returns the
// failure). The failures: a repair read GitHub rate-limits, a repair read the end of the pass's
// context cuts off, a read of the head of #7, whose issue link owes one, that GitHub rate-limits or
// the end of the pass's context cuts off, the slow reconcile's complete read where GitHub refuses
// the direct read of retained #30, and the same failure of the complete read that a push to the
// base owes, the push applied and its new base recorded. Controls: a complete read that a gap in
// the window's events owes, and one whose queue read finds the base moved with no push the window
// applied, leave read_at where the read fails, as the window may have lost events of the
// repository.
//
// Fails where a failed read returns before the caught-up read_at is written, or where a push the
// window applied keeps read_at where a failed complete read leaves it.
func TestAFailedReadOfACaughtUpRepositoryStillMovesReadAt(t *testing.T) {
	t.Parallel()
	refuseRetained := func(t *testing.T, r *WindowReconcile, fake *windowTestGitHub) {
		seedWindowHead(t, t.Context(), r.pool, "acme/widgets", 30, "main")
		seedWindowObservation(t, t.Context(), r.pool, 30, "head-30")
		fake.mu.Lock()
		fake.directRefused = true
		fake.mu.Unlock()
	}
	oweLinkRead := func(t *testing.T, r *WindowReconcile) {
		if _, err := r.pool.Exec(t.Context(), `insert into pull_request_link_reads (repo, number, generation, due_at)
			values ('acme/widgets', 7, nextval('pull_request_link_read_generations'), clock_timestamp())`); err != nil {
			t.Fatal(err)
		}
	}
	for _, row := range []struct {
		name         string
		whole, moves bool
		prepare      func(t *testing.T, r *WindowReconcile, fake *windowTestGitHub, cancel context.CancelFunc)
	}{
		{"a repair read GitHub rate-limits", false, true, func(t *testing.T, _ *WindowReconcile, fake *windowTestGitHub, _ context.CancelFunc) {
			fake.mu.Lock()
			fake.reply = func(w http.ResponseWriter, _, query string) bool {
				if !strings.Contains(query, "pullRequest(number:$n0)") {
					return false
				}
				w.Header().Set("X-RateLimit-Remaining", "0")
				w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(time.Now().Add(time.Hour).Unix(), 10))
				mustEncode(t, w, map[string]any{"data": nil, "errors": []any{map[string]any{"type": "RATE_LIMITED", "message": "API rate limit exceeded for installation"}}})
				return true
			}
			fake.mu.Unlock()
		}},
		{"a repair read the end of the pass's context cuts off", false, true, func(_ *testing.T, _ *WindowReconcile, fake *windowTestGitHub, cancel context.CancelFunc) {
			fake.mu.Lock()
			fake.beforeDirect = cancel
			fake.mu.Unlock()
		}},
		{"the slow reconcile's complete read, a retained pull request refused", true, true, func(t *testing.T, r *WindowReconcile, fake *windowTestGitHub, _ context.CancelFunc) {
			oweWindowSlowReconcile(t, t.Context(), r.pool)
			refuseRetained(t, r, fake)
		}},
		{"a read of a linked head GitHub rate-limits", false, true, func(t *testing.T, r *WindowReconcile, fake *windowTestGitHub, _ context.CancelFunc) {
			oweLinkRead(t, r)
			fake.mu.Lock()
			fake.restRateLimited = true
			fake.mu.Unlock()
		}},
		{"a read of a linked head the end of the pass's context cuts off", false, true, func(t *testing.T, r *WindowReconcile, fake *windowTestGitHub, cancel context.CancelFunc) {
			oweLinkRead(t, r)
			fake.mu.Lock()
			fake.beforeREST = cancel
			fake.mu.Unlock()
		}},
		{"the complete read a push to the base owes, the push applied, a retained pull request refused", true, true, func(t *testing.T, r *WindowReconcile, fake *windowTestGitHub, _ context.CancelFunc) {
			in := &Intake{pool: r.pool, github: r.github, attributor: NewAttributor(), windowRepos: []string{"acme/widgets"},
				heldDurable: heldDurable{tuning: tuningFor(t)}}
			if _, err := in.route(t.Context(), nil, windowBodyEnvelope(t, "delivery-push-main", "push.branch.main", "push", windowPushBody("base", "base-2", "a.go"))); err != nil {
				t.Fatalf("route the push to main: %v", err)
			}
			fake.mu.Lock()
			fake.base = "base-2"
			fake.mu.Unlock()
			refuseRetained(t, r, fake)
		}},
		{"control: a complete read a gap owes, a retained pull request refused", true, false, func(t *testing.T, r *WindowReconcile, fake *windowTestGitHub, _ context.CancelFunc) {
			if _, err := r.pool.Exec(t.Context(), `insert into merge_window_event_gaps (repo, reason, recorded_at)
				values ('acme/widgets', 'an event the window lost', clock_timestamp())`); err != nil {
				t.Fatal(err)
			}
			refuseRetained(t, r, fake)
		}},
		{"control: a complete read of a base moved with no push the window applied, a retained pull request refused", true, false, func(t *testing.T, r *WindowReconcile, fake *windowTestGitHub, _ context.CancelFunc) {
			fake.mu.Lock()
			fake.base = "base-2"
			fake.mu.Unlock()
			refuseRetained(t, r, fake)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
			ctx := t.Context()
			r.WithEventFeed(caughtUpFeed())
			if err := r.Repair(ctx); err != nil {
				t.Fatalf("the cold start: %v", err)
			}
			oweListedWindowRepairs(t, r, fake, windowRepairMarker, 100)
			pass, cancel := context.WithCancel(ctx)
			defer cancel()
			row.prepare(t, r, fake, cancel)
			prior, priorComplete := windowReadAt(t, ctx, r.pool)
			before := windowGitHubReadsOf(fake).lists
			if err := r.Repair(pass); err == nil {
				t.Fatal("control: the pass with a failed read returned no error")
			}
			lists, wantLists := windowGitHubReadsOf(fake).lists-before, 0
			if row.whole {
				wantLists = 1
			}
			readAt, complete := windowReadAt(t, ctx, r.pool)
			if lists != wantLists || readAt.After(prior) != row.moves || !complete.Equal(priorComplete) {
				t.Errorf("the pass made %d list reads, read_at %s, complete_read_at %s; want %d list reads, read_at moved past %s %t, complete_read_at left at %s",
					lists, readAt, complete, wantLists, prior, row.moves, priorComplete)
			}
			wantOwed := []int{100}
			if row.whole {
				wantOwed = nil
			}
			if owed := windowOwed(t, ctx, r.pool); !slices.Equal(owed, wantOwed) {
				t.Errorf("after the failed read the repairs of %v are owed, want %v", owed, wantOwed)
			}
			if !row.whole {
				return
			}
			before = windowGitHubReadsOf(fake).lists
			_ = r.Repair(ctx)
			if lists := windowGitHubReadsOf(fake).lists - before; lists != 1 {
				t.Errorf("the pass after the failed complete read made %d list reads, want the complete read still owed", lists)
			}
		})
	}
}

type windowChecksVersionFault struct{ number int }

func (f windowChecksVersionFault) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if !strings.Contains(data.SQL, "select version from") || len(data.Args) < 2 || data.Args[1] != f.number {
		return ctx
	}
	failed, fail := context.WithCancel(ctx)
	fail()
	return failed
}

func (windowChecksVersionFault) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// TestARepairReadThatFailsAfterItsFactsStaysOwed: a repair read that commits #100's facts, with
// their mergeable_read_at, and then fails to read the version of #100's CI record leaves #100's
// repair owed, so #100 is unread once the read has been owed for longer than
// mergewindow.GitHubReadBound. #101, read whole in the same batch, ends its repair. The pass lists
// the failed read in left.
//
// Fails where the repair pass ends each repair whose facts carry a mergeable_read_at from after
// the read began, though the rest of the read failed.
func TestARepairReadThatFailsAfterItsFactsStaysOwed(t *testing.T) {
	t.Parallel()
	r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
	ctx := t.Context()
	r.WithEventFeed(caughtUpFeed())
	if err := r.Repair(ctx); err != nil {
		t.Fatalf("the cold start: %v", err)
	}
	oweListedWindowRepairs(t, r, fake, windowRepairMarker, 100, 101)
	r.pool = storetest.Traced(t, r.pool, windowChecksVersionFault{number: 100}, nil)
	var logs logtest.Buffer
	r.logger = slog.New(slog.NewJSONHandler(&logs, nil))
	if err := r.Repair(ctx); err != nil {
		t.Fatalf("the repair pass: %v", err)
	}
	var read bool
	if err := r.pool.QueryRow(ctx, `select mergeable_read_at is not null from pull_request_window_facts
		where repo = 'acme/widgets' and number = 100`).Scan(&read); err != nil || !read {
		t.Fatalf("control: #100's facts did not commit before the read of its CI record failed: %t, %v", read, err)
	}
	if owed := windowOwed(t, ctx, r.pool); !slices.Equal(owed, []int{100}) {
		t.Errorf("the repairs of %v are owed, want #100's alone", owed)
	}
	if left, want := windowLeft(t, &logs), [][]string{{windowLeftFailed}}; !slices.EqualFunc(left, want, slices.Equal[[]string]) {
		t.Errorf("the repair pass logged left %q, want %q", left, want)
	}
}

type windowCIRecordFault struct {
	cievents.Reader
	head string
}

func (f windowCIRecordFault) Read(ctx context.Context, repo, sha string) (cievents.Head, error) {
	if sha == f.head {
		return cievents.Head{}, errors.New("the CI record store did not answer")
	}
	return f.Reader.Read(ctx, repo, sha)
}

type windowReadOwedAgainFault struct{ windowChecksVersionFault }

func (f windowReadOwedAgainFault) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if !strings.Contains(data.SQL, "insert into merge_window_repairs") || len(data.Args) < 2 || data.Args[1] != f.number {
		return f.windowChecksVersionFault.TraceQueryStart(ctx, conn, data)
	}
	failed, fail := context.WithCancel(ctx)
	fail()
	return failed
}

// TestARepairPassEndsOnlyTheRepairsItReadWhole: a repair read that commits #100's facts and then
// leaves part of #100 unread leaves #100's repair owed, where the pass has no later write of the
// repair to keep it: the read of #100's CI record fails, and the pass stores that failure as the
// cause of #100's unread checks; or the read of the version of #100's checks row fails, and so does
// the write that owes #100 its read again, as one its one-second bound cuts off does. #101, read
// whole in the same batch, ends its repair, and the pass lists the failed read in left.
//
// Fails where the repair pass ends each repair whose pull request's facts it wrote: #100's repair
// ends though part of its read failed.
func TestARepairPassEndsOnlyTheRepairsItReadWhole(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		fault func(t *testing.T, r *WindowReconcile)
	}{
		{"the read of the CI record fails", func(_ *testing.T, r *WindowReconcile) {
			r.ci = windowCIRecordFault{Reader: r.ci, head: "head-100"}
		}},
		{"the read of the checks' version and the write that owes the read again fail", func(t *testing.T, r *WindowReconcile) {
			r.pool = storetest.Traced(t, r.pool, windowReadOwedAgainFault{windowChecksVersionFault{number: 100}}, nil)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
			ctx := t.Context()
			r.WithEventFeed(caughtUpFeed())
			if err := r.Repair(ctx); err != nil {
				t.Fatalf("the cold start: %v", err)
			}
			oweListedWindowRepairs(t, r, fake, windowRepairMarker, 100, 101)
			owedAt := func() time.Time {
				t.Helper()
				var at time.Time
				if err := r.pool.QueryRow(ctx, `select owed_at from merge_window_repairs where repo = 'acme/widgets' and number = 100`).Scan(&at); err != nil {
					t.Fatalf("read #100's repair: %v", err)
				}
				return at
			}
			before := owedAt()
			row.fault(t, r)
			var logs logtest.Buffer
			r.logger = slog.New(slog.NewJSONHandler(&logs, nil))
			if err := r.Repair(ctx); err != nil {
				t.Fatalf("the repair pass: %v", err)
			}
			var read bool
			if err := r.pool.QueryRow(ctx, `select mergeable_read_at is not null from pull_request_window_facts
				where repo = 'acme/widgets' and number = 100`).Scan(&read); err != nil || !read {
				t.Fatalf("control: #100's facts did not commit before the rest of its read failed: %t, %v", read, err)
			}
			owed := windowOwed(t, ctx, r.pool)
			if !slices.Equal(owed, []int{100}) {
				t.Errorf("the repairs of %v are owed, want #100's alone", owed)
			}
			if slices.Contains(owed, 100) {
				if after := owedAt(); !after.Equal(before) {
					t.Fatalf("control: the pass owed #100's read again (owed at %s, then %s), so no write of the repair failed", before, after)
				}
			}
			if left, want := windowLeft(t, &logs), [][]string{{windowLeftFailed}}; !slices.EqualFunc(left, want, slices.Equal[[]string]) {
				t.Errorf("the repair pass logged left %q, want %q", left, want)
			}
		})
	}
}

// TestAnUnansweredRepairReadIsLeftFailed: a repair read whose answer leaves out #100's alias,
// with no error that names it, leaves #100's repair owed, and the pass lists the failed read in
// left, as it does for a read GitHub refuses.
//
// Fails where only a read that returned an error is listed in left.
func TestAnUnansweredRepairReadIsLeftFailed(t *testing.T) {
	t.Parallel()
	r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
	ctx := t.Context()
	r.WithEventFeed(caughtUpFeed())
	if err := r.Repair(ctx); err != nil {
		t.Fatalf("the cold start: %v", err)
	}
	oweListedWindowRepairs(t, r, fake, windowRepairMarker, 100)
	fake.mu.Lock()
	fake.omitDirect = map[int]bool{100: true}
	fake.mu.Unlock()
	var logs logtest.Buffer
	r.logger = slog.New(slog.NewJSONHandler(&logs, nil))
	if err := r.Repair(ctx); err != nil {
		t.Fatalf("the repair pass: %v", err)
	}
	if owed := windowOwed(t, ctx, r.pool); !slices.Equal(owed, []int{100}) {
		t.Errorf("the repairs of %v are owed, want #100's", owed)
	}
	if left, want := windowLeft(t, &logs), [][]string{{windowLeftFailed}}; !slices.EqualFunc(left, want, slices.Equal[[]string]) {
		t.Errorf("the repair pass logged left %q, want %q", left, want)
	}
}

// TestAMergeableWriteOfTheReleaseBeforeHidesNoRepair: during a rollout the release before this
// one still applies events. Each repair it owes is an upsert (older is its statement) that adds a
// microsecond to the owed time of a row already there and, for its reason "mergeable", which it
// owes on each open pull request whose mergeable answer it lacks, replaces the row's reason, a
// real one too. Nothing owes that answer any more, so a row only the release before wrote with
// reason "mergeable" makes no pull request unread. That reason can hide a real repair, so the
// repair pass reads every row: in each case it reads #7 once and ends the row. Every other row
// makes #7 unread from its own time: a real repair only the release before wrote, also after this
// release owes a repair over it (the row keeps its first time, a microsecond later, and its
// reason), and a repair this release owes that the release before then wrote over. A repair this
// release owes over a "mergeable" row only the release before wrote is owed from its own time,
// with its own reason.
//
// Fails where this release owes every row whatever wrote it (the release before's "mergeable" row
// makes #7 unread), where the repair pass passes over a row for its reason (a real repair the
// release before wrote over with "mergeable" is never read), where a new repair over a real one
// restarts its time (#7 is not unread), where this release tells the rows apart by their reason
// alone (the release before's write hides this release's repair), or where a new repair over a
// "mergeable" row keeps that row's time and reason (#7 is unread at once).
func TestAMergeableWriteOfTheReleaseBeforeHidesNoRepair(t *testing.T) {
	t.Parallel()
	const older = `insert into merge_window_repairs (repo, number, reason, owed_at)
		values ('acme/widgets', 7, $2, clock_timestamp() - $1::interval)
		on conflict (repo, number) do update set owed_at = merge_window_repairs.owed_at + interval '1 microsecond',
			reason = case when excluded.reason = 'mergeable' then excluded.reason else merge_window_repairs.reason end`
	type write = func(context.Context, *WindowReconcile) error
	past := mergewindow.GitHubReadBound + time.Minute
	olderWrite := func(reason string, age time.Duration) write {
		return func(ctx context.Context, r *WindowReconcile) error {
			_, err := r.pool.Exec(ctx, older, age, reason)
			return err
		}
	}
	oweMarker := func(ctx context.Context, r *WindowReconcile) error {
		return oweWindowRepair(ctx, r.pool, "acme/widgets", 7, windowRepairMarker)
	}
	agePastTheBound := func(ctx context.Context, r *WindowReconcile) error {
		_, err := r.pool.Exec(ctx, `update merge_window_repairs set owed_at = clock_timestamp() - $1::interval
			where repo = 'acme/widgets' and number = 7`, past)
		return err
	}
	for _, tc := range []struct {
		name       string
		writes     []write
		unread     bool
		reason     string
		keepsFirst bool
	}{
		{"the release before's write over this release's repair", []write{oweMarker, agePastTheBound, olderWrite("mergeable", 0)}, true, "mergeable", false},
		{"the release before's own row", []write{olderWrite("mergeable", past), olderWrite("mergeable", 0)}, false, "mergeable", false},
		{"the release before's own repair of a reason this release owes", []write{olderWrite(windowRepairHeadMoved, past)}, true, windowRepairHeadMoved, false},
		{"this release's repair over the release before's real repair", []write{olderWrite(windowRepairHeadMoved, past), oweMarker}, true, windowRepairHeadMoved, true},
		{"a real repair the release before wrote over with mergeable", []write{olderWrite(windowRepairHeadMoved, past), olderWrite("mergeable", 0)}, false, "mergeable", false},
		{"this release's repair over the release before's mergeable row", []write{olderWrite("mergeable", past), oweMarker}, false, windowRepairMarker, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
			ctx := t.Context()
			r.WithEventFeed(caughtUpFeed())
			if err := r.Repair(ctx); err != nil {
				t.Fatalf("the cold start: %v", err)
			}
			fake.mu.Lock()
			fake.direct[7] = windowTestPull(7, "main")
			fake.mu.Unlock()
			var times []time.Time
			var reason string
			for _, write := range tc.writes {
				if err := write(ctx, r); err != nil {
					t.Fatal(err)
				}
				var at time.Time
				if err := r.pool.QueryRow(ctx, `select owed_at, reason from merge_window_repairs
					where repo = 'acme/widgets' and number = 7`).Scan(&at, &reason); err != nil {
					t.Fatal(err)
				}
				times = append(times, at)
			}
			owedAt := times[len(times)-1]
			if reason != tc.reason {
				t.Errorf("#7's repair row has the reason %q, want %q", reason, tc.reason)
			}
			if first := times[0].Add(time.Duration(len(times)-1) * time.Microsecond); tc.keepsFirst && !owedAt.Equal(first) {
				t.Errorf("#7's repair row is owed since %v, want its first time a microsecond later for each later write, %v", owedAt, first)
			}
			s, err := windowAttributor().LoadWindowSnapshot(ctx, r.pool, "acme/widgets", windowSnapshotNow(t, ctx, r.pool))
			if err != nil {
				t.Fatal(err)
			}
			i := slices.IndexFunc(s.PullRequests, func(p mergewindow.PullRequest) bool { return p.Number == 7 })
			if i < 0 {
				t.Fatalf("#7 is not in the snapshot: %+v", s.PullRequests)
			}
			switch since := s.PullRequests[i].ReadOwedSince; {
			case tc.unread && (since == nil || !since.Equal(owedAt)):
				t.Errorf("#7 owes a read since %v, want since its repair's time %v, past the bound", since, owedAt)
			case !tc.unread && since != nil:
				t.Errorf("#7 owes a read since %v (its repair row's time is %v), want none", since, owedAt)
			}
			before := windowGitHubReadsOf(fake).direct
			if err := r.Repair(ctx); err != nil {
				t.Fatalf("the repair pass: %v", err)
			}
			if direct := windowGitHubReadsOf(fake).direct - before; direct != 1 {
				t.Errorf("the repair pass made %d direct reads, want 1", direct)
			}
			if left := windowOwed(t, ctx, r.pool); len(left) != 0 {
				t.Errorf("after the repair pass the repair rows of %v are left, want none", left)
			}
		})
	}
}
