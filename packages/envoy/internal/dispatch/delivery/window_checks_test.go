package delivery

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// windowBuildView is the window's view of a record at generation whose one run, of build, the one
// required check, concluded conclusion.
func windowBuildView(generation uint64, conclusion string) cievents.WindowChecks {
	return cievents.WindowView(windowRecord(generation, windowRecordRun{"build", int64(generation), conclusion}), "")
}

// windowChecksRowOfSeven is the failed checks of the checks row of acme/widgets#7 at h1, and the
// source and generation of the view it holds.
func windowChecksRowOfSeven(t *testing.T, ctx context.Context, pool *store.Pool) string {
	t.Helper()
	var failed []string
	var source string
	var generation int64
	if err := pool.QueryRow(ctx, `select failed_checks, coalesce(settlement->>'source', ''), (settlement->>'generation')::bigint
		from pull_request_window_checks where repo = 'acme/widgets' and number = 7 and head_sha = 'h1'`).Scan(&failed, &source, &generation); err != nil {
		t.Fatal(err)
	}
	return fmt.Sprintf("failed=%v source=%s generation=%d", failed, source, generation)
}

// windowOlderBuildsView is a checks row's view as a build before the record wrote it: the
// listener's settlement of h1 (cistore.Summary), with build failed, at generation 50.
const windowOlderBuildsView = `{"kind":"checks","sha":"h1","check_runs":[{"name":"build","id":9,"conclusion":"failure"}],"generation":50,
	"snapshot":"older","failed":{"count":1,"checks":["build"]},"cancelled":{"count":0,"checks":[]}}`

// seedOlderBuildsView writes windowOlderBuildsView as the checks of acme/widgets#7 at h1, read.
func seedOlderBuildsView(t *testing.T, ctx context.Context, pool *store.Pool) {
	t.Helper()
	if _, err := pool.Exec(ctx, `insert into pull_request_window_checks (repo, number, head_sha, settlement, failed_checks)
		values ('acme/widgets', 7, 'h1', $1, '{build}')`, windowOlderBuildsView); err != nil {
		t.Fatal(err)
	}
}

// A view of the record replaces the held one where its generation is greater, and where it is equal
// and the view differs, as a view of the same record under rules read since (here a status merged
// into it); a view of a lower generation changes nothing, and the same view again writes nothing.
// Mutants: a lower generation that replaces the held view (build passes at step 2; fails); a
// greater one that does not (build stays failed at step 3; fails); an equal generation that never
// replaces (step 5; fails).
func TestALaneViewOfAHigherGenerationReplacesTheHeldOne(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	record := func(view cievents.WindowChecks) bool {
		t.Helper()
		wrote, err := recordWindowObservation(ctx, pool, "acme/widgets", 7, "h1", view, nil)
		if err != nil {
			t.Fatal(err)
		}
		return wrote
	}
	differs := windowBuildView(3, "success")
	differs.MergeStatuses([]cievents.WindowStatus{{Context: "ci/legacy", State: "pending"}})
	for i, step := range []struct {
		view  cievents.WindowChecks
		wrote bool
		want  string
	}{
		{windowBuildView(2, "failure"), true, "failed=[build] source=lane generation=2"},
		{windowBuildView(1, "success"), false, "failed=[build] source=lane generation=2"},
		{windowBuildView(3, "success"), true, "failed=[] source=lane generation=3"},
		{windowBuildView(3, "success"), false, "failed=[] source=lane generation=3"},
		{differs, true, "failed=[] source=lane generation=3"},
	} {
		if wrote := record(step.view); wrote != step.wrote {
			t.Errorf("step %d wrote %t, want %t", i+1, wrote, step.wrote)
		}
		if got := windowChecksRowOfSeven(t, ctx, pool); got != step.want {
			t.Errorf("after step %d the row holds %s, want %s", i+1, got, step.want)
		}
	}
}

// A view an older build wrote from the listener's record is replaced by the first view of the
// record, whatever generation each holds, since the listener's generations do not compare with the
// record's. Mutant: the held source not read (generation 50 keeps build failed; fails).
func TestAnOlderBuildsViewIsReplacedByTheFirstLaneView(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedOlderBuildsView(t, ctx, pool)
	wrote, err := recordWindowObservation(ctx, pool, "acme/widgets", 7, "h1", windowBuildView(1, "success"), nil)
	if err != nil || !wrote {
		t.Fatalf("the first view of the record over an older build's wrote %t (%v), want it written", wrote, err)
	}
	if got, want := windowChecksRowOfSeven(t, ctx, pool), "failed=[] source=lane generation=1"; got != want {
		t.Fatalf("the row holds %s, want %s", got, want)
	}
}

func TestEventWindowViewLeavesLegacyChecksUntouched(t *testing.T) {
	pool, ctx := deliveryTestPool(t)
	seedOlderBuildsView(t, ctx, pool)
	if wrote, err := recordWindowObservation(ctx, pool, "acme/widgets", 7, "h1", windowBuildView(51, "success"), nil); err != nil || !wrote {
		t.Fatalf("write the event view: wrote=%t err=%v", wrote, err)
	}
	var unchanged bool
	err := pool.QueryRow(ctx, `select settlement = $1::jsonb and failed_checks = '{build}'::text[] and not unread
		from pull_request_window_checks where repo = 'acme/widgets' and number = 7 and head_sha = 'h1'`,
		windowOlderBuildsView).Scan(&unchanged)
	if err != nil || !unchanged {
		t.Fatalf("event projection touched the row the previous release reads: unchanged=%t err=%v", unchanged, err)
	}
}

func TestEventWindowViewOrdersEpochBeforeSequence(t *testing.T) {
	pool, ctx := deliveryTestPool(t)
	record := func(epoch, seq uint64, conclusion string, want bool) {
		t.Helper()
		view := windowBuildView(seq, conclusion)
		if err := json.Unmarshal(fmt.Appendf(nil, `{"stream_epoch":%d}`, epoch), &view); err != nil {
			t.Fatal(err)
		}
		wrote, err := recordWindowObservation(ctx, pool, "acme/widgets", 7, "h1", view, nil)
		if err != nil || wrote != want {
			t.Errorf("write %d/%d (%s): wrote=%t, err=%v; want wrote=%t", epoch, seq, conclusion, wrote, err, want)
		}
	}
	record(100, 500, "success", true)
	record(200, 1, "failure", true)
	record(100, 501, "success", false)
}

// The window reads a checks row an older build wrote from the listener's record as no view: the
// head's checks unread, with the cause that names it, and no name passed or failed there, until a
// view of the record replaces it. Mutant: the row read as a view of the record (ChecksHead h1,
// nothing unread; fails).
func TestAnOlderBuildsCheckViewReadsUnread(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedWindowRepository(t, ctx, pool)
	seedApprovedSeven(t, ctx, pool, "h1")
	seedOlderBuildsView(t, ctx, pool)
	facts := func() *WindowFacts {
		t.Helper()
		read, err := ReadWindow(ctx, pool, "acme/widgets")
		if err != nil {
			t.Fatal(err)
		}
		i := slices.IndexFunc(read.PullRequests, func(p WindowPullRequest) bool { return p.Head.Number == 7 && p.Facts != nil })
		if i < 0 {
			t.Fatalf("ReadWindow answered no facts of #7: %+v", read.PullRequests)
		}
		return read.PullRequests[i].Facts
	}
	older := facts()
	if older.ChecksHead != "" || len(older.FailedChecks) != 0 || !slices.Contains(older.Unread, mergewindow.UnreadChecks) ||
		older.UnreadCauses[mergewindow.UnreadChecks] != windowOlderChecksView {
		t.Fatalf("#7 over an older build's view reads checks at %q, failed %v, unread %v, causes %v; want no view, checks unread for %q",
			older.ChecksHead, older.FailedChecks, older.Unread, older.UnreadCauses, windowOlderChecksView)
	}
	recordWindowView(t, ctx, pool, 7, "h1", windowRecord(1, windowRecordRun{"ci-ok", 1, "success"}))
	lane := facts()
	if lane.ChecksHead != "h1" || !slices.Equal(lane.PassedChecks, []string{"ci-ok"}) || slices.Contains(lane.Unread, mergewindow.UnreadChecks) {
		t.Fatalf("#7 after a view of the record reads checks at %q, passed %v, unread %v; want h1, ci-ok passed, checks read",
			lane.ChecksHead, lane.PassedChecks, lane.Unread)
	}
}
