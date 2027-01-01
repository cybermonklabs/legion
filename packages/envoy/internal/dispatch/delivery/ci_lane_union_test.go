package delivery

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/cievents/cieventstest"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/lanerepair"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func unionExec(t *testing.T, ctx context.Context, pool *store.Pool, query string, args ...any) {
	t.Helper()
	if _, err := pool.Exec(ctx, query, args...); err != nil {
		t.Fatalf("%v\n%s", err, query)
	}
}

// unionWatch runs the copy lane's watch of this release over reading (watchCIPosition).
func unionWatch(w *eventWindowTest, reading ciStreamReading) {
	w.t.Helper()
	if _, _, err := watchCIPosition(w.ctx, w.pool, bus.DispatchCICopiesPosition, func(context.Context, ciPosition) (ciStreamReading, error) {
		return reading, nil
	}, reading.now); err != nil {
		w.t.Fatalf("watch the copy lane at %s: %v", reading.now, err)
	}
}

// unionOperatorRow stores a row ci-purge writes for first..last of epoch: measured, an operator purge,
// closed at to and, as a watch counts it, counted then. It stores no reason, as a row of #13897 does.
func unionOperatorRow(t *testing.T, ctx context.Context, pool *store.Pool, epoch, first, last int64, from, to time.Time) {
	t.Helper()
	unionExec(t, ctx, pool, `insert into ci_event_gaps (stream_epoch, first_seq, last_seq, gap_from, gap_to, closed_at, counted_at,
			operator_purge, unmeasured)
		values ($1, $2, $3, $4, $5, $5, $5, true, false)`, epoch, first, last, from, to)
}

// unionCover stores the work range first..last of epoch in phase, with a sound lower bound two hours
// before the rig's time, observed an hour before it and its receipt coverage proved half an hour
// before it, and fails unless the range then reads as covered (ci_loss_range_covered).
func unionCover(w *eventWindowTest, epoch, first, last int64, phase string) {
	w.t.Helper()
	w.exec(`insert into ci_loss_recovery (stream_epoch, first_seq, last_seq, retained_through, earliest_at, observed_at, phase,
			receipt_covered_at, receipt_covered_epoch)
		values ($1, $2, $3, $3, $4, $5, $6, $7, 2)`, epoch, first, last, w.at.Add(-2*time.Hour), w.at.Add(-time.Hour), phase,
		w.at.Add(-30*time.Minute))
	var covered bool
	if err := w.pool.QueryRow(w.ctx, `select coalesce((select ci_loss_range_covered(l) from ci_loss_recovery l
		where l.stream_epoch = $1 and l.first_seq = $2 and l.last_seq = $3), false)`, epoch, first, last).Scan(&covered); err != nil || !covered {
		w.t.Fatalf("control: the work range %d..%d of epoch %d does not read as covered (%v)", first, last, epoch, err)
	}
}

// unionHold is the lane hold, ci_lane_gap_to(): nil when no gap row holds the lane.
func unionHold(w *eventWindowTest) *time.Time {
	w.t.Helper()
	var end *time.Time
	if err := w.pool.QueryRow(w.ctx, `select ci_lane_gap_to()`).Scan(&end); err != nil {
		w.t.Fatal(err)
	}
	return end
}

// unionStamp is the lane gap end the window evidence stamp of #7 holds.
func unionStamp(w *eventWindowTest) *time.Time {
	w.t.Helper()
	var end *time.Time
	if err := w.pool.QueryRow(w.ctx, `select e.gap_to from ci_window_evidence_stamp($1, $2) e`, "acme/widgets", w.sha).Scan(&end); err != nil {
		w.t.Fatal(err)
	}
	return end
}

// unionCurrent says whether view, a view of #7, is current (ci_window_evidence_current).
func unionCurrent(w *eventWindowTest, view cievents.WindowChecks) bool {
	w.t.Helper()
	encoded, err := json.Marshal(view)
	if err != nil {
		w.t.Fatal(err)
	}
	var current bool
	if err := w.pool.QueryRow(w.ctx, `select ci_window_evidence_current($1, $2, $3::jsonb)`, "acme/widgets", w.sha, encoded).Scan(&current); err != nil {
		w.t.Fatal(err)
	}
	return current
}

// unionMarked says whether the status of windowStatusName at the head sha of acme/widgets reads
// status_before_lane_gap.
func unionMarked(w *eventWindowTest, sha string) bool {
	w.t.Helper()
	head, err := (cievents.StoreReader{Queryer: w.pool}).Read(w.ctx, "acme/widgets", sha)
	if err != nil {
		w.t.Fatal(err)
	}
	for _, gap := range head.Touching(windowStatusName) {
		if gap.Reason == cievents.GapStatusBeforeLaneGap {
			return true
		}
	}
	return false
}

func unionTime(at *time.Time) string {
	if at == nil {
		return "none"
	}
	return at.UTC().Format(time.RFC3339Nano)
}

func unionGapRow(epoch, first, last int64, reason string, unmeasured bool, to time.Time) string {
	return fmt.Sprintf("epoch %d %d..%d %q unmeasured %t to %s", epoch, first, last, reason, unmeasured, unionTime(&to))
}

// unionGapRows describes every gap row in insertion order (unionGapRow; "" for no reason).
func unionGapRows(w *eventWindowTest) []string {
	w.t.Helper()
	rows, err := w.pool.Query(w.ctx, `select stream_epoch, first_seq, last_seq, coalesce(reason, ''), unmeasured, gap_to
		from ci_event_gaps order by id`)
	if err != nil {
		w.t.Fatal(err)
	}
	defer rows.Close()
	var described []string
	for rows.Next() {
		var epoch, first, last int64
		var reason string
		var unmeasured bool
		var to time.Time
		if err := rows.Scan(&epoch, &first, &last, &reason, &unmeasured, &to); err != nil {
			w.t.Fatal(err)
		}
		described = append(described, unionGapRow(epoch, first, last, reason, unmeasured, to))
	}
	if err := rows.Err(); err != nil {
		w.t.Fatal(err)
	}
	return described
}

// unionOpenHeadWithIssue opens #42 of octo-org/octo-repo, attributed to an issue, whose check states a
// mark of the open heads owes a settle, and returns the issue.
func unionOpenHeadWithIssue(t *testing.T, ctx context.Context, pool *store.Pool) string {
	t.Helper()
	issue := seedHeadIssue(t, ctx, pool, 42)
	at := time.Now()
	if err := UpsertPullRequestHead(ctx, pool, nil, PullRequestHead{
		Repo: "octo-org/octo-repo", Number: 42, HeadSHA: strings.Repeat("a2", 20), HeadRef: "legion/" + issue, BaseRef: "main", State: "open",
		IssueKey: &issue, AttributionSource: string(sourceBranch), AttributionComplete: true, Title: "the work",
		URL: "https://github.com/octo-org/octo-repo/pull/42", EventAt: &at, CheckedAt: &at,
	}); err != nil {
		t.Fatal(err)
	}
	return issue
}

func unionOwed(t *testing.T, ctx context.Context, pool *store.Pool, issue string) int {
	t.Helper()
	var owed int
	if err := pool.QueryRow(ctx, `select count(*) from check_states_owed where issue_key = $1`, issue).Scan(&owed); err != nil {
		t.Fatal(err)
	}
	return owed
}

// unionRepairPublisher connects the repair to the test's own NATS account.
func unionRepairPublisher(t *testing.T) *lanerepair.Publisher {
	t.Helper()
	client, err := bus.Connect([]string{testnats.URL(t)})
	if err != nil {
		t.Fatalf("connect the repair's bus client: %v", err)
	}
	t.Cleanup(func() { bustest.Close(t, client) })
	return &lanerepair.Publisher{Bus: client}
}

func unionCopyEpoch(t *testing.T, publisher *lanerepair.Publisher) int64 {
	t.Helper()
	js, err := publisher.Bus.Connection().JetStream()
	if err != nil {
		t.Fatal(err)
	}
	if err := envoybustest.ProvisionCIEvidence(js, 1); err != nil {
		t.Fatal(err)
	}
	stream, err := publisher.Bus.CIStreamInfo(t.Context(), cievidence.CopiesStream)
	if err != nil {
		t.Fatal(err)
	}
	return stream.Epoch
}

func unionCountRequests(t *testing.T, publisher *lanerepair.Publisher) *githubtest.Counter {
	t.Helper()
	wire := githubtest.NewCounter(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.URL.Path != "/repos/acme/wire-counter-control/installation" {
			t.Errorf("unexpected GitHub request: %s %s", r.Method, r.URL.Path)
		}
		http.NotFound(w, r)
	}})
	_, key := githubtest.Key(t)
	client, err := githubapp.New(&auth.AppConfig{ClientID: "Iv1.union-rearm", PEM: key}, wire.URL(),
		githubapp.WithHTTPClient(wire.HTTPClient(githubrate.CallerOf)))
	if err != nil {
		t.Fatal(err)
	}
	publisher.GitHub = client
	publisher.Readers = cievents.Readers()
	_, _ = client.RepositoryToken(t.Context(), "acme", "wire-counter-control")
	if requests := wire.Requests(); len(requests) != 1 {
		t.Fatalf("control: credential lookup sent %d HTTP requests, want one", len(requests))
	}
	return wire
}

// unionLane is the copy lane of design r8 4.9 on the event window rig (newEventWindowTest): the open
// head #7 holds a status S known one minute before the rig's time; the copy lane is bound at copy 5;
// before is the view of #7 read then; and a replacement durable that delivers from the stream's
// first copy, read at copy 30, wrote the guarded replacement 6..30, whose span ends at g.
type unionLane struct {
	*eventWindowTest
	g      time.Time
	before cievents.WindowChecks
}

func newUnionLane(t *testing.T, copyEpoch int64) *unionLane {
	t.Helper()
	u := &unionLane{eventWindowTest: newEventWindowTest(t)}
	u.g = u.at.Add(10 * time.Minute)
	u.epoch = copyEpoch
	status := windowStatusBody(u.sha, "success", 1100, u.at.Add(-time.Minute))
	payload, err := json.Marshal(status)
	if err != nil {
		t.Fatal(err)
	}
	event := contracts.GithubCIEnvelope(contracts.GithubEnvelopeInput{Event: contracts.GithubStatusKind,
		Delivery: "union-lane-first-status", Body: status}, payload)
	event.Topic = contracts.GithubCICopySubject("acme", "widgets", contracts.GithubStatusKind, "success")
	u.apply(event, 100, u.at.Add(160*time.Second))
	unionWatch(u.eventWindowTest, ciStreamReading{epoch: copyEpoch, consumerCreated: 7, metadataOnly: true, quiet: true, firstSeq: 1,
		lastSeq: 5, ackFloor: 5, now: u.at})
	u.before = u.view()
	if !unionCurrent(u.eventWindowTest, u.before) {
		t.Fatal("control: the view of #7 read before any gap row is not current")
	}
	unionWatch(u.eventWindowTest, ciStreamReading{epoch: copyEpoch, consumerCreated: 8, startsAtFirst: true, metadataOnly: true, firstSeq: 1,
		lastSeq: 30, ackFloor: 5, now: u.at.Add(5 * time.Minute), ruleNow: u.g})
	want := []string{unionGapRow(copyEpoch, 6, 30, cievents.CIGapConsumerRecreated, true, u.g)}
	if got := unionGapRows(u.eventWindowTest); !slices.Equal(got, want) {
		t.Fatalf("control: the lane's gap rows are %q, want only the guarded replacement %q", got, want)
	}
	if end := unionHold(u.eventWindowTest); unionTime(end) != unionTime(&u.g) {
		t.Fatalf("control: with no covered work the lane holds at %s, want G %s", unionTime(end), unionTime(&u.g))
	}
	return u
}

// check reads the four outcomes of design r8 4.9: the lane hold, whether S reads
// status_before_lane_gap, the window evidence stamp of #7, and whether the view read before the
// replacement is current. A held lane holds at G, marks S, stamps G and makes that view stale; a
// released lane does none of these.
func (u *unionLane) check(held bool) {
	u.t.Helper()
	want := "none"
	if held {
		want = unionTime(&u.g)
	}
	if end := unionHold(u.eventWindowTest); unionTime(end) != want {
		u.t.Errorf("the lane hold is %s, want %s", unionTime(end), want)
	}
	if marked := unionMarked(u.eventWindowTest, u.sha); marked != held {
		u.t.Errorf("S, known before G, reads %s: %t, want %t", cievents.GapStatusBeforeLaneGap, marked, held)
	}
	if stamp := unionStamp(u.eventWindowTest); unionTime(stamp) != want {
		u.t.Errorf("the window evidence stamp of #7 holds the lane gap end %s, want %s", unionTime(stamp), want)
	}
	if current := unionCurrent(u.eventWindowTest, u.before); current == held {
		u.t.Errorf("the view of #7 read before the replacement is current: %t, want %t", current, !held)
	}
}

// Design r8 4.9 U-1 to U-3, union release end to end: epoch 1 holds a guarded replacement 6..30
// (gap_to G) and the open head #7 a status S known before G (newUnionLane). Each case checks the lane
// hold (ci_lane_gap_to), whether S reads status_before_lane_gap, the window evidence stamp of #7 and
// whether the view read before the replacement is still current (ci_window_evidence_current).
//   - U-1 coverage: the covered work rows 6..8 and 9..30 of epoch 1 release the replacement: no hold,
//     S not marked, no cutoff in the stamp, that view current.
//   - U-2 hole: 6..8 and 10..30 leave copy 9 uncovered: hold G, S marked, the stamp holds G, that
//     view no longer current.
//   - U-3 other epoch: epoch 2 covers 6..30 and epoch 1 only 6..8: as U-2.
//
// Mutant R32: the replacement released only when one covered work row holds its whole span (U-1
// holds at G; fails; U-2 and U-3 unchanged).
func TestTheUnionOfCoveredWorkRangesReleasesAGuardedReplacement(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		covers [][3]int64 // epoch, first, last
		held   bool
	}{
		{"U-1 coverage: 6..8 and 9..30", [][3]int64{{1, 6, 8}, {1, 9, 30}}, false},
		{"U-2 hole: 6..8 and 10..30", [][3]int64{{1, 6, 8}, {1, 10, 30}}, true},
		{"U-3 other epoch: epoch 2 covers 6..30, epoch 1 only 6..8", [][3]int64{{2, 6, 30}, {1, 6, 8}}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			u := newUnionLane(t, 1)
			for _, cover := range tc.covers {
				unionCover(u.eventWindowTest, cover[0], cover[1], cover[2], "ready")
			}
			u.check(tc.held)
		})
	}
}

// Design r8 4.9 U-4, a coverage reversal: from U-1's coverage, an operator row 9..30 whose gap_from F
// is later than the bound and the coverage time the covered work row 9..30 was judged under leads the
// repair pass (cievents.RepairStep, its re-arm rearmLossBounds) to move that row back to waiting from F,
// its coverage cleared, and to mark the open heads owed, once the copy stream can be read.
// The replacement holds again: hold G, S marked again, the stamp holds G, the view read before the
// replacement no longer current, and the issue of the open head #42 is owed a settle. The operator
// row alone releases nothing (precondition: no hold), as the coverage still holds its copies.
// Mutant R32 fails the precondition (U-1's coverage holds at G).
func TestACoverageReversalHoldsTheGuardedReplacementAgain(t *testing.T) {
	t.Parallel()
	t.Run("copy stream missing", func(t *testing.T) { checkUnionRearm(t, false) })
	t.Run("copy stream present", func(t *testing.T) { checkUnionRearm(t, true) })
}

func checkUnionRearm(t *testing.T, withCopies bool) {
	t.Helper()
	publisher := unionRepairPublisher(t)
	copyEpoch := int64(1)
	if withCopies {
		copyEpoch = unionCopyEpoch(t, publisher)
	}
	u := newUnionLane(t, copyEpoch)
	unionCover(u.eventWindowTest, copyEpoch, 6, 8, "ready")
	unionCover(u.eventWindowTest, copyEpoch, 9, 30, "ready")
	issue := unionOpenHeadWithIssue(t, u.ctx, u.pool)
	f := u.at.Add(time.Minute)
	unionOperatorRow(t, u.ctx, u.pool, copyEpoch, 9, 30, f, u.at.Add(2*time.Minute))
	u.exec(`delete from check_states_owed`)
	if end := unionHold(u.eventWindowTest); end != nil {
		t.Fatalf("precondition: U-1's coverage beside the operator row 9..30 holds the lane at %s, want no hold", unionTime(end))
	}
	var wire *githubtest.Counter
	if !withCopies {
		wire = unionCountRequests(t, publisher)
		u.exec(`insert into ci_receipt_debts
			(repo, repository_id, head_sha, kind, object_id, context, attempt, delivery_guid,
			 stream_epoch, raw_seq, received_at, raw_stream)
			values ($1, $2, $3, 'check_run', 99, '', 0, 'union-missing-copy', $4, 10, $5, $6)`,
			repairRepo, repairRepoID, strings.Repeat("a2", 20), copyEpoch, u.at, cievidence.CopiesStream)
	}
	logs := &lockedBuffer{}
	cievents.NewRepairStep(u.pool, publisher, slog.New(slog.NewJSONHandler(logs, nil))).Run(u.ctx, time.Now().Add(30*time.Second))
	var phase string
	var earliest time.Time
	var coveredAt *time.Time
	if err := u.pool.QueryRow(u.ctx, `select phase, earliest_at, receipt_covered_at from ci_loss_recovery
		where stream_epoch = $1 and first_seq = 9 and last_seq = 30`, copyEpoch).Scan(&phase, &earliest, &coveredAt); err != nil {
		t.Fatal(err)
	}
	if !withCopies {
		if !strings.Contains(logs.String(), "ENVOY_CI_COPIES is missing") {
			t.Errorf("repair did not report the missing copy stream:\n%s", logs.String())
		}
		if phase != "ready" || !earliest.Equal(u.at.Add(-2*time.Hour)) || coveredAt == nil || !coveredAt.Equal(u.at.Add(-30*time.Minute)) {
			t.Errorf("with the copy stream missing, the work row is %s from %s, covered at %s; want its previous bound and coverage",
				phase, earliest, unionTime(coveredAt))
		}
		u.check(false)
		if owed := unionOwed(t, u.ctx, u.pool, issue); owed != 0 {
			t.Errorf("with the copy stream missing, %d settles are owed for %s, want none", owed, issue)
		}
		if got := len(wire.Requests()) - 1; got != 0 {
			t.Errorf("with the copy stream missing, repair sent %d GitHub requests, want none", got)
		}
		return
	}
	if phase != "waiting" || !earliest.Equal(f) || coveredAt != nil {
		t.Errorf("after the repair pass the work row 9..30 is %s from %s, covered at %s; want waiting from F %s, coverage cleared; the pass logged:\n%s",
			phase, earliest, unionTime(coveredAt), f, logs.String())
	}
	u.check(true)
	if owed := unionOwed(t, u.ctx, u.pool, issue); owed == 0 {
		t.Errorf("the re-arm of a covered row marked no settle owed for %s, the issue of the open head #42", issue)
	}
}

// newUnionOldEpoch is the event window rig with a second open head, #8 of acme/widgets at its own
// head, which it returns; each of #7 and #8 holds a status of windowStatusName known one minute before
// the rig's time, stored at epoch 1.
func newUnionOldEpoch(t *testing.T) (*eventWindowTest, string) {
	t.Helper()
	w := newEventWindowTest(t)
	other := repairSHA(812)
	if err := UpsertPullRequestHead(w.ctx, w.pool, nil, PullRequestHead{Repo: "acme/widgets", Number: 8, HeadSHA: other, HeadRef: "feature-8",
		BaseRef: "main", State: "open"}); err != nil {
		t.Fatal(err)
	}
	w.status(w.sha, 100, "success", w.at.Add(-time.Minute))
	w.status(other, 101, "success", w.at.Add(-time.Minute))
	return w, other
}

// unionEpochTwo is a reading of the copy lane on epoch 2 at now: copies 1..3, every one acknowledged.
func unionEpochTwo(now time.Time) ciStreamReading {
	return ciStreamReading{epoch: 2, consumerCreated: 9, metadataOnly: true, quiet: true, firstSeq: 1, lastSeq: 3, ackFloor: 3, now: now}
}

// unionOldEpochHold checks U-5 (i) once a row of epoch 1 holds the lane at h with the copy position on
// epoch 2: the hold, both heads' statuses marked, the stamp, and a view of #7 rebuilt while its newest
// fact is of epoch 1 not current. Then a status of #7 created after h and stored at epoch 2, which a
// full ci-backfill of #7 stores, clears #7's mark only: #8 stays marked and the hold stays h. A view
// of #7 rebuilt then is current, and with one uncovered receipt debt of #7 a rebuilt view is not.
func unionOldEpochHold(w *eventWindowTest, other string, h time.Time) {
	t := w.t
	t.Helper()
	if position, err := readCIPosition(w.ctx, w.pool, bus.DispatchCICopiesPosition, false); err != nil || position.epoch != 2 {
		t.Fatalf("control: the copy position is %+v (%v), want it on epoch 2", position, err)
	}
	if end := unionHold(w); unionTime(end) != unionTime(&h) {
		t.Errorf("the lane hold is %s, want H %s", unionTime(end), unionTime(&h))
	}
	if !unionMarked(w, w.sha) {
		t.Errorf("the status of #7, known before H, does not read %s", cievents.GapStatusBeforeLaneGap)
	}
	if !unionMarked(w, other) {
		t.Errorf("the status of #8, known before H, does not read %s", cievents.GapStatusBeforeLaneGap)
	}
	if stamp := unionStamp(w); unionTime(stamp) != unionTime(&h) {
		t.Errorf("the window evidence stamp of #7 holds the lane gap end %s, want H %s", unionTime(stamp), unionTime(&h))
	}
	if unionCurrent(w, w.view()) {
		t.Error("a view of #7 rebuilt while its newest fact is of epoch 1 and the copy position on epoch 2 is current, want not current")
	}
	w.epoch = 2
	w.status(w.sha, 102, "success", h.Add(time.Minute))
	if unionMarked(w, w.sha) {
		t.Errorf("after its status stored after H the status of #7 still reads %s", cievents.GapStatusBeforeLaneGap)
	}
	if !unionMarked(w, other) {
		t.Errorf("a status stored after H for #7 cleared the mark of #8; the cutoff H stays for the other heads")
	}
	if end := unionHold(w); unionTime(end) != unionTime(&h) {
		t.Errorf("after #7's status stored after H the lane hold is %s, want H %s still", unionTime(end), unionTime(&h))
	}
	if !unionCurrent(w, w.view()) {
		t.Error("the view of #7 rebuilt with its status stored after H, the copy position on its epoch and no uncovered receipt debt is not current")
	}
	w.receipt(w.sha, 103)
	if unionCurrent(w, w.view()) {
		t.Error("uncovered-debt control: the view of #7 rebuilt with an uncovered receipt debt of #7 is current, want not current")
	}
}

// Design r8 4.9 U-5 (PR-α parts), an uncovered old-epoch range and an opaque cutoff.
//   - (i) An uncovered operator row 11..14 of epoch 1 while the copy position is on epoch 2, with no
//     tighter evidence (gap_to H), and separately a stream_recreated row of epoch 1 (gap_to H): the
//     lane holds at H, and the statuses of #7 and #8, both known before H, read
//     status_before_lane_gap, until a status of #7 stored after H clears #7's mark only; the view of
//     #7 is rebuilt current only once its facts are of the copy position's epoch and no uncovered
//     receipt debt of #7 remains (unionOldEpochHold).
//   - (ii) Surviving coverage: a covered work row 11..14 of epoch 1 that finished before the epoch
//     changed: no hold, the status of #7 not marked.
//   - (iii) Tighter evidence: a legacy row 11..14 of epoch 1 with gap_to H0 < H. It holds at H0,
//     and the new operator row for the same copies adds no later hold.
//
// ci-backfill lives in cmd/dispatch (package main), which this package cannot call: a status of #7
// created after H and stored at the current epoch stands in for what a full backfill of #7 stores.
// Mutants: opaque rows released (opaque-released: the stream_recreated row holds nothing; fails); a
// known row holds at its gap_to whatever tighter rows name its copies (hold-without-tighter: (iii)
// holds at H; fails).
func TestAnUncoveredOldEpochRangeHoldsTheLaneUntilItsHeadIsReadAgain(t *testing.T) {
	t.Parallel()
	t.Run("(i) an operator row of the old epoch", func(t *testing.T) {
		t.Parallel()
		w, other := newUnionOldEpoch(t)
		h := w.at.Add(2 * time.Minute)
		unionWatch(w, unionEpochTwo(w.at))
		unionOperatorRow(t, w.ctx, w.pool, 1, 11, 14, w.at, h)
		if got, want := unionGapRows(w), []string{unionGapRow(1, 11, 14, "", false, h)}; !slices.Equal(got, want) {
			t.Fatalf("control: the lane's gap rows are %q, want only the operator row %q", got, want)
		}
		unionOldEpochHold(w, other, h)
	})
	t.Run("(i) a stream_recreated row", func(t *testing.T) {
		t.Parallel()
		w, other := newUnionOldEpoch(t)
		h := w.at.Add(2 * time.Minute)
		unionWatch(w, ciStreamReading{epoch: 1, consumerCreated: 7, metadataOnly: true, quiet: true, firstSeq: 1, lastSeq: 5,
			ackFloor: 5, now: w.at})
		unionWatch(w, unionEpochTwo(h))
		if got, want := unionGapRows(w), []string{unionGapRow(1, 6, 6, cievents.CIGapStreamRecreated, true, h)}; !slices.Equal(got, want) {
			t.Fatalf("control: the lane's gap rows are %q, want only the stream_recreated row %q", got, want)
		}
		unionOldEpochHold(w, other, h)
	})
	t.Run("(ii) surviving coverage", func(t *testing.T) {
		t.Parallel()
		w, _ := newUnionOldEpoch(t)
		h := w.at.Add(2 * time.Minute)
		unionWatch(w, unionEpochTwo(w.at))
		unionOperatorRow(t, w.ctx, w.pool, 1, 11, 14, w.at, h)
		unionCover(w, 1, 11, 14, "finished")
		if end := unionHold(w); end != nil {
			t.Errorf("the operator row 11..14 under a finished covered work row of its extent holds the lane at %s, want no hold", unionTime(end))
		}
		if unionMarked(w, w.sha) {
			t.Errorf("with no hold the status of #7 reads %s", cievents.GapStatusBeforeLaneGap)
		}
	})
	t.Run("(iii) tighter evidence", func(t *testing.T) {
		t.Parallel()
		w, _ := newUnionOldEpoch(t)
		h, h0 := w.at.Add(2*time.Minute), w.at.Add(time.Minute)
		unionWatch(w, unionEpochTwo(w.at))
		w.exec(`insert into ci_event_gaps (stream_epoch, first_seq, last_seq, gap_from, gap_to, closed_at, counted_at,
				operator_purge, unmeasured, reason)
			values (1, 11, 14, $1, $2, $2, $2, true, false, $3)`, w.at, h, cievents.CIGapOperatorPurge)
		w.exec(`insert into ci_event_gaps (stream_epoch, first_seq, last_seq, gap_from, gap_to, closed_at, unmeasured)
			values (1, 11, 14, $1, $2, $2, false)`, w.at, h0)
		if end := unionHold(w); unionTime(end) != unionTime(&h0) {
			t.Errorf("the lane hold is %s, want the tighter H0 %s, not the operator row's H %s", unionTime(end), unionTime(&h0), unionTime(&h))
		}
	})
}

func TestAnUncoveredRetryOfALegacyPurgeStillMarksTheStatus(t *testing.T) {
	t.Parallel()
	w, _ := newUnionOldEpoch(t)
	earlier, statusAt, later := w.at.Add(time.Minute), w.at.Add(2*time.Minute), w.at.Add(3*time.Minute)
	unionWatch(w, unionEpochTwo(w.at))
	unionOperatorRow(t, w.ctx, w.pool, 1, 6, 8, w.at, earlier)
	unionOperatorRow(t, w.ctx, w.pool, 1, 6, 8, w.at, later)
	w.epoch = 2
	w.status(w.sha, 102, "success", statusAt)
	if !unionMarked(w, w.sha) {
		t.Errorf("a status between the two legacy purge cutoffs lacks %s", cievents.GapStatusBeforeLaneGap)
	}
	unionCover(w, 1, 6, 8, "finished")
	if unionMarked(w, w.sha) {
		t.Errorf("receipt coverage of every copy left the status marked %s", cievents.GapStatusBeforeLaneGap)
	}
}

// unionRearmGate holds the repair's re-arm before its commit: on the connection that sent
// MarkOpenHeadsOwed's statement (check_states_owe), it holds the next commit until release, names
// that connection's PID, and hands over the commit's answer once it returns.
type unionRearmGate struct {
	mu      sync.Mutex
	owed    bool
	taken   bool
	held    *pgx.Conn
	pid     uint32
	paused  chan struct{}
	release chan struct{}
	commit  chan error
}

func newUnionRearmGate() *unionRearmGate {
	return &unionRearmGate{paused: make(chan struct{}), release: make(chan struct{}), commit: make(chan error, 1)}
}

func (g *unionRearmGate) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	g.mu.Lock()
	hold := false
	switch {
	case strings.Contains(data.SQL, "check_states_owe("):
		g.owed = true
	case g.owed && !g.taken && strings.EqualFold(strings.TrimSpace(data.SQL), "commit"):
		g.taken, g.held, g.pid, hold = true, conn, conn.PgConn().PID(), true
	}
	g.mu.Unlock()
	if hold {
		close(g.paused)
		select {
		case <-g.release:
		case <-ctx.Done():
		}
	}
	return ctx
}

func (g *unionRearmGate) TraceQueryEnd(_ context.Context, conn *pgx.Conn, data pgx.TraceQueryEndData) {
	g.mu.Lock()
	ended := g.held != nil && conn == g.held
	if ended {
		g.held = nil
	}
	g.mu.Unlock()
	if ended {
		g.commit <- data.Err
	}
}

// Design r8 4.11 O-2 (N4), in the form the schema gives it, two connections with their PIDs named.
// The repair's re-arm R (rearmLossBounds) flips the covered work row 10..14 of epoch 101 back to
// waiting, from the later gap_from of an operator row of that extent, marks the open heads owed and
// holds before its commit. The watch W then holds the lane lock (TakeCILane) and captures the metadata
// prefix 10..14: its work-row insert (on conflict do nothing) meets R's uncommitted update of the same
// key and waits for R. W's backend waits on a lock, R's PID is in pg_blocking_pids(W), and W's
// waiting statement is that insert. Control: pg_locks for R's PID shows no advisory lock and nothing
// stronger than a read on ci_event_positions or ci_event_gaps (and, so the read can see R's locks at
// all, its RowExclusiveLock on ci_loss_recovery), so R waits on nothing W holds and no cycle can form.
// Released, R and W both commit (no 40P01), the work row keeps R's bound, and the issue of the open
// head #42 is owed by both.
// The design names W's wait at its own MarkOpenHeadsOwed, on check_states_owed. That table has no
// unique key and check_states_owe is a plain insert (migration 20261206090012), so no such wait exists;
// this test names the wait that does.
// Mutant: the re-arm takes the lane lock first (rearm-takes-lane-lock: W waits at its TakeCILane, not
// at the insert, holding no advisory lock, and R holds one; fails).
func TestAWatchWaitsOnACoveredRangesReArmAndNoCycleForms(t *testing.T) {
	t.Parallel()
	publisher := unionRepairPublisher(t)
	copyEpoch := unionCopyEpoch(t, publisher)
	pool, ctx := deliveryTestPool(t)
	cieventstest.ActivateLongAgo(t, pool)
	issue := unionOpenHeadWithIssue(t, ctx, pool)
	now := time.Now().UTC().Truncate(time.Second)
	bind := ciStreamReading{epoch: copyEpoch, consumerCreated: 101, metadataOnly: true, quiet: true, firstSeq: 1, lastSeq: 9, ackFloor: 9,
		now: now.Add(-3 * time.Hour)}
	if _, _, err := watchCIPosition(ctx, pool, bus.DispatchCICopiesPosition, func(context.Context, ciPosition) (ciStreamReading, error) {
		return bind, nil
	}, bind.now); err != nil {
		t.Fatalf("bind the copy lane: %v", err)
	}
	bound := now.Add(-10 * time.Minute)
	unionExec(t, ctx, pool, `insert into ci_loss_recovery (stream_epoch, first_seq, last_seq, retained_through, earliest_at, observed_at, phase,
			receipt_covered_at, receipt_covered_epoch)
		values ($1, 10, 14, 14, $2, $3, 'ready', $4, 2)`, copyEpoch, now.Add(-2*time.Hour), now.Add(-time.Hour), now.Add(-30*time.Minute))
	var covered bool
	if err := pool.QueryRow(ctx, `select ci_loss_range_covered(l) from ci_loss_recovery l
		where l.stream_epoch = $1 and l.first_seq = 10 and l.last_seq = 14`, copyEpoch).Scan(&covered); err != nil || !covered {
		t.Fatalf("control: the work row 10..14 does not read as covered (%v)", err)
	}
	unionOperatorRow(t, ctx, pool, copyEpoch, 10, 14, bound, now.Add(-5*time.Minute))
	unionExec(t, ctx, pool, `delete from check_states_owed`)

	logs := &lockedBuffer{}
	gate := newUnionRearmGate()
	repairPool, _ := windowChecksConnection(t, pool, gate)
	watchPool, watchPID := windowChecksConnection(t, pool, nil)
	var running sync.WaitGroup
	t.Cleanup(running.Wait)
	release := sync.OnceFunc(func() { close(gate.release) })
	t.Cleanup(release)

	step := cievents.NewRepairStep(repairPool, publisher, slog.New(slog.NewJSONHandler(logs, nil)))
	repairDone := make(chan struct{})
	running.Add(1)
	go func() {
		defer running.Done()
		defer close(repairDone)
		step.Run(ctx, time.Now().Add(45*time.Second))
	}()
	select {
	case <-gate.paused:
	case <-repairDone:
		t.Fatalf("the repair pass ended without holding a commit after MarkOpenHeadsOwed; it logged:\n%s", logs.String())
	case <-testwait.Context(t).Done():
		t.Fatal("the repair pass did not reach its re-arm's commit")
	}
	repairPID := int32(gate.pid)

	watchDone := make(chan struct{})
	var watchErr error
	later := ciStreamReading{epoch: copyEpoch, consumerCreated: 101, metadataOnly: true, firstSeq: 15, lastSeq: 20, ackFloor: 9, now: now}
	running.Add(1)
	go func() {
		defer running.Done()
		defer close(watchDone)
		_, _, watchErr = watchCIPosition(ctx, watchPool, bus.DispatchCICopiesPosition, func(context.Context, ciPosition) (ciStreamReading, error) {
			return later, nil
		}, now)
	}()
	type backendWait struct {
		ended   bool
		event   string
		query   string
		blocked bool
	}
	waited := testwait.Until(t, "the watch to wait on the re-arm's PID", func() (backendWait, bool) {
		select {
		case <-watchDone:
			return backendWait{ended: true}, true
		default:
		}
		var reading backendWait
		if err := pool.QueryRow(ctx, `select coalesce(wait_event_type, ''), coalesce(query, ''), $2::int = any(pg_blocking_pids(pid))
			from pg_stat_activity where pid = $1`, int32(watchPID), repairPID).Scan(&reading.event, &reading.query, &reading.blocked); err != nil {
			reading.query = err.Error()
			return reading, false
		}
		return reading, reading.event == "Lock" && reading.blocked
	})
	if waited.ended {
		t.Fatalf("the watch (PID %d) answered %v before it waited on the re-arm (PID %d)", watchPID, watchErr, repairPID)
	}
	if !strings.Contains(waited.query, "insert into ci_loss_recovery") {
		t.Errorf("the watch (PID %d) waits on the re-arm (PID %d) in %q, want its work-row insert into ci_loss_recovery", watchPID, repairPID,
			waited.query)
	}
	var watchAdvisory int
	if err := pool.QueryRow(ctx, `select count(*) from pg_locks where pid = $1 and locktype = 'advisory' and granted`,
		int32(watchPID)).Scan(&watchAdvisory); err != nil {
		t.Fatal(err)
	}
	if watchAdvisory == 0 {
		t.Errorf("the waiting watch (PID %d) holds no advisory lock, want the lane lock it took first", watchPID)
	}
	var advisory, positions, gaps, work int
	if err := pool.QueryRow(ctx, `select count(*) filter (where locktype = 'advisory'),
			count(*) filter (where relation = 'ci_event_positions'::regclass and mode <> 'AccessShareLock'),
			count(*) filter (where relation = 'ci_event_gaps'::regclass and mode <> 'AccessShareLock'),
			count(*) filter (where relation = 'ci_loss_recovery'::regclass and mode = 'RowExclusiveLock' and granted)
		from pg_locks where pid = $1`, repairPID).Scan(&advisory, &positions, &gaps, &work); err != nil {
		t.Fatal(err)
	}
	if work == 0 {
		t.Errorf("control: pg_locks shows no RowExclusiveLock of the re-arm (PID %d) on ci_loss_recovery, so it does not read the re-arm's locks", repairPID)
	}
	if advisory != 0 || positions != 0 || gaps != 0 {
		t.Errorf("the paused re-arm (PID %d) holds %d advisory locks, %d write locks on ci_event_positions and %d on ci_event_gaps; want none, so it waits on nothing the watch holds",
			repairPID, advisory, positions, gaps)
	}

	release()
	if err := testwait.Receive(t, "the re-arm's commit", gate.commit); err != nil {
		t.Errorf("the re-arm's commit answered %v, want nil (no 40P01)", err)
	}
	testwait.Receive(t, "the watch's answer", watchDone)
	if watchErr != nil {
		t.Errorf("the watch answered %v once the re-arm committed, want nil (no 40P01)", watchErr)
	}
	testwait.Receive(t, "the end of the repair pass", repairDone)
	var phase string
	var earliest time.Time
	if err := pool.QueryRow(ctx, `select phase, earliest_at from ci_loss_recovery where stream_epoch = $1 and first_seq = 10 and last_seq = 14`, copyEpoch).
		Scan(&phase, &earliest); err != nil {
		t.Fatal(err)
	}
	if phase != "waiting" || !earliest.Equal(bound) {
		t.Errorf("the work row 10..14 is %s from %s, want waiting from the operator row's bound %s", phase, earliest, bound)
	}
	if owed := unionOwed(t, ctx, pool, issue); owed < 2 {
		t.Errorf("%d settles are owed for %s, want one from the re-arm and one from the watch", owed, issue)
	}
}
