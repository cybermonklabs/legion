package delivery

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/sjawhar/envoy/cirecord"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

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
// passed runs or fails it, a commit status of a check that Dispatch's or Legion's own processes post
// counts for nothing (spec R32, R11e), and a name a gap of the record touches is in no list.
func TestWindowCheckResultListsKeepIndependentContracts(t *testing.T) {
	t.Parallel()
	type lists struct {
		failed, passed, running, strict []string
	}
	touched := windowRecord(1, windowRecordRun{"deploy", 1, "success"})
	touched.Missing = []cievents.Gap{{SuiteID: 1, Name: "deploy", Reason: cievents.GapUnresolved}}
	statusGap := windowRecord(1, windowRecordRun{"Dispatch verification", 1, "success"}, windowRecordRun{"lint", 2, "success"})
	statusGap.Missing = []cievents.Gap{
		{Name: "Dispatch verification", Reason: cievents.GapBodyOmitted, FromStatus: true},
		{Name: "lint", Reason: cievents.GapBodyOmitted, FromStatus: true},
	}
	runGap := windowRecord(1, windowRecordRun{"Dispatch verification", 1, "success"})
	runGap.Missing = []cievents.Gap{{SuiteID: 1, Name: "Dispatch verification", Reason: cievents.GapUnresolved}}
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
		{
			name:   "a gap in the statuses of a self-posted check hides nothing of its run, and still hides an ordinary check",
			record: statusGap,
			want:   lists{failed: []string{}, passed: []string{"Dispatch verification"}, strict: []string{"Dispatch verification"}},
		},
		{name: "a gap in the runs of a self-posted check still hides it", record: runGap, want: lists{failed: []string{}}},
		{
			name:   "a status of a self-posted check counts for nothing",
			record: windowRecord(1),
			statuses: []cievents.WindowStatus{
				{Context: "Dispatch verification", State: "success"},
				{Context: "Legion verification", State: "success"},
				{Context: "legion-verdict", State: "success"},
				{Context: "Legion merge order", State: "success"},
				{Context: "merge-window", State: "failure"},
				{Context: "merge-bot", State: "pending"},
				{Context: "lint", State: "success"},
			},
			want: lists{failed: []string{}, passed: []string{"lint"}, strict: []string{"lint"}},
		},
		{
			name:     "a self-posted check's run keeps its own conclusion beside a status of its name",
			record:   windowRecord(1, windowRecordRun{"Dispatch verification", 1, "success"}),
			statuses: []cievents.WindowStatus{{Context: "Dispatch verification", State: "failure"}},
			want:     lists{failed: []string{}, passed: []string{"Dispatch verification"}, strict: []string{"Dispatch verification"}},
		},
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
		{
			name: "a status of a self-posted check counts for nothing",
			runs: []cirecord.CheckRunRef{{Name: "Dispatch verification", Conclusion: "success"}},
			statuses: []cirecord.StatusRef{
				{Context: "Dispatch verification", State: "failure"},
				{Context: "Legion merge order", State: "success"},
				{Context: "legion-verdict", State: "pending"},
				{Context: "lint", State: "success"},
			},
			want: lists{failed: []string{}, passed: []string{"Dispatch verification", "lint"}, strict: []string{"Dispatch verification", "lint"}},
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
