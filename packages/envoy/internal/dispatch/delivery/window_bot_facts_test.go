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

	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/logtest"
)

// The merge bot takes a pull request into a group only where strict successes stand at its current
// head and GitHub answers MERGEABLE for that head and base branch. The window's conflict worker
// checks against the current base.
func TestTheLoaderCarriesThePassedChecksAndGitHubsMergeableAnswer(t *testing.T) {
	t.Parallel()

	// The checks that passed at the head are the names GitHub concluded a success there, check
	// runs and commit statuses alike: a run still running, one the record holds no conclusion of,
	// a skipped one and a failed one are no success, and the window's failed checks stand as they
	// were.
	t.Run("the checks that passed at the head", func(t *testing.T) {
		t.Parallel()
		pool, ctx := deliveryTestPool(t)
		seedWindowRepository(t, ctx, pool)
		seedApprovedSeven(t, ctx, pool, "h1")
		recordWindowSettlement(t, ctx, pool, windowSettlement("h1", 1, []windowSettledRun{
			{"ci-ok", 100, "success"},
			{"lint", 101, "failure"},
			{"slow", 102, ""},
			{"optional", 103, "skipped"},
			{"neutral", 104, "neutral"},
		},
			cistore.StatusRef{Context: "legacy", State: "success", CreatedAt: "2026-01-01T00:01:00Z"},
			cistore.StatusRef{Context: "old", State: "failure", CreatedAt: "2026-01-01T00:01:00Z"}))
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

	// UNKNOWN or an absent answer clears an affirmative answer. The window separately retains
	// a known conflict while GitHub computes the next answer; that remains not ready for the bot.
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

// windowSnapshotPull is acme/widgets#number as the window's snapshot holds it, the pull request
// the merge bot judges (LoadWindowSnapshot).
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

func TestWindowCheckResultListsKeepIndependentContracts(t *testing.T) {
	t.Parallel()
	type lists struct {
		failed, passed, running, strict []string
	}
	for _, row := range []struct {
		name              string
		runs              []cistore.CheckRunRef
		statuses          []cistore.StatusRef
		failed, cancelled []string
		want              lists
	}{
		{name: "no producers", want: lists{failed: []string{}}},
		{
			name:     "successes are sorted and unique",
			runs:     []cistore.CheckRunRef{{Name: "z", Conclusion: "success"}, {Name: "a", Conclusion: "success"}},
			statuses: []cistore.StatusRef{{Context: "a", State: "success"}},
			want:     lists{failed: []string{}, passed: []string{"a", "z"}, strict: []string{"a", "z"}},
		},
		{
			name:     "neutral is a window pass only",
			runs:     []cistore.CheckRunRef{{Name: "lint", Conclusion: "neutral"}},
			statuses: []cistore.StatusRef{{Context: "lint", State: "success"}},
			want:     lists{failed: []string{}, passed: []string{"lint"}},
		},
		{
			name:     "skipped is a window pass only",
			runs:     []cistore.CheckRunRef{{Name: "lint", Conclusion: "skipped"}},
			statuses: []cistore.StatusRef{{Context: "lint", State: "success"}},
			want:     lists{failed: []string{}, passed: []string{"lint"}},
		},
		{
			name:     "a same-name pending producer refuses both passes",
			runs:     []cistore.CheckRunRef{{Name: "ci-ok", Conclusion: "success"}},
			statuses: []cistore.StatusRef{{Context: "ci-ok", State: "pending"}},
			want:     lists{failed: []string{}, running: []string{"ci-ok"}},
		},
		{
			name:     "the failed-list mask does not change strict success",
			runs:     []cistore.CheckRunRef{{Name: "masked", Conclusion: "success"}},
			statuses: []cistore.StatusRef{{Context: "masked", State: "success"}},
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
			runs:     []cistore.CheckRunRef{{Name: "a", Conclusion: "success"}, {Name: "b", Conclusion: "success"}},
			statuses: []cistore.StatusRef{{Context: "a", State: "failure"}, {Context: "b", State: "error"}},
			want:     lists{failed: []string{"a", "b"}},
		},
		{
			name: "an unclassified conclusion is neither passed nor running",
			runs: []cistore.CheckRunRef{{Name: "action", Conclusion: "action_required"}},
			want: lists{failed: []string{}},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			s := cistore.Summary{CheckRuns: row.runs, Statuses: row.statuses}
			s.Failed.Checks, s.Cancelled.Checks = row.failed, row.cancelled
			failed, passed, running, strict := windowCheckResults(s)
			got := lists{failed, passed, running, strict}
			if !reflect.DeepEqual(got, row.want) {
				t.Fatalf("check lists = %+v, want %+v", got, row.want)
			}
		})
	}
}

// The listener's settlement names a context whose newest status is pending in pending_statuses,
// never in statuses, whose readers of earlier releases refuse a pending state. The window decodes
// both and orders them with the statuses it holds by created_at, so a newer pending status takes
// the place of the success it holds and the name runs again, until a newer status settles it.
func TestAPendingStatusTakesThePlaceOfTheSuccessTheWindowHolds(t *testing.T) {
	t.Parallel()
	state := cistore.State{Owner: "o", Repo: "r", Number: "1", SHA: strings.Repeat("a", 40),
		Checks: map[string]cistore.Check{"ci-ok": {Name: "ci-ok", CheckRunID: 1, Status: "completed", Conclusion: "success"}}}
	observe := func(held *cistore.Summary, status, createdAt string) cistore.Summary {
		t.Helper()
		state.Generation++
		state.Statuses = map[string]cistore.Status{"ci-ok": {Context: "ci-ok", State: status, CreatedAt: createdAt}}
		payload, err := json.Marshal(cistore.SummaryOf(state))
		if err != nil {
			t.Fatal(err)
		}
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(payload, &fields); err != nil {
			t.Fatal(err)
		}
		if _, named := fields["statuses"]; named == (status == "pending") {
			t.Fatalf("the settlement of a %s status names statuses %v: %s", status, named, payload)
		}
		in, err := decodeWindowSettlement(fields)
		if err != nil {
			t.Fatal(err)
		}
		return reduceWindowChecks(held, in)
	}
	results := func(view cistore.Summary) [2][]string {
		_, passed, running, _ := windowCheckResults(view)
		return [2][]string{passed, running}
	}
	passed, running := [2][]string{{"ci-ok"}, nil}, [2][]string{nil, {"ci-ok"}}

	if first := observe(nil, "pending", "2026-12-17T08:00:00Z"); !reflect.DeepEqual(results(first), running) {
		t.Fatalf("a first settlement with a pending ci-ok status gives passed and running %v, want %v", results(first), running)
	}
	view := observe(nil, "success", "2026-12-17T08:01:00Z")
	for _, step := range []struct {
		status, createdAt string
		want              [2][]string
	}{
		{"pending", "2026-12-17T08:02:00Z", running},
		{"success", "2026-12-17T08:03:00Z", passed},
	} {
		if got := results(view); reflect.DeepEqual(got, step.want) {
			t.Fatalf("before the %s status the view already gives passed and running %v", step.status, got)
		}
		view = observe(&view, step.status, step.createdAt)
		if got := results(view); !reflect.DeepEqual(got, step.want) {
			t.Fatalf("after a newer %s status the view gives passed and running %v, want %v (statuses %+v)", step.status, got, step.want, view.Statuses)
		}
	}
}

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
		insert into server_processes (instance, signing_keys, heartbeat_at)
		values (gen_random_uuid(), '{key}', clock_timestamp() - interval '1 hour')
		returning instance::text`).Scan(&expired); err != nil {
		t.Fatal(err)
	}
	if _, err := r.pool.Exec(t.Context(), `
		insert into server_process_mergeable_barriers (instance, read_since) values ($1, $2)`,
		expired, newerBarrier); err != nil {
		t.Fatal(err)
	}
	// This newer live process is off and therefore has no barrier registration.
	if _, err := r.pool.Exec(t.Context(), `
		insert into server_processes (instance, signing_keys) values (gen_random_uuid(), '{key}')`); err != nil {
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
	// An orphan left by an earlier binary's delete must not act as a live barrier.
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
				insert into server_processes (instance, signing_keys)
				values (gen_random_uuid(), '{key}') returning instance::text`).Scan(&instance); err != nil {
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
				delete(fake.direct, 8) // The fake answers p1:null with a NOT_FOUND GraphQL error.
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
			fake.mu.Unlock()
			if err := r.Refresh(t.Context()); err != nil {
				t.Fatal(err)
			}
			after8, restored8 := readPair(8)
			after7, _ := readPair(7)
			after9, _ := readPair(9)
			if after8.Before(started) || restored8 == nil || *restored8 != "head-8" || !after7.Equal(first7) || !after9.Equal(first9) {
				t.Fatalf("next pass did not select only the unanswered alias: #7=%v #8=%v/%v #9=%v", after7, after8, restored8, after9)
			}
			lines = logtest.JSONLines(t, logs.Lines("dispatch: merge window refresh"))
			if len(lines) != 2 || lines[1]["missing_pull_aliases"] != float64(0) {
				t.Fatalf("next summary must have no missing aliases: %s", logs.String())
			}
		})
	}
}
