package delivery

import (
	"context"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/cirecord"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// The snapshot carries strict check successes at the current head. ReadWindow
// also carries GitHub's ordinary mergeability answer for the retained facts.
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
		mergeable := func() string {
			t.Helper()
			facts := windowFactsOf(t, r, 8).Facts
			if facts == nil {
				t.Fatal("ReadWindow answers no facts of #8")
			}
			return facts.Mergeable
		}
		if got := mergeable(); got != mergewindow.MergeableYes {
			t.Fatalf("upper layer at its current lower head = %q, want MERGEABLE", got)
		}
		if _, err := r.pool.Exec(t.Context(), `update pull_request_heads set head_sha = 'head-7-next' where repo = 'acme/widgets' and number = 7`); err != nil {
			t.Fatal(err)
		}
		if got := mergeable(); got != mergewindow.MergeableYes {
			t.Fatalf("upper layer's MERGEABLE answer after its lower head moved = %q, want MERGEABLE", got)
		}
	})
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

func TestOrdinaryRefreshIgnoresARetainedMergeabilityBarrier(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
	var previous time.Time
	if err := r.pool.QueryRow(ctx, `select clock_timestamp() - interval '1 hour'`).Scan(&previous); err != nil {
		t.Fatal(err)
	}
	if _, err := r.pool.Exec(ctx, `
		insert into pull_request_window_facts (repo, number, head_sha, mergeable_head, mergeable_base_ref, mergeable_read_at)
		values ('acme/widgets', 7, 'head-7', 'head-7', 'main', $1)`, previous); err != nil {
		t.Fatal(err)
	}
	if _, err := r.pool.Exec(ctx, `with live as (
		insert into server_processes (instance, signing_keys, owner_lock_protocol)
		values (gen_random_uuid(), '{key}', $1) returning instance
	) insert into server_process_mergeable_barriers (instance, read_since)
		select instance, clock_timestamp() from live`, store.OwnerLockProtocol); err != nil {
		t.Fatal(err)
	}
	pull := windowTestPull(7, "main")
	pull["mergeable"] = "MERGEABLE"
	fake.direct[7] = pull
	fake.pulls = []map[string]any{pull}
	if err := r.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	fake.mu.Lock()
	reads := fake.directReads
	fake.mu.Unlock()
	var readAt time.Time
	if err := r.pool.QueryRow(ctx, `select mergeable_read_at from pull_request_window_facts
		where repo = 'acme/widgets' and number = 7`).Scan(&readAt); err != nil {
		t.Fatal(err)
	}
	if reads != 0 || !readAt.Equal(previous) {
		t.Fatalf("the refresh followed a rollback-only barrier: direct reads=%d read_at=%s, previous=%s", reads, readAt, previous)
	}
	if err := r.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	fake.mu.Lock()
	lists, direct := fake.listReads, fake.directReads
	fake.mu.Unlock()
	if lists != 1 || direct != 0 {
		t.Fatalf("ordinary pass lists=%d, direct reads=%d; want one shallow list and no barrier read", lists, direct)
	}
}
