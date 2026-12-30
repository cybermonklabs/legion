package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/cirecord"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/cievents/cieventstest"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/store"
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

// kept for one release: ci-polling-loops
func legacyWindowChecks(t *testing.T, ctx context.Context, pool *store.Pool) string {
	t.Helper()
	rows, err := pool.Query(ctx, `select number, head_sha, settlement, failed_checks from pull_request_window_checks order by number, head_sha`)
	if err != nil {
		t.Fatalf("read the release before's window checks: %v", err)
	}
	defer rows.Close()
	var lines []string
	for rows.Next() {
		var number int
		var head string
		var raw []byte
		var failed []string
		if err := rows.Scan(&number, &head, &raw, &failed); err != nil {
			t.Fatalf("read the release before's window checks: %v", err)
		}
		var view cirecord.Summary
		if err := json.Unmarshal(raw, &view); err != nil {
			t.Fatalf("decode the release before's window checks of #%d at %s: %v", number, head, err)
		}
		statuses := make([]string, len(view.Statuses))
		for i, status := range view.Statuses {
			statuses[i] = status.Context + ":" + status.State
		}
		lines = append(lines, fmt.Sprintf("#%d %s runs=%s apps=%s failed=%v statuses=[%s]", number, head,
			legacyWindowRunRefs(view.CheckRuns), legacyWindowRunRefs(view.CheckRunsByApp), failed, strings.Join(statuses, " ")))
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the release before's window checks: %v", err)
	}
	return strings.Join(lines, "\n")
}

// kept for one release: ci-polling-loops
func legacyWindowRunRefs(runs []cirecord.CheckRunRef) string {
	refs := make([]string, len(runs))
	for i, run := range runs {
		refs[i] = fmt.Sprintf("%s:%d:%s@%d", run.Name, run.ID, run.Conclusion, run.AppID)
	}
	return "[" + strings.Join(refs, " ") + "]"
}

// kept for one release: ci-polling-loops
func legacyWindowAppsRecord(t *testing.T, sha string, edit func(map[string]any)) cirecord.State {
	t.Helper()
	wire := map[string]any{
		"owner": "acme", "repo": "widgets", "number": "7", "sha": sha, "generation": 2,
		"checks": map[string]any{"ci-ok": map[string]any{"name": "ci-ok", "check_run_id": 200, "url": "", "status": "completed",
			"conclusion": "failure", "observed_at": "2026-12-20T09:05:00Z", "app_id": "5341240"}},
		"checks_by_app": map[string]any{"ci-ok": map[string]any{"15368": map[string]any{"check_run_id": 100, "status": "completed",
			"conclusion": "success", "observed_at": "2026-12-20T09:04:00Z"}}},
	}
	if edit != nil {
		edit(wire)
	}
	raw, err := json.Marshal(wire)
	if err != nil {
		t.Fatal(err)
	}
	var st cirecord.State
	if err := json.Unmarshal(raw, &st); err != nil {
		t.Fatalf("decode the record %s: %v", raw, err)
	}
	return st
}

// kept for one release: ci-polling-loops
func TestASettlementMergesIntoTheViewTheReleaseBeforeReads(t *testing.T) {
	t.Parallel()
	ok, failed := "success", "failure"
	apps := func(edit func(map[string]any)) cirecord.Summary {
		return cirecord.SummaryOf(legacyWindowAppsRecord(t, "h1", edit))
	}
	run := func(generation, id int, app, status, conclusion string) cirecord.Summary {
		return apps(func(wire map[string]any) {
			delete(wire, "checks_by_app")
			wire["generation"] = generation
			wire["checks"] = map[string]any{"ci-ok": map[string]any{"name": "ci-ok", "check_run_id": id, "url": "", "status": status,
				"conclusion": conclusion, "observed_at": "2026-12-20T09:04:00Z", "app_id": app}}
		})
	}
	actions, other := run(1, 100, "15368", "completed", ok), apps(func(wire map[string]any) { delete(wire, "checks_by_app") })
	actions150, actions100, unknown100 := run(3, 150, "15368", "completed", ok), run(2, 100, "15368", "completed", failed), run(1, 100, "", "completed", failed)
	const byApp = "runs=[ci-ok:200:failure@5341240] apps=[ci-ok:100:success@15368 ci-ok:200:failure@5341240] failed=[ci-ok] statuses=[]"
	const once = "runs=[ci-ok:150:success@15368] apps=[] failed=[] statuses=[]"
	for _, row := range []struct {
		name         string
		observations []cirecord.Summary
		want         string
	}{
		{"a sparse settlement does not drop a failure", []cirecord.Summary{
			{SHA: "h1", Generation: 2, Snapshot: "first", CheckRuns: []cirecord.CheckRunRef{{Name: "ci-ok", ID: 100, Conclusion: failed}, {Name: "lint", ID: 101, Conclusion: ok}},
				Failed: cirecord.StatusGroup{Checks: []string{"ci-ok"}}},
			{SHA: "h1", Generation: 3, Snapshot: "second", CheckRuns: []cirecord.CheckRunRef{{Name: "lint", ID: 102, Conclusion: ok}}},
		}, "runs=[ci-ok:100:failure@0 lint:102:success@0] apps=[] failed=[ci-ok] statuses=[]"},
		{"mixed attempts take the newest run per name", []cirecord.Summary{
			{SHA: "h1", Generation: 3, Snapshot: "first", CheckRuns: []cirecord.CheckRunRef{{Name: "ci-ok", ID: 901, Conclusion: ok}, {Name: "lint", ID: 800, Conclusion: failed}},
				Failed: cirecord.StatusGroup{Checks: []string{"lint"}}},
			{SHA: "h1", Generation: 2, Snapshot: "second", CheckRuns: []cirecord.CheckRunRef{{Name: "ci-ok", ID: 900, Conclusion: failed}, {Name: "lint", ID: 801, Conclusion: ok}},
				Failed: cirecord.StatusGroup{Checks: []string{"ci-ok"}}},
		}, "runs=[ci-ok:901:success@0 lint:801:success@0] apps=[] failed=[] statuses=[]"},
		{"an older status does not undo a newer status", []cirecord.Summary{
			{SHA: "h1", Generation: 5, Snapshot: "first", CheckRuns: []cirecord.CheckRunRef{{Name: "ci-ok", ID: 100, Conclusion: ok}},
				Statuses: []cirecord.StatusRef{{Context: "legacy", State: "failure", CreatedAt: "2026-01-01T00:02:00Z"}}},
			{SHA: "h1", Generation: 4, Snapshot: "second", CheckRuns: []cirecord.CheckRunRef{{Name: "ci-ok", ID: 100, Conclusion: ok}},
				Statuses: []cirecord.StatusRef{{Context: "legacy", State: "success", CreatedAt: "2026-01-01T00:01:00Z"}}},
		}, "runs=[ci-ok:100:success@0] apps=[] failed=[legacy] statuses=[legacy:failure]"},
		{"a newer status in an otherwise stale settlement", []cirecord.Summary{
			{SHA: "h1", Generation: 5, Snapshot: "first", CheckRuns: []cirecord.CheckRunRef{{Name: "ci-ok", ID: 100, Conclusion: failed}},
				Failed:   cirecord.StatusGroup{Checks: []string{"ci-ok"}},
				Statuses: []cirecord.StatusRef{{Context: "legacy", State: "failure", CreatedAt: "2026-01-01T00:02:00Z"}}},
			{SHA: "h1", Generation: 4, Snapshot: "second", CheckRuns: []cirecord.CheckRunRef{{Name: "ci-ok", ID: 99, Conclusion: ok}},
				Statuses: []cirecord.StatusRef{{Context: "legacy", State: "success", CreatedAt: "2026-01-01T00:03:00Z"}}},
		}, "runs=[ci-ok:100:failure@0] apps=[] failed=[ci-ok] statuses=[legacy:success]"},
		{"one settlement of both Apps' runs", []cirecord.Summary{apps(nil)}, byApp},
		{"two settlements, the named App's run first", []cirecord.Summary{actions, other}, byApp},
		{"two settlements, the other App's newer run first", []cirecord.Summary{other, actions}, byApp},
		{"run 100 with no App, then with its App, then run 150", []cirecord.Summary{unknown100, actions100, actions150}, once},
		{"run 150, then run 100 with its App, then with no App", []cirecord.Summary{actions150, actions100, unknown100}, once},
		{"run 100 with its App, then run 150, then run 100 with no App", []cirecord.Summary{actions100, actions150, unknown100}, once},
		{"the newer report of a run named by no App", []cirecord.Summary{run(1, 100, "15368", "in_progress", ""), run(2, 100, "", "completed", ok)},
			"runs=[ci-ok:100:success@0] apps=[ci-ok:100:success@15368] failed=[] statuses=[]"},
		{"the newer copy of a run an older report names the App of", []cirecord.Summary{
			apps(func(wire map[string]any) {
				wire["checks"].(map[string]any)["ci-ok"].(map[string]any)["conclusion"] = ok
				wire["checks"].(map[string]any)["ci-ok"].(map[string]any)["app_id"] = ""
				wire["checks_by_app"].(map[string]any)["ci-ok"].(map[string]any)["15368"].(map[string]any)["conclusion"] = failed
			}),
			apps(func(wire map[string]any) {
				delete(wire, "checks_by_app")
				wire["generation"] = 1
				wire["checks"] = map[string]any{"ci-ok": map[string]any{"name": "ci-ok", "check_run_id": 200, "url": "", "status": "in_progress",
					"conclusion": "", "observed_at": "2026-12-20T09:03:00Z", "app_id": "15368"}}
			}),
		}, "runs=[ci-ok:200:success@0] apps=[ci-ok:200:success@15368] failed=[] statuses=[]"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			for _, observation := range row.observations {
				if _, err := recordLegacyWindowObservation(ctx, pool, "acme/widgets", 7, "h1", observation); err != nil {
					t.Fatalf("record a settlement of #7 at h1: %v", err)
				}
			}
			if got, want := legacyWindowChecks(t, ctx, pool), "#7 h1 "+row.want; got != want {
				t.Fatalf("the view the release before reads:\n%s\nwant\n%s", got, want)
			}
		})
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

// The window never takes the view an older build wrote from the listener's record as evidence.
func TestTheWindowReadsOnlyTheEventCIProjection(t *testing.T) {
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
	cieventstest.ActivateLongAgo(t, pool)
	if missing := facts(); missing.ChecksHead != "" || len(missing.FailedChecks) != 0 ||
		!slices.Contains(missing.Unread, mergewindow.UnreadChecks) {
		t.Fatalf("the window read an older build's view without an event view: %+v", missing)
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

func TestTheWindowReadsTheCurrentEventViewsAlone(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedWindowRepository(t, ctx, pool)
	seedApprovedSeven(t, ctx, pool, "h1")
	seedApprovedThreeAndEleven(t, ctx, pool)
	seedOlderBuildsView(t, ctx, pool)
	cieventstest.ActivateLongAgo(t, pool)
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
	rows, err := pool.Query(ctx, `select number, head_sha, failed_checks, unread from pull_request_event_window_checks
		where repo = 'acme/widgets' and ci_window_evidence_current(repo, head_sha, settlement)`)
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
	if held != 1 {
		t.Fatalf("%d of the event views are current, want #7's alone: %+v", held, want)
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
			t.Errorf("the window reads the checks of #%d as %+v, the current event views hold %+v", number, read, view)
		}
	}
}

func TestWindowSnapshotIgnoresIrrelevantCheckPayloads(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name        string
		olderBuilds bool
		repo        string
		number      int
		head        string
		state       string
	}{
		{"the older builds' view", true, "acme/widgets", 7, "h1", ""},
		{"closed head", false, "acme/widgets", 19, "h19", "closed"},
		{"closed pull request at an open head's commit", false, "acme/widgets", 19, "h1", "closed"},
		{"old head", false, "acme/widgets", 7, "h0", ""},
		{"other repository", false, "acme/gadgets", 7, "h1", "open"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			seedWindowRepository(t, ctx, pool)
			seedApprovedSeven(t, ctx, pool, "h1")
			seedOlderBuildsView(t, ctx, pool)
			recordWindowView(t, ctx, pool, 7, "h1", windowRecord(1, windowRecordRun{"build", 1, "success"}))
			seedApprovedThreeAndEleven(t, ctx, pool)
			recordWindowView(t, ctx, pool, 11, "h11", windowRecord(1, windowRecordRun{"build", 11, "success"}))
			if err := advanceWindowFixtureEvidence(ctx, pool, "h11"); err != nil {
				t.Fatal(err)
			}
			if row.state != "" {
				if err := UpsertPullRequestHead(ctx, pool, nil, PullRequestHead{
					Repo: row.repo, Number: row.number, HeadSHA: row.head, HeadRef: "irrelevant", BaseRef: "main", State: row.state,
				}); err != nil {
					t.Fatal(err)
				}
			}
			if row.olderBuilds {
				tag, err := pool.Exec(ctx, `update pull_request_window_checks
					set settlement = jsonb_set(settlement, '{check_runs}', '"not-check-runs"')
					where repo = $1 and number = $2 and head_sha = $3`, row.repo, row.number, row.head)
				if err != nil || tag.RowsAffected() != 1 {
					t.Fatalf("corrupt the older builds' settlement: %v, %v", tag, err)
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
		var databaseError *pgconn.PgError
		if !errors.As(err, &databaseError) || databaseError.Code != "22P02" ||
			!strings.Contains(databaseError.Message, "not-a-generation") {
			t.Fatalf("snapshot with malformed current evidence returned %v, want PostgreSQL 22P02 for not-a-generation", err)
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
	w.status(w.sha, 102, "success", w.at.Add(time.Minute))
	w.project(w.view())
	w.requireDecision("status stored after the gap", true, false)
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
	cieventstest.ActivateLongAgo(t, pool)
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
	body := windowStatusBody(w.sha, state, 2000+seq, created)
	e := contracts.GithubCIRepairEnvelope(contracts.RepairInput{Kind: contracts.GithubStatusKind,
		Repo: "acme/widgets", ObjectName: windowStatusName, Need: "5", HeadSHA: w.sha,
		Reason: contracts.RepairOverdue, Boundary: boundary, BoundaryEpoch: w.epoch, ReadAt: readAt,
		Status: 200, Phase: contracts.RepairPhaseObject, Body: contracts.StatusListAnswerBody([]map[string]any{body})})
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
