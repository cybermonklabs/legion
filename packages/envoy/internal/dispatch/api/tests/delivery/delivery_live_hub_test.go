//go:build testhooks

package delivery_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/delivery/deliverytest"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/horizontest"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func newClockedHubRig(t *testing.T, clock *testserver.FakeHubClock) *testserver.HubRig {
	t.Helper()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{})
	return testserver.HubOn(t, handler, database, deps, clock, nil)
}

func newMeasuredHubRig(t *testing.T, clock *testserver.FakeHubClock) *testserver.HubRig {
	t.Helper()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{})
	return testserver.HubOnStore(t, handler, database, deps, storetest.SecondProcess(t, database), clock, nil)
}

func newHeldHubClock() *testserver.FakeHubClock {
	fake := clocktest.Held()
	return &testserver.FakeHubClock{On: fake, Fake: fake}
}

func reconciledAt(at time.Time) func(core.DeliveryFreshnessHeardForTest) bool {
	return func(heard core.DeliveryFreshnessHeardForTest) bool {
		return core.DeliveryFreshnessHeardLastReconcileAtForTest(&heard) != nil && !core.DeliveryFreshnessHeardLastReconcileAtForTest(&heard).Before(at.Truncate(time.Microsecond))
	}
}

func upsertDeploy(t *testing.T, database *store.Store, id int64, head, done time.Time) {
	t.Helper()
	ctx := context.Background()
	success := delivery.DeliveryRunConclusionSuccess
	jobSuccess := delivery.DeliveryJobConclusionSuccess
	if err := delivery.UpsertRun(ctx, database.Pool, delivery.DeliveryRun{
		Repo: "acme/widgets", RunID: id, Kind: delivery.DeliveryRunKindDeploy, HeadSHA: "sha" + strconv.FormatInt(id, 10),
		HeadCommitAt: head, StartedAt: head, CompletedAt: &done, Conclusion: &success,
		URL: "https://github.com/acme/widgets/actions/runs/" + strconv.FormatInt(id, 10), HeadBranch: new("main"), Event: new("push"),
	}); err != nil {
		t.Fatalf("upsert deploy run %d: %v", id, err)
	}
	if err := delivery.UpsertRunJobs(ctx, database.Pool, "acme/widgets", id, nil, []delivery.DeliveryRunJob{
		{Repo: "acme/widgets", RunID: id, Name: "release / release", StartedAt: &head, CompletedAt: &done, Conclusion: &jobSuccess},
	}, delivery.ListedAfterEnd(nil)); err != nil {
		t.Fatalf("upsert deploy run %d's job: %v", id, err)
	}
}

func truncateChanges(t *testing.T, database *store.Store) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `truncate delivery_changes restart identity`); err != nil {
		t.Fatalf("truncate delivery_changes: %v", err)
	}
}

func latestChange(t *testing.T, database *store.Store) int64 {
	t.Helper()
	if _, err := delivery.DrainPending(context.Background(), database.Pool); err != nil {
		t.Fatalf("drain the change log's outbox: %v", err)
	}
	head, err := delivery.ChangesHead(context.Background(), database.Pool)
	if err != nil {
		t.Fatalf("read the newest change: %v", err)
	}
	return head.Seq
}

func TestAProductionJobFlipsTheWaitingPullRequestsItShips(t *testing.T) {
	t.Parallel()
	rig := testserver.NewStillHubRig(t, nil)
	apitest.SeedHubSettings(t, rig.Database)
	now := rig.Clock.Now()
	for n := 1; n <= 3; n++ {
		apitest.UpsertPR(t, rig.Database, apitest.HubPR(n, now.Add(-time.Duration(10-n)*time.Hour)))
	}
	head, started := now.Add(-5*time.Hour), now.Add(-4*time.Hour)
	if err := delivery.UpsertRun(t.Context(), rig.Database.Pool, delivery.DeliveryRun{
		Repo: "acme/widgets", RunID: 300, Kind: delivery.DeliveryRunKindDeploy, HeadSHA: "sha300",
		HeadCommitAt: head, StartedAt: started, URL: "https://github.com/acme/widgets/actions/runs/300",
		HeadBranch: new("main"), Event: new("push"),
	}); err != nil {
		t.Fatalf("upsert the running deploy: %v", err)
	}
	if err := delivery.UpsertRunJobs(t.Context(), rig.Database.Pool, "acme/widgets", 300, nil, []delivery.DeliveryRunJob{
		{Repo: "acme/widgets", RunID: 300, Name: "release / release", StartedAt: &started},
	}, delivery.ListedWhileRunning()); err != nil {
		t.Fatalf("upsert the running production job: %v", err)
	}
	conn := testserver.NewFakeLiveConn()
	rig.Hub.Subscribe(conn, testserver.SubscribeFrame("p", testserver.PresetView(core.DeliveryLiveTimelineForTest, 7, "")))
	snapshot := conn.Snapshot(t, "p")
	rig.SettlePastQuiet(t)

	done := now.Add(-3 * time.Hour)
	success := delivery.DeliveryJobConclusionSuccess
	if err := delivery.UpsertRunJobs(t.Context(), rig.Database.Pool, "acme/widgets", 300, nil, []delivery.DeliveryRunJob{
		{Repo: "acme/widgets", RunID: 300, Name: "release / release", StartedAt: &started, CompletedAt: &done, Conclusion: &success},
	}, delivery.ListedWhileRunning()); err != nil {
		t.Fatalf("finish the production job: %v", err)
	}
	deliverytest.ShipAsALinearHistory(t, rig.Database.Pool)
	rig.PassQuiet(t)
	delta := conn.Delta(t, "p")
	if got := testserver.LiveUpsertIDs(t, delta, "prs"); !slices.Equal(got, []string{"acme/widgets#1", "acme/widgets#2", "acme/widgets#3"}) {
		t.Fatalf("the job's delta upserts %v, want the three pull requests run 300 ships", got)
	}
	if got := testserver.LiveUpsertIDs(t, delta, "runs"); !slices.Equal(got, []string{"300"}) {
		t.Fatalf("the job's delta upserts runs %v, want run 300", got)
	}
	testserver.RequireLandsOnRead(t, rig.Handler, rig.Database, core.DeliveryLiveTimelineForTest, snapshot.Body, delta, "")
}

func TestAPRChecksRunMarksOnlyPipelineViews(t *testing.T) {
	t.Parallel()
	rig := testserver.NewStillHubRig(t, nil)
	apitest.SeedHubSettings(t, rig.Database)
	conn := testserver.NewFakeLiveConn()
	rig.Hub.Subscribe(conn, testserver.SubscribeFrame("t", testserver.PresetView(core.DeliveryLiveTimelineForTest, 7, "")))
	rig.Hub.Subscribe(conn, testserver.SubscribeFrame("m", testserver.PresetView(core.DeliveryLiveMeasuresForTest, 7, "")))
	rig.Hub.Subscribe(conn, testserver.SubscribeFrame("p", testserver.LivePipelineView(nil)))
	conn.FirstSnapshots(t, "t", "m", "p")

	rig.SettlePastQuiet(t)
	start := rig.Mark()
	now := rig.Clock.Now()
	started, done := now.Add(-time.Hour), now.Add(-50*time.Minute)
	success := delivery.DeliveryRunConclusionSuccess
	if err := delivery.UpsertRun(t.Context(), rig.Database.Pool, delivery.DeliveryRun{
		Repo: "acme/widgets", RunID: 400, Kind: delivery.DeliveryRunKindPRChecks, HeadSHA: "sha400",
		HeadCommitAt: started, StartedAt: started, CompletedAt: &done, Conclusion: &success,
		URL: "https://github.com/acme/widgets/actions/runs/400", HeadBranch: new("feature"), Event: new("pull_request"),
	}); err != nil {
		t.Fatalf("upsert the PR-checks run: %v", err)
	}
	rig.PassQuiet(t)
	if delta := conn.Delta(t, "p"); len(delta.Set) == 0 {
		t.Fatalf("the pipeline delta sets nothing: %+v", delta)
	}
	rig.RequireNothingSentPastQuiet(t, conn, "the pipeline's delta")
	if n := rig.Count(start, func(note core.DeliveryHubNoteForTest) bool {
		return core.DeliveryHubNoteWhatForTest(&note) == "recompute begin" && !strings.HasPrefix(core.DeliveryHubNoteViewForTest(&note), core.DeliveryLivePipelineForTest)
	}); n != 0 {
		t.Fatalf("a PR-checks run recomputed %d timeline or measures views, want only the pipeline view", n)
	}
}

func TestASessionGroupEditReachesEveryView(t *testing.T) {
	t.Parallel()
	rig := testserver.NewStillHubRig(t, nil)
	apitest.SeedHubSettings(t, rig.Database)
	pr := apitest.HubPR(1, rig.Clock.Now().Add(-3*time.Hour))
	pr.Sessions = []string{"s-1"}
	apitest.UpsertPR(t, rig.Database, pr)
	conn := testserver.NewFakeLiveConn()
	rig.Hub.Subscribe(conn, testserver.SubscribeFrame("t", testserver.PresetView(core.DeliveryLiveTimelineForTest, 7, "")))
	rig.Hub.Subscribe(conn, testserver.SubscribeFrame("m", testserver.PresetView(core.DeliveryLiveMeasuresForTest, 7, "")))
	rig.Hub.Subscribe(conn, testserver.SubscribeFrame("p", testserver.LivePipelineView(nil)))
	conn.FirstSnapshots(t, "t", "m", "p")
	rig.SettlePastQuiet(t)

	start := rig.Mark()
	createSessionGroup(t, rig.Database, "Night shift", "s-1")
	rig.PassQuiet(t)
	delta := conn.Delta(t, "t")
	if got := testserver.LiveUpsertIDs(t, delta, "session_groups"); len(got) != 1 {
		t.Fatalf("the timeline's delta upserts session groups %v, want the new group", got)
	}
	rig.WaitFor(t, start, "the measures view's recompute", func(note core.DeliveryHubNoteForTest) bool {
		return core.DeliveryHubNoteWhatForTest(&note) == "recompute end" && strings.HasPrefix(core.DeliveryHubNoteViewForTest(&note), core.DeliveryLiveMeasuresForTest)
	})
	rig.WaitFor(t, start, "the pipeline view's recompute", func(note core.DeliveryHubNoteForTest) bool {
		return core.DeliveryHubNoteWhatForTest(&note) == "recompute end" && strings.HasPrefix(core.DeliveryHubNoteViewForTest(&note), core.DeliveryLivePipelineForTest)
	})
}

func TestAResetChangeLogIsCaughtAndEveryViewRecomputed(t *testing.T) {
	t.Parallel()
	rig := testserver.NewStillHubRig(t, nil)
	apitest.SeedHubSettings(t, rig.Database)
	now := rig.Clock.Now()
	for n := 1; n <= 40; n++ {
		apitest.UpsertPR(t, rig.Database, apitest.HubPR(n, now.Add(-time.Duration(100+n)*time.Hour)))
	}
	if seq := latestChange(t, rig.Database); seq < 40 {
		t.Fatalf("changes before the reset reach seq %d, want at least 40", seq)
	}
	conn := testserver.NewFakeLiveConn()
	rig.Hub.Subscribe(conn, testserver.SubscribeFrame("t", testserver.PresetView(core.DeliveryLiveTimelineForTest, 7, "")))
	rig.Hub.Subscribe(conn, testserver.SubscribeFrame("m", testserver.MeasuresRange(time.Date(2024, 6, 1, 0, 0, 0, 0, time.UTC), time.Date(2024, 6, 8, 0, 0, 0, 0, time.UTC), "")))
	timeline := conn.FirstSnapshots(t, "t", "m")["t"].Body
	rig.SettlePastQuiet(t)

	truncateChanges(t, rig.Database)
	start := rig.Mark()
	apitest.UpsertPR(t, rig.Database, apitest.HubPR(41, rig.Clock.Now().Add(-time.Hour)))
	testwait.Until(t, "the hub's change cursor to come down to 1, the reset log's one change (where it stands)", func() (int64, bool) {
		seq := rig.ChangeCursor()
		return seq, seq == 1
	})
	rig.PassQuiet(t)
	delta := conn.Delta(t, "t")
	if got := testserver.LiveUpsertIDs(t, delta, "prs"); !slices.Contains(got, "acme/widgets#41") {
		t.Fatalf("after the reset the delta upserts %v, want acme/widgets#41", got)
	}
	timeline = testserver.RequireLandsOnRead(t, rig.Handler, rig.Database, core.DeliveryLiveTimelineForTest, timeline, delta, "")
	rig.WaitFor(t, start, "the measures view's recompute", func(note core.DeliveryHubNoteForTest) bool {
		return core.DeliveryHubNoteWhatForTest(&note) == "recompute begin" && strings.HasPrefix(core.DeliveryHubNoteViewForTest(&note), core.DeliveryLiveMeasuresForTest)
	})
	if seq := rig.ChangeCursor(); seq != 1 {
		t.Fatalf("the hub's change cursor after the reset = %d, want 1", seq)
	}

	apitest.UpsertPR(t, rig.Database, apitest.HubPR(42, rig.Clock.Now().Add(-50*time.Minute)))
	rig.PassQuiet(t)
	timeline = testserver.RequireLandsOnRead(t, rig.Handler, rig.Database, core.DeliveryLiveTimelineForTest, timeline, conn.Delta(t, "t"), "")
	if seq := rig.ChangeCursor(); seq != 2 {
		t.Fatalf("the hub's change cursor = %d, want 2", seq)
	}
	truncateChanges(t, rig.Database)
	start = rig.Mark()
	merged := rig.Clock.Now().Add(-30 * time.Minute)
	if _, err := rig.Database.Pool.Exec(t.Context(), `
		insert into delivery_pull_requests (repo, number, title, url, author, created_at, merged_at)
		select 'acme/widgets', n, 'feat: change ' || n, 'https://github.com/acme/widgets/pull/' || n, 'octocat', $1::timestamptz, $1::timestamptz
		from generate_series(43, 45) n
	`, merged); err != nil {
		t.Fatalf("merge three pull requests in one commit: %v", err)
	}
	rig.PassQuiet(t)
	delta = conn.Delta(t, "t")
	if got := slices.Sorted(slices.Values(testserver.LiveUpsertIDs(t, delta, "prs"))); !slices.Equal(got, []string{"acme/widgets#43", "acme/widgets#44", "acme/widgets#45"}) {
		t.Fatalf("after the second reset the delta upserts %v, want the three merges", got)
	}
	testserver.RequireLandsOnRead(t, rig.Handler, rig.Database, core.DeliveryLiveTimelineForTest, timeline, delta, "")
	rig.WaitFor(t, start, "the measures view's recompute after the second reset", func(note core.DeliveryHubNoteForTest) bool {
		return core.DeliveryHubNoteWhatForTest(&note) == "recompute begin" && strings.HasPrefix(core.DeliveryHubNoteViewForTest(&note), core.DeliveryLiveMeasuresForTest)
	})
	if seq := rig.ChangeCursor(); seq != 3 {
		t.Fatalf("the hub's change cursor after the second reset = %d, want 3", seq)
	}
}

func TestResumeWithRevsGetsOnlyWhatChanged(t *testing.T) {
	t.Parallel()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{})
	apitest.SeedHubSettings(t, database)
	clock := testserver.NewStillHubClock()
	now := clock.Now()
	for n := 1; n <= 4; n++ {
		apitest.UpsertPR(t, database, apitest.HubPR(n, now.Add(-time.Duration(10*n)*time.Hour)))
	}
	first := testserver.HubOn(t, handler, database, deps, clock, nil)
	conn := testserver.NewFakeLiveConn()
	view := testserver.TimelineRange(now.Add(-7*24*time.Hour), now, "")
	first.Hub.Subscribe(conn, testserver.SubscribeFrame("t", view))
	snapshot := conn.Snapshot(t, "t")
	first.Stop()
	changed := apitest.HubPR(2, now.Add(-20*time.Hour))
	changed.Title = "feat: a title the page has not seen"
	apitest.UpsertPR(t, database, changed)
	apitest.UpsertPR(t, database, apitest.HubPR(5, now.Add(-time.Hour)))

	second := testserver.HubOn(t, handler, database, deps, clock, nil)
	resumed := testserver.NewFakeLiveConn()
	frame := testserver.SubscribeFrame("t", view)
	frame.Resume = &core.DeliveryLiveResume{Seq: snapshot.Seq, Revs: snapshot.Revs}
	second.Hub.Subscribe(resumed, frame)
	delta := resumed.Delta(t, "t")
	if got := testserver.LiveUpsertIDs(t, delta, "prs"); !slices.Equal(got, []string{"acme/widgets#2", "acme/widgets#5"}) {
		t.Fatalf("the resume's delta upserts %v, want the two pull requests that changed", got)
	}
	testserver.RequireLandsOnRead(t, handler, database, core.DeliveryLiveTimelineForTest, snapshot.Body, delta, "")
}

// The hub's cursor decides where the first subscribe's snapshot stands, and nothing of the hub
// runs until that subscribe starts its generation (deliveryHub.Subscribe), so the cursor is read
// after the prune below and stands on a kept change, with no catch-up racing it. A
// catch-up that found its own cursor row gone would read the log as reset (catchUpChanges); a
// recompute that read across a reset keeps no change position (recompute); and the snapshot would
// then stand at 0, before the oldest kept change, so the second resume below would be answered
// with a snapshot of its own rather than with the nothing this test is about. The listener here
// reaches no connection, so every catch-up is this test's own, and one of them runs inside the
// first recompute's read.
func TestResumeFromBeforeTheKeptDayGetsASnapshot(t *testing.T) {
	t.Parallel()
	var drove sync.Once
	rig := testserver.NewStillHubRig(t, func(hub *core.DeliveryHubForTest) {
		(*core.DeliveryHubDialForTest(hub)) = func(context.Context) (*pgx.Conn, error) { return nil, context.DeadlineExceeded }
		observe := (*core.DeliveryHubObserveForTest(hub))
		(*core.DeliveryHubObserveForTest(hub)) = func(note core.DeliveryHubNoteForTest) {
			observe(note)
			if core.DeliveryHubNoteWhatForTest(&note) == "recompute position" {
				drove.Do(core.DeliveryHubCatchUpNowFuncForTest(hub))
			}
		}
	})
	apitest.SeedHubSettings(t, rig.Database)
	now := rig.Clock.Now()
	for n := 1; n <= 3; n++ {
		apitest.UpsertPR(t, rig.Database, apitest.HubPR(n, now.Add(-time.Duration(n)*time.Hour)))
	}
	if _, err := rig.Database.Pool.Exec(t.Context(), `update delivery_changes set at = now() - interval '2 days' where seq <= 2`); err != nil {
		t.Fatalf("age the first changes: %v", err)
	}
	if _, err := delivery.PruneChanges(t.Context(), rig.Database.Pool); err != nil {
		t.Fatalf("prune the change log: %v", err)
	}
	conn := testserver.NewFakeLiveConn()
	frame := testserver.SubscribeFrame("t", testserver.PresetView(core.DeliveryLiveTimelineForTest, 7, ""))
	frame.Resume = &core.DeliveryLiveResume{Seq: "1", Revs: core.DeliveryLiveRevs{
		Items: map[string]map[string]string{}, Maps: map[string]map[string]string{},
		Counts: map[string]map[string]map[string]string{}, Fields: map[string]string{},
	}}
	rig.Hub.Subscribe(conn, frame)
	snapshot := conn.Snapshot(t, "t")
	apitest.RequireSameBody(t, "a resume from before the kept day", snapshot.Body, testserver.FreshViewBody(t, rig.Handler, rig.Database, core.DeliveryLiveTimelineForTest, snapshot.Body, ""))

	oldest, err := delivery.OldestChangeSeq(t.Context(), rig.Database.Pool)
	if err != nil {
		t.Fatalf("read the oldest kept change: %v", err)
	}
	if seq, err := strconv.ParseInt(snapshot.Seq, 10, 64); err != nil || seq < oldest {
		t.Fatalf("the snapshot stands at change %q, want one the log still keeps (from %d)", snapshot.Seq, oldest)
	}
	rig.SettlePastQuiet(t)

	kept := testserver.NewFakeLiveConn()
	frame.Sub, frame.Resume = "u", &core.DeliveryLiveResume{Seq: snapshot.Seq, Revs: snapshot.Revs}
	rig.Hub.Subscribe(kept, frame)
	kept.Freshness(t, "the verdict for a resume with nothing to catch up")
	rig.RequireNothingSentPastQuiet(t, kept, "a resume from the change the view's body reflects")
}

// TestAHubThatReadNothingForADayCatchesUpWhatThePruneTook: a hub that has read nothing of the
// change log for longer than its retention (a catch-up failing for a day; here no listener wakes
// it) finds the change its cursor rests on pruned, and with it a merge in its view's window that
// it never read. It reads the log as lost and recomputes every view, so the merge reaches the
// view. Read as a change pruned in its time, the cursor would read only the change the prune kept
// after it, which touches no timeline, and the view would never learn of the merge.
func TestAHubThatReadNothingForADayCatchesUpWhatThePruneTook(t *testing.T) {
	t.Parallel()
	rig := testserver.NewHubRig(t, func(hub *core.DeliveryHubForTest) {
		(*core.DeliveryHubDialForTest(hub)) = func(context.Context) (*pgx.Conn, error) { return nil, context.DeadlineExceeded }
	})
	apitest.SeedHubSettings(t, rig.Database)
	now := rig.Clock.Now()
	apitest.UpsertPR(t, rig.Database, apitest.HubPR(1, now.Add(-2*time.Hour)))
	conn := testserver.NewFakeLiveConn()
	rig.Hub.Subscribe(conn, testserver.SubscribeFrame("t", testserver.PresetView(core.DeliveryLiveTimelineForTest, 7, "")))
	conn.Snapshot(t, "t")
	if rig.ChangeCursor() == 0 {
		t.Fatal("the hub's cursor rests on no change")
	}
	apitest.UpsertPR(t, rig.Database, apitest.HubPR(2, now.Add(-time.Hour)))
	if _, err := rig.Database.Pool.Exec(t.Context(), `update delivery_changes set at = now() - interval '2 days'`); err != nil {
		t.Fatalf("age the change log by two days: %v", err)
	}
	if _, err := delivery.PruneChanges(t.Context(), rig.Database.Pool); err != nil {
		t.Fatalf("prune the change log: %v", err)
	}
	if _, err := rig.Database.Pool.Exec(t.Context(), `insert into delivery_changes (kind, repo, ref) values ('issue_filings', 'NONE', 'NONE-1')`); err != nil {
		t.Fatalf("log a change after the prune: %v", err)
	}
	var recordedAt time.Time
	if err := rig.Database.Pool.QueryRow(t.Context(), `select now() - interval '25 hours'`).Scan(&recordedAt); err != nil {
		t.Fatalf("read the database's clock: %v", err)
	}
	core.DeliveryHubMuForTest(rig.Hub).Lock()
	lastRead := now.Add(-25 * time.Hour)
	core.HubGenerationChangeForTest(core.DeliveryHubGenerationForTest(rig.Hub)).At, core.HubGenerationChangeForTest(core.DeliveryHubGenerationForTest(rig.Hub)).ReadAt = &recordedAt, lastRead
	epoch := core.HubGenerationEpochForTest(core.DeliveryHubGenerationForTest(rig.Hub))
	core.DeliveryHubMuForTest(rig.Hub).Unlock()
	core.DeliveryHubCatchUpNowForTest(rig.Hub)
	core.DeliveryHubMuForTest(rig.Hub).Lock()
	resets := core.HubGenerationEpochForTest(core.DeliveryHubGenerationForTest(rig.Hub)) - epoch
	core.DeliveryHubMuForTest(rig.Hub).Unlock()
	if resets != 1 {
		t.Fatalf("the catch-up after a day with no read counted %d resets of the log, want 1: it read past the merge the prune took as a change pruned in its time", resets)
	}
	if got := testserver.LiveUpsertIDs(t, conn.Delta(t, "t"), "prs"); !slices.Contains(got, "acme/widgets#2") {
		t.Fatalf("after a day with no read the delta upserts %v, want acme/widgets#2, the merge the prune took", got)
	}
}

func TestAReconnectCatchesUpWhatTheListenerMissed(t *testing.T) {
	t.Parallel()
	var blind atomic.Bool
	var dials apitest.ListenerDials
	rig := testserver.NewStillHubRig(t, func(hub *core.DeliveryHubForTest) {
		dial := (*core.DeliveryHubDialForTest(hub))
		(*core.DeliveryHubDialForTest(hub)) = dials.Wrap(func(ctx context.Context) (*pgx.Conn, error) {
			if blind.Load() {
				return nil, context.DeadlineExceeded
			}
			return dial(ctx)
		})
		(*core.DeliveryHubBackoffForTest(hub)) = func(int) time.Duration { return 50 * time.Millisecond }
	})
	apitest.SeedHubSettings(t, rig.Database)
	conn := testserver.NewFakeLiveConn()
	rig.Hub.Subscribe(conn, testserver.SubscribeFrame("t", testserver.PresetView(core.DeliveryLiveTimelineForTest, 7, "")))
	snapshot := conn.Snapshot(t, "t")
	rig.WaitFor(t, 0, "the listener's first connection", func(note core.DeliveryHubNoteForTest) bool {
		return core.DeliveryHubNoteWhatForTest(&note) == "connected"
	})
	rig.SettlePastQuiet(t)

	blind.Store(true)
	apitest.TerminateListener(t, rig.Database, &dials)
	apitest.UpsertPR(t, rig.Database, apitest.HubPR(1, rig.Clock.Now().Add(-time.Hour)))
	merge := latestChange(t, rig.Database)
	var listening int
	if err := rig.Database.Pool.QueryRow(t.Context(), `select count(*) from pg_stat_activity where pid = any($1)`, dials.Pids()).Scan(&listening); err != nil {
		t.Fatalf("count the listener's backends: %v", err)
	}
	cursor, owes := rig.ChangeCursor(), rig.IntakeOwes()
	if listening != 0 || cursor >= merge || owes != "" {
		t.Fatalf("while the listener is blind: %d of its backends connected, the hub's change cursor at %d with the merge at %d, the intake owes %q; want no backend, the cursor below the merge and nothing owed", listening, cursor, merge, owes)
	}
	conn.Empty(t, "a merge the listener could not hear")
	reconnecting := rig.Mark()
	blind.Store(false)
	rig.WaitFor(t, reconnecting, "the listener's reconnection", testserver.NoteIs("connected"))
	if seq := rig.ChangeCursor(); seq < merge {
		t.Fatalf("the hub's change cursor once the listener reconnected = %d, want the merge's %d, which the reconnection's catch-up reads", seq, merge)
	}
	rig.Clock.Advance(core.ViewQuietForTest)
	delta := conn.Delta(t, "t")
	if got := testserver.LiveUpsertIDs(t, delta, "prs"); !slices.Equal(got, []string{"acme/widgets#1"}) {
		t.Fatalf("after the reconnection the delta upserts %v, want the merge it missed", got)
	}
	testserver.RequireLandsOnRead(t, rig.Handler, rig.Database, core.DeliveryLiveTimelineForTest, snapshot.Body, delta, "")
}

func patchHubIssue(t *testing.T, handler http.Handler, key string, patch map[string]any) {
	t.Helper()
	if response := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+key, patch, "alice"); response.Code != http.StatusOK {
		t.Fatalf("patch %s %v: status = %d, body = %s", key, patch, response.Code, response.Body.String())
	}
}

func prNaming(n int, merged time.Time, issue string) delivery.DeliveryPullRequest {
	pr := apitest.HubPR(n, merged)
	pr.IssueKey = &issue
	return pr
}

func seedHubComponents(t *testing.T, database *store.Store) {
	t.Helper()
	for _, statement := range []string{
		`insert into architecture_sources (project_key, id, repo, branch, installation_id, created_by)
			values ('HUB', 1, 'acme/hub', 'main', 1, '{"kind":"system","id":"test"}')`,
		`insert into architecture_snapshots (id, project_key, commit, files) values (901, 'HUB', 'c1', '{}')`,
		`insert into components (project_key, id, title, prose, parent, snapshot_id, source_id) values
			('HUB', 'platform', 'The platform', '', null, 901, 1), ('HUB', 'api', 'Public API', '', 'platform', 901, 1)`,
	} {
		if _, err := database.Pool.Exec(context.Background(), statement); err != nil {
			t.Fatalf("seed components: %v\n%s", err, statement)
		}
	}
}

func TestAnIssueTitleChangeReachesPagesThatNameTheIssue(t *testing.T) {
	t.Parallel()
	rig := testserver.NewStillHubRig(t, nil)
	apitest.SeedHubSettings(t, rig.Database)
	named := testserver.CreateHubIssue(t, rig.Handler, map[string]any{"title": "Ship widgets"})
	other := testserver.CreateHubIssue(t, rig.Handler, map[string]any{"title": "Tidy docs"})
	now := rig.Clock.Now()
	apitest.UpsertPR(t, rig.Database, prNaming(1, now.Add(-3*time.Hour), named))
	apitest.UpsertPR(t, rig.Database, prNaming(2, time.Date(2024, 6, 3, 12, 0, 0, 0, time.UTC), other))
	conn := testserver.NewFakeLiveConn()
	rig.Hub.Subscribe(conn, testserver.SubscribeFrame("names", testserver.PresetView(core.DeliveryLiveTimelineForTest, 7, "")))
	rig.Hub.Subscribe(conn, testserver.SubscribeFrame("other", testserver.TimelineRange(time.Date(2024, 6, 1, 0, 0, 0, 0, time.UTC), time.Date(2024, 6, 8, 0, 0, 0, 0, time.UTC), "")))
	held := conn.FirstSnapshots(t, "names", "other")["names"].Body

	rig.SettlePastQuiet(t)
	start := rig.Mark()
	patchHubIssue(t, rig.Handler, named, map[string]any{"title": "Ship the widgets"})
	rig.PassQuiet(t)
	delta := conn.EventDelta(t, rig.Database, "names")
	if got := liveMapValues(t, delta, "issue_titles"); got[named] != "Ship the widgets" {
		t.Fatalf("the delta's issue_titles = %v, want %s retitled", got, named)
	}
	testserver.RequireLandsOnRead(t, rig.Handler, rig.Database, core.DeliveryLiveTimelineForTest, held, delta, "")
	rig.RequireNothingSentPastQuiet(t, conn, "a title change the other page does not name")
	if n := rig.Count(start, func(note core.DeliveryHubNoteForTest) bool {
		return core.DeliveryHubNoteWhatForTest(&note) == "recompute begin" && strings.Contains(core.DeliveryHubNoteViewForTest(&note), "2024-06-01")
	}); n != 0 {
		t.Fatalf("a title change the other page does not name recomputed it %d times, want 0", n)
	}
}

func TestAParentsComponentChangeReachesPagesHoldingItsChildren(t *testing.T) {
	t.Parallel()
	rig := testserver.NewStillHubRig(t, nil)
	apitest.SeedHubSettings(t, rig.Database)
	parent := testserver.CreateHubIssue(t, rig.Handler, map[string]any{"title": "Platform work"})
	seedHubComponents(t, rig.Database)
	child := testserver.CreateHubIssue(t, rig.Handler, map[string]any{"title": "A child", "parent": parent})
	apitest.UpsertPR(t, rig.Database, prNaming(1, rig.Clock.Now().Add(-3*time.Hour), child))
	conn := testserver.NewFakeLiveConn()
	rig.Hub.Subscribe(conn, testserver.SubscribeFrame("t", testserver.PresetView(core.DeliveryLiveTimelineForTest, 7, "")))
	snapshot := conn.Snapshot(t, "t")
	rig.SettlePastQuiet(t)

	patchHubIssue(t, rig.Handler, parent, map[string]any{"components": map[string]any{"mode": "explicit", "ids": []string{"api"}}})
	rig.PassQuiet(t)
	delta := conn.EventDelta(t, rig.Database, "t")
	if got := testserver.LiveUpsertIDs(t, delta, "prs"); !slices.Equal(got, []string{"acme/widgets#1"}) {
		t.Fatalf("the parent's component change upserts %v, want the child's pull request", got)
	}
	testserver.RequireLandsOnRead(t, rig.Handler, rig.Database, core.DeliveryLiveTimelineForTest, snapshot.Body, delta, "")
}

// TestTheHubRecomputesAViewAgainAfterAnEventDuringItsRead: a view's first read finishes before an
// issue it shows is retitled, and the retitle's event reaches the hub while that recompute still
// holds no issue of the view's. The view is recomputed once more and its page gets the new title.
//
// The relay's feed stands before the view subscribes. The feed starts at the event log's newest id
// as the relay's start read finds it (firstRelayCursor), and that read runs on a goroutine of the
// hub's own (seedEvents), which nothing orders before the test's next write: a start read that a
// loaded machine schedules after the retitle starts the feed at the retitle, which then never
// arrives on it, and the view's second recompute is the feed's (applyFeed marks every view dirty)
// rather than the one the event heard during the read asks for (recheckHeardLocked).
func TestTheHubRecomputesAViewAgainAfterAnEventDuringItsRead(t *testing.T) {
	t.Parallel()
	reading := make(chan struct{})
	release := make(chan struct{})
	releaseOnce := sync.OnceFunc(func() { close(release) })
	var held atomic.Bool
	rig := testserver.NewStillHubRig(t, func(hub *core.DeliveryHubForTest) {
		observe := (*core.DeliveryHubObserveForTest(hub))
		(*core.DeliveryHubObserveForTest(hub)) = func(note core.DeliveryHubNoteForTest) {
			observe(note)
			if core.DeliveryHubNoteWhatForTest(&note) == "recompute read" && strings.HasPrefix(core.DeliveryHubNoteViewForTest(&note), core.DeliveryLiveTimelineForTest) && held.CompareAndSwap(false, true) {
				close(reading)
				<-release
			}
		}
	})
	testcleanup.Add(t, releaseOnce)
	apitest.SeedHubSettings(t, rig.Database)
	key := testserver.CreateHubIssue(t, rig.Handler, map[string]any{"title": "Ship widgets"})
	apitest.UpsertPR(t, rig.Database, prNaming(1, rig.Clock.Now().Add(-3*time.Hour), key))
	warm := testserver.NewFakeLiveConn()
	rig.Hub.Subscribe(warm, testserver.SubscribeFrame("m", testserver.PresetView(core.DeliveryLiveMeasuresForTest, 28, "")))
	warm.Snapshot(t, "m")
	rig.SettlePastQuiet(t)

	conn := testserver.NewFakeLiveConn()
	rig.Hub.Subscribe(conn, testserver.SubscribeFrame("t", testserver.PresetView(core.DeliveryLiveTimelineForTest, 7, "")))
	testwait.Receive(t, "the timeline view's first recompute, held between its read and its answer", reading)

	start := rig.Mark()
	patchHubIssue(t, rig.Handler, key, map[string]any{"title": "Ship the widgets"})
	var newest int64
	if err := rig.Database.Pool.QueryRow(t.Context(), `select max(id) from events`).Scan(&newest); err != nil {
		t.Fatalf("read the newest event: %v", err)
	}
	rig.WaitForEvent(t, start, "the retitle on the hub's feed", func(note core.DeliveryHubNoteForTest) bool {
		return core.DeliveryHubNoteWhatForTest(&note) == "event" && core.DeliveryHubNoteEventIDForTest(&note) == newest
	})
	releaseOnce()

	snapshot := conn.Snapshot(t, "t")
	var read struct {
		IssueTitles map[string]string `json:"issue_titles"`
	}
	if err := json.Unmarshal(snapshot.Body, &read); err != nil {
		t.Fatalf("decode the snapshot: %v", err)
	}
	if got := read.IssueTitles[key]; got != "Ship widgets" {
		t.Fatalf("the snapshot, read before the retitle, titles %s %q, want %q", key, got, "Ship widgets")
	}
	conn.Freshness(t, "the verdict after the timeline's first snapshot")
	rig.PassQuiet(t)
	delta := conn.Delta(t, "t")
	if got := liveMapValues(t, delta, "issue_titles"); got[key] != "Ship the widgets" {
		t.Fatalf("the delta's issue_titles = %v, want %s retitled", got, key)
	}
	testserver.RequireLandsOnRead(t, rig.Handler, rig.Database, core.DeliveryLiveTimelineForTest, snapshot.Body, delta, "")
}

// TestASessionWriteDuringAViewsReadThatItsAnswerDoesNotShowRecomputesNothing: a session's event
// reaches the hub while a view's first recompute holds its read, and that read's answer shows no
// such session, so the view is not recomputed again.
func TestASessionWriteDuringAViewsReadThatItsAnswerDoesNotShowRecomputesNothing(t *testing.T) {
	t.Parallel()
	reading := make(chan struct{})
	release := make(chan struct{})
	releaseOnce := sync.OnceFunc(func() { close(release) })
	var held atomic.Bool
	rig := testserver.NewStillHubRig(t, func(hub *core.DeliveryHubForTest) {
		observe := (*core.DeliveryHubObserveForTest(hub))
		(*core.DeliveryHubObserveForTest(hub)) = func(note core.DeliveryHubNoteForTest) {
			observe(note)
			if core.DeliveryHubNoteWhatForTest(&note) == "recompute read" && strings.HasPrefix(core.DeliveryHubNoteViewForTest(&note), core.DeliveryLiveTimelineForTest) && held.CompareAndSwap(false, true) {
				close(reading)
				<-release
			}
		}
	})
	testcleanup.Add(t, releaseOnce)
	apitest.SeedHubSettings(t, rig.Database)
	key := testserver.CreateHubIssue(t, rig.Handler, map[string]any{"title": "Ship widgets"})
	apitest.UpsertPR(t, rig.Database, prNaming(1, rig.Clock.Now().Add(-3*time.Hour), key))
	warm := testserver.NewFakeLiveConn()
	rig.Hub.Subscribe(warm, testserver.SubscribeFrame("m", testserver.PresetView(core.DeliveryLiveMeasuresForTest, 28, "")))
	warm.Snapshot(t, "m")
	rig.SettlePastQuiet(t)

	conn := testserver.NewFakeLiveConn()
	rig.Hub.Subscribe(conn, testserver.SubscribeFrame("t", testserver.PresetView(core.DeliveryLiveTimelineForTest, 7, "")))
	testwait.Receive(t, "the timeline view's first recompute, held between its read and its answer", reading)

	start := rig.Mark()
	written := testserver.AppendHubEvent(t, rig, core.OwnerEventForTest(core.ProjectOwnerForTest("HUB"), "user_state.updated",
		model.Actor{Kind: "session", ID: "session-not-shown"}, model.UserStateEventPayload{}))
	rig.WaitForEvent(t, start, "the session's event on the hub's feed", func(note core.DeliveryHubNoteForTest) bool {
		return core.DeliveryHubNoteWhatForTest(&note) == "event" && core.DeliveryHubNoteEventIDForTest(&note) == written.ID
	})
	releaseOnce()

	snapshot := conn.Snapshot(t, "t")
	var read core.DeliveryTimelineWithMeasuresForTest
	if err := json.Unmarshal(snapshot.Body, &read); err != nil {
		t.Fatalf("decode the snapshot: %v", err)
	}
	if _, shown := read.SessionTitles["session-not-shown"]; shown {
		t.Fatalf("the snapshot's session_titles = %v, want the writing session not shown", read.SessionTitles)
	}
	conn.Freshness(t, "the verdict after the timeline's first snapshot")
	rig.RequireNothingSentPastQuiet(t, conn, "a session write the view's answer does not show")
	if n := rig.Count(start, testserver.RecomputeBegin("")); n != 0 {
		t.Fatalf("the session write during the read recomputed the view %d times more, want none", n)
	}
}

func unownedP0Fields(t *testing.T, body json.RawMessage, kind string) map[string]any {
	t.Helper()
	if kind == core.DeliveryLiveTimelineForTest {
		var timeline struct {
			Measures json.RawMessage `json:"measures"`
		}
		if err := json.Unmarshal(body, &timeline); err != nil {
			t.Fatalf("decode the timeline's measures: %v", err)
		}
		body = timeline.Measures
	}
	var decoded map[string]any
	if err := json.Unmarshal(body, &decoded); err != nil {
		t.Fatalf("decode the measures: %v", err)
	}
	return map[string]any{"unowned_p0": decoded["unowned_p0"], "status": decoded["status"]}
}

func unownedP0Keys(t *testing.T, body json.RawMessage, kind string) map[string]bool {
	t.Helper()
	keys := map[string]bool{}
	listed, _ := unownedP0Fields(t, body, kind)["unowned_p0"].([]any)
	for _, issue := range listed {
		if fields, ok := issue.(map[string]any); ok {
			if key, ok := fields["key"].(string); ok {
				keys[key] = true
			}
		}
	}
	return keys
}

func freshUnownedP0(t *testing.T, rig *testserver.HubRig, body json.RawMessage) map[string]bool {
	t.Helper()
	return unownedP0Keys(t, testserver.FreshViewBody(t, rig.Handler, rig.Database, core.DeliveryLiveMeasuresForTest, body, ""), core.DeliveryLiveMeasuresForTest)
}

// TestAnUnownedP0ChangeReachesEveryTimelineAndMeasuresView: each write that moves the unowned P0
// list reaches every timeline and measures view as one delta each, landing on a fresh measures read. The
// list holds an issue with no priority of its own whose parent is P0, so a child filed under the P0
// joins it, the parent's lowering to P1 takes the child off, and its raising to P0 again brings the
// child back. Each of those steps reads fresh first, so a build that reads the child's own
// priority alone fails there by name rather than wait for a delta it never sends.
func TestAnUnownedP0ChangeReachesEveryTimelineAndMeasuresView(t *testing.T) {
	t.Parallel()
	rig := testserver.NewStillHubRig(t, nil)
	apitest.SeedHubSettings(t, rig.Database)
	apitest.UpsertPR(t, rig.Database, apitest.HubPR(1, rig.Clock.Now().Add(-3*time.Hour)))
	seed := testserver.CreateHubIssue(t, rig.Handler, map[string]any{"title": "Raised later", "priority": 1})
	conn := testserver.NewFakeLiveConn()
	held, kinds := subscribeDeliveryViews(t, rig, conn)
	rig.SettlePastQuiet(t)
	var created, child string
	unownedNow := func(after string, want bool) {
		t.Helper()
		if got := freshUnownedP0(t, rig, held["m"])[child]; got != want {
			t.Fatalf("after %s, a fresh measures read lists %s, which has no priority of its own under %s, on unowned_p0: %t, want %t", after, child, seed, got, want)
		}
	}
	for _, step := range []struct {
		name string
		act  func()
	}{
		{"a P0 created", func() {
			created = testserver.CreateHubIssue(t, rig.Handler, map[string]any{"title": "Production is down", "priority": 0})
		}},
		{"a P0 claimed", func() {
			if response := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v1/issues/"+created+"/claim", map[string]any{}, "alice"); response.Code != http.StatusOK {
				t.Fatalf("claim: status = %d, body = %s", response.Code, response.Body.String())
			}
		}},
		{"a claimed P0 released", func() {
			if response := apitest.DispatchRequest(t, rig.Handler, http.MethodDelete, "/api/v1/issues/"+created+"/claim", nil, "alice"); response.Code != http.StatusOK {
				t.Fatalf("release: status = %d, body = %s", response.Code, response.Body.String())
			}
		}},
		{"a P0 closed", func() { patchHubIssue(t, rig.Handler, created, map[string]any{"status": "done"}) }},
		{"a P1 raised to P0", func() { patchHubIssue(t, rig.Handler, seed, map[string]any{"priority": 0}) }},
		{"a P0 routed", func() { patchHubIssue(t, rig.Handler, seed, map[string]any{"route": "role:reviewer"}) }},
		{"a routed P0 unrouted", func() { patchHubIssue(t, rig.Handler, seed, map[string]any{"route": ""}) }},
		{"a child with no priority filed under the P0", func() {
			child = testserver.CreateHubIssue(t, rig.Handler, map[string]any{"title": "Restore the failing service", "parent": seed})
			unownedNow("a child with no priority filed under the P0", true)
		}},
		{"a P0 lowered to P1", func() {
			patchHubIssue(t, rig.Handler, seed, map[string]any{"priority": 1})
			unownedNow("its parent lowered to P1", false)
		}},
		{"the P1 parent raised to P0 again", func() {
			patchHubIssue(t, rig.Handler, seed, map[string]any{"priority": 0})
			unownedNow("its parent raised to P0 again", true)
		}},
	} {
		step.act()
		rig.PassQuiet(t)
		for range 2 {
			delta, ok := conn.EventNext(t, rig.Database, "each view's delta after "+step.name).(core.DeliveryLiveDelta)
			if !ok {
				t.Fatalf("after %s: want a delta for each view", step.name)
			}
			kind := kinds[delta.Sub]
			applied := testserver.ApplyLiveDelta(t, kind, held[delta.Sub], delta)
			want := unownedP0Fields(t, testserver.FreshViewBody(t, rig.Handler, rig.Database, core.DeliveryLiveMeasuresForTest, applied, ""), core.DeliveryLiveMeasuresForTest)
			if got := unownedP0Fields(t, applied, kind); !reflect.DeepEqual(got, want) {
				t.Fatalf("after %s, %s's measures hold %v; a fresh read answers %v", step.name, delta.Sub, got, want)
			}
			held[delta.Sub] = applied
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestAnArchitectureSyncReachesEveryView(t *testing.T) {
	t.Parallel()
	rig := testserver.NewStillHubRig(t, nil)
	apitest.SeedHubSettings(t, rig.Database)
	testserver.CreateHubIssue(t, rig.Handler, map[string]any{"title": "Anything"})
	conn := testserver.NewFakeLiveConn()
	rig.Hub.Subscribe(conn, testserver.SubscribeFrame("t", testserver.PresetView(core.DeliveryLiveTimelineForTest, 7, "")))
	rig.Hub.Subscribe(conn, testserver.SubscribeFrame("m", testserver.MeasuresRange(time.Date(2024, 6, 1, 0, 0, 0, 0, time.UTC), time.Date(2024, 6, 8, 0, 0, 0, 0, time.UTC), "")))
	rig.Hub.Subscribe(conn, testserver.SubscribeFrame("p", testserver.LivePipelineView(nil)))
	conn.FirstSnapshots(t, "t", "m", "p")
	rig.SettlePastQuiet(t)
	start := rig.Mark()
	testserver.AppendHubEvent(t, rig, core.OwnerEventForTest(core.ProjectOwnerForTest("HUB"), "architecture.synced", model.Actor{Kind: "system", ID: "architecture-importer"}, model.ArchitectureSyncedEventPayload{Commit: "c2"}))
	rig.PassQuiet(t)
	for _, kind := range []string{core.DeliveryLiveTimelineForTest, core.DeliveryLiveMeasuresForTest, core.DeliveryLivePipelineForTest} {
		rig.WaitFor(t, start, "the "+kind+" view's recompute", func(note core.DeliveryHubNoteForTest) bool {
			return core.DeliveryHubNoteWhatForTest(&note) == "recompute begin" && strings.HasPrefix(core.DeliveryHubNoteViewForTest(&note), kind)
		})
	}
}

// TestAResetEventLogIsCaughtAndEveryViewRecomputed: the relay ends its feed when the event log is
// reset under its cursor, and the hub answers the closed feed by recomputing every view, which
// reads what the new log's events changed.
func TestAResetEventLogIsCaughtAndEveryViewRecomputed(t *testing.T) {
	t.Parallel()
	rig := testserver.NewStillHubRig(t, nil)
	apitest.SeedHubSettings(t, rig.Database)
	key := testserver.CreateHubIssue(t, rig.Handler, map[string]any{"title": "Ship widgets"})
	testserver.AppendHubEvents(t, rig, 299, core.OwnerEventForTest(core.ProjectOwnerForTest("HUB"), "user_state.updated", model.Actor{Kind: "user", ID: "alice"}, model.UserStateEventPayload{}))
	apitest.UpsertPR(t, rig.Database, prNaming(1, rig.Clock.Now().Add(-3*time.Hour), key))
	conn := testserver.NewFakeLiveConn()
	rig.Hub.Subscribe(conn, testserver.SubscribeFrame("t", testserver.PresetView(core.DeliveryLiveTimelineForTest, 7, "")))
	held := conn.Snapshot(t, "t").Body
	rig.SettlePastQuiet(t)

	firstReset := rig.Mark()
	if _, err := rig.Database.Pool.Exec(t.Context(), `truncate events restart identity cascade`); err != nil {
		t.Fatalf("truncate events: %v", err)
	}
	patchHubIssue(t, rig.Handler, key, map[string]any{"title": "Ship the widgets"})
	retitle := apitest.EventHead(t, rig.Database)
	rig.WaitForEvent(t, firstReset, fmt.Sprintf("the hub's view marked for the retitle (event %d): a feed taken after the reset whose head covers it, or the event itself", retitle), func(note core.DeliveryHubNoteForTest) bool {
		return (core.DeliveryHubNoteWhatForTest(&note) == "events seeded" || core.DeliveryHubNoteWhatForTest(&note) == "event") && core.DeliveryHubNoteEventIDForTest(&note) >= retitle
	})
	rig.PassQuiet(t)
	delta := conn.EventDelta(t, rig.Database, "t")
	if got := liveMapValues(t, delta, "issue_titles"); got[key] != "Ship the widgets" {
		t.Fatalf("after the event log's reset the delta's issue_titles = %v, want %s retitled", got, key)
	}
	held = testserver.RequireLandsOnRead(t, rig.Handler, rig.Database, core.DeliveryLiveTimelineForTest, held, delta, "")
	rig.WaitForEvent(t, firstReset, "the hub's event feed after the reset", func(note core.DeliveryHubNoteForTest) bool {
		return core.DeliveryHubNoteWhatForTest(&note) == "events seeded"
	})
	firstOfNewLog := apitest.EventHead(t, rig.Database)
	horizontest.PollInProcess(t, "the relay's cursor on the reset log's newest event", rig.Database, func() bool {
		return testserver.RelayPublished(rig.Relay) >= firstOfNewLog
	})

	reset := rig.Mark()
	if _, err := rig.Database.Pool.Exec(t.Context(), `
		truncate events restart identity cascade;
		update issues set title = 'Ship every widget' where key = '`+key+`';
		insert into events (project_key, seq, type, actor, payload, notify, created_at)
		select 'HUB', n, 'user_state.updated', '{"kind":"user","id":"alice"}', '{}', false, now() - interval '1 hour'
		from generate_series(1, 5) n;
		update projects set last_seq = 5 where key = 'HUB';
	`); err != nil {
		t.Fatalf("reset and refill the event log: %v", err)
	}
	rig.WaitForEvent(t, reset, "the hub losing its feed to the second reset", func(note core.DeliveryHubNoteForTest) bool {
		return core.DeliveryHubNoteWhatForTest(&note) == "feed closed"
	})
	rig.WaitForEvent(t, reset, "the hub's event feed after the second reset", func(note core.DeliveryHubNoteForTest) bool {
		return core.DeliveryHubNoteWhatForTest(&note) == "events seeded"
	})
	rig.PassQuiet(t)
	delta = conn.Delta(t, "t")
	if got := liveMapValues(t, delta, "issue_titles"); got[key] != "Ship every widget" {
		t.Fatalf("after the second reset the delta's issue_titles = %v, want %s retitled", got, key)
	}
	testserver.RequireLandsOnRead(t, rig.Handler, rig.Database, core.DeliveryLiveTimelineForTest, held, delta, "")
}

// TestEventsNoViewReadsRecomputeNothing: 500 events of a type no view reads, written without the
// broker as another task's would be, reach the hub on the relay's feed and mark no view.
func TestEventsNoViewReadsRecomputeNothing(t *testing.T) {
	t.Parallel()
	rig := testserver.NewStillHubRig(t, nil)
	apitest.SeedHubSettings(t, rig.Database)
	testserver.CreateHubIssue(t, rig.Handler, map[string]any{"title": "Anything"})
	conn := testserver.NewFakeLiveConn()
	rig.Hub.Subscribe(conn, testserver.SubscribeFrame("t", testserver.PresetView(core.DeliveryLiveTimelineForTest, 7, "")))
	conn.Snapshot(t, "t")

	rig.SettlePastQuiet(t)
	start := rig.Mark()
	if _, err := rig.Database.Pool.Exec(t.Context(), `
		insert into events (project_key, seq, type, actor, payload, notify)
		select 'HUB', (select last_seq from projects where key = 'HUB') + n, 'artifact.version', '{"kind":"user","id":"alice"}', '{}', false
		from generate_series(1, 500) n
	`); err != nil {
		t.Fatalf("append 500 events: %v", err)
	}
	var newest int64
	if err := rig.Database.Pool.QueryRow(t.Context(), `select max(id) from events`).Scan(&newest); err != nil {
		t.Fatalf("read the newest event: %v", err)
	}
	rig.WaitForEvent(t, start, "the newest event on the hub's feed", func(note core.DeliveryHubNoteForTest) bool {
		return core.DeliveryHubNoteWhatForTest(&note) == "event" && core.DeliveryHubNoteEventIDForTest(&note) == newest
	})
	if n := rig.Count(start, func(note core.DeliveryHubNoteForTest) bool { return core.DeliveryHubNoteWhatForTest(&note) == "event" }); n != 500 {
		t.Fatalf("the hub received %d events, want each of the 500 once", n)
	}
	rig.RequireNothingSentPastQuiet(t, conn, "500 events no view reads")
	if n := rig.Count(start, testserver.RecomputeBegin("")); n != 0 {
		t.Fatalf("500 events no view reads recomputed %d views, want none", n)
	}
}

// TestAClosedFeedReloadsTheOpenP0sAndRecomputesEveryView: when the relay's feed closes (here its
// generation ended, as a reset does, and as an overflow closes one subscription), events may have
// gone by that the hub never received. It subscribes again, reads the open P0 issues afresh and
// recomputes every view.
// An issue raised to P0 while the hub had no feed reaches every timeline and measures view, though
// no view names it, and lowering it again does too, which only the reloaded P0s can tell the hub:
// the lowering's payload says P1, so without the reload the issue was never a P0 to it.
func TestAClosedFeedReloadsTheOpenP0sAndRecomputesEveryView(t *testing.T) {
	t.Parallel()
	release := make(chan struct{})
	releaseOnce := sync.OnceFunc(func() { close(release) })
	rig := testserver.NewStillHubRig(t, func(hub *core.DeliveryHubForTest) {
		observe := (*core.DeliveryHubObserveForTest(hub))
		(*core.DeliveryHubObserveForTest(hub)) = func(note core.DeliveryHubNoteForTest) {
			observe(note)
			if core.DeliveryHubNoteWhatForTest(&note) == "feed closed" {
				<-release
			}
		}
	})
	testcleanup.Add(t, releaseOnce)
	apitest.SeedHubSettings(t, rig.Database)
	apitest.UpsertPR(t, rig.Database, apitest.HubPR(1, rig.Clock.Now().Add(-3*time.Hour)))
	raised := testserver.CreateHubIssue(t, rig.Handler, map[string]any{"title": "Raised while unheard", "priority": 1})
	conn := testserver.NewFakeLiveConn()
	held := map[string]json.RawMessage{}
	kinds := map[string]string{"t": core.DeliveryLiveTimelineForTest, "m": core.DeliveryLiveMeasuresForTest}
	rig.Hub.Subscribe(conn, testserver.SubscribeFrame("t", testserver.PresetView(core.DeliveryLiveTimelineForTest, 7, "")))
	rig.Hub.Subscribe(conn, testserver.SubscribeFrame("m", testserver.PresetView(core.DeliveryLiveMeasuresForTest, 28, "")))
	for range 2 {
		snapshot, ok := conn.Next(t, "each view's snapshot").(core.DeliveryLiveSnapshot)
		if !ok {
			t.Fatal("want a snapshot for each view")
		}
		held[snapshot.Sub] = snapshot.Body
	}
	requireEveryViewShowsTheUnownedP0s := func(after string) {
		t.Helper()
		for range 2 {
			var delta core.DeliveryLiveDelta
			for ok := false; !ok; {
				frame := conn.Next(t, "each view's delta after "+after)
				if _, fresh := frame.(core.DeliveryLiveFreshness); fresh {
					continue
				}
				if delta, ok = frame.(core.DeliveryLiveDelta); !ok {
					t.Fatalf("after %s: frame = %+v, want a delta for each view", after, frame)
				}
			}
			kind := kinds[delta.Sub]
			applied := testserver.ApplyLiveDelta(t, kind, held[delta.Sub], delta)
			want := unownedP0Fields(t, testserver.FreshViewBody(t, rig.Handler, rig.Database, core.DeliveryLiveMeasuresForTest, applied, ""), core.DeliveryLiveMeasuresForTest)
			if got := unownedP0Fields(t, applied, kind); !reflect.DeepEqual(got, want) {
				t.Fatalf("after %s, %s's measures hold %v; a fresh read answers %v", after, delta.Sub, got, want)
			}
			held[delta.Sub] = applied
		}
	}

	rig.SettlePastQuiet(t)
	start := rig.Mark()
	endRelayGeneration(rig.Relay)
	rig.WaitFor(t, start, "the hub losing its feed", func(note core.DeliveryHubNoteForTest) bool {
		return core.DeliveryHubNoteWhatForTest(&note) == "feed closed"
	})
	patchHubIssue(t, rig.Handler, raised, map[string]any{"priority": 0})
	releaseOnce()
	rig.WaitForEvent(t, start, "the hub's feed taken again", func(note core.DeliveryHubNoteForTest) bool {
		return core.DeliveryHubNoteWhatForTest(&note) == "events seeded"
	})
	rig.PassQuiet(t)
	requireEveryViewShowsTheUnownedP0s("a P1 raised to P0 while the hub had no feed")

	lowering := rig.Mark()
	patchHubIssue(t, rig.Handler, raised, map[string]any{"priority": 1})
	lowered := apitest.EventHead(t, rig.Database)
	rig.WaitForEvent(t, lowering, "the lowering on the hub's feed", func(note core.DeliveryHubNoteForTest) bool {
		return core.DeliveryHubNoteWhatForTest(&note) == "event" && core.DeliveryHubNoteEventIDForTest(&note) >= lowered
	})
	rig.PassQuiet(t)
	requireEveryViewShowsTheUnownedP0s("the reloaded P0 lowered to P1")
}

// TestAHubActsOnAnEventOnlyOnceEveryLowerIDIsFinal: event ids are not commit order, so a write
// that drew the lower id a can still be open after one that drew b > a has committed. The hub acts
// only on what the relay publishes, and the relay publishes only up to the safe horizon, which a's
// open transaction holds below a: so the hub acts on neither while a is open (acting on b would
// leave a to a feed that will never carry it), and on both once a commits. Each event makes its
// own issue a P0 in the hub's view, which is what shows it was acted on. Each issue's priority is
// written in its event's transaction, as a route writes it, so the database agrees with the events
// from their commit on: each recompute of a view that shows the unowned P0 list reads the open P0
// issues afresh (deliveryHub.read), and one that read after the hub applied both events would take
// out of its set an issue the database did not hold at P0.
func TestAHubActsOnAnEventOnlyOnceEveryLowerIDIsFinal(t *testing.T) {
	t.Parallel()
	rig := testserver.NewStillHubRig(t, nil)
	apitest.SeedHubSettings(t, rig.Database)
	first := testserver.CreateHubIssue(t, rig.Handler, map[string]any{"title": "First"})
	second := testserver.CreateHubIssue(t, rig.Handler, map[string]any{"title": "Second"})
	conn := testserver.NewFakeLiveConn()
	rig.Hub.Subscribe(conn, testserver.SubscribeFrame("t", testserver.PresetView(core.DeliveryLiveTimelineForTest, 7, "")))
	conn.Snapshot(t, "t")
	rig.Settle(t)
	start := rig.Mark()

	alice := model.Actor{Kind: "user", ID: "alice"}
	ctx := t.Context()
	raise := func(tx pgx.Tx, key string) {
		t.Helper()
		if _, err := tx.Exec(ctx, `update issues set priority = 0 where key = $1`, key); err != nil {
			t.Fatalf("write %s's priority 0 in its event's transaction: %v", key, err)
		}
	}
	open, err := rig.Database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the lower id's transaction: %v", err)
	}
	testcleanup.Add(t, func() { _ = open.Rollback(context.Background()) })
	raise(open, first)
	low, err := rig.Deps.Events.Append(ctx, open, core.OwnerEventForTest(core.IssueOwnerForTest(first), "issue.updated", alice,
		model.IssueEventPayload{Issue: model.Issue{Key: first, Priority: new(0), ResolvedPriority: new(0), Status: "open"}}))
	if err != nil {
		t.Fatalf("append the lower id: %v", err)
	}
	committed, err := rig.Database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the higher id's transaction: %v", err)
	}
	testcleanup.Add(t, func() { _ = committed.Rollback(context.Background()) })
	raise(committed, second)
	high, err := rig.Deps.Events.Append(ctx, committed, core.OwnerEventForTest(core.IssueOwnerForTest(second), "issue.updated", alice,
		model.IssueEventPayload{Issue: model.Issue{Key: second, Priority: new(0), ResolvedPriority: new(0), Status: "open"}}))
	if err != nil {
		t.Fatalf("append the higher id: %v", err)
	}
	if err := committed.Commit(ctx); err != nil {
		t.Fatalf("commit the higher id: %v", err)
	}
	if high.ID <= low.ID {
		t.Fatalf("event ids %d (open) and %d (committed) are not out of commit order, so this test proves nothing", low.ID, high.ID)
	}
	if err := open.Commit(ctx); err != nil {
		t.Fatalf("commit the lower id: %v", err)
	}
	rig.WaitForEventCursor(t, high.ID, "both ids committed")
	applied := rig.EventsApplied(start)
	if at := slices.Index(applied, low.ID); at < 0 || at > slices.Index(applied, high.ID) {
		t.Fatalf("the hub applied the events %v, want the open id %d before the committed id %d", applied, low.ID, high.ID)
	}
	if !rig.IsP0(first) || !rig.IsP0(second) {
		t.Fatalf("after both commits: %s a P0 = %v, %s a P0 = %v; want both acted on", first, rig.IsP0(first), second, rig.IsP0(second))
	}
}

// An event write of Dispatch's database that stays open keeps every safe horizon of the event log
// from being proven past it, and a migration or a stalled request can hold one open for as long as
// it likes. A fresh hub still serves its pages meanwhile: the delivery change log has nothing to
// do with that horizon, and the relay subscription that waits on it is taken on a goroutine of the
// generation's own (seedEvents), so the hub is ready at once, answers a page its snapshot and
// carries a delivery change to it while the write is open, and the issue event committed meanwhile
// reaches the page once the horizon is proven.
func TestAFreshHubServesDeliveryChangesWhileATransactionHoldsTheEventHorizon(t *testing.T) {
	t.Parallel()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{})
	rig := testserver.HubOn(t, handler, database, deps, testserver.NewStillHubClock(), nil)
	apitest.SeedHubSettings(t, rig.Database)
	key := testserver.CreateHubIssue(t, rig.Handler, map[string]any{"title": "Ship widgets"})
	apitest.UpsertPR(t, rig.Database, prNaming(1, rig.Clock.Now().Add(-3*time.Hour), key))

	release := apitest.HoldEventWrite(t, rig.Database)
	conn := testserver.NewFakeLiveConn()
	rig.Hub.Subscribe(conn, testserver.SubscribeFrame("t", testserver.PresetView(core.DeliveryLiveTimelineForTest, 7, "")))
	core.DeliveryHubMuForTest(rig.Hub).Lock()
	ready := core.HubGenerationReadyForTest(core.DeliveryHubGenerationForTest(rig.Hub))
	core.DeliveryHubMuForTest(rig.Hub).Unlock()
	testwait.Receive(t, "the hub's ready, while a transaction holds the event horizon", ready)
	held := conn.Snapshot(t, "t").Body

	apitest.UpsertPR(t, rig.Database, apitest.HubPR(2, rig.Clock.Now().Add(-time.Hour)))
	rig.WaitChangeCursor(t, latestChange(t, rig.Database))
	rig.Clock.Advance(core.ViewQuietForTest)
	delta := conn.Delta(t, "t")
	if got := testserver.LiveUpsertIDs(t, delta, "prs"); !slices.Equal(got, []string{"acme/widgets#2"}) {
		t.Fatalf("the change's delta upserts %v, want acme/widgets#2", got)
	}
	held = testserver.RequireLandsOnRead(t, rig.Handler, rig.Database, core.DeliveryLiveTimelineForTest, held, delta, "")

	patchHubIssue(t, rig.Handler, key, map[string]any{"title": "Ship the widgets"})
	release()
	rig.PassQuiet(t)
	delta = conn.EventDelta(t, rig.Database, "t")
	if got := liveMapValues(t, delta, "issue_titles"); got[key] != "Ship the widgets" {
		t.Fatalf("after the hold the delta's issue_titles = %v, want %s retitled", got, key)
	}
	testserver.RequireLandsOnRead(t, rig.Handler, rig.Database, core.DeliveryLiveTimelineForTest, held, delta, "")
}

// TestAHubWhoseCursorReadFailsReadsAgainOnThePollClock: a generation's read of where the delivery
// change log stands, which alone closes its ready (intake), is read again after the listener's
// redial backoff when it fails (pglisten.RedialBackoff), and that wait runs on the server's poll
// clock (Deps.PollClock). The hub reads through a pool of its own that refuses every connection
// from before the page's subscribe until the retry is armed (refusedAcquires), so the
// generation's first read fails: the intake arms its retry on the fake, ready stays open while
// the fake stands still, and closes once the test moves the fake to the retry and the second read
// answers. An event write holds the event horizon throughout, so the feed's seed worker waits in
// its relay subscribe (firstRelayCursor) and arms nothing on the fake beside the intake.
func TestAHubWhoseCursorReadFailsReadsAgainOnThePollClock(t *testing.T) {
	t.Parallel()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{})
	refused := apitest.NewRefusedAcquires(t, database)
	polls := clocktest.New(time.Now())
	rig := testserver.HubOnStore(t, handler, database, deps, refused.Store, testserver.NewStillHubClock(), func(hub *core.DeliveryHubForTest) {
		api.ServerDepsForTest(api.DeliveryHubServerForTest(hub)).PollClock = polls
	})
	apitest.HoldEventWrite(t, database)
	refused.Refusing.Store(true)
	rig.Hub.Subscribe(testserver.NewFakeLiveConn(), testserver.SubscribeFrame("t", testserver.PresetView(core.DeliveryLiveTimelineForTest, 7, "")))
	core.DeliveryHubMuForTest(rig.Hub).Lock()
	ready := core.HubGenerationReadyForTest(core.DeliveryHubGenerationForTest(rig.Hub))
	core.DeliveryHubMuForTest(rig.Hub).Unlock()

	start := polls.Now()
	armed := polls.AwaitArmed(t, "the intake's retry of the change cursor read its pool refused", 1)
	refused.Refusing.Store(false)
	if retry := armed[0].Sub(start); len(armed) != 1 || retry < time.Second || retry > 1500*time.Millisecond {
		t.Fatalf("the fake has %v armed from %v, want the one retry of the listener's first redial backoff, 1 s to 1.5 s on", armed, start)
	}
	select {
	case <-ready:
		t.Fatal("the generation was ready while its cursor read's retry was armed and the fake stood still, want ready only once the second read answers")
	default:
	}
	polls.Set(armed[0])
	testwait.Receive(t, "the generation's ready, once the fake reached the cursor read's retry", ready)
}

func TestAPageIsToldOnceThatItsViewCannotBeReadAndAnsweredOnceItCan(t *testing.T) {
	t.Parallel()
	type pools struct {
		rig      *testserver.HubRig
		polls    *clocktest.Fake
		refusing func(refuse bool)
	}
	open := func(t *testing.T, refuse func(deps *core.Deps, refused *store.Store)) pools {
		t.Helper()
		handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{})
		apitest.SeedHubSettings(t, database)
		refused, polls := apitest.NewRefusedAcquires(t, database), clocktest.New(time.Now())
		rig := testserver.HubOnStore(t, handler, database, deps, deps.Store, testserver.NewStillHubClock(), func(hub *core.DeliveryHubForTest) {
			served := api.ServerDepsForTest(api.DeliveryHubServerForTest(hub))
			served.PollClock = polls
			refuse(served, refused.Store)
		})
		return pools{rig: rig, polls: polls, refusing: refused.Refusing.Store}
	}
	ownReads := func(deps *core.Deps, refused *store.Store) { deps.Store = refused }
	accessReads := func(deps *core.Deps, refused *store.Store) { deps.System = refused }
	subscribe := func(rig *testserver.HubRig, sub string, view core.DeliveryLiveView, epoch <-chan struct{}) *testserver.FakeLiveConn {
		conn, frame := testserver.NewFakeLiveConn(), testserver.SubscribeFrame(sub, view)
		frame.Caller, frame.ReaderEpoch = model.BrowserActor("alice"), epoch
		rig.Hub.Subscribe(conn, frame)
		return conn
	}
	present := func(rig *testserver.HubRig) <-chan struct{} {
		return api.ServerSocketAccessForTest(api.DeliveryHubServerForTest(rig.Hub)).Epoch()
	}
	week, fortnight := testserver.PresetView(core.DeliveryLiveTimelineForTest, 7, ""), testserver.PresetView(core.DeliveryLiveTimelineForTest, 14, "")
	answeredAtTheSecondRetry := func(t *testing.T, on pools, conn *testserver.FakeLiveConn) {
		t.Helper()
		retry := on.rig.Clock.Now().Add(core.DeliveryLiveRetryForTest)
		on.rig.Clock.AwaitArmedAt(t, "the first retry", retry)
		on.rig.Clock.Set(retry)
		on.rig.Clock.AwaitArmedAt(t, "the second retry", retry.Add(core.DeliveryLiveRetryForTest))
		conn.Empty(t, "a second failed read")
		on.refusing(false)
		on.rig.Clock.Set(retry.Add(core.DeliveryLiveRetryForTest))
		conn.Snapshot(t, "p")
	}
	t.Run("where the change log stands", func(t *testing.T) {
		t.Parallel()
		on := open(t, ownReads)
		apitest.HoldEventWrite(t, on.rig.Database)
		on.refusing(true)
		conn := subscribe(on.rig, "p", week, present(on.rig))
		conn.Refusal(t, "p", "INTERNAL")
		on.polls.Set(on.polls.AwaitArmed(t, "the intake's first retry", 1)[0])
		second := on.polls.AwaitArmed(t, "the intake's second retry", 1)[0]
		conn.Empty(t, "a second failed read of where the change log stands")
		on.refusing(false)
		on.polls.Set(second)
		conn.Snapshot(t, "p")
	})
	t.Run("the view itself", func(t *testing.T) {
		t.Parallel()
		on := open(t, ownReads)
		subscribe(on.rig, "warm", week, present(on.rig)).Snapshot(t, "warm")
		on.rig.SettleConnected(t)
		on.rig.SettlePastQuiet(t)
		on.refusing(true)
		conn := subscribe(on.rig, "p", fortnight, present(on.rig))
		conn.Refusal(t, "p", "INTERNAL")
		answeredAtTheSecondRetry(t, on, conn)
	})
	t.Run("a view that has an older body", func(t *testing.T) {
		t.Parallel()
		on := open(t, ownReads)
		subscribe(on.rig, "warm", week, present(on.rig)).Snapshot(t, "warm")
		on.rig.SettleConnected(t)
		on.rig.SettlePastQuiet(t)
		on.refusing(true)
		core.DeliveryHubDirtyAllForTest(on.rig.Hub, on.rig.Clock.Now())
		conn := subscribe(on.rig, "p", week, present(on.rig))
		conn.Refusal(t, "p", "INTERNAL")
		api.ServerSocketAccessForTest(api.DeliveryHubServerForTest(on.rig.Hub)).Invalidate()
		answeredAtTheSecondRetry(t, on, conn)
	})
	t.Run("what its reader sees", func(t *testing.T) {
		t.Parallel()
		on := open(t, accessReads)
		on.refusing(true)
		ended := make(chan struct{})
		close(ended)
		conn := subscribe(on.rig, "p", week, ended)
		conn.Refusal(t, "p", "INTERNAL")
		answeredAtTheSecondRetry(t, on, conn)
	})
	t.Run("the view after a refusal", func(t *testing.T) {
		t.Parallel()
		on := open(t, ownReads)
		apitest.SeedLegionProjects(t, on.rig.Handler, "SEEN")
		conn := subscribe(on.rig, "b", testserver.LegionView("SEEN"), present(on.rig))
		conn.Refusal(t, "b", "LEGION_NOT_CONFIGURED")
		on.rig.SettleConnected(t)
		on.rig.SettlePastQuiet(t)
		on.refusing(true)
		from := on.rig.Mark()
		apitest.NameLegionDaemon(t, on.rig.Handler, "SEEN", "http://legion-seen.internal:13370")
		on.rig.WaitFor(t, from, "the notice that SEEN names its daemon", func(note core.DeliveryHubNoteForTest) bool {
			return core.DeliveryHubNoteWhatForTest(&note) == "notified" && core.DeliveryHubNoteChannelForTest(&note) == legion.StateChannel
		})
		on.rig.Clock.Advance(core.ViewQuietForTest)
		conn.Refusal(t, "b", "INTERNAL")
		retry := on.rig.Clock.Now().Add(core.DeliveryLiveRetryForTest)
		on.rig.Clock.AwaitArmedAt(t, "the view's first retry", retry)
		on.refusing(false)
		on.rig.Clock.Set(retry)
		conn.Snapshot(t, "b")
	})
}

func TestAViewThatCannotBeReadHoldsUpNoOther(t *testing.T) {
	t.Parallel()
	rig := testserver.NewStillHubRig(t, nil)
	apitest.SeedHubSettings(t, rig.Database)
	apitest.SeedLegionProjects(t, rig.Handler, "INFRA")
	apitest.NameLegionDaemon(t, rig.Handler, "INFRA", "http://legion-infra.example:13370")
	issue := apitest.SeedLegionIssue(t, rig.Database, "INFRA", 1, "The issue the page shows", "a", nil, "")
	view := core.DeliveryLiveView{Kind: core.LegionIssueViewForTest, Issue: apitest.IssueMember(issue)}
	apitest.LegionExec(t, rig.Database, `alter table legion_reads rename to legion_reads_away`)

	unread, other := testserver.NewFakeLiveConn(), testserver.NewFakeLiveConn()
	rig.Hub.Subscribe(unread, testserver.SubscribeFrame("i", view))
	unread.Refusal(t, "i", "INTERNAL")
	retry := rig.Clock.Now().Add(core.DeliveryLiveRetryForTest)
	rig.Clock.AwaitArmedAt(t, "the retry of the view that cannot be read", retry)
	rig.Hub.Subscribe(other, testserver.SubscribeFrame("p", testserver.LivePipelineView(nil)))
	other.Snapshot(t, "p")
	if n := rig.Count(0, func(note core.DeliveryHubNoteForTest) bool {
		return core.DeliveryHubNoteWhatForTest(&note) == "recompute begin" && strings.Contains(core.DeliveryHubNoteViewForTest(&note), issue)
	}); n != 1 {
		t.Fatalf("the view that cannot be read was read %d times before its retry was due, want once", n)
	}
	unread.Empty(t, "the other view's first answer")

	apitest.LegionExec(t, rig.Database, `alter table legion_reads_away rename to legion_reads`)
	rig.Clock.Set(retry)
	unread.Snapshot(t, "i")
}

// TestAHubSeedWorkerWhoseFirstTryFailsTriesAgainOnThePollClock: the feed's seed worker, whose
// relay subscribe fails, tries again after the listener's redial backoff
// (pglisten.RedialBackoff), and that wait runs on the server's poll clock (Deps.PollClock). The
// relay reads through a pool of its own that refuses every connection from before the page's
// subscribe until the retry is armed (refusedAcquires), so the relay's start fails the worker's
// first try; the hub reads through the test server's pool, so its intake reads its cursor and
// arms nothing on the fake. The worker arms its retry on the fake, no "feed ready" note, which
// only the worker makes, comes while the fake stands still, and one comes once the test moves the
// fake to the retry and the second try answers.
func TestAHubSeedWorkerWhoseFirstTryFailsTriesAgainOnThePollClock(t *testing.T) {
	t.Parallel()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{})
	refused := apitest.NewRefusedAcquires(t, database)
	relayDeps := deps
	relayDeps.Store = refused.Store
	polls := clocktest.New(time.Now())
	rig := testserver.HubOnStore(t, handler, database, relayDeps, deps.Store, testserver.NewStillHubClock(), func(hub *core.DeliveryHubForTest) {
		api.ServerDepsForTest(api.DeliveryHubServerForTest(hub)).PollClock = polls
	})
	feedReady := func(note core.DeliveryHubNoteForTest) bool {
		return core.DeliveryHubNoteWhatForTest(&note) == "feed ready"
	}
	since := rig.Mark()
	refused.Refusing.Store(true)
	rig.Hub.Subscribe(testserver.NewFakeLiveConn(), testserver.SubscribeFrame("t", testserver.PresetView(core.DeliveryLiveTimelineForTest, 7, "")))

	start := polls.Now()
	armed := polls.AwaitArmed(t, "the seed worker's retry of the relay subscribe its relay's pool refused", 1)
	refused.Refusing.Store(false)
	if retry := armed[0].Sub(start); len(armed) != 1 || retry < time.Second || retry > 1500*time.Millisecond {
		t.Fatalf("the fake has %v armed from %v, want the one retry of the listener's first redial backoff, 1 s to 1.5 s on", armed, start)
	}
	if notes := rig.Count(since, feedReady); notes != 0 {
		t.Fatalf("the hub noted the feed ready %d times while the seed worker's retry was armed and the fake stood still, want none", notes)
	}
	polls.Set(armed[0])
	rig.WaitForEvent(t, since, "the feed ready, once the fake reached the seed worker's retry", feedReady)
}

// TestAHubWithNoViewReadsNothingAndHoldsNoListener: the hub runs only while a page holds a view.
// Before the first subscribe and after the last view's drop, commits to the event log and the
// change log cost the hub and its relay no read, and neither holds a LISTEN connection; while a
// view is open both do, and the subscribe after the drop starts a generation that follows both logs
// again.
//
// The test reads only the hub's and the relay's own listeners, through their dial (listenerDials).
// The relay's listener dials once its generation's first cursor has awaited the event horizon
// (firstRelayCursor), which an event write of this database open then holds back, so the wait for
// it is the horizon's. After the drop the test waits for every goroutine of the hub and of the
// relay to return: a listener's Run returns only once it has closed its connection.
//
// That a commit costs an idle hub nothing is proven from the state it leaves the hub and the relay
// in, read before and after the commits: neither runs a generation, and every goroutine of both has
// returned. Every goroutine of either is a generation's, and only a subscribe starts a generation
// (deliveryHub.Subscribe, eventStreamRelay.subscribe), so from that state no read and no dial can
// come, however long the test went on watching.
func TestAHubWithNoViewReadsNothingAndHoldsNoListener(t *testing.T) {
	t.Parallel()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{})
	deps.Store = storetest.SecondProcess(t, database)
	var hubDials apitest.ListenerDials
	rig := testserver.HubOn(t, handler, database, deps, testserver.NewStillHubClock(), func(hub *core.DeliveryHubForTest) {
		(*core.DeliveryHubDialForTest(hub)) = hubDials.Wrap((*core.DeliveryHubDialForTest(hub)))
	})
	relayDials := testserver.RecordRelayDials(rig.Relay, deps)
	allDials := func() []*pgx.Conn { return slices.Concat(hubDials.Dialed(), relayDials.Dialed()) }
	apitest.SeedHubSettings(t, database)
	key := testserver.CreateHubIssue(t, handler, map[string]any{"title": "Ship widgets"})
	apitest.UpsertPR(t, database, prNaming(1, rig.Clock.Now().Add(-3*time.Hour), key))
	merges := 1
	requireIdle := func(when string) {
		t.Helper()
		core.DeliveryHubMuForTest(rig.Hub).Lock()
		hubRunning := core.DeliveryHubGenerationForTest(rig.Hub) != nil
		core.DeliveryHubMuForTest(rig.Hub).Unlock()
		core.EventStreamRelayMuForTest(rig.Relay).Lock()
		relayRunning := core.EventStreamRelayGenerationForTest(rig.Relay) != nil
		core.EventStreamRelayMuForTest(rig.Relay).Unlock()
		if hubRunning || relayRunning {
			t.Fatalf("a generation runs %s: the hub's = %t, the relay's = %t, want neither", when, hubRunning, relayRunning)
		}
		testwait.Returns(t, "every goroutine of the hub to have returned "+when, core.DeliveryHubRunningForTest(rig.Hub).Wait)
		testwait.Returns(t, "every goroutine of the relay to have returned "+when, core.EventStreamRelayRunningForTest(rig.Relay).Wait)
	}
	idle := func(when string) {
		t.Helper()
		dialed := len(allDials())
		requireIdle(when + ", before the commits")
		before := apitest.Acquires(deps.Store)
		patchHubIssue(t, handler, key, map[string]any{"title": "Retitled " + when})
		merges++
		apitest.UpsertPR(t, database, apitest.HubPR(merges, rig.Clock.Now().Add(-2*time.Hour)))
		requireIdle(when + ", after the commits")
		if got := apitest.Acquires(deps.Store); got != before {
			t.Fatalf("the hub and its relay took %d connections %s, want none", got-before, when)
		}
		if got := len(allDials()); got != dialed {
			t.Fatalf("the hub and its relay dialed %d listener connections %s, want none", got-dialed, when)
		}
	}

	if dialed := len(allDials()); dialed != 0 {
		t.Fatalf("the hub and its relay dialed %d listener connections before any page subscribed, want none", dialed)
	}
	idle("before any page subscribed")

	first := testserver.NewFakeLiveConn()
	rig.Hub.Subscribe(first, testserver.SubscribeFrame("t", testserver.PresetView(core.DeliveryLiveTimelineForTest, 7, "")))
	first.Snapshot(t, "t")
	apitest.WaitListening(t, database, "the hub's listener holding a LISTEN", &hubDials)
	horizontest.PollInProcess(t, "the relay's generation, started for the hub's feed", database, func() bool {
		return testserver.RelaySubscribers(rig.Relay) > 0
	})
	apitest.WaitListening(t, database, "the relay's listener holding a LISTEN", relayDials)
	rig.Hub.Close(first)
	testwait.Returns(t, "every goroutine of the hub to return after the last view's drop", core.DeliveryHubRunningForTest(rig.Hub).Wait)
	testwait.Returns(t, "every goroutine of the relay to return after the last view's drop", core.EventStreamRelayRunningForTest(rig.Relay).Wait)
	for _, conn := range allDials() {
		if !conn.IsClosed() {
			t.Fatalf("the listener connection to backend %d is still open after the last view's drop", conn.PgConn().PID())
		}
	}

	idle("after the last view's drop")

	second := testserver.NewFakeLiveConn()
	rig.Hub.Subscribe(second, testserver.SubscribeFrame("t", testserver.PresetView(core.DeliveryLiveTimelineForTest, 7, "")))
	held := second.Snapshot(t, "t").Body
	merges++
	apitest.UpsertPR(t, database, prNaming(merges, rig.Clock.Now().Add(-time.Hour), key))
	rig.PassQuiet(t)
	delta := second.Delta(t, "t")
	if got := testserver.LiveUpsertIDs(t, delta, "prs"); !slices.Equal(got, []string{"acme/widgets#" + strconv.Itoa(merges)}) {
		t.Fatalf("the new generation's merge delta upserts %v, want acme/widgets#%d", got, merges)
	}
	held = testserver.RequireLandsOnRead(t, handler, database, core.DeliveryLiveTimelineForTest, held, delta, "")
	patchHubIssue(t, handler, key, map[string]any{"title": "Ship every widget"})
	rig.PassQuiet(t)
	delta = second.EventDelta(t, database, "t")
	if got := liveMapValues(t, delta, "issue_titles"); got[key] != "Ship every widget" {
		t.Fatalf("the new generation's retitle delta has issue_titles %v, want %s retitled", got, key)
	}
	testserver.RequireLandsOnRead(t, handler, database, core.DeliveryLiveTimelineForTest, held, delta, "")
}

const handOverRounds = 20

// TestAGenerationEndingDuringTheFeedHandOverLeavesTheRelayNoSubscriber: seedEvents hands the
// relay subscription it took to the intake, and the generation can end during that hand-over. No
// subscription may outlive the generation's goroutines: one the intake never took and nobody
// cancelled keeps the relay's generation, its LISTEN connection and its reads of the event log
// running with no page open.
//
// Each round holds the intake inside its "connected" note, where it takes no feed, until
// seedEvents has made its "feed ready" note; then it drops the generation's one sub, lets the
// intake go and waits for every goroutine of the hub to return. A hand-over that left the feed in a
// slot (g.feeds) leaves the intake's next select a choice between that feed and the generation's
// end, which Go makes at random, so the round is repeated (handOverRounds).
func TestAGenerationEndingDuringTheFeedHandOverLeavesTheRelayNoSubscriber(t *testing.T) {
	t.Parallel()
	type handOver struct {
		hold, ready      sync.Once
		held, readied    chan struct{}
		release, stopped chan struct{}
	}
	stopped := make(chan struct{})
	var mu sync.Mutex
	var round *handOver
	current := func() *handOver {
		mu.Lock()
		defer mu.Unlock()
		return round
	}
	rig := testserver.NewStillHubRig(t, func(hub *core.DeliveryHubForTest) {
		noted := (*core.DeliveryHubObserveForTest(hub))
		(*core.DeliveryHubObserveForTest(hub)) = func(note core.DeliveryHubNoteForTest) {
			noted(note)
			r := current()
			if r == nil {
				return
			}
			switch core.DeliveryHubNoteWhatForTest(&note) {
			case "connected":
				r.hold.Do(func() {
					close(r.held)
					select {
					case <-r.release:
					case <-r.stopped:
					}
				})
			case "feed ready":
				select {
				case <-r.held:
				case <-r.stopped:
				}
				r.ready.Do(func() { close(r.readied) })
			}
		}
	})
	testcleanup.Add(t, func() { close(stopped) })
	apitest.SeedHubSettings(t, rig.Database)
	for i := range handOverRounds {
		r := &handOver{held: make(chan struct{}), readied: make(chan struct{}), release: make(chan struct{}), stopped: stopped}
		mu.Lock()
		round = r
		mu.Unlock()
		conn := testserver.NewFakeLiveConn()
		rig.Hub.Subscribe(conn, testserver.SubscribeFrame("t", testserver.PresetView(core.DeliveryLiveTimelineForTest, 7, "")))
		horizontest.WaitInProcess(t, fmt.Sprintf("round %d: seedEvents' hand-over of the relay's feed", i), r.readied, rig.Database)
		rig.Hub.Close(conn)
		close(r.release)
		testwait.Returns(t, fmt.Sprintf("round %d: every goroutine of the hub to return after its generation ended", i), core.DeliveryHubRunningForTest(rig.Hub).Wait)
		mu.Lock()
		round = nil
		mu.Unlock()
		if n := testserver.RelaySubscribers(rig.Relay); n != 0 {
			t.Fatalf("round %d: the relay keeps %d subscriber(s) after the hub's generation ended during the feed's hand-over, want none", i, n)
		}
	}
}

func holdRelay(t *testing.T, relay *core.EventStreamRelayForTest) (letGo func()) {
	t.Helper()
	core.EventStreamRelayMuForTest(relay).Lock()
	letGo = sync.OnceFunc(core.EventStreamRelayMuForTest(relay).Unlock)
	testcleanup.Add(t, letGo)
	return letGo
}

func subscribeOnItsOwn(t *testing.T, hub *core.DeliveryHubForTest, conn core.DeliveryLiveConnForTest, frame core.DeliverySubscriptionForTest) (uint64, bool) {
	t.Helper()
	ids, subscribed := make(chan uint64, 1), make(chan bool, 1)
	go func() {
		ids <- goroutinetest.ID()
		subscribed <- hub.Subscribe(conn, frame)
	}()
	id := testwait.Receive(t, "the subscribe's goroutine to start", ids)
	return id, testwait.Receive(t, "the subscribe's answer", subscribed)
}

// A hub whose wait has begun answers a subscribe that would start a generation with nothing, though
// the server's lifetime has not ended, and starts no goroutine for it: shutdown waits for the hub's
// goroutines before the pool closes (server.waitBackground), and a generation started once that
// wait has returned would read the database while the pool closes.
// If this test fails because it is brittle, delete it.
func TestASubscribeAfterTheHubClosedStartsNoGeneration(t *testing.T) {
	t.Parallel()
	rig := testserver.NewStillHubRig(t, nil)
	testwait.Returns(t, "the hub's wait, with no generation running", core.DeliveryHubWaitFuncForTest(rig.Hub))

	conn := testserver.NewFakeLiveConn()
	subscriber, subscribed := subscribeOnItsOwn(t, rig.Hub, conn, testserver.SubscribeFrame("t", testserver.PresetView(core.DeliveryLiveTimelineForTest, 7, "")))
	if subscribed {
		t.Fatal("the hub took a subscribe after its wait began; want it refused")
	}
	core.DeliveryHubMuForTest(rig.Hub).Lock()
	started := core.DeliveryHubGenerationForTest(rig.Hub) != nil
	core.DeliveryHubMuForTest(rig.Hub).Unlock()
	if started {
		t.Fatal("the refused subscribe started a generation of the hub; want none")
	}
	if workers := goroutinesStartedBy(subscriber); len(workers) != 0 {
		t.Fatalf("the refused subscribe started %d goroutines; want none:\n%s", len(workers), strings.Join(workers, "\n\n"))
	}
	if sent := len(conn.Frames); sent != 0 {
		t.Fatalf("the refused subscribe was sent %d frames; want none, as its socket closes with 1012", sent)
	}
}

// The hub's wait holds for a seed worker the hub admitted, after every other goroutine of its
// generation has returned: the worker is counted from before its goroutine starts (seedEvents). The
// test holds the relay's lock, so the generation's first seed worker stands in the relay's
// subscribe whatever its context does. The generation's last view then closes and its context
// ends, so its listener, intake and work loop return; the hub's wait stays parked while the held
// worker runs, and returns once the relay lets it go.
// If this test fails because it is brittle, delete it.
func TestTheHubsCloseWaitsForAnAdmittedSeedWorker(t *testing.T) {
	t.Parallel()
	rig := testserver.NewStillHubRig(t, nil)
	letRelayGo := holdRelay(t, rig.Relay)
	conn := testserver.NewFakeLiveConn()
	starter, subscribed := subscribeOnItsOwn(t, rig.Hub, conn, testserver.SubscribeFrame("t", testserver.PresetView(core.DeliveryLiveTimelineForTest, 7, "")))
	if !subscribed {
		t.Fatal("the hub refused the view")
	}
	rig.Hub.Close(conn)
	testwait.Until(t, "the generation's listener, intake and work loop to return once its last view closed, its seed worker still in the relay's subscribe", func() ([]string, bool) {
		left := goroutinesStartedBy(starter)
		return left, len(left) == 1 && strings.Contains(left[0], "core.(*EventStreamRelay).Subscribe(")
	})
	waited := apitest.WaitParkedIn(t, "the hub's wait", core.DeliveryHubWaitFuncForTest(rig.Hub), "core.(*DeliveryHub).Wait", "its seed worker was still held in the relay's subscribe")
	letRelayGo()
	testwait.Receive(t, "the hub's wait to return once the relay let its seed worker go", waited)
}

// Once the hub's wait has begun, a reseed of a generation's feed starts no seed worker: the count
// refuses it (seedEvents), so no subscribe reaches the relay, and the wait returns once the
// generation's own goroutines have. The wait begins while the generation is live, so it stops
// admission and then waits on the listener, the intake and the work loop. The test then ends the
// relay's generation, which closes the hub's feed, so the intake asks for a reseed; it holds the
// relay's lock from that end until it has looked, so a seed worker the reseed started would still
// stand among the goroutines the intake started, at the relay's subscribe or before it.
// If this test fails because it is brittle, delete it.
func TestAReseedAfterTheHubsCloseBeganStartsNoSeedWorker(t *testing.T) {
	t.Parallel()
	var intake atomic.Uint64
	rig := testserver.NewStillHubRig(t, func(hub *core.DeliveryHubForTest) {
		noted := (*core.DeliveryHubObserveForTest(hub))
		(*core.DeliveryHubObserveForTest(hub)) = func(note core.DeliveryHubNoteForTest) {
			if core.DeliveryHubNoteWhatForTest(&note) == "events seeded" {
				intake.Store(goroutinetest.ID())
			}
			noted(note)
		}
	})
	conn := testserver.NewFakeLiveConn()
	if !rig.Hub.Subscribe(conn, testserver.SubscribeFrame("t", testserver.PresetView(core.DeliveryLiveTimelineForTest, 7, ""))) {
		t.Fatal("the hub refused the view")
	}
	rig.WaitConnected(t)
	waited := apitest.WaitParkedIn(t, "the hub's wait", core.DeliveryHubWaitFuncForTest(rig.Hub), "core.(*DeliveryHub).Wait", "its generation was still live")

	since := rig.Mark()
	letRelayGo := holdRelay(t, rig.Relay)
	relayed := core.EventStreamRelayGenerationForTest(rig.Relay)
	if relayed == nil {
		t.Fatal("the relay runs no generation while the hub holds its feed")
	}
	core.EventStreamRelayEndLockedForTest(rig.Relay, relayed)
	rig.WaitFor(t, since, "the intake's note that its feed closed", func(note core.DeliveryHubNoteForTest) bool {
		return core.DeliveryHubNoteWhatForTest(&note) == "feed closed"
	})
	core.DeliveryHubCatchUpNowForTest(rig.Hub)
	for _, trace := range goroutinesStartedBy(intake.Load()) {
		if strings.Contains(trace, "(*DeliveryHub).seedEvents") {
			t.Fatalf("the reseed after the hub's wait began started a seed worker; want none:\n%s", trace)
		}
	}
	letRelayGo()
	rig.Hub.Close(conn)
	testwait.Receive(t, "the hub's wait to return once the generation's last view closed", waited)
}

func TestAnEventAnotherTaskCommittedReachesThisHub(t *testing.T) {
	t.Parallel()
	rig := testserver.NewStillHubRig(t, nil)
	apitest.SeedHubSettings(t, rig.Database)
	key := testserver.CreateHubIssue(t, rig.Handler, map[string]any{"title": "Ship widgets"})
	apitest.UpsertPR(t, rig.Database, prNaming(1, rig.Clock.Now().Add(-3*time.Hour), key))
	conn := testserver.NewFakeLiveConn()
	rig.Hub.Subscribe(conn, testserver.SubscribeFrame("t", testserver.PresetView(core.DeliveryLiveTimelineForTest, 7, "")))
	snapshot := conn.Snapshot(t, "t")
	rig.SettlePastQuiet(t)

	other := events.NewBroker()
	documents := docs.New(docs.Deps{Store: rig.Database, Events: other, Origins: apitest.TestOrigins, Settle: 20 * time.Millisecond})
	testcleanup.Add(t, func() { _ = docstest.Shutdown(t, context.Background(), documents) })
	deps, err := api.NewDeps(api.DepsInput{
		Store: rig.Database, Identity: apitest.HeaderIdentity(rig.Database), AgentTokens: apitest.SharedAgentTokens(t, "agent-token"),
		ServerURL: "https://dispatch.example", Docs: documents, Events: other,
	})
	if err != nil {
		t.Fatalf("the other task's dependencies: %v", err)
	}
	otherTask := http.NewServeMux()
	background := api.Register(otherTask, t.Context(), deps)
	testcleanup.Add(t, func() {
		testwait.Returns(t, "the other task's background work to return once the test's context ended", background.Wait)
	})
	patchHubIssue(t, otherTask, key, map[string]any{"title": "Ship the widgets"})
	rig.PassQuiet(t)
	delta := conn.EventDelta(t, rig.Database, "t")
	if got := liveMapValues(t, delta, "issue_titles"); got[key] != "Ship the widgets" {
		t.Fatalf("the delta's issue_titles = %v, want %s retitled by the other task", got, key)
	}
	testserver.RequireLandsOnRead(t, rig.Handler, rig.Database, core.DeliveryLiveTimelineForTest, snapshot.Body, delta, "")
}

// The clock stands still at noon, so the pull request's leaving, two seconds on, is the view's
// first expiry, never the midnight one, and the test moves the clock past it rather than waiting.
func TestAPresetViewSendsItsOldestPullRequestLeavingWithoutAReadingTheDatabase(t *testing.T) {
	t.Parallel()
	clock := testserver.NewStillHubClock()
	rig := newMeasuredHubRig(t, clock)
	apitest.SeedHubSettings(t, rig.Database)
	now := clock.Now()
	apitest.UpsertPR(t, rig.Database, apitest.HubPR(1, now.Add(-28*24*time.Hour+2*time.Second)))
	apitest.UpsertPR(t, rig.Database, apitest.HubPR(2, now.Add(-time.Hour)))
	conn := testserver.NewFakeLiveConn()
	rig.Hub.Subscribe(conn, testserver.SubscribeFrame("p", testserver.PresetView(core.DeliveryLiveTimelineForTest, 28, "")))
	snapshot := conn.Snapshot(t, "p")
	rig.WaitConnected(t)
	rig.Settle(t)
	held := snapshot.Body
	clock.Advance(2 * core.ViewQuietForTest)
	rig.Settle(t)
	for drained := false; !drained; {
		select {
		case sent := <-conn.Frames:
			frame := sent.Frame
			earlier, ok := frame.(core.DeliveryLiveDelta)
			if !ok {
				t.Fatalf("frame before the expiry = %+v, want a delta of a change the snapshot did not hold", frame)
			}
			held = testserver.RequireLandsOnRead(t, rig.Handler, rig.Database, core.DeliveryLiveTimelineForTest, held, earlier, "")
		default:
			drained = true
		}
	}
	before := rig.HubAcquires()

	clock.Advance(3 * time.Second)
	delta := conn.Delta(t, "p")
	if got := rig.HubAcquires(); got != before {
		t.Fatalf("the hub took %d connections while the oldest pull request left, want none", got-before)
	}
	if got := delta.Items["prs"].Remove; !slices.Equal(got, []string{"acme/widgets#1"}) {
		t.Fatalf("the expiry's delta removes %v, want acme/widgets#1", got)
	}
	rig.RequireNothingSent(t, conn, "the expiry's one delta")
	testserver.RequireLandsOnRead(t, rig.Handler, rig.Database, core.DeliveryLiveTimelineForTest, held, delta, "")
}

// The clock stands still at noon UTC until the row moves it, so a real UTC midnight the row's run
// crosses decides nothing.
func TestAPipelineViewMovesItsDaysAtMidnightWithoutReadingTheDatabase(t *testing.T) {
	t.Parallel()
	clock := testserver.NewStillHubClock()
	rig := newMeasuredHubRig(t, clock)
	apitest.SeedHubSettings(t, rig.Database)
	conn := testserver.NewFakeLiveConn()
	rig.Hub.Subscribe(conn, testserver.SubscribeFrame("p", testserver.LivePipelineView(nil)))
	conn.Snapshot(t, "p")
	rig.WaitConnected(t)
	rig.SettlePastQuiet(t)
	before := rig.HubAcquires()

	now := clock.Now()
	clock.Advance(core.NextUTCMidnightForTest(now).Sub(now) + time.Second)
	delta := conn.Delta(t, "p")
	if got := rig.HubAcquires(); got != before {
		t.Fatalf("the hub took %d connections at midnight, want none", got-before)
	}
	var days []string
	if err := json.Unmarshal(delta.Set["days"], &days); err != nil {
		t.Fatalf("decode the delta's days %s: %v", delta.Set["days"], err)
	}
	var want struct {
		Days []string `json:"days"`
	}
	if err := json.Unmarshal(testserver.ReadDeliveryBody(t, rig.Database, core.DeliveryLivePipelineForTest, "at="+clock.Now().Format(time.RFC3339Nano)), &want); err != nil {
		t.Fatalf("decode GET /pipeline: %v", err)
	}
	if !slices.Equal(days, want.Days) {
		t.Fatalf("after midnight the delta's days = %v, GET /pipeline answers %v", days, want.Days)
	}
}

// TestAHubClockMovedBetweenTheWorkersReadAndItsArmStillFiresItsTimer moves the clock past the
// view's expiry inside the worker's arm of its timer, after the worker has read the clock and
// before the arm reads it, where a test's move can land when the race detector slows the worker.
// The clock stands still at noon and its timers fire only when the test moves it. So the row first
// runs out the recompute the relay's feed asked for (applyFeed) past the quiet, and waits for the
// worker to have armed its one timer for the view's expiry (AwaitArmedAt): the view then holds its
// answer with nothing dirty or computing, and the worker waits on that timer alone, since the row
// writes nothing more. The row then wakes the worker, as any mark would, so that it runs its loop
// once more with nothing due, reads the clock, stops its timer and arms it again for the expiry;
// inside that arm, before the arm reads the clock, the hook moves the clock a second past the
// expiry. A timer that names the moment fires at once, since the clock has passed it, and the
// expiry's recompute and its delta follow. One armed for the wait the worker read before the move
// would come due a second past the expiry, a moment nothing moves the clock to, and the row would
// give up waiting for the expiry's recompute.
//
// The hook moves the clock only at an arm where the view holds its answer for that expiry with
// nothing dirty or computing and no wake pending, so only the timer can wake the worker after it.
// The worker stopped its last timer before this arm, so the move fires nothing; and a move returns
// once each timer it fired has, so no wake of a timer an earlier move fired is still on its way.
//
// The listener's connection is waited for too before the hook is installed. On it the intake
// catches the change log up and reads the freshness row (readFreshness), and the row that read
// applies wakes the worker (hearFreshnessLocked) as a mark does: a first LISTEN that landed after
// the hook had answered true would send that wake after the clock moved, in the timer's place, and
// the row would pass however the arm placed its timer. The intake makes its "connected" note only
// once that read has applied its row, so once the note is made the read's wake is either pending,
// where the hook finds it and answers false, or spent. Nothing else the intake can still owe here
// wakes the worker: a catch-up of the change log after a notification, or a freshness
// notification, follows only a write, and the row writes nothing after the generation starts.
func TestAHubClockMovedBetweenTheWorkersReadAndItsArmStillFiresItsTimer(t *testing.T) {
	t.Parallel()
	clock := testserver.NewStillHubClock()
	rig := newClockedHubRig(t, clock)
	apitest.SeedHubSettings(t, rig.Database)
	conn := testserver.NewFakeLiveConn()
	rig.Hub.Subscribe(conn, testserver.SubscribeFrame("p", testserver.LivePipelineView(nil)))
	conn.Snapshot(t, "p")
	rig.SettlePastQuiet(t)
	rig.WaitFor(t, 0, "the listener's connection", testserver.ListenerConnected)
	var expiry time.Time
	core.DeliveryHubMuForTest(rig.Hub).Lock()
	for _, view := range core.HubGenerationViewsForTest(core.DeliveryHubGenerationForTest(rig.Hub)) {
		expiry = core.DeliveryViewExpiryForTest(view)
	}
	core.DeliveryHubMuForTest(rig.Hub).Unlock()
	if expiry.IsZero() {
		t.Fatal("the pipeline view's answer names no expiry")
	}
	clock.AwaitArmedAt(t, "the hub's timer for the view's expiry at "+expiry.Format(time.RFC3339Nano), expiry)
	clock.OnArm(func() bool {
		core.DeliveryHubMuForTest(rig.Hub).Lock()
		g := core.DeliveryHubGenerationForTest(rig.Hub)
		ready := g != nil && len(core.HubGenerationViewsForTest(g)) == 1 && len(core.HubGenerationWakeWorkForTest(g)) == 0
		if ready {
			for _, view := range core.HubGenerationViewsForTest(g) {
				ready = ready && core.DeliveryViewBodyForTest(view) != nil && !core.DeliveryViewDirtyForTest(view) && !core.DeliveryViewComputingForTest(view) && core.DeliveryViewExpiryForTest(view).Equal(expiry)
			}
		}
		core.DeliveryHubMuForTest(rig.Hub).Unlock()
		if ready {
			clock.Set(expiry.Add(time.Second))
		}
		return ready
	})
	core.DeliveryHubMuForTest(rig.Hub).Lock()
	wake := core.HubGenerationWakeWorkForTest(core.DeliveryHubGenerationForTest(rig.Hub))
	core.DeliveryHubMuForTest(rig.Hub).Unlock()
	core.SignalForTest(wake)
	rig.WaitFor(t, 0, "the expiry's recompute", func(note core.DeliveryHubNoteForTest) bool {
		return core.DeliveryHubNoteWhatForTest(&note) == "recompute end" && core.DeliveryHubNoteCauseForTest(&note) == core.DeliveryCauseExpiryForTest
	})
	delta := conn.Delta(t, "p")
	var days []string
	if err := json.Unmarshal(delta.Set["days"], &days); err != nil {
		t.Fatalf("decode the delta's days %s: %v", delta.Set["days"], err)
	}
	var want struct {
		Days []string `json:"days"`
	}
	if err := json.Unmarshal(testserver.ReadDeliveryBody(t, rig.Database, core.DeliveryLivePipelineForTest, "at="+clock.Now().Format(time.RFC3339Nano)), &want); err != nil {
		t.Fatalf("decode GET /pipeline: %v", err)
	}
	if !slices.Equal(days, want.Days) {
		t.Fatalf("after midnight the delta's days = %v, GET /pipeline answers %v", days, want.Days)
	}
}

func TestFreshnessIsSentOnlyWhenItsVerdictChanges(t *testing.T) {
	t.Parallel()
	clock := newHeldHubClock()
	rig := newClockedHubRig(t, clock)
	apitest.SeedHubSettings(t, rig.Database)
	conn := testserver.NewFakeLiveConn()
	rig.Hub.Subscribe(conn, testserver.SubscribeFrame("m", testserver.MeasuresRange(time.Date(2024, 6, 1, 0, 0, 0, 0, time.UTC), time.Date(2024, 6, 8, 0, 0, 0, 0, time.UTC), "")))
	conn.Snapshot(t, "m")
	rig.WaitConnected(t)
	pool := rig.Database.Pool

	for range 2 {
		at := clock.Now()
		if err := delivery.RecordReconcileSuccess(t.Context(), pool, at); err != nil {
			t.Fatalf("record a reconcile: %v", err)
		}
		rig.WaitFreshnessHeard(t, "the hub to hear the reconcile that changed no verdict", reconciledAt(at))
		conn.Empty(t, "a reconcile that changed no verdict")
	}
	if err := delivery.RecordReconcileError(t.Context(), pool, "GitHub answered 502"); err != nil {
		t.Fatalf("record a reconcile error: %v", err)
	}
	failed := conn.Freshness(t, "the freshness frame naming the error")
	if failed.Freshness.LastError == nil || *failed.Freshness.LastError != "GitHub answered 502" || len(failed.Stale) != 0 {
		t.Fatalf("the error's freshness frame = %+v, want last_error \"GitHub answered 502\" and nothing stale", failed)
	}
	cleared := clock.Now()
	if err := delivery.RecordReconcileSuccess(t.Context(), pool, cleared); err != nil {
		t.Fatalf("record the next reconcile: %v", err)
	}
	clearing := conn.Freshness(t, "the freshness frame clearing the error")
	if clearing.Freshness.LastError != nil || len(clearing.Stale) != 0 {
		t.Fatalf("the clearing freshness frame = %+v, want no last_error and nothing stale", clearing)
	}
	rig.WaitFreshnessHeard(t, "the hub to hear the reconcile that cleared the error", reconciledAt(cleared))
	conn.Empty(t, "the clearing frame")

	clock.Advance(core.DeliveryStaleAfterForTest + time.Second)
	stale := conn.Freshness(t, "the freshness frame naming the stale sources")
	if !slices.Equal(stale.Stale, []string{"prs", "runs", "ci"}) {
		t.Fatalf("the stale freshness frame names %v, want [prs runs ci]", stale.Stale)
	}
	passed := clock.Now()
	if err := delivery.RecordReconcileSuccess(t.Context(), pool, passed); err != nil {
		t.Fatalf("record the reconcile that clears the stale sources: %v", err)
	}
	again := conn.Freshness(t, "the freshness frame clearing the stale sources")
	if len(again.Stale) != 0 || again.Freshness.LastError != nil {
		t.Fatalf("the freshness frame after the next pass = %+v, want nothing stale and no last_error", again)
	}
	rig.WaitFreshnessHeard(t, "the hub to hear the pass that cleared the stale sources", reconciledAt(passed))
	conn.Empty(t, "the frame clearing the stale sources")
}

func TestAnUnfetchablePullRequestSendsAFreshnessFrame(t *testing.T) {
	t.Parallel()
	rig := testserver.NewStillHubRig(t, nil)
	apitest.SeedHubSettings(t, rig.Database)
	apitest.UpsertPR(t, rig.Database, apitest.HubPR(1, rig.Clock.Now().Add(-3*time.Hour)))
	conn := testserver.NewFakeLiveConn()
	rig.Hub.Subscribe(conn, testserver.SubscribeFrame("p", testserver.PresetView(core.DeliveryLiveTimelineForTest, 7, "")))
	snapshot := conn.Snapshot(t, "p")
	rig.WaitConnected(t)
	rig.SettlePastQuiet(t)

	if err := delivery.MarkPullRequestUnfetchable(t.Context(), rig.Database.Pool, "acme/widgets", 1, "the pull request is gone"); err != nil {
		t.Fatalf("mark the pull request unfetchable: %v", err)
	}
	rig.PassQuiet(t)
	delta := conn.Delta(t, "p")
	if got := testserver.LiveUpsertIDs(t, delta, "prs"); !slices.Equal(got, []string{"acme/widgets#1"}) {
		t.Fatalf("the mark's delta upserts %v, want acme/widgets#1", got)
	}
	testserver.RequireLandsOnRead(t, rig.Handler, rig.Database, core.DeliveryLiveTimelineForTest, snapshot.Body, delta, "")
	fresh := conn.Freshness(t, "the freshness frame carrying the unfetchable count")
	if fresh.Freshness.UnfetchableCount != 1 {
		t.Fatalf("the freshness frame's unfetchable_count = %d, want 1", fresh.Freshness.UnfetchableCount)
	}
	rig.RequireNothingSentPastQuiet(t, conn, "the mark's delta and freshness frame")
}

// A page keeps the last verdict it was sent, and the hub sends one to its open pages only when the
// verdict changes, so a socket that was down at a change, and a page that held no delivery view
// then, would show the old verdict for good. A subscription is therefore sent the verdict the hub
// knows right after its first answer: a socket opened since, one that resumes with nothing to
// catch up, and a page's next view on a socket it already holds. The first verdict is set
// silently, from the read whose body the first subscription is answered, so that one is told
// nothing more.
func TestASubscriptionAfterAVerdictChangeIsSentThatVerdict(t *testing.T) {
	t.Parallel()
	rig := testserver.NewStillHubRig(t, nil)
	apitest.SeedHubSettings(t, rig.Database)
	measures := testserver.MeasuresRange(time.Date(2024, 6, 1, 0, 0, 0, 0, time.UTC), time.Date(2024, 6, 8, 0, 0, 0, 0, time.UTC), "")
	at := time.Date(2024, 6, 4, 12, 0, 0, 0, time.UTC)
	page := testserver.NewFakeLiveConn()
	rig.Hub.Subscribe(page, testserver.SubscribeFrame("m", measures))
	held := page.Snapshot(t, "m")
	rig.RequireNothingSentPastQuiet(t, page, "the first snapshot, whose verdict is set silently")
	rig.WaitConnected(t)

	if err := delivery.RecordReconcileError(t.Context(), rig.Database.Pool, "GitHub answered 502"); err != nil {
		t.Fatalf("record a reconcile error: %v", err)
	}
	requireVerdict := func(conn *testserver.FakeLiveConn, what string) {
		t.Helper()
		verdict := conn.Freshness(t, what)
		if verdict.Freshness.LastError == nil || *verdict.Freshness.LastError != "GitHub answered 502" || len(verdict.Stale) != 0 {
			t.Fatalf("%s = %+v, want last_error \"GitHub answered 502\" and nothing stale", what, verdict)
		}
		rig.RequireNothingSentPastQuiet(t, conn, what)
	}
	requireVerdict(page, "the verdict the change sent the open page")

	opened := testserver.NewFakeLiveConn()
	rig.Hub.Subscribe(opened, testserver.SubscribeFrame("m", measures))
	opened.Snapshot(t, "m")
	requireVerdict(opened, "the verdict after a new socket's snapshot")

	resumed := testserver.NewFakeLiveConn()
	resume := testserver.SubscribeFrame("m", measures)
	resume.Resume = &core.DeliveryLiveResume{Seq: held.Seq, Revs: held.Revs}
	rig.Hub.Subscribe(resumed, resume)
	requireVerdict(resumed, "the verdict for a resume with nothing to catch up")

	rig.Hub.Subscribe(page, testserver.SubscribeFrame("p", testserver.LivePipelineView(&at)))
	page.Snapshot(t, "p")
	requireVerdict(page, "the verdict after the page's next view's snapshot")
}

func TestASubscriberGetsTheGETBodyAsItsSnapshot(t *testing.T) {
	t.Parallel()
	rig := testserver.NewStillHubRig(t, nil)
	apitest.SeedHubSettings(t, rig.Database)
	now := rig.Clock.Now()
	fixed := time.Date(2024, 6, 3, 12, 0, 0, 0, time.UTC)
	for i, merged := range []time.Time{fixed, fixed.Add(3 * time.Hour), now.Add(-26 * time.Hour), now.Add(-2 * time.Hour)} {
		apitest.UpsertPR(t, rig.Database, apitest.HubPR(i+1, merged))
	}
	upsertDeploy(t, rig.Database, 100, fixed.Add(time.Hour), fixed.Add(2*time.Hour))
	upsertDeploy(t, rig.Database, 101, now.Add(-25*time.Hour), now.Add(-24*time.Hour))

	from, to := time.Date(2024, 6, 1, 0, 0, 0, 0, time.UTC), time.Date(2024, 6, 8, 0, 0, 0, 0, time.UTC)
	at := fixed.Add(30 * time.Hour)
	conn := testserver.NewFakeLiveConn()
	for i, test := range []struct {
		sub   string
		view  core.DeliveryLiveView
		kind  string
		query string
	}{
		{sub: "timeline", view: testserver.TimelineRange(from, to, "author=octocat"), kind: core.DeliveryLiveTimelineForTest, query: "author=octocat"},
		{sub: "measures", view: testserver.MeasuresRange(from, to, ""), kind: core.DeliveryLiveMeasuresForTest},
		{sub: "pipeline", view: testserver.LivePipelineView(&at), kind: core.DeliveryLivePipelineForTest, query: "at=" + at.Format(time.RFC3339Nano)},
		{sub: "preset", view: testserver.PresetView(core.DeliveryLiveTimelineForTest, 7, ""), kind: core.DeliveryLiveTimelineForTest},
	} {
		rig.Hub.Subscribe(conn, testserver.SubscribeFrame(test.sub, test.view))
		snapshot := conn.Snapshot(t, test.sub)
		if i > 0 {
			conn.Freshness(t, "the verdict after the snapshot of "+test.sub)
		}
		apitest.RequireSameBody(t, test.sub, snapshot.Body, testserver.FreshViewBody(t, rig.Handler, rig.Database, test.kind, snapshot.Body, test.query))
		if snapshot.Seq == "" || len(snapshot.Revs.Fields) == 0 {
			t.Fatalf("%s snapshot seq = %q, revs = %+v; want its change position and every revision", test.sub, snapshot.Seq, snapshot.Revs)
		}
	}
}

func TestAMergedPullRequestReachesTheSubscriberAsOneDelta(t *testing.T) {
	t.Parallel()
	rig := testserver.NewStillHubRig(t, nil)
	apitest.SeedHubSettings(t, rig.Database)
	now := rig.Clock.Now()
	apitest.UpsertPR(t, rig.Database, apitest.HubPR(1, now.Add(-30*time.Hour)))
	conn := testserver.NewFakeLiveConn()
	rig.Hub.Subscribe(conn, testserver.SubscribeFrame("p", testserver.PresetView(core.DeliveryLiveTimelineForTest, 7, "")))
	snapshot := conn.Snapshot(t, "p")
	rig.SettlePastQuiet(t)

	apitest.UpsertPR(t, rig.Database, apitest.HubPR(2, rig.Clock.Now().Add(-time.Hour)))
	rig.PassQuiet(t)
	delta := conn.Delta(t, "p")
	set, items, mapsChanged, counts := liveSections(delta)
	if !slices.Equal(items, []string{"prs"}) || !slices.Equal(testserver.LiveUpsertIDs(t, delta, "prs"), []string{"acme/widgets#2"}) || len(delta.Items["prs"].Remove) != 0 {
		t.Fatalf("delta items = %v, prs upsert %v remove %v; want acme/widgets#2 upserted alone", items, testserver.LiveUpsertIDs(t, delta, "prs"), delta.Items["prs"].Remove)
	}
	if !slices.Equal(set, []string{"measures", "window"}) || len(mapsChanged) != 0 {
		t.Fatalf("delta set = %v, maps = %v; want measures and window, and no map", set, mapsChanged)
	}
	var held struct {
		FacetCounts map[string]map[string]int `json:"facet_counts"`
		ColorCounts map[string]map[string]int `json:"color_counts"`
	}
	if err := json.Unmarshal(snapshot.Body, &held); err != nil {
		t.Fatalf("decode the snapshot's counts: %v", err)
	}
	for _, name := range counts {
		before := map[string]map[string]map[string]int{"facet_counts": held.FacetCounts, "color_counts": held.ColorCounts}[name]
		for facet, values := range liveCounts(delta, name) {
			for value, count := range values {
				if previous, ok := before[facet][value]; ok && previous == count {
					t.Fatalf("delta %s[%s][%s] = %d, the count the page already holds", name, facet, value, count)
				}
			}
		}
	}
	if len(counts) == 0 {
		t.Fatal("the merge moved no count")
	}
	testserver.RequireLandsOnRead(t, rig.Handler, rig.Database, core.DeliveryLiveTimelineForTest, snapshot.Body, delta, "")
	rig.RequireNothingSentPastQuiet(t, conn, "the merge's one delta")
}

func TestAReconcilePassThatFindsNothingNewSendsNothing(t *testing.T) {
	t.Parallel()
	rig := testserver.NewStillHubRig(t, nil)
	apitest.SeedHubSettings(t, rig.Database)
	if err := delivery.RecordReconcileSuccess(t.Context(), rig.Database.Pool, rig.Clock.Now()); err != nil {
		t.Fatalf("record a reconcile: %v", err)
	}
	now := rig.Clock.Now()
	prs := []delivery.DeliveryPullRequest{apitest.HubPR(1, now.Add(-30*time.Hour)), apitest.HubPR(2, now.Add(-3*time.Hour))}
	for _, pr := range prs {
		apitest.UpsertPR(t, rig.Database, pr)
	}
	upsertDeploy(t, rig.Database, 100, now.Add(-29*time.Hour), now.Add(-28*time.Hour))
	conn := testserver.NewFakeLiveConn()
	rig.Hub.Subscribe(conn, testserver.SubscribeFrame("p", testserver.PresetView(core.DeliveryLiveTimelineForTest, 7, "")))
	conn.Snapshot(t, "p")
	rig.WaitFor(t, 0, "the listener's first connection", testserver.ListenerConnected)
	rig.SettlePastQuiet(t)

	for _, pr := range prs {
		apitest.UpsertPR(t, rig.Database, pr)
	}
	upsertDeploy(t, rig.Database, 100, now.Add(-29*time.Hour), now.Add(-28*time.Hour))
	passed := rig.Clock.Now()
	if err := delivery.RecordReconcileSuccess(t.Context(), rig.Database.Pool, passed); err != nil {
		t.Fatalf("record the pass: %v", err)
	}
	rig.WaitFreshnessHeard(t, "the hub to hear the reconcile pass recorded at "+passed.UTC().Format(time.RFC3339Nano), reconciledAt(passed))
	rig.RequireNothingSentPastQuiet(t, conn, "a reconcile pass that found nothing new")
}

func freshnessRange() core.DeliveryLiveView {
	return testserver.MeasuresRange(time.Date(2024, 6, 1, 0, 0, 0, 0, time.UTC), time.Date(2024, 6, 8, 0, 0, 0, 0, time.UTC), "")
}

// A freshness-only write (a reconcile pass, its error, a GitHub event) logs no delivery change and
// reaches the hub only as a delivery_freshness notification, which Postgres sends only to a
// connection that listens as the write commits. A generation's first recompute does not wait for
// its listener's first LISTEN, so a pass recorded between the two is notified to no connection of
// the hub's, and the hub hears it by reading the freshness row after that LISTEN (readFreshness).
// The listener's dials are held here until the pass has committed. The pass before it is past the
// stale threshold, so the page's first answer names the reconciled sources stale, and only a hub
// that heard the new pass sends the page the verdict that clears them.
func TestAPassRecordedBeforeTheListenersFirstListenReachesThePage(t *testing.T) {
	t.Parallel()
	recorded := make(chan struct{})
	rig := testserver.NewHubRig(t, func(hub *core.DeliveryHubForTest) {
		dial := (*core.DeliveryHubDialForTest(hub))
		(*core.DeliveryHubDialForTest(hub)) = func(ctx context.Context) (*pgx.Conn, error) {
			select {
			case <-recorded:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
			return dial(ctx)
		}
	})
	apitest.SeedHubSettings(t, rig.Database)
	pool := rig.Database.Pool
	if err := delivery.RecordReconcileSuccess(t.Context(), pool, rig.Clock.Now().Add(-core.DeliveryStaleAfterForTest-time.Minute)); err != nil {
		t.Fatalf("record a pass past the stale threshold: %v", err)
	}
	conn := testserver.NewFakeLiveConn()
	rig.Hub.Subscribe(conn, testserver.SubscribeFrame("m", freshnessRange()))
	conn.Snapshot(t, "m")

	passed := rig.Clock.Now()
	if err := delivery.RecordReconcileSuccess(t.Context(), pool, passed); err != nil {
		t.Fatalf("record the pass: %v", err)
	}
	close(recorded)
	fresh := conn.Freshness(t, "the freshness frame of the pass recorded before the listener's first LISTEN")
	if at := fresh.Freshness.LastReconcileAt; at == nil || at.Before(passed.Truncate(time.Microsecond)) || len(fresh.Stale) != 0 || fresh.Freshness.LastError != nil {
		t.Fatalf("the pass's freshness frame = %+v, want last_reconcile_at at %v, nothing stale and no last_error", fresh, passed)
	}
	rig.RequireNothingSent(t, conn, "the pass's freshness frame")
}

// The first recompute sets the hub's first verdict from its own read of the settings, while the
// listener may already apply a freshness notification: one applied after that read and before
// the recompute installs its answer is of a newer row, and an install that put the read's row in
// its place would keep the older verdict on every page until the next freshness write. The first
// recompute is held here once its read has returned (the "recompute read" note, made before the
// install takes the hub's lock) until the hub has heard a reconcile error recorded then; the page,
// answered with the read's verdict, is then sent the error's.
func TestAReconcileErrorHeardDuringTheFirstRecomputesReadReachesThePage(t *testing.T) {
	t.Parallel()
	read, release := make(chan struct{}), make(chan struct{})
	var hold sync.Once
	rig := testserver.NewHubRig(t, func(hub *core.DeliveryHubForTest) {
		observe := (*core.DeliveryHubObserveForTest(hub))
		(*core.DeliveryHubObserveForTest(hub)) = func(note core.DeliveryHubNoteForTest) {
			observe(note)
			if core.DeliveryHubNoteWhatForTest(&note) == "recompute read" {
				hold.Do(func() {
					close(read)
					select {
					case <-release:
					case <-core.DeliveryHubLifetimeForTest(hub).Done():
					}
				})
			}
		}
	})
	apitest.SeedHubSettings(t, rig.Database)
	conn := testserver.NewFakeLiveConn()
	rig.Hub.Subscribe(conn, testserver.SubscribeFrame("m", freshnessRange()))
	testwait.Receive(t, "the first recompute's read", read)
	rig.WaitFor(t, 0, "the listener's connection", testserver.ListenerConnected)
	if err := delivery.RecordReconcileError(t.Context(), rig.Database.Pool, "GitHub answered 502"); err != nil {
		t.Fatalf("record a reconcile error: %v", err)
	}
	rig.WaitFreshnessHeard(t, "the hub to hear the error recorded while the first recompute held its read", func(heard core.DeliveryFreshnessHeardForTest) bool {
		return core.DeliveryFreshnessHeardLastErrorForTest(&heard) != nil && *core.DeliveryFreshnessHeardLastErrorForTest(&heard) == "GitHub answered 502"
	})
	close(release)
	conn.Snapshot(t, "m")
	fresh := conn.Freshness(t, "the freshness frame naming the error heard while the first recompute read")
	if fresh.Freshness.LastError == nil || *fresh.Freshness.LastError != "GitHub answered 502" || len(fresh.Stale) != 0 {
		t.Fatalf("the error's freshness frame = %+v, want last_error \"GitHub answered 502\" and nothing stale", fresh)
	}
	rig.RequireNothingSent(t, conn, "the error's freshness frame")
}

// Each row records a reconcile error of 1,200 two-byte runes and has the hub take it in through one
// read of the freshness row: the read after a LISTEN, of an error recorded while the listener was
// down, which was notified to no connection of the hub's and is no change that the change log holds,
// and whose frame must name the whole of it; and the first recompute's read, of an error recorded
// before the first subscribe, whose verdict, set silently, must name the whole of it. In that row
// the listener's dials are held until the verdict has been read, so no read after a LISTEN sets it
// first. Each row then records a GitHub event (delivery.RecordEventAt), which writes last_event_at
// alone, so the read that its notification asks for finds the standing error and changes nothing of
// the verdict: the page must be sent nothing.
func TestALongReconcileErrorReachesThePageWhole(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("é", 1200)
	requireWhole := func(t *testing.T, got *string, what string) {
		t.Helper()
		if got == nil {
			t.Fatalf("%s is none, want the error's 1200 runes", what)
		}
		if *got != long {
			t.Fatalf("%s holds %d runes in %d bytes, want the error's 1200 runes (2400 bytes)",
				what, utf8.RuneCountInString(*got), len(*got))
		}
	}
	requireNothingOnANotification := func(t *testing.T, rig *testserver.HubRig, conn *testserver.FakeLiveConn) {
		t.Helper()
		pool := rig.Database.Pool
		if err := delivery.RecordEventAt(t.Context(), pool); err != nil {
			t.Fatalf("record a GitHub event: %v", err)
		}
		settings, err := delivery.GetSettings(t.Context(), pool)
		if err != nil {
			t.Fatalf("read the delivery settings: %v", err)
		}
		if settings.LastEventAt == nil {
			t.Fatal("the delivery settings name no last_event_at after a GitHub event was recorded")
		}
		rig.WaitFreshnessHeard(t, "the hub to hear the GitHub event's notification", func(heard core.DeliveryFreshnessHeardForTest) bool {
			return core.DeliveryFreshnessHeardLastEventAtForTest(&heard) != nil && !core.DeliveryFreshnessHeardLastEventAtForTest(&heard).Before(*settings.LastEventAt)
		})
		rig.RequireNothingSent(t, conn, "the notification of a GitHub event beside the standing error")
	}

	t.Run("the read after a LISTEN", func(t *testing.T) {
		var blind atomic.Bool
		recorded := make(chan struct{})
		var dials apitest.ListenerDials
		rig := testserver.NewHubRig(t, func(hub *core.DeliveryHubForTest) {
			dial := dials.Wrap((*core.DeliveryHubDialForTest(hub)))
			(*core.DeliveryHubDialForTest(hub)) = func(ctx context.Context) (*pgx.Conn, error) {
				if blind.Load() {
					select {
					case <-recorded:
					case <-ctx.Done():
						return nil, ctx.Err()
					}
				}
				return dial(ctx)
			}
		})
		apitest.SeedHubSettings(t, rig.Database)
		conn := testserver.NewFakeLiveConn()
		rig.Hub.Subscribe(conn, testserver.SubscribeFrame("m", freshnessRange()))
		conn.Snapshot(t, "m")
		rig.WaitFor(t, 0, "the listener's first connection", testserver.ListenerConnected)
		start := rig.Mark()

		blind.Store(true)
		apitest.TerminateListener(t, rig.Database, &dials)
		if err := delivery.RecordReconcileError(t.Context(), rig.Database.Pool, long); err != nil {
			t.Fatalf("record a reconcile error: %v", err)
		}
		close(recorded)
		rig.WaitFor(t, start, "the listener's reconnection", testserver.ListenerConnected)
		fresh := conn.Freshness(t, "the freshness frame naming the error recorded while the listener was down")
		requireWhole(t, fresh.Freshness.LastError, "the freshness frame's last_error")
		if len(fresh.Stale) != 0 {
			t.Fatalf("the error's freshness frame names %v stale, want nothing", fresh.Stale)
		}
		requireNothingOnANotification(t, rig, conn)
	})

	t.Run("the first recompute's read", func(t *testing.T) {
		listen := make(chan struct{})
		rig := testserver.NewHubRig(t, func(hub *core.DeliveryHubForTest) {
			dial := (*core.DeliveryHubDialForTest(hub))
			(*core.DeliveryHubDialForTest(hub)) = func(ctx context.Context) (*pgx.Conn, error) {
				select {
				case <-listen:
				case <-ctx.Done():
					return nil, ctx.Err()
				}
				return dial(ctx)
			}
		})
		apitest.SeedHubSettings(t, rig.Database)
		if err := delivery.RecordReconcileError(t.Context(), rig.Database.Pool, long); err != nil {
			t.Fatalf("record a reconcile error: %v", err)
		}
		conn := testserver.NewFakeLiveConn()
		rig.Hub.Subscribe(conn, testserver.SubscribeFrame("m", freshnessRange()))
		conn.Snapshot(t, "m")
		first := testwait.Until(t, "the hub's first verdict", func() (core.DeliveryFreshnessVerdictForTest, bool) {
			core.DeliveryHubMuForTest(rig.Hub).Lock()
			defer core.DeliveryHubMuForTest(rig.Hub).Unlock()
			g := core.DeliveryHubGenerationForTest(rig.Hub)
			if g == nil || !core.HubGenerationKnownForTest(g) {
				return core.DeliveryFreshnessVerdictForTest{}, false
			}
			return core.HubGenerationSentForTest(g), true
		})
		requireWhole(t, core.DeliveryFreshnessVerdictLastErrorForTest(&first), "the first verdict's last_error")
		close(listen)
		rig.WaitFor(t, 0, "the listener's connection", testserver.ListenerConnected)
		requireNothingOnANotification(t, rig, conn)
	})
}

func listenWithNoRights(t *testing.T, database *store.Store, channel string) *pgx.Conn {
	t.Helper()
	ctx := testwait.Context(t)
	role, password := "listener_"+strings.ReplaceAll(uuid.NewString(), "-", ""), uuid.NewString()
	if _, err := database.Pool.Exec(ctx, "create role "+role+" login password '"+password+"'"); err != nil {
		t.Fatalf("create the listening login (this test needs a role that may create roles): %v", err)
	}
	testcleanup.Add(t, func() {
		if _, err := database.Pool.Exec(context.Background(), "drop role "+role); err != nil {
			t.Errorf("drop the listening login: %v", err)
		}
	})
	config := database.Pool.Config().ConnConfig.Copy()
	config.User, config.Password = role, password
	conn, err := pgx.ConnectConfig(ctx, config)
	if err != nil {
		t.Fatalf("connect the listening login: %v", err)
	}
	testcleanup.Add(t, func() { _ = conn.Close(context.Background()) })
	if _, err := conn.Exec(ctx, "listen "+channel); err != nil {
		t.Fatalf("listen on %s: %v", channel, err)
	}
	return conn
}

func TestALoginThatListensHearsNoReconcileErrorAndThePageShowsItWhole(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	rig := testserver.NewHubRig(t, nil)
	apitest.SeedHubSettings(t, rig.Database)
	pool := rig.Database.Pool
	login := listenWithNoRights(t, rig.Database, "delivery_freshness")
	conn := testserver.NewFakeLiveConn()
	rig.Hub.Subscribe(conn, testserver.SubscribeFrame("m", freshnessRange()))
	conn.Snapshot(t, "m")
	rig.WaitConnected(t)

	reconcileError := "GitHub answered 502 for acme/quillfeather" + strings.Repeat(" marmalade", 120)
	if err := delivery.RecordReconcileError(ctx, pool, reconcileError); err != nil {
		t.Fatalf("record a reconcile error: %v", err)
	}
	failed := conn.Freshness(t, "the freshness frame naming the error")
	if failed.Freshness.LastError == nil || *failed.Freshness.LastError != reconcileError {
		t.Fatalf("the error's freshness frame = %+v, want the whole of the error, %q", failed, reconcileError)
	}
	if err := delivery.RecordEventAt(ctx, pool); err != nil {
		t.Fatalf("record a GitHub event: %v", err)
	}
	if err := delivery.RecordReconcileSuccess(ctx, pool, rig.Clock.Now()); err != nil {
		t.Fatalf("record the pass that clears the error: %v", err)
	}
	cleared := conn.Freshness(t, "the freshness frame clearing the error")
	if cleared.Freshness.LastError != nil {
		t.Fatalf("the clearing freshness frame = %+v, want no last_error", cleared)
	}

	for _, write := range []struct {
		name  string
		error bool
	}{{"the reconcile error", true}, {"the GitHub event beside the error", true}, {"the pass that clears the error", false}} {
		notification, err := login.WaitForNotification(ctx)
		if err != nil {
			t.Fatalf("hear the notification of %s: %v", write.name, err)
		}
		var heard map[string]any
		if err := json.Unmarshal([]byte(notification.Payload), &heard); err != nil {
			t.Fatalf("the notification of %s, %q, is not JSON: %v", write.name, notification.Payload, err)
		}
		if said, named := heard["last_error"]; !named || (said != nil) != write.error {
			t.Errorf("the notification of %s names last_error %v, so a server that takes the error from it shows the wrong thing: want one: %t", write.name, said, write.error)
		}
		for _, word := range []string{"GitHub", "502", "acme", "quillfeather", "marmalade"} {
			if strings.Contains(notification.Payload, word) {
				t.Errorf("a login with no right in the database hears %q in the notification of %s: %.200s", word, write.name, notification.Payload)
			}
		}
	}
}

func TestTheHubTakesAnErrorFromItsRowWhateverTextTheNotificationCarries(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	rig := testserver.NewHubRig(t, nil)
	apitest.SeedHubSettings(t, rig.Database)
	conn := testserver.NewFakeLiveConn()
	rig.Hub.Subscribe(conn, testserver.SubscribeFrame("m", freshnessRange()))
	conn.Snapshot(t, "m")
	rig.WaitConnected(t)

	reconcileError := strings.Repeat("é", 1200)
	tx, err := rig.Database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if _, err := tx.Exec(ctx, `alter table delivery_settings disable trigger delivery_settings_changed`); err != nil {
		t.Fatalf("keep the schema from sending its own notification: %v", err)
	}
	if _, err := tx.Exec(ctx, `update delivery_settings set last_error = $1 where singleton`, reconcileError); err != nil {
		t.Fatalf("record the error: %v", err)
	}
	if _, err := tx.Exec(ctx, `select pg_notify('delivery_freshness', json_build_object(
		'last_event_at', last_event_at, 'last_reconcile_at', last_reconcile_at, 'last_error', left(last_error, 1000))::text)
		from delivery_settings where singleton`); err != nil {
		t.Fatalf("send a notification that carries the start of the error: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the error and its notification: %v", err)
	}
	failed := conn.Freshness(t, "the freshness frame naming the error")
	if failed.Freshness.LastError == nil || *failed.Freshness.LastError != reconcileError {
		t.Fatalf("the error's freshness frame names %d runes of the error, want its 1200, which only the row holds",
			utf8.RuneCountInString(core.Deref(failed.Freshness.LastError)))
	}
}

func TestAPassRecordedWhileTheHubReadsAnErrorLeavesNoErrorOnThePage(t *testing.T) {
	t.Parallel()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{})
	held := apitest.NewHeldStatement(t, "from delivery_settings")
	rig := testserver.HubOnStore(t, handler, database, deps, storetest.TracedStore(t, database, held), testserver.NewStillHubClock(), nil)
	apitest.SeedHubSettings(t, rig.Database)
	conn := testserver.NewFakeLiveConn()
	rig.Hub.Subscribe(conn, testserver.SubscribeFrame("m", freshnessRange()))
	conn.Snapshot(t, "m")
	rig.WaitConnected(t)
	rig.Settle(t)

	held.Armed.Store(true)
	if err := delivery.RecordReconcileError(t.Context(), rig.Database.Pool, "GitHub answered 502"); err != nil {
		t.Fatalf("record a reconcile error: %v", err)
	}
	testwait.Receive(t, "the hub's read of the row that holds the error", held.Reached)
	passed := rig.Clock.Now()
	if err := delivery.RecordReconcileSuccess(t.Context(), rig.Database.Pool, passed); err != nil {
		t.Fatalf("record the pass that clears the error: %v", err)
	}
	rig.WaitFreshnessHeard(t, "the hub to hear the pass while it still holds what it read before", reconciledAt(passed))
	held.Let()
	rig.RequireNothingSent(t, conn, "a pass that cleared the error before the hub had read it")
}

// TestFailedReadsOfTheFreshnessRowAreTriedAgainOnceASecond: while the row cannot be read, each notification of a standing
// error asks for a read that fails, 100 ms apart on a clock that stands still, so retries of their own would come due apart
// and be counted apart.
func TestFailedReadsOfTheFreshnessRowAreTriedAgainOnceASecond(t *testing.T) {
	t.Parallel()
	const (
		events  = 5
		seconds = 3
		step    = 100 * time.Millisecond
	)
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{})
	recorder := &storetest.StatementRecorder{}
	rig := testserver.HubOnStore(t, handler, database, deps, storetest.TracedStore(t, database, recorder), testserver.NewStillHubClock(), nil)
	apitest.SeedHubSettings(t, rig.Database)
	pool := rig.Database.Pool
	conn := testserver.NewFakeLiveConn()
	rig.Hub.Subscribe(conn, testserver.SubscribeFrame("m", freshnessRange()))
	conn.Snapshot(t, "m")
	rig.WaitConnected(t)
	rig.SettlePastQuiet(t)
	reads := func() int {
		n := 0
		for _, statement := range recorder.Statements() {
			if strings.HasSuffix(statement, " from delivery_settings where singleton") {
				n++
			}
		}
		return n
	}
	rename := func(column, to string) {
		t.Helper()
		if _, err := pool.Exec(t.Context(), "alter table delivery_settings rename column "+column+" to "+to); err != nil {
			t.Fatalf("rename a column that only the hub's read names: %v", err)
		}
	}

	rename("production_apply_step_name", "renamed")
	before := reads()
	for event := range events {
		write := delivery.RecordEventAt
		if event == 0 {
			write = func(ctx context.Context, pool *store.Pool) error {
				return delivery.RecordReconcileError(ctx, pool, "GitHub answered 502")
			}
		}
		if err := write(t.Context(), pool); err != nil {
			t.Fatalf("write %d of the freshness row: %v", event+1, err)
		}
		testwait.Until(t, "the hub's read of the row for the notification", func() (int, bool) {
			made := reads() - before
			return made, made > event
		})
		rig.Settle(t)
		if made := reads() - before; made != event+1 {
			t.Fatalf("the hub read the freshness row %d times for %d notifications within a second, want once for each", made, event+1)
		}
		rig.Clock.Advance(step)
	}
	before = reads()
	for range seconds * int(time.Second/step) {
		rig.Clock.Advance(step)
		rig.Settle(t)
	}
	if made := reads() - before; made != seconds {
		t.Fatalf("after %d reads of the freshness row had failed, the hub read it %d times in %d s without an event, want once a second", events, made, seconds)
	}

	rename("renamed", "production_apply_step_name")
	rig.Clock.Advance(time.Second)
	fresh := conn.Freshness(t, "the freshness frame naming the error, once the row can be read again")
	if fresh.Freshness.LastError == nil || *fresh.Freshness.LastError != "GitHub answered 502" {
		t.Fatalf("the error's freshness frame = %+v, want last_error \"GitHub answered 502\"", fresh)
	}
	rig.RequireNothingSent(t, conn, "the error's freshness frame")
}

// TestARecomputeAfterTiedRowsAreWrittenAgainSendsNothing: a reconcile pass writes a failed run's
// jobs and the pull requests a deploy shipped again as they were, which logs no change but puts each
// row's new version after the rest of its table. The jobs started and finished together and the
// pull requests merged in one second, so an order neither read decides would come back changed on
// the next recompute, here one for a change no view shows, and the hub would send both runs again.
// The hub reads on a sequential scan, the plan that answers rows as they lie.
func TestARecomputeAfterTiedRowsAreWrittenAgainSendsNothing(t *testing.T) {
	t.Parallel()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{})
	deps.Store = &store.Store{Pool: storetest.Planned(t, database.Pool, storetest.SequentialScan)}
	rig := testserver.HubOn(t, handler, database, deps, testserver.NewStillHubClock(), nil)
	apitest.SeedHubSettings(t, rig.Database)
	ctx := context.Background()
	now := rig.Clock.Now().Truncate(time.Second)

	merged := now.Add(-30 * time.Hour)
	prs := []delivery.DeliveryPullRequest{apitest.HubPR(1, merged), apitest.HubPR(2, merged), apitest.HubPR(3, merged)}
	for _, pr := range prs {
		apitest.UpsertPR(t, rig.Database, pr)
	}
	upsertDeploy(t, rig.Database, 101, now.Add(-29*time.Hour), now.Add(-28*time.Hour))

	started, finished := now.Add(-27*time.Hour), now.Add(-26*time.Hour)
	failure, jobFailure, jobSkipped := delivery.DeliveryRunConclusionFailure, delivery.DeliveryJobConclusionFailure, delivery.DeliveryJobConclusionSkipped
	if err := delivery.UpsertRun(ctx, rig.Database.Pool, delivery.DeliveryRun{
		Repo: "acme/widgets", RunID: 102, Kind: delivery.DeliveryRunKindDeploy, HeadSHA: "sha102",
		HeadCommitAt: started, StartedAt: started, CompletedAt: &finished, Conclusion: &failure,
		URL: "https://github.com/acme/widgets/actions/runs/102", HeadBranch: new("main"), Event: new("push"),
	}); err != nil {
		t.Fatalf("upsert failed run 102: %v", err)
	}
	jobs := []delivery.DeliveryRunJob{
		{Repo: "acme/widgets", RunID: 102, Name: "test / unit", StartedAt: &started, CompletedAt: &finished, Conclusion: &jobFailure},
		{Repo: "acme/widgets", RunID: 102, Name: "lint", StartedAt: &started, CompletedAt: &finished, Conclusion: &jobFailure},
		{Repo: "acme/widgets", RunID: 102, Name: "build", StartedAt: &started, CompletedAt: &finished, Conclusion: &jobFailure},
		{Repo: "acme/widgets", RunID: 102, Name: "release / release", Conclusion: &jobSkipped},
	}
	if err := delivery.UpsertRunJobs(ctx, rig.Database.Pool, "acme/widgets", 102, nil, jobs, delivery.ListedAfterEnd(nil)); err != nil {
		t.Fatalf("upsert run 102's jobs: %v", err)
	}
	other := apitest.HubPR(9, now.Add(-30*24*time.Hour))
	other.Repo, other.URL = "acme/other", "https://github.com/acme/other/pull/9"
	apitest.UpsertPR(t, rig.Database, other)

	conn := testserver.NewFakeLiveConn()
	rig.Hub.Subscribe(conn, testserver.SubscribeFrame("p", testserver.PresetView(core.DeliveryLiveTimelineForTest, 7, "")))
	conn.Snapshot(t, "p")
	rig.SettlePastQuiet(t)

	if err := delivery.UpsertRunJobs(ctx, rig.Database.Pool, "acme/widgets", 102, nil, jobs[:1], delivery.ListedAfterEnd(nil)); err != nil {
		t.Fatalf("upsert run 102's first job again: %v", err)
	}
	apitest.UpsertPR(t, rig.Database, prs[0])
	start := rig.Mark()
	other.Title = "feat: a title no view shows"
	apitest.UpsertPR(t, rig.Database, other)
	rig.PassQuiet(t)
	rig.WaitFor(t, start, "the recompute of the change", func(note core.DeliveryHubNoteForTest) bool {
		return core.DeliveryHubNoteWhatForTest(&note) == "recompute end" && core.DeliveryHubNoteCauseForTest(&note) == core.DeliveryCauseChangeForTest
	})
	rig.RequireNothingSentPastQuiet(t, conn, "a recompute after tied rows were written again unchanged")
}

func TestIdenticalViewsShareOneRecompute(t *testing.T) {
	t.Parallel()
	rig := testserver.NewStillHubRig(t, nil)
	apitest.SeedHubSettings(t, rig.Database)
	apitest.UpsertPR(t, rig.Database, apitest.HubPR(1, rig.Clock.Now().Add(-30*time.Hour)))
	warm := testserver.NewFakeLiveConn()
	rig.Hub.Subscribe(warm, testserver.SubscribeFrame("m", testserver.PresetView(core.DeliveryLiveMeasuresForTest, 28, "")))
	warm.Snapshot(t, "m")
	rig.SettlePastQuiet(t)
	first, second := testserver.NewFakeLiveConn(), testserver.NewFakeLiveConn()
	start := rig.Mark()
	rig.Hub.Subscribe(first, testserver.SubscribeFrame("a", testserver.PresetView(core.DeliveryLiveTimelineForTest, 7, "author=octocat&repo=acme/widgets")))
	first.Snapshot(t, "a")
	first.Freshness(t, "the verdict the running generation already knows")
	rig.Hub.Subscribe(second, testserver.SubscribeFrame("b", testserver.PresetView(core.DeliveryLiveTimelineForTest, 7, "repo=acme%2Fwidgets&author=octocat")))
	second.Snapshot(t, "b")
	second.Freshness(t, "the verdict the first view's read set, after the second's snapshot")
	timeline := func(cause string) func(core.DeliveryHubNoteForTest) bool {
		begin := testserver.RecomputeBegin(cause)
		return func(note core.DeliveryHubNoteForTest) bool {
			return begin(note) && strings.HasPrefix(core.DeliveryHubNoteViewForTest(&note), core.DeliveryLiveTimelineForTest)
		}
	}
	if n := rig.Count(start, timeline("")); n != 1 {
		t.Fatalf("recomputes for two identical views = %d, want 1", n)
	}

	merged := rig.Mark()
	apitest.UpsertPR(t, rig.Database, apitest.HubPR(2, rig.Clock.Now().Add(-time.Hour)))
	rig.PassQuiet(t)
	first.Delta(t, "a")
	second.Delta(t, "b")
	if n := rig.Count(merged, timeline(core.DeliveryCauseChangeForTest)); n != 1 {
		t.Fatalf("recomputes for one merge both views show = %d, want 1", n)
	}
}

// TestABurstCoalescesIntoOneRecompute writes 50 merges on a clock that stands still, so the burst
// is one instant to the hub however long the writes take: nothing is due until the clock moves
// viewQuiet past the last mark, and then one recompute sends all 50 in one delta.
func TestABurstCoalescesIntoOneRecompute(t *testing.T) {
	t.Parallel()
	rig := testserver.NewStillHubRig(t, nil)
	clock := rig.Clock
	apitest.SeedHubSettings(t, rig.Database)
	conn := testserver.NewFakeLiveConn()
	rig.Hub.Subscribe(conn, testserver.SubscribeFrame("p", testserver.PresetView(core.DeliveryLiveTimelineForTest, 7, "")))
	conn.Snapshot(t, "p")

	rig.SettlePastQuiet(t)
	start := rig.Mark()
	now := clock.Now()
	for n := 1; n <= 50; n++ {
		apitest.UpsertPR(t, rig.Database, apitest.HubPR(n, now.Add(-time.Duration(n)*time.Minute)))
	}
	core.DeliveryHubCatchUpNowForTest(rig.Hub)
	rig.RequireNothingSent(t, conn, "a burst the clock has not moved past")
	if n := rig.Count(start, testserver.RecomputeBegin(core.DeliveryCauseChangeForTest)); n != 0 {
		t.Fatalf("recomputes before the burst's quiet passed = %d, want 0", n)
	}

	clock.Advance(core.ViewQuietForTest)
	delta := conn.Delta(t, "p")
	if got := len(testserver.LiveUpsertIDs(t, delta, "prs")); got != 50 {
		t.Fatalf("the burst's delta upserts %d pull requests, want all 50", got)
	}
	rig.RequireNothingSentPastQuiet(t, conn, "the burst's one delta")
	if n := rig.Count(start, testserver.RecomputeBegin(core.DeliveryCauseChangeForTest)); n != 1 {
		t.Fatalf("recomputes for a burst of 50 upserts = %d, want 1", n)
	}
}

func TestOneRecomputeAtATime(t *testing.T) {
	t.Parallel()
	var inFlight, most atomic.Int32
	var holding atomic.Bool
	begun, held := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(held) })
	rig := testserver.NewStillHubRig(t, func(hub *core.DeliveryHubForTest) {
		observe := (*core.DeliveryHubObserveForTest(hub))
		(*core.DeliveryHubObserveForTest(hub)) = func(note core.DeliveryHubNoteForTest) {
			switch core.DeliveryHubNoteWhatForTest(&note) {
			case "recompute begin":
				n := inFlight.Add(1)
				for {
					seen := most.Load()
					if n <= seen || most.CompareAndSwap(seen, n) {
						break
					}
				}
				if holding.CompareAndSwap(true, false) {
					close(begun)
					<-held
				}
			case "recompute end":
				inFlight.Add(-1)
			}
			observe(note)
		}
	})
	testcleanup.Add(t, release)
	apitest.SeedHubSettings(t, rig.Database)
	conn := testserver.NewFakeLiveConn()
	views := []core.DeliveryLiveView{
		testserver.PresetView(core.DeliveryLiveTimelineForTest, 7, ""), testserver.PresetView(core.DeliveryLiveTimelineForTest, 14, ""),
		testserver.PresetView(core.DeliveryLiveMeasuresForTest, 7, ""), testserver.PresetView(core.DeliveryLiveMeasuresForTest, 28, ""), testserver.LivePipelineView(nil),
	}
	subs := make([]string, len(views))
	for i, view := range views {
		subs[i] = "v" + strconv.Itoa(i)
		rig.Hub.Subscribe(conn, testserver.SubscribeFrame(subs[i], view))
	}
	conn.FirstSnapshots(t, subs...)
	rig.SettlePastQuiet(t)

	holding.Store(true)
	apitest.UpsertPR(t, rig.Database, apitest.HubPR(1, rig.Clock.Now().Add(-time.Hour)))
	rig.PassQuiet(t)
	testwait.Receive(t, "the merge's first recompute, held open", begun)
	testwait.Until(t, "the merge to leave every other view due a recompute, or a second recompute to begin (how many are due)", func() (int, bool) {
		now := rig.Clock.Now()
		core.DeliveryHubMuForTest(rig.Hub).Lock()
		defer core.DeliveryHubMuForTest(rig.Hub).Unlock()
		due := 0
		for _, view := range core.HubGenerationViewsForTest(core.DeliveryHubGenerationForTest(rig.Hub)) {
			if at, _, ok := core.DeliveryViewDueAtForTest(view); ok && core.DeliveryViewDirtyForTest(view) && !at.After(now) {
				due++
			}
		}
		return due, due == len(views)-1 || most.Load() > 1
	})
	release()
	for range views {
		if _, ok := conn.Next(t, "every view's delta").(core.DeliveryLiveDelta); !ok {
			t.Fatal("want a delta for every view")
		}
	}
	if n := most.Load(); n != 1 {
		t.Fatalf("recomputes at once = %d, want 1", n)
	}
}

func TestAChangeOutsideAWindowRecomputesNothing(t *testing.T) {
	t.Parallel()
	rig := testserver.NewStillHubRig(t, nil)
	apitest.SeedHubSettings(t, rig.Database)
	conn := testserver.NewFakeLiveConn()
	from, to := time.Date(2024, 6, 1, 0, 0, 0, 0, time.UTC), time.Date(2024, 6, 8, 0, 0, 0, 0, time.UTC)
	rig.Hub.Subscribe(conn, testserver.SubscribeFrame("m", testserver.MeasuresRange(from, to, "")))
	conn.Snapshot(t, "m")

	rig.SettlePastQuiet(t)
	start := rig.Mark()
	apitest.UpsertPR(t, rig.Database, apitest.HubPR(1, rig.Clock.Now()))
	rig.RequireNothingSentPastQuiet(t, conn, "a merge outside the view's window")
	if n := rig.Count(start, testserver.RecomputeBegin("")); n != 0 {
		t.Fatalf("recomputes for a merge outside the window = %d, want 0", n)
	}
}

func TestNotConfiguredIsAnErrorFrameThenASnapshotOnceConfigured(t *testing.T) {
	t.Parallel()
	rig := testserver.NewStillHubRig(t, nil)
	conn := testserver.NewFakeLiveConn()
	view := testserver.PresetView(core.DeliveryLiveTimelineForTest, 7, "")
	rig.Hub.Subscribe(conn, testserver.SubscribeFrame("p", view))
	conn.Refusal(t, "p", "DELIVERY_NOT_CONFIGURED")
	rig.SettlePastQuiet(t)

	start := rig.Mark()
	apitest.UpsertPR(t, rig.Database, apitest.HubPR(1, rig.Clock.Now().Add(-time.Hour)))
	rig.PassQuiet(t)
	rig.WaitFor(t, start, "a recompute of the merge", testserver.RecomputeBegin(core.DeliveryCauseChangeForTest))
	rig.RequireNothingSentPastQuiet(t, conn, "a second recompute while delivery is not configured")

	apitest.SeedHubSettings(t, rig.Database)
	rig.PassQuiet(t)
	snapshot := conn.Snapshot(t, "p")
	apitest.RequireSameBody(t, "the first snapshot once configured", snapshot.Body, testserver.FreshViewBody(t, rig.Handler, rig.Database, core.DeliveryLiveTimelineForTest, snapshot.Body, ""))
}

// TestALegionBoardsSnapshotAndDeltasLandOnItsGET: the fourth view kind holds the hub's own rule —
// the snapshot plus every delta a page applies is the GET route's body — through a record of the
// daemon the Legion intake announces (legion.StateChannel) and through a write of one of the
// board's issues, the two things that move it.
func TestALegionBoardsSnapshotAndDeltasLandOnItsGET(t *testing.T) {
	t.Parallel()
	rig := testserver.NewStillHubRig(t, nil)
	apitest.SeedLegionProjects(t, rig.Handler, "INFRA")
	apitest.NameLegionDaemon(t, rig.Handler, "INFRA", "http://legion-infra.invalid:13370")
	apitest.SeedLegionBoard(t, rig.Database, "INFRA", rig.Clock.Now())

	conn := testserver.NewFakeLiveConn()
	rig.Hub.Subscribe(conn, testserver.SubscribeFrame("b", testserver.LegionView("INFRA")))
	snapshot := conn.Snapshot(t, "b")
	apitest.RequireSameBody(t, "the board's first snapshot", snapshot.Body,
		testserver.FreshViewBody(t, rig.Handler, rig.Database, core.LegionBoardViewForTest, snapshot.Body, ""))
	rig.WaitFor(t, 0, "the listener's first connection", testserver.NoteIs("connected"))
	rig.SettlePastQuiet(t)

	held := snapshot.Body
	now := rig.Clock.Now()
	apitest.SeedLegionObservation(t, rig.Database, "INFRA", "INFRA-4", legion.FieldPhase, `"reviewing"`, now)
	apitest.SeedLegionObservation(t, rig.Database, "INFRA", "INFRA-4", legion.ClaimFieldPrefix+"implementer", `"idle"`, now)
	apitest.SeedLegionRead(t, rig.Database, "INFRA", now, "")
	apitest.NotifyChannel(t, rig.Database, legion.StateChannel, "INFRA")
	rig.Clock.AwaitArmedAt(t, "the hub's timer for the board's recompute, due a quiet after the notification's mark", now.Add(core.ViewQuietForTest))
	rig.Clock.Advance(core.ViewQuietForTest)
	held = testserver.RequireLandsOnRead(t, rig.Handler, rig.Database, core.LegionBoardViewForTest, held, conn.Delta(t, "b"), "")

	patched := apitest.DispatchRequest(t, rig.Handler, http.MethodPatch, "/api/v1/issues/INFRA-4",
		map[string]any{"title": "The reviewer's child"}, "alice")
	if patched.Code != http.StatusOK {
		t.Fatalf("retitle the card's issue: status=%d body=%s", patched.Code, patched.Body.String())
	}
	rig.PassQuiet(t)
	held = testserver.RequireLandsOnRead(t, rig.Handler, rig.Database, core.LegionBoardViewForTest, held, conn.EventDelta(t, rig.Database, "b"), "")
	if !strings.Contains(string(held), "The reviewer's child") {
		t.Fatalf("the board a page holds after the deltas does not carry the new title: %s", held)
	}
}

// TestALegionBoardOfAProjectWithNoDaemonIsRefusedOnce: a view of a project that names no daemon is
// told LEGION_NOT_CONFIGURED once and stays open, as a delivery view with no settings is.
func TestALegionBoardOfAProjectWithNoDaemonIsRefusedOnce(t *testing.T) {
	t.Parallel()
	rig := testserver.NewStillHubRig(t, nil)
	apitest.SeedLegionProjects(t, rig.Handler, "INFRA")
	conn := testserver.NewFakeLiveConn()
	rig.Hub.Subscribe(conn, testserver.SubscribeFrame("b", testserver.LegionView("INFRA")))
	conn.Refusal(t, "b", "LEGION_NOT_CONFIGURED")
	rig.RequireNothingSentPastQuiet(t, conn, "the refusal of a project with no daemon")
}

// TestALegionBoardOfAProjectThatDoesNotExistIsRefusedAsTheRouteRefusesIt: a view of a project
// that does not exist is told what GET /api/v1/projects/{key}/legion/board answers it,
// loadProject's PROJECT_NOT_FOUND with its words, once, rather than LEGION_NOT_CONFIGURED: what is
// missing is the project, not its daemon. The refusal ends the subscription, so a timeline on another
// connection keeps the hub running while the test looks for a second frame.
func TestALegionBoardOfAProjectThatDoesNotExistIsRefusedAsTheRouteRefusesIt(t *testing.T) {
	t.Parallel()
	rig := testserver.NewStillHubRig(t, nil)
	routed := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, "/api/v1/projects/NOPE/legion/board", nil, "alice")
	answer := apitest.DecodeBody[apitest.RefusalAnswer](t, routed)
	if routed.Code != http.StatusNotFound || answer.Code != "PROJECT_NOT_FOUND" {
		t.Fatalf("GET the board of NOPE: status=%d body=%s, want 404 PROJECT_NOT_FOUND", routed.Code, routed.Body.String())
	}
	rig.Hub.Subscribe(testserver.NewFakeLiveConn(), testserver.SubscribeFrame("t", testserver.PresetView(core.DeliveryLiveTimelineForTest, 7, "")))
	conn := testserver.NewFakeLiveConn()
	rig.Hub.Subscribe(conn, testserver.SubscribeFrame("b", testserver.LegionView("NOPE")))
	if refusal := conn.Refusal(t, "b", answer.Code); refusal.Message != answer.Error {
		t.Errorf("the refusal's message = %q, want the board route's %q", refusal.Message, answer.Error)
	}
	rig.RequireNothingSentPastQuiet(t, conn, "the refusal of a project that does not exist")
}

// TestALegionViewNamesItsProjectAndNothingElse: the kind's shape is held where every other kind's
// is, so a frame of another kind's shape is refused before anything is subscribed. A badly spelled
// project is refused as GET /api/v1/projects/{key}/legion/board refuses it, INVALID_PROJECT and its
// words alike, so the two doors to one board name one refusal.
func TestALegionViewNamesItsProjectAndNothingElse(t *testing.T) {
	t.Parallel()
	window := core.DeliveryLiveWindow{Preset: new(7)}
	project := "INFRA"
	for _, refused := range []struct {
		what string
		view core.DeliveryLiveView
	}{
		{"a legion view with no project", core.DeliveryLiveView{Kind: core.LegionBoardViewForTest}},
		{"a legion view with a window", core.DeliveryLiveView{Kind: core.LegionBoardViewForTest, Project: &project, Window: &window}},
		{"a timeline view with a project", core.DeliveryLiveView{Kind: core.DeliveryLiveTimelineForTest, Window: &window, Project: &project}},
	} {
		if _, refusal := core.ParseDeliveryLiveViewForTest(refused.view); refusal == nil || refusal.Code != "INVALID_FRAME" {
			t.Errorf("%s: refusal = %+v, want INVALID_FRAME", refused.what, refusal)
		}
	}
	notAKey := "infra"
	routed := apitest.DispatchRequest(t, testserver.NewTestHandler(t), http.MethodGet, "/api/v1/projects/"+notAKey+"/legion/board", nil, "alice")
	answer := apitest.DecodeBody[apitest.RefusalAnswer](t, routed)
	if routed.Code != http.StatusBadRequest || answer.Code != "INVALID_PROJECT" {
		t.Fatalf("GET the board of %q: status=%d body=%s, want 400 INVALID_PROJECT", notAKey, routed.Code, routed.Body.String())
	}
	_, refusal := core.ParseDeliveryLiveViewForTest(core.DeliveryLiveView{Kind: core.LegionBoardViewForTest, Project: &notAKey})
	if refusal == nil || refusal.Code != answer.Code || refusal.Message != answer.Error {
		t.Errorf("a legion view of %q: refusal = %+v, want the board route's %+v", notAKey, refusal, answer)
	}
	spec, refusal := core.ParseDeliveryLiveViewForTest(testserver.LegionView("INFRA"))
	if refusal != nil {
		t.Fatalf("a legion view of INFRA: %+v", refusal)
	}
	if core.DeliveryLiveSpecProjectForTest(&spec) != "INFRA" || core.DeliveryLiveSpecKeyForTest(&spec) != "legion|INFRA|" {
		t.Fatalf("the spec = %+v, want the project it names and a key of its own", spec)
	}
}
