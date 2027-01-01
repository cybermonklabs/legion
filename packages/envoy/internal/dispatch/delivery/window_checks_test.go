package delivery

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/cievents/cieventstest"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/testnatsstream"
)

func windowBuildView(generation uint64, conclusion string) cievents.WindowChecks {
	return cievents.WindowView(windowRecord(generation, windowRecordRun{"build", int64(generation), conclusion}), "")
}

func windowChecksRowOfSeven(t *testing.T, ctx context.Context, pool *store.Pool) string {
	t.Helper()
	var failed []string
	var source string
	var generation int64
	if err := pool.QueryRow(ctx, `select failed_checks, coalesce(settlement->>'source', ''), (settlement->>'generation')::bigint
		from pull_request_event_window_checks where repo = 'acme/widgets' and number = 7 and head_sha = 'h1'`).Scan(&failed, &source, &generation); err != nil {
		t.Fatal(err)
	}
	return fmt.Sprintf("failed=%v source=%s generation=%d", failed, source, generation)
}

const windowOlderBuildsView = `{"kind":"checks","sha":"h1","check_runs":[{"name":"build","id":9,"conclusion":"failure"}],"generation":50,
	"snapshot":"older","failed":{"count":1,"checks":["build"]},"cancelled":{"count":0,"checks":[]}}`

func seedOlderBuildsView(t *testing.T, ctx context.Context, pool *store.Pool) {
	t.Helper()
	if _, err := pool.Exec(ctx, `insert into pull_request_window_checks (repo, number, head_sha, settlement, failed_checks)
		values ('acme/widgets', 7, 'h1', $1, '{build}')`, windowOlderBuildsView); err != nil {
		t.Fatal(err)
	}
}

// Only the canonical generation orders views. A view of the current generation can still
// change when the rule that selects checks changes.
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
	old := windowBuildView(1, "success")
	old.Evidence = mustWindowEvidence(t, ctx, pool, "h1")
	if _, err := pool.Exec(ctx, `insert into ci_head_evidence values ('acme/widgets', 'h1', 1)`); err != nil {
		t.Fatal(err)
	}
	failure := windowBuildView(2, "failure")
	failure.Evidence = mustWindowEvidence(t, ctx, pool, "h1")
	if !record(failure) || record(old) {
		t.Fatal("current failure should be written and an older success must not replace it")
	}
	if got := windowChecksRowOfSeven(t, ctx, pool); got != "failed=[build] source=lane generation=2" {
		t.Fatal(got)
	}
	if _, err := pool.Exec(ctx, `update ci_head_evidence set generation = 2 where repo = 'acme/widgets' and head_sha = 'h1'`); err != nil {
		t.Fatal(err)
	}
	success := windowBuildView(3, "success")
	success.Evidence = mustWindowEvidence(t, ctx, pool, "h1")
	if !record(success) || record(success) {
		t.Fatal("new success should be written only once")
	}
	success.MergeStatuses([]cievents.WindowStatus{{Context: "ci/legacy", State: "pending"}})
	if !record(success) || windowChecksRowOfSeven(t, ctx, pool) != "failed=[] source=lane generation=3" {
		t.Fatal("updated check selection should replace the current view")
	}
}

// A view an older build wrote from the listener's record is replaced by the first view of the
// record, whatever generation each holds, since the listener's generations do not compare with the
// record's. Mutant: the held source not read (generation 50 keeps build failed; fails).
func TestAnOlderBuildsViewIsReplacedByTheFirstLaneView(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedOlderBuildsView(t, ctx, pool)
	view := windowBuildView(1, "success")
	view.Evidence = mustWindowEvidence(t, ctx, pool, "h1")
	wrote, err := recordWindowObservation(ctx, pool, "acme/widgets", 7, "h1", view, nil)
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
	view := windowBuildView(51, "success")
	view.Evidence = mustWindowEvidence(t, ctx, pool, "h1")
	if wrote, err := recordWindowObservation(ctx, pool, "acme/widgets", 7, "h1", view, nil); err != nil || !wrote {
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
		view.Evidence = mustWindowEvidence(t, ctx, pool, "h1")
		if err := json.Unmarshal(fmt.Appendf(nil, `{"stream_epoch":%d}`, epoch), &view); err != nil {
			t.Fatal(err)
		}
		wrote, err := recordWindowObservation(ctx, pool, "acme/widgets", 7, "h1", view, nil)
		if err != nil || wrote != want {
			t.Errorf("write %d/%d (%s): wrote=%t, err=%v; want wrote=%t", epoch, seq, conclusion, wrote, err, want)
		}
	}
	record(100, 500, "success", true)
	if _, err := pool.Exec(ctx, `insert into ci_event_positions (durable, stream_epoch, last_applied_seq, last_applied_published_at, last_commit_at)
		values ('dispatch-ci', 200, 0, now(), now())`); err != nil {
		t.Fatal(err)
	}
	record(200, 1, "failure", true)
	record(100, 501, "success", false)
}

func mustWindowEvidence(t *testing.T, ctx context.Context, q store.Queryer, head string) json.RawMessage {
	t.Helper()
	evidence, err := readWindowEvidence(ctx, q, "acme/widgets", head)
	if err != nil {
		t.Fatal(err)
	}
	return evidence
}

func TestTheWindowReadsOnlyTheSelectedCIProjection(t *testing.T) {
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
	if older.ChecksHead != "h1" || !slices.Equal(older.FailedChecks, []string{"build"}) {
		t.Fatalf("legacy mode does not read the legacy failure: %+v", older)
	}
	cieventstest.ServeForTest(t, pool)
	if missing := facts(); missing.ChecksHead != "" || len(missing.FailedChecks) != 0 ||
		!slices.Contains(missing.Unread, mergewindow.UnreadChecks) {
		t.Fatalf("event mode fell back to legacy without an event view: %+v", missing)
	}
	recordWindowView(t, ctx, pool, 7, "h1", windowRecord(1, windowRecordRun{"ci-ok", 1, "success"}))
	lane := facts()
	if lane.ChecksHead != "h1" || !slices.Equal(lane.PassedChecks, []string{"ci-ok"}) || slices.Contains(lane.Unread, mergewindow.UnreadChecks) {
		t.Fatalf("#7 after a view of the record reads checks at %q, passed %v, unread %v; want h1, ci-ok passed, checks read",
			lane.ChecksHead, lane.PassedChecks, lane.Unread)
	}
}

func seedApprovedThreeAndEleven(t *testing.T, ctx context.Context, pool *store.Pool) {
	t.Helper()
	for _, head := range []PullRequestHead{
		{Repo: "acme/widgets", Number: 11, HeadSHA: "h11", HeadRef: "branch-11", BaseRef: "main", State: "open"},
		{Repo: "acme/widgets", Number: 3, HeadSHA: "h3", HeadRef: "branch-3", BaseRef: "main", State: "open"},
	} {
		if err := UpsertPullRequestHead(ctx, pool, nil, head); err != nil {
			t.Fatal(err)
		}
		recordWindowPayload(t, ctx, pool, map[string]any{"kind": "pr", "action": "opened", "number": fmt.Sprint(head.Number),
			"head_sha": head.HeadSHA, "head_ref": head.HeadRef, "base_ref": head.BaseRef, "draft": "false"})
		seedWriterApproval(t, ctx, pool, head.Number, "alice", head.HeadSHA)
	}
}

func TestTheWindowReadsTheChecksTheServingViewHolds(t *testing.T) {
	t.Parallel()
	for _, serving := range []bool{false, true} {
		t.Run(fmt.Sprintf("event evidence serves %t", serving), func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			seedWindowRepository(t, ctx, pool)
			seedApprovedSeven(t, ctx, pool, "h1")
			seedApprovedThreeAndEleven(t, ctx, pool)
			seedOlderBuildsView(t, ctx, pool)
			if serving {
				cieventstest.ServeForTest(t, pool)
			}
			if _, err := pool.Exec(ctx, `insert into pull_request_window_checks (repo, number, head_sha, settlement, failed_checks)
				select repo, 11, 'h11', settlement, failed_checks from pull_request_window_checks where number = 7`); err != nil {
				t.Fatal(err)
			}
			for number, head := range map[int]string{7: "h1", 11: "h11"} {
				view := windowViewOf(windowRecord(1, windowRecordRun{"lint", int64(number), "failure"}))
				view.Evidence = mustWindowEvidence(t, ctx, pool, head)
				if wrote, err := recordWindowObservation(ctx, pool, "acme/widgets", number, head, view, nil); err != nil || !wrote {
					t.Fatalf("record the event projection of #%d: wrote=%t err=%v", number, wrote, err)
				}
			}
			if err := advanceWindowFixtureEvidence(ctx, pool, "h11"); err != nil {
				t.Fatal(err)
			}

			type checks struct {
				Head   string
				Failed []string
				Unread bool
			}
			rows, err := pool.Query(ctx, `select number, head_sha, failed_checks, unread from pull_request_serving_window_checks where repo = 'acme/widgets'`)
			if err != nil {
				t.Fatal(err)
			}
			want := map[int]checks{3: {Unread: true}, 7: {Unread: true}, 11: {Unread: true}}
			held := 0
			var number int
			var row checks
			if _, err := pgx.ForEachRow(rows, []any{&number, &row.Head, &row.Failed, &row.Unread}, func() error {
				want[number] = row
				held++
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			if wantHeld := map[bool]int{false: 2, true: 1}[serving]; held != wantHeld {
				t.Fatalf("the serving view holds %d rows, want %d: %+v", held, wantHeld, want)
			}

			read, err := ReadWindow(ctx, pool, "acme/widgets")
			if err != nil {
				t.Fatal(err)
			}
			got := map[int]checks{}
			for _, p := range read.PullRequests {
				got[p.Head.Number] = checks{p.Facts.ChecksHead, p.Facts.FailedChecks, slices.Contains(p.Facts.Unread, mergewindow.UnreadChecks)}
			}
			for number, view := range want {
				if read := got[number]; read.Head != view.Head || !slices.Equal(read.Failed, view.Failed) || read.Unread != view.Unread {
					t.Errorf("the window reads the checks of #%d as %+v, the serving view holds %+v", number, read, view)
				}
			}
		})
	}
}

func TestWindowSnapshotIgnoresIrrelevantCheckPayloads(t *testing.T) {
	t.Parallel()
	t.Run("old legacy head", func(t *testing.T) {
		t.Parallel()
		pool, ctx := deliveryTestPool(t)
		seedWindowRepository(t, ctx, pool)
		seedApprovedSeven(t, ctx, pool, "h1")
		seedOlderBuildsView(t, ctx, pool)
		if _, err := pool.Exec(ctx, `insert into pull_request_window_checks (repo, number, head_sha, settlement, failed_checks)
			values ('acme/widgets', 7, 'h0', $1, '{}')`,
			`{"kind":"checks","sha":"h0","check_runs":[{"name":"build","id":8,"conclusion":"success"}]}`); err != nil {
			t.Fatal(err)
		}

		pulls, err := readWindowPullRequests(ctx, pool, windowAttributor().windowQuery, "acme/widgets")
		if err != nil {
			t.Fatal(err)
		}
		if len(pulls) != 1 {
			t.Fatalf("snapshot query returned %d rows, want one for #7 at h1: %+v", len(pulls), pulls)
		}
		got := pulls[0]
		if got.Head.Number != 7 || got.Head.HeadSHA != "h1" || got.Facts == nil {
			t.Fatalf("snapshot query returned %+v, want #7 at h1 with facts", got)
		}
		facts := got.Facts
		if facts.EventCIEvidence || facts.ChecksHead != "h1" ||
			!slices.Equal(facts.FailedChecks, []string{"build"}) || len(facts.PassedChecks) != 0 ||
			slices.Contains(facts.Unread, mergewindow.UnreadChecks) {
			t.Fatalf("snapshot query returned checks %+v, want the current failed legacy build at h1", facts)
		}
	})

	for _, row := range []struct {
		name          string
		legacyMode    bool
		legacyPayload bool
		repo          string
		number        int
		head          string
		state         string
	}{
		{"unselected legacy", false, true, "acme/widgets", 7, "h1", ""},
		{"unselected event", true, false, "acme/widgets", 7, "h1", ""},
		{"closed head", false, false, "acme/widgets", 19, "h19", "closed"},
		{"closed pull request at an open head's commit", false, false, "acme/widgets", 19, "h1", "closed"},
		{"old head", false, false, "acme/widgets", 7, "h0", ""},
		{"other repository", false, false, "acme/gadgets", 7, "h1", "open"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			seedWindowRepository(t, ctx, pool)
			seedApprovedSeven(t, ctx, pool, "h1")
			seedOlderBuildsView(t, ctx, pool)
			if row.legacyMode {
				view := windowBuildView(1, "success")
				view.Evidence = mustWindowEvidence(t, ctx, pool, "h1")
				if wrote, err := recordWindowObservation(ctx, pool, "acme/widgets", 7, "h1", view, nil); err != nil || !wrote {
					t.Fatalf("record the unselected event projection: wrote=%t err=%v", wrote, err)
				}
			} else {
				recordWindowView(t, ctx, pool, 7, "h1", windowRecord(1, windowRecordRun{"build", 1, "success"}))
			}
			seedApprovedThreeAndEleven(t, ctx, pool)
			if !row.legacyMode {
				recordWindowView(t, ctx, pool, 11, "h11", windowRecord(1, windowRecordRun{"build", 11, "success"}))
				if err := advanceWindowFixtureEvidence(ctx, pool, "h11"); err != nil {
					t.Fatal(err)
				}
			}
			if row.state != "" {
				if err := UpsertPullRequestHead(ctx, pool, nil, PullRequestHead{
					Repo: row.repo, Number: row.number, HeadSHA: row.head, HeadRef: "irrelevant", BaseRef: "main", State: row.state,
				}); err != nil {
					t.Fatal(err)
				}
			}
			if row.legacyPayload {
				tag, err := pool.Exec(ctx, `update pull_request_window_checks
					set settlement = jsonb_set(settlement, '{check_runs}', '"not-check-runs"')
					where repo = $1 and number = $2 and head_sha = $3`, row.repo, row.number, row.head)
				if err != nil || tag.RowsAffected() != 1 {
					t.Fatalf("corrupt the legacy settlement: %v, %v", tag, err)
				}
			} else {
				if _, err := pool.Exec(ctx, `insert into pull_request_event_window_checks (repo, number, head_sha, settlement, failed_checks)
					select $1, $2, $3, settlement, failed_checks from pull_request_event_window_checks
					where repo = 'acme/widgets' and number = 7 and head_sha = 'h1'
					on conflict (repo, number, head_sha) do nothing`, row.repo, row.number, row.head); err != nil {
					t.Fatal(err)
				}
				tag, err := pool.Exec(ctx, `update pull_request_event_window_checks
					set settlement = jsonb_set(settlement, '{evidence,generation}', '"not-a-generation"')
					where repo = $1 and number = $2 and head_sha = $3`, row.repo, row.number, row.head)
				if err != nil || tag.RowsAffected() != 1 {
					t.Fatalf("corrupt the event settlement: %v, %v", tag, err)
				}
			}
			snapshot, err := windowAttributor().LoadWindowSnapshot(ctx, pool, "acme/widgets", time.Now())
			if err != nil {
				t.Fatalf("load current heads with a malformed %s settlement: %v", row.name, err)
			}
			if snapshot.EventCIEvidence == row.legacyMode {
				t.Errorf("the snapshot reads event evidence: %t, want %t", snapshot.EventCIEvidence, !row.legacyMode)
			}
			want := []struct {
				number     int
				head       string
				checksHead string
				passed     []string
				failed     []string
				unread     bool
			}{
				{3, "h3", "", nil, nil, true},
				{7, "h1", "h1", []string{"build"}, nil, false},
				{11, "h11", "", nil, nil, true},
			}
			if row.legacyMode {
				want[1].passed, want[1].failed = nil, []string{"build"}
			}
			if len(snapshot.PullRequests) != len(want) {
				t.Fatalf("snapshot heads = %+v, want #3 at h3, #7 at h1 and #11 at h11 exactly once", snapshot.PullRequests)
			}
			for i, expected := range want {
				got := snapshot.PullRequests[i]
				if got.Number != expected.number || got.Head != expected.head || got.ChecksHead != expected.checksHead ||
					!slices.Equal(got.PassedChecks, expected.passed) || !slices.Equal(got.FailedChecks, expected.failed) ||
					len(got.RunningChecks) != 0 || slices.Contains(got.Unread, mergewindow.UnreadChecks) != expected.unread {
					t.Errorf("snapshot head[%d] = %+v, want %+v", i, got, expected)
				}
			}
		})
	}
}

func TestWindowSnapshotKeepsRelevantEvidenceErrors(t *testing.T) {
	t.Parallel()
	t.Run("selected current event", func(t *testing.T) {
		t.Parallel()
		w := newEventWindowTest(t)
		recordWindowView(t, w.ctx, w.pool, 7, w.sha, windowRecord(1, windowRecordRun{"build", 1, "success"}))
		tag, err := w.pool.Exec(w.ctx, `update pull_request_event_window_checks
			set settlement = jsonb_set(settlement, '{evidence,generation}', '"not-a-generation"')
			where repo = 'acme/widgets' and number = 7 and head_sha = $1`, w.sha)
		if err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("corrupt the selected current settlement: %v, %v", tag, err)
		}
		_, err = windowAttributor().LoadWindowSnapshot(w.ctx, w.pool, "acme/widgets", w.at)
		if state := store.ReadSQLState(err); !state.Is(pgerrcode.InvalidTextRepresentation) ||
			!strings.Contains(state.PgError().Message, "not-a-generation") {
			t.Fatalf("snapshot with malformed current evidence returned %v, want PostgreSQL %s for not-a-generation", err, pgerrcode.InvalidTextRepresentation)
		}
	})
}

func TestEventWindowRefusesSuccessAfterSourceNewerAnswer(t *testing.T) {
	w := newEventWindowTest(t)
	w.status(w.sha, 100, "success", w.at.Add(-time.Minute))
	stale := w.view()
	w.project(stale)
	w.requireDecision("initial projection", true, false)

	w.answer(90, 101, "failure", w.at)
	if h := w.head(); len(h.Statuses) != 1 || h.Statuses[0].State != "failure" || h.Generation != 90 {
		t.Fatalf("canonical evidence should be the failure at read boundary 90: %+v", h)
	}
	w.requireDecision("after canonical commit, before projection", false, true)
	w.rejectProjection(stale)
	w.requireDecision("delayed writer after canonical commit", false, true)
	w.project(w.view())
	w.requireDecision("after failure projection", false, false)
	w.rejectProjection(stale)
	w.requireDecision("delayed writer after failure projection", false, false)

	w.answer(102, 103, "success", w.at.Add(-time.Minute))
	w.project(w.view())
	w.requireDecision("older GitHub answer", false, false)
	w.epoch++
	w.status(w.sha, 1, "success", w.at.Add(time.Minute))
	w.project(w.view())
	w.requireDecision("replacement stream projection", true, false)
}

// The window refuses a pass on a status GitHub created before a recorded purge gap, at projection
// and when a delayed writer serves the view, and takes it once a status created after the gap is
// stored. The database carries the CI lane's retained history (seedHoldCostHistory, design 14165
// r8, 4.10), every row released and each ending after the statuses the test writes, so each
// decision stays the same. Mutants: an anchored alarm, a guarded replacement or a measured row that
// the covered work of its epoch no longer releases (the history holds the lane past every status
// here; requireNoLaneHold fails).
func TestEventWindowRefusesSuccessAfterRecordedPurgeGap(t *testing.T) {
	w := newEventWindowTest(t)
	seedHoldCostHistory(t, w.pool, w.at.Add(10*time.Minute))
	requireNoLaneHold(t, w.pool, "over the retained history alone")
	w.status(w.sha, 100, "success", w.at.Add(-time.Minute))
	stale := w.view()
	w.project(stale)
	w.requireDecision("before the purge records a gap", true, false)

	w.exec(`insert into ci_event_gaps (stream_epoch, first_seq, last_seq, gap_from, gap_to, closed_at)
		values ($1, 101, 101, $2, $3, $3)`, w.epoch, w.at.Add(160*time.Second), w.at.Add(161*time.Second))
	if _, gap := w.head().Touched(windowStatusName); !gap {
		t.Fatal("purge fixture did not invalidate the canonical status")
	}
	w.requireDecision("recorded gap before projection", false, true)
	w.rejectProjection(stale)
	w.requireDecision("delayed writer after gap", false, true)
	w.project(w.view())
	w.requireDecision("current projection of the gapped status", false, false)
	w.status(w.sha, 102, "success", w.at.Add(time.Minute))
	w.project(w.view())
	w.requireDecision("status created before the gap and stored after it", false, false)
	w.status(w.sha, 103, "success", w.at.Add(3*time.Minute))
	w.project(w.view())
	w.requireDecision("status created after the gap", true, false)
	w.rejectProjection(stale)
	w.requireDecision("delayed writer after replacement", true, false)
}

func TestEventWindowRefusesSuccessWhileAReceiptIsUncovered(t *testing.T) {
	w := newEventWindowTest(t)
	w.status(w.sha, 100, "success", w.at)
	stale := w.view()
	w.project(stale)
	w.requireDecision("before a receipt", true, false)
	w.receipt(repairSHA(812), 101)
	w.requireDecision("uncovered receipt for another head", true, false)
	w.receipt(w.sha, 103)
	if !hasReceiptGap(w.head(), windowStatusName) {
		t.Fatal("receipt fixture did not leave an uncovered receipt")
	}
	w.requireDecision("uncovered receipt before projection", false, true)
	w.rejectProjection(stale)
	w.requireDecision("delayed writer after uncovered receipt", false, true)
	w.answer(105, 106, "success", w.at.Add(time.Minute))
	w.requireDecision("covered receipt before replacement projection", false, true)
	w.project(w.view())
	w.requireDecision("covered receipt with a current projection", true, false)
}

// A Dispatch of an earlier release reads a status's freshness from its last message, so during a
// roll it can project a pass on a status GitHub created before a lane gap, with the same gap end
// this release reads. This release marks its own views (lane_gap_rule), and the shared validator
// refuses an unmarked view while the head holds a status known before the live gap end, at
// projection and when the view is served. Churn: this release's views are never refused for it, so
// a head costs one re-read for each earlier-release view of it, and an unmarked view of a head with
// no such status stays current.
// Mutants: no marker on this release's views (its own view is refused on every pass; the churn
// count fails); no check of unmarked views (the earlier release's pass is served; fails).
// The database carries the CI lane's retained history (seedHoldCostHistory, design 14165 r8, 4.10),
// every row released and each ending after the statuses the test writes, so each decision stays
// the same. Mutants: an anchored alarm, a guarded replacement or a measured row that the covered
// work of its epoch no longer releases (the history holds the lane past every status here;
// requireNoLaneHold fails).
func TestEventWindowRefusesAnEarlierReleasesViewOfAStatusBeforeTheGap(t *testing.T) {
	w := newEventWindowTest(t)
	seedHoldCostHistory(t, w.pool, w.at.Add(10*time.Minute))
	requireNoLaneHold(t, w.pool, "over the retained history alone")
	w.status(w.sha, 100, "success", w.at.Add(-time.Minute))
	passed := w.view()
	w.exec(`insert into ci_event_gaps (stream_epoch, first_seq, last_seq, gap_from, gap_to, closed_at, unmeasured)
		values ($1, 101, 101, $2, $3, $3, false)`, w.epoch, w.at.Add(160*time.Second), w.at.Add(161*time.Second))
	earlier := func(view cievents.WindowChecks) cievents.WindowChecks {
		t.Helper()
		evidence := map[string]any{}
		if err := json.Unmarshal(w.view().Evidence, &evidence); err != nil {
			t.Fatal(err)
		}
		if _, ok := evidence["lane_gap_rule"]; !ok {
			t.Fatalf("this release's view carries no lane_gap_rule: %v", evidence)
		}
		delete(evidence, "lane_gap_rule")
		encoded, err := json.Marshal(evidence)
		if err != nil {
			t.Fatal(err)
		}
		view.Evidence = encoded
		return view
	}
	w.rejectProjection(earlier(passed))
	w.requireDecision("an earlier release's pass at the live gap end", false, true)
	refused := 0
	for range 3 {
		current := w.view()
		if wrote, err := recordWindowObservation(w.ctx, w.pool, "acme/widgets", 7, w.sha, current, nil); err != nil {
			t.Fatal(err)
		} else if !wrote {
			var stored bool
			if err := w.pool.QueryRow(w.ctx, `select exists (select from pull_request_event_window_checks
				where repo = 'acme/widgets' and number = 7 and head_sha = $1 and ci_window_evidence_current(repo, head_sha, settlement))`, w.sha).Scan(&stored); err != nil {
				t.Fatal(err)
			}
			if !stored {
				refused++
			}
		}
	}
	if refused != 0 {
		t.Errorf("this release's own view of a head holding a status from before the gap was refused %d times in 3 passes, want 0", refused)
	}
	w.requireDecision("this release's view of the gapped status", false, false)
	w.status(w.sha, 102, "success", w.at.Add(3*time.Minute))
	w.project(earlier(w.view()))
	w.requireDecision("an earlier release's view once every status is known after the gap", true, false)
}

const windowStatusName = "ci/required"

type eventWindowTest struct {
	t     *testing.T
	pool  *store.Pool
	ctx   context.Context
	sha   string
	at    time.Time
	epoch int64
}

func newEventWindowTest(t *testing.T) *eventWindowTest {
	t.Helper()
	pool, ctx := deliveryTestPool(t)
	w := &eventWindowTest{t: t, pool: pool, ctx: ctx, sha: repairSHA(811), at: time.Now().UTC().Truncate(time.Second), epoch: 1}
	seedWindowRepository(t, ctx, pool)
	seedApprovedSeven(t, ctx, pool, w.sha)
	cieventstest.ServeForTest(t, pool)
	return w
}

func (w *eventWindowTest) exec(query string, args ...any) {
	w.t.Helper()
	if _, err := w.pool.Exec(w.ctx, query, args...); err != nil {
		w.t.Fatal(err)
	}
}

// apply applies e as a message of ENVOY_NOTIFICATIONS: the intake takes a receipt on a
// notifications subject only from that stream.
func (w *eventWindowTest) apply(e contracts.Envelope, seq uint64, published time.Time) {
	w.t.Helper()
	data, err := json.Marshal(e)
	if err != nil {
		w.t.Fatal(err)
	}
	cieventstest.Apply(w.t, w.pool, cievents.Raw{Stream: testnatsstream.NotificationsStream, Subject: e.Topic, Data: data, StreamEpoch: w.epoch,
		StreamSeq: seq, PublishedAt: published})
}

func windowStatusBody(sha, state string, id uint64, created time.Time) map[string]any {
	return map[string]any{"id": id, "sha": sha, "context": windowStatusName, "state": state, "created_at": githubTime(created),
		"repository": map[string]any{"id": 517, "full_name": "acme/widgets"}}
}

func (w *eventWindowTest) status(sha string, seq uint64, state string, created time.Time) {
	w.t.Helper()
	body := windowStatusBody(sha, state, uint64(w.epoch)*1000+seq, created)
	data, err := json.Marshal(body)
	if err != nil {
		w.t.Fatal(err)
	}
	e := contracts.GithubCIEnvelope(contracts.GithubEnvelopeInput{Event: contracts.GithubStatusKind,
		Delivery: fmt.Sprintf("window-status-%d-%d", w.epoch, seq), Body: body}, data)
	e.Topic = contracts.GithubCICopySubject("acme", "widgets", contracts.GithubStatusKind, state)
	w.apply(e, seq, w.at.Add(time.Duration(w.epoch)*time.Minute+time.Duration(seq)*time.Second))
}

func (w *eventWindowTest) answer(boundary, seq uint64, state string, created time.Time) {
	w.t.Helper()
	readAt := w.at.Add(time.Duration(seq) * time.Second)
	body := contracts.StatusListEntry{ID: new(int64(2000 + seq)), Context: new(windowStatusName),
		State: &state, CreatedAt: new(githubTime(created))}
	e := contracts.GithubCIRepairEnvelope(contracts.RepairInput{Kind: contracts.GithubStatusKind,
		Repo: "acme/widgets", ObjectName: windowStatusName, Need: "5", HeadSHA: w.sha,
		Reason: contracts.RepairOverdue, Boundary: boundary, BoundaryEpoch: w.epoch, ReadAt: readAt,
		Status: 200, Phase: contracts.RepairPhaseObject, Body: contracts.StatusListAnswerBody([]contracts.StatusListEntry{body})})
	w.apply(e, seq, readAt.Add(time.Second))
}

func (w *eventWindowTest) receipt(sha string, rawSeq uint64) {
	w.t.Helper()
	body := windowStatusBody(sha, "failure", 3000+rawSeq, w.at)
	e, err := contracts.GitHubCIReceiptFor(contracts.GithubEnvelopeInput{Event: contracts.GithubStatusKind,
		Delivery: fmt.Sprintf("window-missing-%d", rawSeq), Body: body}, rawSeq)
	if err != nil {
		w.t.Fatal(err)
	}
	w.apply(e, rawSeq+1, w.at.Add(time.Duration(rawSeq+1)*time.Second))
}

func (w *eventWindowTest) head() cievents.Head {
	w.t.Helper()
	h, err := (cievents.StoreReader{Queryer: w.pool}).Read(w.ctx, "acme/widgets", w.sha)
	if err != nil {
		w.t.Fatal(err)
	}
	return h
}

func (w *eventWindowTest) view() cievents.WindowChecks {
	w.t.Helper()
	head, view, err := readWindowRecord(w.ctx, w.pool, cievents.StoreReader{Queryer: w.pool}, "acme/widgets", w.sha, "")
	if err != nil || !head.Known {
		w.t.Fatalf("read the canonical projection: known=%t err=%v", head.Known, err)
	}
	return view
}

func (w *eventWindowTest) project(view cievents.WindowChecks) {
	w.t.Helper()
	if _, err := recordWindowObservation(w.ctx, w.pool, "acme/widgets", 7, w.sha, view, nil); err != nil {
		w.t.Fatal(err)
	}
}

func (w *eventWindowTest) rejectProjection(view cievents.WindowChecks) {
	w.t.Helper()
	cleared := false
	wrote, err := recordWindowObservation(w.ctx, w.pool, "acme/widgets", 7, w.sha, view, func(pgx.Tx) error {
		cleared = true
		return nil
	})
	if err != nil || wrote || cleared {
		w.t.Fatalf("stale projection was not refused: wrote=%t callback=%t err=%v", wrote, cleared, err)
	}
}

func (w *eventWindowTest) requireDecision(stage string, wantPass, wantUnread bool) {
	w.t.Helper()
	read, err := ReadWindow(w.ctx, w.pool, "acme/widgets")
	if err != nil {
		w.t.Fatal(err)
	}
	for _, p := range read.PullRequests {
		if p.Head.Number != 7 || p.Facts == nil {
			continue
		}
		f := p.Facts
		_, unsuccessful := mergewindow.FirstUnsuccessfulCheck(mergewindow.PullRequest{
			SuccessfulChecks: f.SuccessfulChecks, CheckRuns: f.CheckRuns}, []string{windowStatusName}, nil)
		if unread := slices.Contains(f.Unread, mergewindow.UnreadChecks); !unsuccessful != wantPass || unread != wantUnread {
			w.t.Errorf("%s: merge reads successful=%t unread=%t (successful checks %v), want %t/%t",
				stage, !unsuccessful, unread, f.SuccessfulChecks, wantPass, wantUnread)
		}
		return
	}
	w.t.Fatal("window returned no persisted facts for #7")
}

// The shape of the retained history seedHoldCostHistory writes (design 14165 r8, 4.10).
const (
	holdCostEpochs        = 4
	holdCostEpisodes      = 20
	holdCostWidth         = 25
	holdCostPrefixes      = 19
	holdCostFirstSeq      = 100000
	holdCostGapsPerEpoch  = 500
	holdCostWorkPerEpoch  = 50
	holdCostCoveredRows   = 50
	holdCostReceiptEpochs = 1
)

// holdCostCovered is how many of each epoch's work rows are covered: 50 of the 200, a quarter.
var holdCostCovered = [holdCostEpochs]int{13, 13, 12, 12}

// seedHoldCostHistory writes into pool's database the CI lane's retained history that a hold-cost
// fixture carries (design 14165 r8, 4.10), in one transaction with its statement_timeout off, so
// only the reads under test run under the role's. In each of four stream epochs, created before
// base, it writes 500 gap rows, all closed and counted, in 20 episodes of 25 copies: per episode 19
// metadata prefixes that grow by one copy per watch, two operator purges that overlap them, an age
// alarm anchored at the episode's first copy, a fixture proof of the episode's first three copies
// (durable_proved, which no writer of this release sets), a guarded replacement of the episode and
// an empty one. It writes 50 work rows per epoch, 200 in all: a quarter covered (finished, with
// receipt coverage), which together hold every copy of the epoch, and the rest unknown for a stream
// identity change, so no repair pass takes one up. Under an activation recorded more than 5 minutes
// before base every row is released: each copy is covered, each alarm's anchor is covered and
// proved, and each replacement's span is covered or empty. Its times run from base to 80 minutes
// after it. It first checks that the database's role starts each session at the server role's
// statement_timeout, so a read of the fixture past that bound fails. It answers the history's stream
// epochs.
func seedHoldCostHistory(t *testing.T, pool *store.Pool, base time.Time) []int64 {
	t.Helper()
	if bound := storetest.StatementTimeoutIn(t, pool, "on the hold-cost fixture's database"); bound != store.RoleStatementTimeout {
		t.Fatalf("control: the fixture's sessions start at statement_timeout %s, want the server role's %s, so a read past it fails", bound, store.RoleStatementTimeout)
	}
	var (
		epochs                                 []int64
		gapEpoch, gapFirst, gapLast, gapAnchor []int64
		gapFrom, gapTo                         []time.Time
		gapUnmeasured, gapOperator, gapProved  []bool
		gapReason                              []string
		workEpoch, workFirst, workLast         []int64
		workCoveredEpoch                       []int64
		workEarliest                           []time.Time
		workPhase                              []string
	)
	gap := func(epoch, first, last int64, from time.Time, end time.Duration, unmeasured bool, anchor int64, operator, proved bool, reason string) {
		gapEpoch, gapFirst, gapLast, gapAnchor = append(gapEpoch, epoch), append(gapFirst, first), append(gapLast, last), append(gapAnchor, anchor)
		gapFrom, gapTo = append(gapFrom, from), append(gapTo, from.Add(end))
		gapUnmeasured, gapOperator, gapProved = append(gapUnmeasured, unmeasured), append(gapOperator, operator), append(gapProved, proved)
		gapReason = append(gapReason, reason)
	}
	covered := 0
	work := func(epoch, first, last int64, earliest time.Time, isCovered bool) {
		workEpoch, workFirst, workLast = append(workEpoch, epoch), append(workFirst, first), append(workLast, last)
		workEarliest = append(workEarliest, earliest)
		if isCovered {
			covered++
			workCoveredEpoch, workPhase = append(workCoveredEpoch, epoch+holdCostReceiptEpochs), append(workPhase, "finished")
			return
		}
		workCoveredEpoch, workPhase = append(workCoveredEpoch, 0), append(workPhase, "unknown")
	}
	for i := range holdCostEpochs {
		epoch := base.Add(-time.Duration(holdCostEpochs-i) * 24 * time.Hour).UnixMicro()
		epochs = append(epochs, epoch)
		episode := func(j int) (int64, time.Time) {
			return holdCostFirstSeq + int64(j*holdCostWidth), base.Add(time.Duration(i*holdCostEpisodes+j) * time.Minute)
		}
		for j := range holdCostEpisodes {
			s, from := episode(j)
			for k := range holdCostPrefixes {
				gap(epoch, s, s+int64(k), from, time.Duration(k+1)*time.Second, false, 0, false, false, cievents.CIGapMetadataPrefix)
			}
			gap(epoch, s+10, s+20, from.Add(5*time.Second), 25*time.Second, false, 0, true, false, cievents.CIGapOperatorPurge)
			gap(epoch, s+15, s+holdCostWidth-1, from.Add(6*time.Second), 25*time.Second, false, 0, true, false, cievents.CIGapOperatorPurge)
			gap(epoch, s, s, from, 40*time.Second, true, s, false, false, cievents.CIGapOldestUncommitted)
			gap(epoch, s, s+2, from, 45*time.Second, false, 0, false, true, "fetched_not_applied")
			gap(epoch, s, s+holdCostWidth-1, from, 50*time.Second, true, 0, false, false, cievents.CIGapConsumerRecreated)
			gap(epoch, s+holdCostWidth, s+holdCostWidth-1, from, 51*time.Second, true, 0, false, false, cievents.CIGapConsumerRecreated)
		}
		next := 0
		for g := range holdCostCovered[i] {
			size := 1
			if g < holdCostEpisodes-holdCostCovered[i] {
				size = 2
			}
			s, from := episode(next)
			work(epoch, s, s+int64(size*holdCostWidth)-1, from, true)
			next += size
		}
		if next != holdCostEpisodes {
			t.Fatalf("the history's covered work of stream epoch %d holds %d episodes, want all %d", epoch, next, holdCostEpisodes)
		}
		for u := range holdCostWorkPerEpoch - holdCostCovered[i] {
			if u < holdCostEpisodes {
				s, from := episode(u)
				work(epoch, s, s+holdCostPrefixes-1, from, false)
				continue
			}
			s, from := episode(u - holdCostEpisodes)
			work(epoch, s+10, s+20, from, false)
		}
	}
	if len(gapEpoch) != holdCostEpochs*holdCostGapsPerEpoch || len(workEpoch) != holdCostEpochs*holdCostWorkPerEpoch || covered != holdCostCoveredRows {
		t.Fatalf("the history holds %d gap rows and %d work rows, %d covered; want %d, %d and %d", len(gapEpoch), len(workEpoch), covered,
			holdCostEpochs*holdCostGapsPerEpoch, holdCostEpochs*holdCostWorkPerEpoch, holdCostCoveredRows)
	}
	if err := storetest.WithoutStatementTimeout(t.Context(), pool, func(tx pgx.Tx) error {
		tag, err := tx.Exec(t.Context(), `insert into ci_event_gaps (stream_epoch, first_seq, last_seq, gap_from, gap_to, closed_at, counted_at,
				unmeasured, unapplied_from, operator_purge, reason, durable_proved)
			select h.stream_epoch, h.first_seq, h.last_seq, h.gap_from, h.gap_to, h.gap_to, h.gap_to, h.unmeasured, nullif(h.anchor, 0),
				h.operator_purge, h.reason, h.durable_proved
			from unnest($1::bigint[], $2::bigint[], $3::bigint[], $4::timestamptz[], $5::timestamptz[], $6::boolean[], $7::bigint[],
				$8::boolean[], $9::text[], $10::boolean[])
				as h(stream_epoch, first_seq, last_seq, gap_from, gap_to, unmeasured, anchor, operator_purge, reason, durable_proved)`,
			gapEpoch, gapFirst, gapLast, gapFrom, gapTo, gapUnmeasured, gapAnchor, gapOperator, gapReason, gapProved)
		if err != nil {
			return fmt.Errorf("store the history's gap rows: %w", err)
		}
		if tag.RowsAffected() != int64(len(gapEpoch)) {
			return fmt.Errorf("stored %d of the history's %d gap rows", tag.RowsAffected(), len(gapEpoch))
		}
		tag, err = tx.Exec(t.Context(), `insert into ci_loss_recovery (stream_epoch, first_seq, last_seq, retained_through, earliest_at,
				observed_at, phase, receipt_covered_at, receipt_covered_epoch, unknown_reason)
			select w.stream_epoch, w.first_seq, w.last_seq, w.last_seq, w.earliest_at, w.earliest_at + interval '1 minute', w.phase,
				case when w.covered_epoch <> 0 then w.earliest_at + interval '2 minutes' end, w.covered_epoch,
				case when w.covered_epoch = 0 then 'stream_identity_changed' else '' end
			from unnest($1::bigint[], $2::bigint[], $3::bigint[], $4::timestamptz[], $5::text[], $6::bigint[])
				as w(stream_epoch, first_seq, last_seq, earliest_at, phase, covered_epoch)`,
			workEpoch, workFirst, workLast, workEarliest, workPhase, workCoveredEpoch)
		if err != nil {
			return fmt.Errorf("store the history's work rows: %w", err)
		}
		if tag.RowsAffected() != int64(len(workEpoch)) {
			return fmt.Errorf("stored %d of the history's %d work rows", tag.RowsAffected(), len(workEpoch))
		}
		return nil
	}); err != nil {
		t.Fatalf("seed the CI lane's retained history: %v", err)
	}
	return epochs
}

// requireNoLaneHold fails the test unless the lane hold, ci_lane_gap_to(), is clear on pool's
// database, read under the role's statement_timeout; what names the state the database is in. Over
// the retained history alone it is clear, since every row of the history is released.
func requireNoLaneHold(t *testing.T, pool *store.Pool, what string) {
	t.Helper()
	var gapTo *time.Time
	if err := pool.QueryRow(t.Context(), `select ci_lane_gap_to()`).Scan(&gapTo); err != nil {
		t.Fatalf("%s: read the lane hold: %v", what, err)
	}
	if gapTo != nil {
		t.Fatalf("control: %s the lane hold ends at %s, want none: the retained history holds the lane", what, gapTo.UTC())
	}
}

func TestEventWindowCheckReadKeepsItsOriginalRequiredStart(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	const repo, head, required = "acme/widgets", "h1", "build"
	view := windowBuildView(1, "success")
	view.Evidence = mustWindowEvidence(t, ctx, pool, head)
	at := time.Unix(1700000000, 0).UTC()
	record := func(ctx context.Context, now time.Time) {
		t.Helper()
		if _, err := recordWindowObservation(withWindowReadAt(ctx, now), pool, repo, 7, head, view, nil); err != nil {
			t.Fatal(err)
		}
	}
	read := func() *time.Time {
		t.Helper()
		var start *time.Time
		if err := pool.QueryRow(ctx, `select required_check_started_at from pull_request_window_check_first_reads
			where repo = $1 and number = 7 and head_sha = $2`, repo, head).Scan(&start); err != nil {
			t.Fatal(err)
		}
		return start
	}
	record(ctx, at)
	if got := read(); got != nil {
		t.Fatalf("recorded a start before any rules were known: %v", got)
	}
	record(withWindowCheckRules(ctx, windowCheckRules{repo: repo, required: []string{required}}), at.Add(time.Minute))
	if got := read(); got == nil || !got.Equal(at) {
		t.Fatalf("start = %v; want original event-view read at %v", got, at)
	}
}

func TestDelayedEventReadKeepsTheEarlierRequiredCheckStart(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	const repo, head = "acme/widgets", "h1"
	ctx = withWindowCheckRules(ctx, windowCheckRules{repo: repo, required: []string{"build"}})
	start := time.Unix(1700000000, 0).UTC()
	early := windowBuildView(1, "success")
	early.Evidence = mustWindowEvidence(t, ctx, pool, head)
	if _, err := pool.Exec(ctx, `insert into ci_head_evidence values ($1, $2, 1)`, repo, head); err != nil {
		t.Fatal(err)
	}
	late := windowBuildView(2, "failure")
	late.Evidence = mustWindowEvidence(t, ctx, pool, head)
	if _, err := recordWindowObservation(withWindowReadAt(ctx, start.Add(time.Minute)), pool, repo, 7, head, late, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := recordWindowObservation(withWindowReadAt(ctx, start), pool, repo, 7, head, early, nil); err != nil {
		t.Fatal(err)
	}
	if got := windowChecksRowOfSeven(t, ctx, pool); got != "failed=[build] source=lane generation=2" {
		t.Fatalf("the delayed read replaced the current event view: %s", got)
	}
	var stored time.Time
	if err := pool.QueryRow(ctx, `select required_check_started_at from pull_request_window_check_first_reads
		where repo = $1 and number = 7 and head_sha = $2`, repo, head).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if !stored.Equal(start) {
		t.Fatalf("required check start = %v, want the earlier valid read at %v", stored, start)
	}
}

func TestFirstRequiredCheckStartOfOwnCIAfterCutover(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	const repo, head = "cybermonklabs/legion", "head"
	cutover := windowCheckRules{repo: repo, required: []string{"title"}, apps: map[string][]int64{"title": {17}}}
	before := windowCheckRules{repo: repo, required: []string{"title", "ci"}, apps: map[string][]int64{"title": {17}, "ci": {15368}}}
	now := time.Unix(1700000000, 0).UTC()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer rollbackOnItsOwnContext(ctx, tx)
	write := func(number int, rules windowCheckRules, name string, app int64, at time.Time) {
		t.Helper()
		read := mergewindow.CheckReads{}.Add([]mergewindow.CheckRun{{Name: name, App: app, Running: true}}, nil, at)
		if _, err := recordWindowFirstCheckRead(withWindowCheckRules(ctx, rules), tx, repo, number, head, read); err != nil {
			t.Fatal(err)
		}
	}
	expect := func(number int, want time.Time) {
		t.Helper()
		var started *time.Time
		if err := tx.QueryRow(ctx, `select required_check_started_at from pull_request_window_check_first_reads
			where repo = $1 and number = $2 and head_sha = $3`, repo, number, head).Scan(&started); err != nil {
			t.Fatal(err)
		}
		if want.IsZero() && started != nil || !want.IsZero() && (started == nil || !started.Equal(want)) {
			t.Fatalf("#%d first required check start = %v, want %v (zero means unset)", number, started, want)
		}
	}
	write(1, cutover, "ci", 18, now)
	expect(1, time.Time{})
	write(1, cutover, "another Workflow", 15368, now.Add(time.Minute))
	expect(1, now.Add(time.Minute))
	write(1, cutover, "ci", 15368, now.Add(2*time.Minute))
	expect(1, now.Add(time.Minute))
	write(2, before, "ci", 15368, now)
	write(2, cutover, "ci", 15368, now.Add(time.Minute))
	expect(2, now)
}
