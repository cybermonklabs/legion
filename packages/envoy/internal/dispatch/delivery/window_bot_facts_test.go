package delivery

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/cirecord"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/logtest"
)

// If this test fails because it is brittle, delete it.
func TestTheLoaderCarriesThePassedChecksAndGitHubsMergeableAnswer(t *testing.T) {
	t.Parallel()

	t.Run("the checks that passed at the head", func(t *testing.T) {
		t.Parallel()
		pool, ctx := deliveryTestPool(t)
		seedWindowRepository(t, ctx, pool)
		seedApprovedSeven(t, ctx, pool, "h1")
		recordWindowView(t, ctx, pool, 7, "h1", windowRecord(1,
			windowRecordRun{"ci-ok", 100, "success"},
			windowRecordRun{"lint", 101, "failure"},
			windowRecordRun{"slow", 102, ""},
			windowRecordRun{"optional", 103, "skipped"},
			windowRecordRun{"neutral", 104, "neutral"}),
			cievents.WindowStatus{Context: "legacy", State: "success"},
			cievents.WindowStatus{Context: "old", State: "failure"})
		pr := windowSnapshotPull(t, ctx, pool, 7)
		if want := []string{"ci-ok", "legacy"}; !slices.Equal(pr.SuccessfulChecks, want) {
			t.Errorf("the successful checks of #7 at h1 = %v, want %v", pr.SuccessfulChecks, want)
		}
		if want := []string{"ci-ok", "legacy", "neutral", "optional"}; !slices.Equal(pr.PassedChecks, want) {
			t.Errorf("the window's passed checks of #7 at h1 = %v, want %v", pr.PassedChecks, want)
		}
		if want := []string{"lint", "old"}; !slices.Equal(pr.FailedChecks, want) {
			t.Errorf("the failed checks of #7 at h1 = %v, want %v", pr.FailedChecks, want)
		}
	})

	t.Run("the checks that passed at the head of the legacy view", func(t *testing.T) {
		t.Parallel()
		pool, ctx := deliveryTestPool(t)
		seedWindowRepository(t, ctx, pool)
		seedApprovedSeven(t, ctx, pool, "h1")
		recordWindowSettlement(t, ctx, pool, cirecord.Summary{SHA: "h1", Generation: 1, Snapshot: "h1-1",
			CheckRuns: []cirecord.CheckRunRef{
				{Name: "ci-ok", ID: 100, Conclusion: "success"},
				{Name: "lint", ID: 101, Conclusion: "failure"},
				{Name: "slow", ID: 102},
				{Name: "optional", ID: 103, Conclusion: "skipped"},
				{Name: "neutral", ID: 104, Conclusion: "neutral"},
			},
			Failed: cirecord.StatusGroup{Count: 1, Checks: []string{"lint"}},
			Statuses: []cirecord.StatusRef{
				{Context: "legacy", State: "success", CreatedAt: "2026-01-01T00:01:00Z"},
				{Context: "old", State: "failure", CreatedAt: "2026-01-01T00:01:00Z"},
			}})
		pr := windowSnapshotPull(t, ctx, pool, 7)
		if want := []string{"ci-ok", "legacy"}; !slices.Equal(pr.SuccessfulChecks, want) {
			t.Errorf("the successful checks of #7 at h1 = %v, want %v", pr.SuccessfulChecks, want)
		}
		if want := []string{"ci-ok", "legacy", "neutral", "optional"}; !slices.Equal(pr.PassedChecks, want) {
			t.Errorf("the window's passed checks of #7 at h1 = %v, want %v", pr.PassedChecks, want)
		}
		if want := []string{"lint", "old"}; !slices.Equal(pr.FailedChecks, want) {
			t.Errorf("the failed checks of #7 at h1 = %v, want %v", pr.FailedChecks, want)
		}
	})

	t.Run("GitHub's mergeable answer at the head and base", func(t *testing.T) {
		t.Parallel()
		r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
		ctx := t.Context()
		pass := func(step string, mergeable any) {
			t.Helper()
			pull := windowTestPull(7, "main")
			if mergeable != nil {
				pull["mergeable"] = mergeable
			}
			fake.mu.Lock()
			fake.pulls = []map[string]any{pull}
			fake.mu.Unlock()
			if err := r.Pass(ctx); err != nil {
				t.Fatalf("%s: Pass: %v", step, err)
			}
		}
		mergeable := func(step string) string {
			t.Helper()
			facts := windowFactsOf(t, r, 7).Facts
			if facts == nil {
				t.Fatalf("after %s, ReadWindow answers no facts of #7", step)
			}
			return facts.Mergeable
		}
		for _, step := range []struct {
			name      string
			mergeable any
			want      string
		}{
			{"GitHub's first answer holds no mergeable", nil, mergewindow.MergeableUnknown},
			{"GitHub answers MERGEABLE", "MERGEABLE", mergewindow.MergeableYes},
			{"GitHub answers UNKNOWN after MERGEABLE", "UNKNOWN", mergewindow.MergeableUnknown},
			{"GitHub answers CONFLICTING", "CONFLICTING", mergewindow.MergeableConflicting},
			{"GitHub answers UNKNOWN after CONFLICTING", "UNKNOWN", mergewindow.MergeableConflicting},
			{"GitHub's answer holds no mergeable", nil, mergewindow.MergeableConflicting},
			{"GitHub answers MERGEABLE again", "MERGEABLE", mergewindow.MergeableYes},
			{"GitHub's answer holds no mergeable after MERGEABLE", nil, mergewindow.MergeableUnknown},
		} {
			pass(step.name, step.mergeable)
			if got := mergeable(step.name); got != step.want {
				t.Errorf("after %s, #7's mergeable answer = %q, want %q", step.name, got, step.want)
			}
		}
	})

	t.Run("a stacked MERGEABLE answer survives a lower layer's push", func(t *testing.T) {
		t.Parallel()
		r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
		seedWindowHead(t, t.Context(), r.pool, "acme/widgets", 8, "branch-7")
		lower := windowTestPull(7, "main")
		lower["mergeable"] = "MERGEABLE"
		upper := windowTestPull(8, "branch-7")
		upper["mergeable"] = "MERGEABLE"
		for _, pull := range []map[string]any{lower, upper} {
			pull["stack"] = map[string]any{"number": 1, "baseRefName": "main"}
		}
		fake.mu.Lock()
		fake.pulls = []map[string]any{lower, upper}
		fake.mu.Unlock()
		if err := r.Pass(t.Context()); err != nil {
			t.Fatal(err)
		}
		if got := windowSnapshotPull(t, t.Context(), r.pool, 8).Mergeable; got != mergewindow.MergeableYes {
			t.Fatalf("upper layer at its current lower head = %q, want MERGEABLE", got)
		}
		if _, err := r.pool.Exec(t.Context(), `update pull_request_heads set head_sha = 'head-7-next' where repo = 'acme/widgets' and number = 7`); err != nil {
			t.Fatal(err)
		}
		if got := windowSnapshotPull(t, t.Context(), r.pool, 8).Mergeable; got != mergewindow.MergeableYes {
			t.Fatalf("upper layer's MERGEABLE answer after its lower head moved = %q, want MERGEABLE", got)
		}
	})
}

func TestTheSnapshotCarriesTheStatusesAtTheHead(t *testing.T) {
	t.Parallel()
	t.Run("statuses at the head", func(t *testing.T) {
		t.Parallel()
		pool, ctx := deliveryTestPool(t)
		seedWindowRepository(t, ctx, pool)
		seedApprovedSeven(t, ctx, pool, "h1")
		recordWindowSettlement(t, ctx, pool, legacyWindowStatusFixture(
			cirecord.StatusRef{Context: "deploy/preview", State: "success", CreatedAt: "2026-01-01T00:01:00Z"},
			cirecord.StatusRef{Context: "a-lint", State: "pending", CreatedAt: "2026-01-01T00:01:00Z"}))
		want := []mergewindow.CommitStatus{{Context: "a-lint", State: "pending"}, {Context: "deploy/preview", State: "success"}}
		if got := windowSnapshotPull(t, ctx, pool, 7).Statuses; !slices.Equal(got, want) {
			t.Fatalf("the statuses of #7 at h1 = %v, want %v", got, want)
		}
	})
	t.Run("no status at the head", func(t *testing.T) {
		t.Parallel()
		pool, ctx := deliveryTestPool(t)
		seedWindowRepository(t, ctx, pool)
		seedApprovedSeven(t, ctx, pool, "h1")
		recordWindowSettlement(t, ctx, pool, legacyWindowStatusFixture())
		pr := windowSnapshotPull(t, ctx, pool, 7)
		if pr.ChecksHead != "h1" || pr.Statuses != nil {
			t.Fatalf("the snapshot's #7 = %+v, want #7 read at h1 with no status", pr)
		}
		encoded, err := json.Marshal(pr)
		if err != nil {
			t.Fatal(err)
		}
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(encoded, &fields); err != nil {
			t.Fatal(err)
		}
		if value, held := fields["Statuses"]; held {
			t.Fatalf("the snapshot's #7 with no status encodes Statuses as %s; want no such key, as the build before the field wrote", value)
		}
	})
}

func legacyWindowStatusFixture(statuses ...cirecord.StatusRef) cirecord.Summary {
	return cirecord.Summary{
		SHA: "h1", Generation: 1, Snapshot: "1", Statuses: statuses,
		CheckRuns: []cirecord.CheckRunRef{{Name: "go-checks", ID: 100, Conclusion: "success"}},
	}
}

func recordWindowSettlement(t *testing.T, ctx context.Context, pool *store.Pool, s cirecord.Summary) {
	t.Helper()
	if _, err := recordLegacyWindowObservation(ctx, pool, "acme/widgets", 7, s.SHA, s, nil); err != nil {
		t.Fatalf("record the legacy window view of #7 at %s: %v", s.SHA, err)
	}
}

func windowSnapshotPull(t *testing.T, ctx context.Context, pool *store.Pool, number int) mergewindow.PullRequest {
	t.Helper()
	s, err := windowAttributor().LoadWindowSnapshot(ctx, pool, "acme/widgets", time.Now())
	if err != nil {
		t.Fatalf("LoadWindowSnapshot: %v", err)
	}
	for _, pr := range s.PullRequests {
		if pr.Number == number {
			return pr
		}
	}
	t.Fatalf("the snapshot holds no #%d: %+v", number, s.PullRequests)
	return mergewindow.PullRequest{}
}

// The window's check lists are what one view of a head's checks says of each name
// (windowCheckLists over cievents.WindowView, the head's statuses merged in): failed is never nil,
// each list is sorted and holds a name once, a neutral or skipped run passes its name for the
// window but is no strict success for the merge bot, a pending or failed status of a name its runs
// passed runs or fails it, and a name a gap of the record touches is in no list.
func TestWindowCheckResultListsKeepIndependentContracts(t *testing.T) {
	t.Parallel()
	type lists struct {
		failed, passed, running, strict []string
	}
	touched := windowRecord(1, windowRecordRun{"deploy", 1, "success"})
	touched.Missing = []cievents.Gap{{SuiteID: 1, Name: "deploy", Reason: cievents.GapUnresolved}}
	for _, row := range []struct {
		name     string
		record   cievents.Head
		statuses []cievents.WindowStatus
		want     lists
	}{
		{name: "no producers", record: windowRecord(1), want: lists{failed: []string{}}},
		{
			name:     "successes are sorted and unique",
			record:   windowRecord(1, windowRecordRun{"z", 1, "success"}, windowRecordRun{"a", 2, "success"}),
			statuses: []cievents.WindowStatus{{Context: "a", State: "success"}},
			want:     lists{failed: []string{}, passed: []string{"a", "z"}, strict: []string{"a", "z"}},
		},
		{
			name:     "neutral is a window pass only",
			record:   windowRecord(1, windowRecordRun{"lint", 1, "neutral"}),
			statuses: []cievents.WindowStatus{{Context: "lint", State: "success"}},
			want:     lists{failed: []string{}, passed: []string{"lint"}},
		},
		{
			name:     "skipped is a window pass only",
			record:   windowRecord(1, windowRecordRun{"lint", 1, "skipped"}),
			statuses: []cievents.WindowStatus{{Context: "lint", State: "success"}},
			want:     lists{failed: []string{}, passed: []string{"lint"}},
		},
		{
			name:     "a same-name pending producer refuses both passes",
			record:   windowRecord(1, windowRecordRun{"build", 1, "success"}),
			statuses: []cievents.WindowStatus{{Context: "build", State: "pending"}},
			want:     lists{failed: []string{}, running: []string{"build"}},
		},
		{
			name:     "failed and errored statuses mask window results",
			record:   windowRecord(1, windowRecordRun{"a", 1, "success"}, windowRecordRun{"b", 2, "success"}),
			statuses: []cievents.WindowStatus{{Context: "a", State: "failure"}, {Context: "b", State: "error"}},
			want:     lists{failed: []string{"a", "b"}},
		},
		{
			name:   "a run that waits for a person fails its name",
			record: windowRecord(1, windowRecordRun{"action", 1, "action_required"}),
			want:   lists{failed: []string{"action"}},
		},
		{name: "a name a gap of the record touches is in no list", record: touched, want: lists{failed: []string{}}},
	} {
		t.Run(row.name, func(t *testing.T) {
			view := cievents.WindowView(row.record, "")
			view.MergeStatuses(row.statuses)
			failed, passed, running, strict := windowCheckLists(view)
			got := lists{failed, passed, running, strict}
			if !reflect.DeepEqual(got, row.want) {
				t.Fatalf("check lists = %+v, want %+v", got, row.want)
			}
		})
	}
}

func TestLegacyWindowCheckResultListsKeepIndependentContracts(t *testing.T) {
	t.Parallel()
	type lists struct {
		failed, passed, running, strict []string
	}
	for _, row := range []struct {
		name              string
		runs              []cirecord.CheckRunRef
		statuses          []cirecord.StatusRef
		failed, cancelled []string
		want              lists
	}{
		{name: "no producers", want: lists{failed: []string{}}},
		{
			name:     "successes are sorted and unique",
			runs:     []cirecord.CheckRunRef{{Name: "z", Conclusion: "success"}, {Name: "a", Conclusion: "success"}},
			statuses: []cirecord.StatusRef{{Context: "a", State: "success"}},
			want:     lists{failed: []string{}, passed: []string{"a", "z"}, strict: []string{"a", "z"}},
		},
		{
			name:     "neutral is a window pass only",
			runs:     []cirecord.CheckRunRef{{Name: "lint", Conclusion: "neutral"}},
			statuses: []cirecord.StatusRef{{Context: "lint", State: "success"}},
			want:     lists{failed: []string{}, passed: []string{"lint"}},
		},
		{
			name:     "skipped is a window pass only",
			runs:     []cirecord.CheckRunRef{{Name: "lint", Conclusion: "skipped"}},
			statuses: []cirecord.StatusRef{{Context: "lint", State: "success"}},
			want:     lists{failed: []string{}, passed: []string{"lint"}},
		},
		{
			name:     "a same-name pending producer refuses both passes",
			runs:     []cirecord.CheckRunRef{{Name: "ci-ok", Conclusion: "success"}},
			statuses: []cirecord.StatusRef{{Context: "ci-ok", State: "pending"}},
			want:     lists{failed: []string{}, running: []string{"ci-ok"}},
		},
		{
			name:     "the failed-list mask does not change strict success",
			runs:     []cirecord.CheckRunRef{{Name: "masked", Conclusion: "success"}},
			statuses: []cirecord.StatusRef{{Context: "masked", State: "success"}},
			failed:   []string{"masked"},
			want:     lists{failed: []string{"masked"}, strict: []string{"masked"}},
		},
		{
			name:   "group-only names are failed but have no strict producer",
			failed: []string{"z", "a"}, cancelled: []string{"a", "b"},
			want: lists{failed: []string{"a", "b", "z"}},
		},
		{
			name:     "failed and errored statuses mask window results",
			runs:     []cirecord.CheckRunRef{{Name: "a", Conclusion: "success"}, {Name: "b", Conclusion: "success"}},
			statuses: []cirecord.StatusRef{{Context: "a", State: "failure"}, {Context: "b", State: "error"}},
			want:     lists{failed: []string{"a", "b"}},
		},
		{
			name: "an unclassified conclusion is neither passed nor running",
			runs: []cirecord.CheckRunRef{{Name: "action", Conclusion: "action_required"}},
			want: lists{failed: []string{}},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			s := cirecord.Summary{CheckRuns: row.runs, Statuses: row.statuses}
			s.Failed.Checks, s.Cancelled.Checks = row.failed, row.cancelled
			failed, passed, running, strict := windowCheckResults(s)
			got := lists{failed, passed, running, strict}
			if !reflect.DeepEqual(got, row.want) {
				t.Fatalf("check lists = %+v, want %+v", got, row.want)
			}
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestStaleMergeabilityReadsAreBoundedAndOldestFirst(t *testing.T) {
	t.Parallel()
	r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
	var oldRead time.Time
	if err := r.pool.QueryRow(t.Context(), `select clock_timestamp() - interval '1 hour'`).Scan(&oldRead); err != nil {
		t.Fatal(err)
	}
	for number := 1; number <= windowMergeableReads+1; number++ {
		seedWindowHead(t, t.Context(), r.pool, "acme/widgets", number, "main")
		if _, err := r.pool.Exec(t.Context(), `
			insert into pull_request_window_facts (repo, number, head_sha, mergeable_head, mergeable_base_ref, mergeable_read_at)
			values ('acme/widgets', $1, $2, $2, 'main', $3)
			on conflict (repo, number) do update set head_sha = excluded.head_sha,
				mergeable_head = excluded.mergeable_head, mergeable_base_ref = excluded.mergeable_base_ref,
				mergeable_read_at = excluded.mergeable_read_at`, number, fmt.Sprintf("head-%d", number), oldRead.Add(-time.Duration(number)*time.Second)); err != nil {
			t.Fatal(err)
		}
		pull := windowTestPull(number, "main")
		pull["mergeable"] = "MERGEABLE"
		fake.mu.Lock()
		fake.direct[number] = pull
		fake.mu.Unlock()
	}
	var started time.Time
	if err := r.pool.QueryRow(t.Context(), `select clock_timestamp()`).Scan(&started); err != nil {
		t.Fatal(err)
	}
	r.WithMergeableReadSince(started, 15*time.Second)
	fake.mu.Lock()
	fake.failListOf = "acme/widgets"
	fake.mu.Unlock()
	requireFresh := func(want int, deferredFresh bool) {
		t.Helper()
		var count int
		var deferredRead time.Time
		if err := r.pool.QueryRow(t.Context(), `
			select count(*) filter (where mergeable_read_at >= $1),
				max(mergeable_read_at) filter (where number = $2)
			from pull_request_window_facts where repo = 'acme/widgets'`, started, 1).Scan(&count, &deferredRead); err != nil {
			t.Fatal(err)
		}
		if count != want || !deferredRead.Before(started) != deferredFresh {
			t.Fatalf("fresh candidates=%d, newest stale candidate read=%v (start %v); want %d, fresh=%t", count, deferredRead, started, want, deferredFresh)
		}
	}
	requireFresh(0, false)
	if err := r.Pass(t.Context()); err == nil || !strings.Contains(err.Error(), "Something went wrong") {
		t.Fatalf("control: expected the normal open-list failure after the bounded batch, got %v", err)
	}
	requireFresh(windowMergeableReads, false)
	if err := r.Pass(t.Context()); err == nil || !strings.Contains(err.Error(), "Something went wrong") {
		t.Fatalf("control: expected the same open-list failure on the next pass, got %v", err)
	}
	requireFresh(windowMergeableReads+1, true)
	fake.mu.Lock()
	defer fake.mu.Unlock()
	if fake.directReads != 2 {
		t.Fatalf("freshness queries=%d, want two bounded alias batches", fake.directReads)
	}
}

func TestMergeableRefreshCountsOnlyLivePrintBarriers(t *testing.T) {
	t.Parallel()
	r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
	pull := windowTestPull(7, "main")
	pull["mergeable"] = "MERGEABLE"
	fake.mu.Lock()
	fake.pulls = []map[string]any{pull}
	fake.direct[7] = pull
	fake.mu.Unlock()
	if err := r.Pass(t.Context()); err != nil {
		t.Fatal(err)
	}
	var pairRead, newerBarrier time.Time
	if err := r.pool.QueryRow(t.Context(), `
		select mergeable_read_at, clock_timestamp() from pull_request_window_facts
		where repo = 'acme/widgets' and number = 7`).Scan(&pairRead, &newerBarrier); err != nil {
		t.Fatal(err)
	}
	if !pairRead.Before(newerBarrier) {
		t.Fatal("control: the pair must predate the peer's barrier")
	}
	var expired string
	if err := r.pool.QueryRow(t.Context(), `
		insert into server_processes (instance, signing_keys, heartbeat_at, owner_lock_protocol)
		values (gen_random_uuid(), '{key}', clock_timestamp() - interval '1 hour', $1)
		returning instance::text`, store.OwnerLockProtocol).Scan(&expired); err != nil {
		t.Fatal(err)
	}
	if _, err := r.pool.Exec(t.Context(), `
		insert into server_process_mergeable_barriers (instance, read_since) values ($1, $2)`,
		expired, newerBarrier); err != nil {
		t.Fatal(err)
	}
	if _, err := r.pool.Exec(t.Context(), `
		insert into server_processes (instance, signing_keys, owner_lock_protocol) values (gen_random_uuid(), '{key}', $1)`,
		store.OwnerLockProtocol); err != nil {
		t.Fatal(err)
	}
	r.WithMergeableReadSince(pairRead.Add(-time.Second), time.Minute)
	requireReads := func(want int) {
		t.Helper()
		fake.mu.Lock()
		defer fake.mu.Unlock()
		if fake.directReads != want {
			t.Fatalf("mergeability reads=%d, want %d", fake.directReads, want)
		}
	}
	if err := r.Refresh(t.Context()); err != nil {
		t.Fatal(err)
	}
	requireReads(0)
	if _, err := r.pool.Exec(t.Context(), `update server_processes set heartbeat_at = clock_timestamp() where instance = $1`, expired); err != nil {
		t.Fatal(err)
	}
	if err := r.Refresh(t.Context()); err != nil {
		t.Fatal(err)
	}
	requireReads(1)
	if _, err := r.pool.Exec(t.Context(), `delete from server_processes where instance = $1`, expired); err != nil {
		t.Fatal(err)
	}
	if _, err := r.pool.Exec(t.Context(), `
		update pull_request_window_facts set mergeable_read_at = $1
		where repo = 'acme/widgets' and number = 7`, pairRead); err != nil {
		t.Fatal(err)
	}
	if err := r.Refresh(t.Context()); err != nil {
		t.Fatal(err)
	}
	requireReads(1)
}

func TestOffReconcilerRepairsForALivePrintProcess(t *testing.T) {
	t.Parallel()
	for _, livePrint := range []bool{false, true} {
		name := "all processes off"
		if livePrint {
			name = "off holder with a live print evaluator"
		}
		t.Run(name, func(t *testing.T) {
			r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
			seedWindowHead(t, t.Context(), r.pool, "acme/widgets", 7, "main")
			var oldRead, barrier time.Time
			if err := r.pool.QueryRow(t.Context(), `select clock_timestamp() - interval '1 hour', clock_timestamp()`).Scan(&oldRead, &barrier); err != nil {
				t.Fatal(err)
			}
			if _, err := r.pool.Exec(t.Context(), `
				insert into pull_request_window_facts (repo, number, head_sha, mergeable_head, mergeable_base_ref, mergeable_read_at)
				values ('acme/widgets', 7, 'head-7', 'head-7', 'main', $1)`, oldRead); err != nil {
				t.Fatal(err)
			}
			var instance string
			if err := r.pool.QueryRow(t.Context(), `
				insert into server_processes (instance, signing_keys, owner_lock_protocol)
				values (gen_random_uuid(), '{key}', $1) returning instance::text`, store.OwnerLockProtocol).Scan(&instance); err != nil {
				t.Fatal(err)
			}
			if livePrint {
				if _, err := r.pool.Exec(t.Context(), `insert into server_process_mergeable_barriers (instance, read_since) values ($1, $2)`, instance, barrier); err != nil {
					t.Fatal(err)
				}
			}
			pull := windowTestPull(7, "main")
			pull["mergeable"] = "MERGEABLE"
			fake.mu.Lock()
			fake.direct[7] = pull
			fake.mu.Unlock()
			r.WithMergeableReadSince(time.Time{}, processes.LiveWindow)
			if err := r.Refresh(t.Context()); err != nil {
				t.Fatal(err)
			}
			var readAt time.Time
			var head, base string
			if err := r.pool.QueryRow(t.Context(), `
				select mergeable_read_at, mergeable_head, mergeable_base_ref
				from pull_request_window_facts where repo = 'acme/widgets' and number = 7`).Scan(&readAt, &head, &base); err != nil {
				t.Fatal(err)
			}
			fake.mu.Lock()
			reads := fake.directReads
			fake.mu.Unlock()
			if livePrint {
				if reads != 1 || readAt.Before(barrier) || head != "head-7" || base != "main" {
					t.Fatalf("off holder repaired %d times at %v with pair %s/%s; want one read after live barrier %v", reads, readAt, head, base, barrier)
				}
			} else if reads != 0 || !readAt.Equal(oldRead) {
				t.Fatalf("all-off refresh read %d times and stamped %v, want no read and original %v", reads, readAt, oldRead)
			}
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestMergeabilityAliasPresenceControlsFreshness(t *testing.T) {
	t.Parallel()
	for _, missing := range []bool{true, false} {
		name := "present null with error"
		if missing {
			name = "missing alias"
		}
		t.Run(name, func(t *testing.T) {
			r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
			var oldRead time.Time
			if err := r.pool.QueryRow(t.Context(), `select clock_timestamp() - interval '1 hour'`).Scan(&oldRead); err != nil {
				t.Fatal(err)
			}
			for _, number := range []int{7, 8, 9} {
				seedWindowHead(t, t.Context(), r.pool, "acme/widgets", number, "main")
				if _, err := r.pool.Exec(t.Context(), `
					insert into pull_request_window_facts (repo, number, head_sha, mergeable_head, mergeable_base_ref, mergeable_read_at)
					values ('acme/widgets', $1, $2, $2, 'main', $3)
					on conflict (repo, number) do update set head_sha = excluded.head_sha,
						mergeable_head = excluded.mergeable_head, mergeable_base_ref = excluded.mergeable_base_ref,
						mergeable_read_at = excluded.mergeable_read_at`, number, fmt.Sprintf("head-%d", number), oldRead); err != nil {
					t.Fatal(err)
				}
				pull := windowTestPull(number, "main")
				pull["mergeable"] = "MERGEABLE"
				fake.mu.Lock()
				fake.direct[number] = pull
				fake.mu.Unlock()
			}
			fake.mu.Lock()
			if missing {
				fake.omitDirect = map[int]bool{8: true}
			} else {
				delete(fake.direct, 8)
			}
			fake.mu.Unlock()
			var started time.Time
			if err := r.pool.QueryRow(t.Context(), `select clock_timestamp()`).Scan(&started); err != nil {
				t.Fatal(err)
			}
			r.WithMergeableReadSince(started, 15*time.Second)
			var logs logtest.Buffer
			r.logger = slog.New(slog.NewJSONHandler(&logs, nil))
			if err := r.Refresh(t.Context()); err != nil {
				t.Fatal(err)
			}
			readPair := func(number int) (time.Time, *string) {
				t.Helper()
				var at time.Time
				var head *string
				if err := r.pool.QueryRow(t.Context(), `
					select mergeable_read_at, mergeable_head from pull_request_window_facts
					where repo = 'acme/widgets' and number = $1`, number).Scan(&at, &head); err != nil {
					t.Fatal(err)
				}
				return at, head
			}
			first7, head7 := readPair(7)
			first9, head9 := readPair(9)
			at8, head8 := readPair(8)
			if first7.Before(started) || first9.Before(started) || head7 == nil || head9 == nil {
				t.Fatalf("answered aliases were not stamped: #7=%v/%v #9=%v/%v", first7, head7, first9, head9)
			}
			wantMissing := float64(0)
			if missing {
				wantMissing = 1
				if !at8.Equal(oldRead) || head8 == nil || *head8 != "head-8" {
					t.Fatalf("missing alias was treated as a fresh UNKNOWN: read=%v pair=%v, want old read %v and head-8", at8, head8, oldRead)
				}
			} else if at8.Before(started) || head8 != nil {
				t.Fatalf("present null/error must keep the existing UNKNOWN read handling: read=%v pair=%v", at8, head8)
			}
			lines := logtest.JSONLines(t, logs.Lines("dispatch: merge window refresh"))
			if len(lines) != 1 || lines[0]["missing_pull_aliases"] != wantMissing {
				t.Fatalf("one summary must log missing aliases=%v: %s", wantMissing, logs.String())
			}
			if !missing {
				return
			}
			fake.mu.Lock()
			fake.omitDirect = nil
			asked8, queries := fake.initialReads[8], fake.directReads
			fake.mu.Unlock()
			if err := r.Refresh(t.Context()); err != nil {
				t.Fatal(err)
			}
			fake.mu.Lock()
			askedAgain, queriedAgain := fake.initialReads[8]-asked8, fake.directReads-queries
			fake.mu.Unlock()
			if waited8, _ := readPair(8); askedAgain != 0 || queriedAgain != 0 || !waited8.Equal(oldRead) {
				t.Fatalf("the refresh right after the omitted alias asked for #8 %d times in %d mergeability queries and stamped %v; want no query for 30 s and the old read %v", askedAgain, queriedAgain, waited8, oldRead)
			}
			backdateMergeableAttempt(t, r, 8, 30*time.Second)
			if err := r.Refresh(t.Context()); err != nil {
				t.Fatal(err)
			}
			after8, restored8 := readPair(8)
			after7, _ := readPair(7)
			after9, _ := readPair(9)
			if after8.Before(started) || restored8 == nil || *restored8 != "head-8" || !after7.Equal(first7) || !after9.Equal(first9) {
				t.Fatalf("the refresh 30 s later did not select only the unanswered alias: #7=%v #8=%v/%v #9=%v", after7, after8, restored8, after9)
			}
			lines = logtest.JSONLines(t, logs.Lines("dispatch: merge window refresh"))
			if len(lines) < 2 || lines[len(lines)-1]["missing_pull_aliases"] != float64(0) {
				t.Fatalf("the refresh 30 s later must log a summary with no missing aliases: %s", logs.String())
			}
		})
	}
}

func backdateMergeableAttempt(t *testing.T, r *WindowReconcile, number int, by time.Duration) {
	t.Helper()
	ageMergeableAttempts(t, r, by, number)
}

// An alias that GitHub fails stays unread, and the refresh asks for it again 30 s after the
// attempt, then 60 s, doubling with each such attempt in a row up to 10 min. An attempt the release
// before made, which leaves the count as it was, is waited for as a first one: 30 s. A new head is
// asked for at once.
func TestAFailedMergeabilityAliasWaitsLongerAfterEachAttempt(t *testing.T) {
	t.Parallel()
	r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
	ctx := t.Context()
	seedWindowHead(t, ctx, r.pool, "acme/widgets", 8, "main")
	if _, err := r.pool.Exec(ctx, `insert into pull_request_window_facts (repo, number, head_sha, mergeable_read_at)
		values ('acme/widgets', 8, 'head-8', clock_timestamp() - interval '1 hour')
		on conflict (repo, number) do update set head_sha = excluded.head_sha, mergeable_read_at = excluded.mergeable_read_at`); err != nil {
		t.Fatal(err)
	}
	r.WithMergeableReadSince(time.Now().Add(time.Hour), time.Minute)
	fake.mu.Lock()
	fake.nodeRefused = map[int]string{8: "."}
	fake.mu.Unlock()
	asked := 0
	requireAsked := func(step string, want bool) {
		t.Helper()
		err := r.readStaleMergeability(ctx, &windowPassCost{})
		fake.mu.Lock()
		reads := fake.initialReads[8]
		fake.mu.Unlock()
		if got := reads > asked; got != want || got != (err != nil) {
			t.Fatalf("%s: #8 asked %t (%d reads, the refresh answered %v); want asked %t, and an error naming the failed alias whenever it is asked", step, got, reads, err, want)
		}
		asked = reads
	}
	requireAsked("the first refresh", true)
	requireAsked("the refresh right after it", false)
	for _, wait := range []time.Duration{30 * time.Second, time.Minute, 2 * time.Minute} {
		backdateMergeableAttempt(t, r, 8, wait-5*time.Second)
		requireAsked(fmt.Sprintf("5 s before %s", wait), false)
		backdateMergeableAttempt(t, r, 8, 5*time.Second)
		requireAsked(fmt.Sprintf("%s after the last attempt", wait), true)
	}
	if _, err := r.pool.Exec(ctx, `update merge_window_mergeable_attempts set failures = 20 where repo = 'acme/widgets' and number = 8`); err != nil {
		t.Fatal(err)
	}
	backdateMergeableAttempt(t, r, 8, 10*time.Minute-5*time.Second)
	requireAsked("5 s before the 10 min cap", false)
	backdateMergeableAttempt(t, r, 8, 5*time.Second)
	requireAsked("10 min after the last attempt", true)
	if _, err := r.pool.Exec(ctx, `insert into merge_window_mergeable_attempts (repo, number, head_sha, attempted_at)
		values ('acme/widgets', 8, 'head-8', clock_timestamp())
		on conflict (repo, number) do update set head_sha = excluded.head_sha, attempted_at = excluded.attempted_at`); err != nil {
		t.Fatal(err)
	}
	backdateMergeableAttempt(t, r, 8, 25*time.Second)
	requireAsked("25 s after an attempt of the release before", false)
	backdateMergeableAttempt(t, r, 8, 5*time.Second)
	requireAsked("30 s after an attempt of the release before", true)
	if _, err := r.pool.Exec(ctx, `update pull_request_window_facts set head_sha = 'head-8b' where repo = 'acme/widgets' and number = 8;
		update pull_request_heads set head_sha = 'head-8b' where repo = 'acme/widgets' and number = 8`); err != nil {
		t.Fatal(err)
	}
	requireAsked("a new head", true)
}

// TestAnAnswerStartsTheMergeabilityWaitsOver: after GitHub answers an alias it failed three times
// in a row, the next failure waits 30 s again, not the 4 min a fourth failure in a row would.
func TestAnAnswerStartsTheMergeabilityWaitsOver(t *testing.T) {
	t.Parallel()
	r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
	ctx := t.Context()
	seedWindowHead(t, ctx, r.pool, "acme/widgets", 8, "main")
	if _, err := r.pool.Exec(ctx, `insert into pull_request_window_facts (repo, number, head_sha, mergeable_read_at)
		values ('acme/widgets', 8, 'head-8', clock_timestamp() - interval '1 hour')
		on conflict (repo, number) do update set head_sha = excluded.head_sha, mergeable_read_at = excluded.mergeable_read_at`); err != nil {
		t.Fatal(err)
	}
	r.WithMergeableReadSince(time.Now().Add(time.Hour), time.Minute)
	pull := windowTestPull(8, "main")
	pull["mergeable"] = "MERGEABLE"
	fail := func(on bool) {
		fake.mu.Lock()
		defer fake.mu.Unlock()
		fake.direct[8], fake.nodeRefused = pull, map[int]string{}
		if on {
			fake.nodeRefused[8] = "."
		}
	}
	elapse := func(by time.Duration) {
		t.Helper()
		ageMergeableAttempts(t, r, by, 8)
		if _, err := r.pool.Exec(ctx, `update pull_request_window_facts set mergeable_read_at = mergeable_read_at - make_interval(secs => $1)
			where repo = 'acme/widgets' and number = 8`, by.Seconds()); err != nil {
			t.Fatal(err)
		}
	}
	asked := 0
	requireAsked := func(step string, want bool) {
		t.Helper()
		_ = r.readStaleMergeability(ctx, &windowPassCost{})
		fake.mu.Lock()
		reads := fake.initialReads[8]
		fake.mu.Unlock()
		if got := reads > asked; got != want {
			t.Fatalf("%s: #8 asked %t (%d reads); want asked %t", step, got, reads, want)
		}
		asked = reads
	}
	fail(true)
	requireAsked("the first refresh", true)
	for _, wait := range []time.Duration{30 * time.Second, time.Minute} {
		elapse(wait)
		requireAsked(fmt.Sprintf("%s after the last failure", wait), true)
	}
	fail(false)
	elapse(2 * time.Minute)
	requireAsked("2 min after the third failure, answered", true)
	var answered bool
	if err := r.pool.QueryRow(ctx, `select f.mergeable_read_at > a.attempted_at from pull_request_window_facts f
		join merge_window_mergeable_attempts a on a.repo = f.repo and a.number = f.number
		where f.repo = 'acme/widgets' and f.number = 8`).Scan(&answered); err != nil || !answered {
		t.Fatalf("the answered attempt stamped no read after it (%v); want the answer stored", err)
	}
	fail(true)
	elapse(time.Second)
	requireAsked("the refresh after the answer, failed again", true)
	elapse(25 * time.Second)
	requireAsked("25 s after the first failure since the answer", false)
	elapse(5 * time.Second)
	requireAsked("30 s after the first failure since the answer", true)
}
