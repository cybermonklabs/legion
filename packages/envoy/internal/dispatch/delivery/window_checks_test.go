package delivery

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/cievents/cieventstest"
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
		from pull_request_event_window_checks where repo = 'acme/widgets' and number = 7 and head_sha = 'h1'`).Scan(&failed, &source, &generation); err != nil {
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

// Neither selecting an event view nor falling back to legacy treats the other source as evidence.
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

func TestEventWindowRefusesSuccessAfterSourceNewerAnswer(t *testing.T) {
	w := newEventWindowTest(t)
	w.status(w.sha, 100, "success", w.at.Add(-time.Minute))
	stale := w.view()
	w.project(stale)
	w.requireDecision("initial projection", true, false)

	// The backfill started at 90; the delivery at 100 was late, not newer at GitHub.
	w.answer(90, 101, "failure", w.at)
	if h := w.head(); len(h.Statuses) != 1 || h.Statuses[0].State != "failure" || h.Generation != 90 {
		t.Fatalf("canonical evidence should be the failure at read boundary 90: %+v", h)
	}
	w.requireDecision("after canonical commit, before projection", false, true)
	w.project(stale)
	w.requireDecision("delayed writer after canonical commit", false, true)
	w.project(w.view())
	w.requireDecision("after failure projection", false, false)
	w.project(stale)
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

	// Record the gap the purge command commits before removing pending copies.
	w.exec(`insert into ci_event_gaps (stream_epoch, first_seq, last_seq, gap_from, gap_to, closed_at)
		values ($1, 101, 101, $2, $3, $3)`, w.epoch, w.at.Add(160*time.Second), w.at.Add(161*time.Second))
	if _, gap := w.head().Touched(windowStatusName); !gap {
		t.Fatal("purge fixture did not invalidate the canonical status")
	}
	w.requireDecision("recorded gap before projection", false, true)
	w.project(stale)
	w.requireDecision("delayed writer after gap", false, true)
	w.status(w.sha, 102, "success", w.at.Add(time.Minute))
	w.project(w.view())
	w.requireDecision("status stored after the gap", true, false)
	w.project(stale)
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
	w.project(stale)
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

func (w *eventWindowTest) apply(e contracts.Envelope, seq uint64, published time.Time) {
	w.t.Helper()
	data, err := json.Marshal(e)
	if err != nil {
		w.t.Fatal(err)
	}
	cieventstest.Apply(w.t, w.pool, cievents.Raw{Subject: e.Topic, Data: data, StreamEpoch: w.epoch, StreamSeq: seq, PublishedAt: published})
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
	return windowView(w.head(), "")
}

func (w *eventWindowTest) project(view cievents.WindowChecks) {
	w.t.Helper()
	if _, err := recordWindowObservation(w.ctx, w.pool, "acme/widgets", 7, w.sha, view, nil); err != nil {
		w.t.Fatal(err)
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
