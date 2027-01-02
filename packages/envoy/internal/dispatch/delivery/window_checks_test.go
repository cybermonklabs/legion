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
	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/internal/testwait"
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

// GitHub's failed answer after a gap is no proof of the status, neither for this release nor for the
// one before, which decides by the row's last_message_at and can store a view that shows the status
// as passed. Mutants: such an answer moves last_message_at; only a status with no proved time makes
// the older release's view not current.
func TestEventWindowRefusesSuccessAfterRecordedPurgeGap(t *testing.T) {
	w := newEventWindowTest(t)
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
	w.repair(w.sha, 100, 101, w.at.Add(161*time.Second), w.at.Add(162*time.Second), 502)
	var lastMessage time.Time
	if err := w.pool.QueryRow(w.ctx, `select last_message_at from ci_commit_statuses where head_sha = $1`, w.sha).Scan(&lastMessage); err != nil {
		t.Fatal(err)
	}
	if gapEnd := w.at.Add(161 * time.Second); !lastMessage.Before(gapEnd) {
		t.Errorf("after the failed answer the status's last message is at %s, want it before the gap's end %s", lastMessage, gapEnd)
	}
	older := w.view()
	delete(older.NotPassed, windowStatusName)
	older.Passed = map[string]string{windowStatusName: "success"}
	if w.current(w.sha, older) {
		t.Error("the view of a release that counts the failed answer as proof is current, want it refused")
	}
	w.project(w.view())
	w.requireDecision("failed answer after the gap", false, false)
	w.status(w.sha, 102, "success", w.at.Add(time.Minute))
	w.project(w.view())
	w.requireDecision("status stored after the gap", true, false)
	w.rejectProjection(stale)
	w.requireDecision("delayed writer after replacement", true, false)
}

// A view made before a gap was recorded stays current (ci_window_evidence_current) only where each
// status of its head is newer than the gap or, at an open head, was read after it, also where the
// view knew an earlier gap. The gap's end is before each case's last message, as when the intake's
// watch finds a gap late. A row with no proved time is one that the release before stored, with a
// view of its own. Mutants: a status's last message of any kind proves it; a status with no proved
// time is left out.
func TestEventWindowKeepsAStatusOlderThanARecordedGapHeld(t *testing.T) {
	for _, earlierGap := range []bool{false, true} {
		w := newEventWindowTest(t)
		created, gapTo := w.at.Add(-time.Minute), w.at.Add(200*time.Second)
		afterGap := gapTo.Add(10 * time.Second)
		read := func(sha string, seq uint64, readAt time.Time, status int, statuses ...contracts.StatusListEntry) {
			w.repair(sha, seq-1, seq, readAt, afterGap.Add(time.Second), status, statuses...)
		}
		same := windowStatusEntry("success", 5000, created)
		newer := func(sha string, seq uint64) { w.deliver(seq, afterGap, windowStatusBody(sha, "success", 6000, w.at)) }
		cases := []struct {
			name                      string
			open, first, noTime, want bool
			after                     func(sha string, seq uint64)
		}{
			{name: "a failed answer", open: true, after: func(sha string, seq uint64) { read(sha, seq, afterGap, 502) }},
			{name: "an answer with no status of the context", open: true, after: func(sha string, seq uint64) { read(sha, seq, afterGap, 200) }},
			{name: "an older status that arrives late", open: true, after: func(sha string, seq uint64) {
				w.deliver(seq, afterGap, windowStatusBody(sha, "pending", 4000, created.Add(-time.Second)))
			}},
			{name: "an answer whose read began before the gap", open: true, after: func(sha string, seq uint64) {
				read(sha, seq, gapTo.Add(-time.Second), 200, same)
			}},
			{name: "an answer with the same status and no id at a merge-group head", after: func(sha string, seq uint64) {
				status := same
				status.ID = nil
				read(sha, seq, afterGap, 200, status)
			}},
			{name: "a status with no proved time", open: true, noTime: true, after: newer},
			{name: "the first status, whose read began before the gap", open: true, first: true, after: func(sha string, seq uint64) {
				read(sha, seq, gapTo.Add(-time.Second), 200, same)
			}},
			{name: "the first status, whose read began after the gap, at a merge-group head", first: true, want: true, after: func(sha string, seq uint64) {
				read(sha, seq, afterGap, 200, same)
			}},
			{name: "an answer of a read begun after the gap", open: true, want: true, after: func(sha string, seq uint64) {
				read(sha, seq, afterGap, 200, same)
			}},
			{name: "a newer status at a merge-group head", want: true, after: newer},
		}
		if earlierGap {
			w.gap(1, w.at)
		}
		views := make([]cievents.WindowChecks, len(cases))
		for i, c := range cases {
			sha, seq := repairSHA(820+i), uint64(10*(i+1))
			if c.open {
				w.exec(`insert into pull_request_heads (repo, number, head_sha, state) values ('acme/widgets', $1, $2, 'open')`, 20+i, sha)
			}
			if !c.first {
				w.deliver(seq, w.at.Add(time.Second), windowStatusBody(sha, "success", 5000, created))
			}
			c.after(sha, seq+1)
			views[i] = w.viewOf(sha)
			if !w.current(sha, views[i]) {
				t.Fatalf("%s, earlier gap %t: before the gap is recorded the head's view is not current", c.name, earlierGap)
			}
			if c.noTime {
				w.exec(`update ci_commit_statuses set newer_at = null, status_read_at = null where head_sha = $1`, sha)
			}
		}
		w.gap(9, gapTo)
		for i, c := range cases {
			t.Run(fmt.Sprintf("%s, earlier gap %t", c.name, earlierGap), func(t *testing.T) {
				if got := w.current(repairSHA(820+i), views[i]); got != c.want {
					t.Errorf("once the gap is recorded, the view made before it is current %t, want %t", got, c.want)
				}
			})
		}
	}
}

// A view that holds a status with no proved time is current, also after a later gap: otherwise the
// head's checks would stay unread until the status is proved. Mutant: such a status makes each view
// of its head not current.
func TestEventWindowTakesAViewThatHoldsAStatusWithNoProvedTime(t *testing.T) {
	w := newEventWindowTest(t)
	w.status(w.sha, 100, "success", w.at)
	w.exec(`update ci_commit_statuses set newer_at = null, status_read_at = null`)
	w.gap(101, w.at.Add(time.Second))
	w.project(w.view())
	w.requireDecision("a view that holds the status", false, false)
	w.gap(102, w.at.Add(2*time.Second))
	w.requireDecision("the same view after a later gap", false, false)
}

// The migration that adds the proved times runs while the release before serves, whose reads take
// the recorded gaps and the statuses in one transaction: the window's read the gaps first, a read of
// the record alone the statuses first. In neither order does the migration wait for a read that waits
// for it: it applies, or it is refused a lock, which the runner tries again. Mutant: the migration
// alters ci_commit_statuses and then waits for ci_event_gaps, with no lock_timeout.
func TestTheStatusProofMigrationEndsInNoDeadlockWithAReadOfBothTables(t *testing.T) {
	set, err := store.EmbeddedMigrations()
	if err != nil {
		t.Fatal(err)
	}
	for _, order := range [][2]string{{"ci_event_gaps", "ci_commit_statuses"}, {"ci_commit_statuses", "ci_event_gaps"}} {
		t.Run(order[0]+" first", func(t *testing.T) {
			w := newEventWindowTest(t)
			script := func(sql string) {
				t.Helper()
				if err := storetest.RunScript(w.ctx, w.pool, sql); err != nil {
					t.Fatal(err)
				}
			}
			up := ""
			for _, m := range slices.Backward(set) {
				switch {
				case strings.HasSuffix(m.Name, "_ci_repair_gap_reads.up.sql"):
					script(m.Down)
				case strings.HasSuffix(m.Name, "_ci_status_gap_proof.up.sql"):
					script(m.Down)
					up = m.SQL
				}
			}
			if up == "" {
				t.Fatal("no embedded migration is named ci_status_gap_proof")
			}
			read, err := w.pool.Begin(w.ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer rollbackOnItsOwnContext(w.ctx, read)
			if _, err := read.Exec(w.ctx, "select from "+order[0]); err != nil {
				t.Fatal(err)
			}
			migrating, err := w.pool.Acquire(w.ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer migrating.Release()
			migrated := make(chan error, 1)
			go func() {
				_, err := migrating.Exec(w.ctx, up)
				migrated <- err
			}()
			refused, answered := storetest.WaitForQueuedBehind(t, read, migrating.Conn().PgConn().PID(), migrated)
			if _, err := read.Exec(w.ctx, "select from "+order[1]); err != nil {
				t.Errorf("the read of %s after %s, beside the migration: %v", order[1], order[0], err)
			}
			if err := read.Rollback(w.ctx); err != nil {
				t.Fatal(err)
			}
			if !answered {
				refused = testwait.Receive(t, "the migration to end after the read", migrated)
			}
			if refused != nil {
				if !store.ReadSQLState(refused).Is(pgerrcode.LockNotAvailable) {
					t.Fatalf("the migration beside the read of %s and then %s: %v, want it applied or refused a lock", order[0], order[1], refused)
				}
				script(up)
			}
		})
	}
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
	w.deliver(seq, w.at.Add(time.Duration(w.epoch)*time.Minute+time.Duration(seq)*time.Second),
		windowStatusBody(sha, state, uint64(w.epoch)*1000+seq, created))
}

func (w *eventWindowTest) gap(seq int64, to time.Time) {
	w.t.Helper()
	w.exec(`insert into ci_event_gaps (stream_epoch, first_seq, last_seq, gap_from, gap_to, closed_at)
		values ($1, $2, $2, $3, $4, $4)`, w.epoch, seq, to.Add(-time.Second), to)
}

func (w *eventWindowTest) deliver(seq uint64, published time.Time, body map[string]any) {
	w.t.Helper()
	data, err := json.Marshal(body)
	if err != nil {
		w.t.Fatal(err)
	}
	e := contracts.GithubCIEnvelope(contracts.GithubEnvelopeInput{Event: contracts.GithubStatusKind,
		Delivery: fmt.Sprintf("window-status-%d-%d", w.epoch, seq), Body: body}, data)
	e.Topic = contracts.GithubCICopySubject("acme", "widgets", contracts.GithubStatusKind, body["state"].(string))
	w.apply(e, seq, published)
}

func (w *eventWindowTest) answer(boundary, seq uint64, state string, created time.Time) {
	w.t.Helper()
	readAt := w.at.Add(time.Duration(seq) * time.Second)
	w.repair(w.sha, boundary, seq, readAt, readAt.Add(time.Second), 200, windowStatusEntry(state, 2000+seq, created))
}

func windowStatusEntry(state string, id uint64, created time.Time) contracts.StatusListEntry {
	return contracts.StatusListEntry{ID: new(int64(id)), Context: new(windowStatusName), State: &state, CreatedAt: new(githubTime(created))}
}

func (w *eventWindowTest) repair(sha string, boundary, seq uint64, readAt, published time.Time, status int, statuses ...contracts.StatusListEntry) {
	w.t.Helper()
	in := contracts.RepairInput{Kind: contracts.GithubStatusKind, Repo: "acme/widgets", ObjectName: windowStatusName, Need: "5",
		HeadSHA: sha, Reason: contracts.RepairOverdue, Boundary: boundary, BoundaryEpoch: w.epoch, ReadAt: readAt, Status: status,
		Phase: contracts.RepairPhaseObject}
	if status == 200 {
		in.Body = contracts.StatusListAnswerBody(statuses)
	}
	w.apply(contracts.GithubCIRepairEnvelope(in), seq, published)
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
	return w.viewOf(w.sha)
}

func (w *eventWindowTest) viewOf(sha string) cievents.WindowChecks {
	w.t.Helper()
	head, view, err := readWindowRecord(w.ctx, w.pool, cievents.StoreReader{Queryer: w.pool}, "acme/widgets", sha, "")
	if err != nil || !head.Known {
		w.t.Fatalf("read the canonical projection: known=%t err=%v", head.Known, err)
	}
	return view
}

func (w *eventWindowTest) current(sha string, view cievents.WindowChecks) bool {
	w.t.Helper()
	var current bool
	if err := w.pool.QueryRow(w.ctx, `select ci_window_evidence_current('acme/widgets', $1, $2)`, sha, view).Scan(&current); err != nil {
		w.t.Fatal(err)
	}
	return current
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

func TestWindowSnapshotBoundsSettlementWork(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	const repo = "acme/widgets"
	const count = 128
	seedWindowRepository(t, ctx, pool)
	cieventstest.ServeForTest(t, pool)
	if _, err := pool.Exec(ctx, `insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, url)
		select $1, n, 'head-' || n, 'branch-' || n, 'main', 'open', 'https://github.com/' || $1 || '/pull/' || n
		from generate_series(1, $2::int) as n`, repo, count); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `insert into pull_request_window_facts (repo, number, head_sha, draft, cross_repository)
		select repo, number, head_sha, false, false from pull_request_heads where repo = $1`, repo); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `insert into pull_request_event_window_checks (repo, number, head_sha, settlement, failed_checks)
		select h.repo, h.number, h.head_sha, jsonb_build_object('evidence', to_jsonb(e), 'passed', jsonb_build_object('build', 'success')), '{}'
		from pull_request_heads h cross join lateral ci_window_evidence_stamp(h.repo, h.head_sha) e where h.repo = $1`, repo); err != nil {
		t.Fatal(err)
	}
	if err := advanceWindowFixtureEvidence(ctx, pool, fmt.Sprintf("head-%d", count)); err != nil {
		t.Fatal(err)
	}

	query := windowAttributor().windowClaimsQuery
	pulls, err := readWindowPullRequests(ctx, pool, query, repo)
	if err != nil || len(pulls) != count {
		t.Fatalf("the window returned %d heads with error %v, want %d", len(pulls), err, count)
	}
	for i, pull := range pulls {
		number, head := i+1, fmt.Sprintf("head-%d", i+1)
		if pull.Head.Number != number || pull.Head.HeadSHA != head || pull.Facts == nil || !pull.Facts.EventCIEvidence {
			t.Fatalf("head %d has unexpected projection %+v", number, pull)
		}
		facts := pull.Facts
		if number == count {
			if facts.ChecksHead != "" || len(facts.PassedChecks) != 0 || !slices.Contains(facts.Unread, mergewindow.UnreadChecks) {
				t.Fatalf("the stale head returned %+v, want its checks unread", facts)
			}
		} else if facts.ChecksHead != head || !slices.Equal(facts.PassedChecks, []string{"build"}) || slices.Contains(facts.Unread, mergewindow.UnreadChecks) {
			t.Fatalf("head %s returned %+v, want the current passed build", head, facts)
		}
	}

	var raw []byte
	if err := pool.QueryRow(ctx, "explain (analyze, buffers, timing off, verbose, format json) "+query,
		repo, mergewindow.UnreadQueue, mergewindow.MergeableConflicting, mergewindow.MergeableYes, mergewindow.MergeableUnknown).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	plan := explaintest.OnePlan(t, raw)
	var touched bool
	nodes := explaintest.Nodes(t, plan)
	for _, node := range nodes {
		touched = touched || node.Relation == "pull_request_event_window_checks" && node.Rows > 0 && node.Loops > 0
		if node.Loops > 1 && (node.SubplanName == "CTE candidate" ||
			node.CTE == "candidate" && strings.Contains(node.Filter, "ci_window_evidence_current")) {
			t.Fatalf("snapshot repeated its current-settlement subplan %.0f times on %d open heads (%s):\n%s",
				node.Loops, count, node, explaintest.Outline(t, plan))
		}
	}
	if !touched {
		t.Fatalf("the snapshot plan read no event settlements:\n%s", explaintest.Outline(t, plan))
	}
	work := explaintest.RowsHandled(nodes)
	if work > count*100 {
		t.Fatalf("snapshot read %d open heads and handled %.0f rows, want at most %d:\n%s", count, work, count*100, explaintest.Outline(t, plan))
	}
	t.Logf("snapshot read %d open heads and handled %.0f plan rows", count, work)
	contextPlans := 0
	for _, node := range nodes {
		if node.SubplanName != "CTE repository_evidence" {
			continue
		}
		contextPlans++
		if node.Loops != 1 || node.Rows != 1 {
			t.Fatalf("repository evidence produced %.0f rows in %.0f loops, want one row once", node.Rows, node.Loops)
		}
	}
	if contextPlans != 1 {
		t.Fatalf("snapshot used %d repository evidence materializations for %d open heads; want one", contextPlans, count)
	}
	t.Logf("snapshot materialized repository evidence once for %d open heads", count)

	if _, err := pool.Exec(ctx, `insert into ci_check_suites (check_suite_id, repository_id, repo, head_sha,
		app_id, app_slug, status, conclusion, latest_check_runs_count, lists_pull_request, updated_at,
		first_stored_at, last_delivery_at, last_message_at, stream_seq, stream_epoch, delivery)
		values (517, 517, $1, 'head-1', 15368, 'github-actions', 'completed', 'success', 1, true,
			now(), now(), now(), now(), 1, 1, 'snapshot-alias')`, repo); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `insert into ci_head_evidence (repo, head_sha, generation)
		values ('id:517', 'head-1', 1)`); err != nil {
		t.Fatal(err)
	}
	if tag, err := pool.Exec(ctx, `update pull_request_event_window_checks c
		set settlement = jsonb_set(c.settlement, '{evidence}',
			(select to_jsonb(stamp) from ci_window_evidence_stamp(c.repo, c.head_sha) stamp))
		where c.repo = $1 and c.number = 1 and c.head_sha = 'head-1'`, repo); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("seed one projection with aliased evidence: %v, %v", tag, err)
	}
	requireAlias := func(current bool) {
		t.Helper()
		var scalar bool
		if err := pool.QueryRow(ctx, `select ci_window_evidence_current(repo, head_sha, settlement)
			from pull_request_event_window_checks where repo = $1 and number = 1 and head_sha = 'head-1'`, repo).Scan(&scalar); err != nil || scalar != current {
			t.Fatalf("scalar alias current = %t (%v), want %t", scalar, err, current)
		}
		pulls, err := readWindowPullRequests(ctx, pool, query, repo)
		if err != nil || len(pulls) != count || pulls[0].Head.Number != 1 || pulls[0].Facts == nil {
			t.Fatalf("snapshot with alias returned %d heads (%v), want %d starting at #1 with facts", len(pulls), err, count)
		}
		facts := pulls[0].Facts
		if (facts.ChecksHead == "head-1") != current || slices.Contains(facts.Unread, mergewindow.UnreadChecks) == current {
			t.Fatalf("snapshot alias current = %t, got %+v", current, facts)
		}
	}
	requireAlias(true)
	if tag, err := pool.Exec(ctx, `update ci_head_evidence set generation = 2
		where repo = 'id:517' and head_sha = 'head-1'`); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("advance one aliased generation: %v, %v", tag, err)
	}
	requireAlias(false)
	t.Log("scalar and snapshot accepted current and rejected advanced aliased evidence")
}
