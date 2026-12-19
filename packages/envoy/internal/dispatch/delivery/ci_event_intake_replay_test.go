package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/topology"
)

// The replay of parked no_handler rows (D6, "Projection versions, and replay at every bind"): at
// each bind, and after each fetch that brought a message, never on a timer; one parked batch between
// two fetched batches; RetryLater's backoff; NeedsMessage's replay message.

// parkedAt parks a delivery of ciTestKind at (epoch, seq), its publish time an hour ago plus seq
// seconds, and answers its envelope.
func (r *ciRig) parkedAt(epoch int64, seq uint64) contracts.Envelope {
	r.t.Helper()
	item := ciEnvelope(ciTestKind, fmt.Sprintf("parked-%d", seq), `{}`)
	r.insertParked(ciTestKind, item, epoch, seq, parkedPublished(seq))
	return item
}

// parkedPublished is the publish time parkedAt gives the row at seq.
func parkedPublished(seq uint64) time.Time {
	return time.Date(2026, 12, 19, 5, 0, 0, 0, time.UTC).Add(time.Duration(seq) * time.Second)
}

// replayed reports whether a handler's message is a replayed row: no JetStream message behind it.
func replayed(msg cievents.Message) bool { return !msg.CanHold() && msg.AfterCommit == nil }

// countReplayed is how many of calls' messages were replayed rows.
func countReplayed(calls *recordingCI) int {
	n := 0
	for _, msg := range calls.all() {
		if replayed(msg) {
			n++
		}
	}
	return n
}

// A handler that holds the live messages it is handed applies a replayed row inline, since the row
// has no message to hold (AfterCommit is not offered and CanHold answers false), and the row is
// deleted; a row whose handler answers RetryLater stays parked with attempts 1, due a minute later.
// Mutant: AfterCommit offered to a replayed row (the handler holds it, and its inline write never
// happens; fails).
func TestAReplayedRowIsFinishedInlineOrLeftParked(t *testing.T) {
	t.Parallel()
	calls := &recordingCI{}
	registry := cievents.NewRegistry(ciHandler(ciTestKind, "ci_rig_holding", calls, func(ctx context.Context, tx pgx.Tx, msg cievents.Message) error {
		if msg.AfterCommit != nil {
			msg.AfterCommit(func(h cievents.HeldMessage) { _ = h.Ack() })
			return cievents.Held
		}
		if msg.ID == "parked-2" {
			return fmt.Errorf("%w: not yet", cievents.RetryLater)
		}
		return writeRow(ctx, tx, msg)
	}))
	r := newCIRig(t, registry, ciRigOptions{})
	r.rowsTable()
	epoch := r.streamEpoch()
	r.parkedAt(epoch, 1)
	r.parkedAt(epoch, 2)
	r.start()
	testwait.Until(t, "the inline row to be applied and deleted", func() (int, bool) {
		_, held := r.parked(epoch, 1)
		return len(r.rows()), !held && len(r.rows()) == 1
	})
	if rows := r.rows(); rows[0].delivery != "parked-1" || rows[0].seq != 1 {
		t.Errorf("the inline replay wrote %+v, want parked-1 at sequence 1", rows[0])
	}
	later := testwait.Until(t, "the RetryLater row to wait", func() (ciParked, bool) {
		row, _ := r.parked(epoch, 2)
		return row, row.attempts == 1
	})
	if wait := time.Until(later.notBefore); later.reason != cievents.ParkedNoHandler || wait < 50*time.Second || wait > time.Minute {
		t.Errorf("the RetryLater row is %+v, due in %s; want no_handler, due about a minute on", later, wait)
	}
}

// countingRederive is a handler's Rederive that counts its runs.
func countingRederive(runs *atomic.Int64) func(context.Context, *store.Pool) error {
	return func(context.Context, *store.Pool) error {
		runs.Add(1)
		return nil
	}
}

// Two replicas, each with handlers of its own: only the one that holds the durable replays and
// rederives, so all 500 parked rows are applied once by one replica, the other applies none, and
// Rederive runs once. Mutant: the replay outside the hold (the standby takes rows too; fails).
func TestAProjectionReplayRunsInOneReplica(t *testing.T) {
	t.Parallel()
	calls := [2]*recordingCI{{}, {}}
	var rederived [2]atomic.Int64
	registries := [2]*cievents.Registry{}
	for i := range registries {
		handler := ciHandler(ciTestKind, "ci_rig_replayed", calls[i], nil)
		handler.Rederive = countingRederive(&rederived[i])
		registries[i] = cievents.NewRegistry(handler)
	}
	r := newCIRig(t, registries[0], ciRigOptions{})
	epoch := r.streamEpoch()
	for seq := uint64(1); seq <= 500; seq++ {
		r.parkedAt(epoch, seq)
	}
	r.startWith(registries[0], metrics.New())
	r.startWith(registries[1], metrics.New())
	testwait.Until(t, "the 500 parked rows to be replayed", func() (int, bool) {
		return r.parkedCount(""), r.parkedCount("") == 0
	})
	r.awaitFetches(4)
	first, second := calls[0].count(), calls[1].count()
	if first+second != 500 || (first != 0 && second != 0) || rederived[0].Load()+rederived[1].Load() != 1 {
		t.Errorf("the replicas made %d and %d handler calls and %d and %d rederives, want 500 from one replica alone and one rederive",
			first, second, rederived[0].Load(), rederived[1].Load())
	}
	var version int
	if err := r.pool.QueryRow(context.Background(), `select version from ci_event_projections where kind = $1`, ciTestKind).Scan(&version); err != nil || version != 1 {
		t.Errorf("ci_event_projections holds version %d (%v) for %s, want 1", version, err, ciTestKind)
	}
}

// A row parked after the kind's version was recorded (an older build's, after a pin moved back, or
// an old replica's during a roll) is applied once at the next bind and deleted; Rederive does not run
// again, since the version is the one recorded. Mutant: the replay gated by the version (the row
// stays; fails).
func TestARowParkedAfterTheVersionWasRecordedIsAppliedAtTheNextBind(t *testing.T) {
	t.Parallel()
	calls := &recordingCI{}
	var rederived atomic.Int64
	handler := ciHandler(ciTestKind, "ci_rig_versioned", calls, nil)
	handler.Rederive = countingRederive(&rederived)
	r := newCIRig(t, cievents.NewRegistry(handler), ciRigOptions{})
	if _, err := r.pool.Exec(context.Background(), `insert into ci_event_projections (kind, version) values ($1, 1)`, ciTestKind); err != nil {
		t.Fatal(err)
	}
	epoch := r.streamEpoch()
	r.parkedAt(epoch, 4)
	r.start()
	testwait.Until(t, "the row parked after the version to be applied at the bind", func() (int, bool) {
		_, held := r.parked(epoch, 4)
		return calls.count(), !held && calls.count() == 1
	})
	if rederived.Load() != 0 {
		t.Errorf("Rederive ran %d times for a version already recorded, want 0", rederived.Load())
	}
}

// A row parked after the bind is not replayed while no message comes, however far the intake's clock
// moves; the first fetch that brings a message applies it once and deletes it. Mutants: the replay at
// the bind alone (the row stays; fails); a timer replay (the row applied with no message; fails).
func TestARowParkedAfterTheBindIsReplayedAfterTheNextFetchNotOnATimer(t *testing.T) {
	t.Parallel()
	calls := &recordingCI{}
	r := newCIRig(t, cievents.NewRegistry(ciHandler(ciTestKind, "ci_rig_after_bind", calls, nil)), ciRigOptions{})
	epoch := r.streamEpoch()
	r.start()
	r.awaitBound()
	r.awaitFetches(2)
	r.parkedAt(epoch, 1000)
	r.tuning.offset.Add(int64(time.Hour))
	r.awaitFetches(10)
	if n := countReplayed(calls); n != 0 {
		t.Fatalf("with no message, a clock an hour on replayed %d rows, want none", n)
	}
	if _, held := r.parked(epoch, 1000); !held {
		t.Fatalf("the row parked after the bind is gone with no message fetched")
	}
	seq := r.publishDelivery(ciTestKind, "delivery-live", `{}`)
	r.awaitAckFloor(seq)
	testwait.Until(t, "the row to be replayed after the fetch that brought a message", func() (int, bool) {
		_, held := r.parked(epoch, 1000)
		return countReplayed(calls), !held && countReplayed(calls) == 1
	})
}

// A parked row whose handler answers RetryLater is called once over 100 fetches within its minute's
// backoff, each fetch bringing a message; with the clock a minute on, once more, then waiting two
// minutes with attempts 2. Mutant: no not_before (a call each fetch; fails).
func TestARetryLaterRowWaitsItsBackoffAcrossFetches(t *testing.T) {
	t.Parallel()
	calls := &recordingCI{}
	r := newCIRig(t, cievents.NewRegistry(ciHandler(ciTestKind, "ci_rig_backoff", calls, func(_ context.Context, _ pgx.Tx, msg cievents.Message) error {
		if replayed(msg) {
			return fmt.Errorf("%w: waiting for the attempt row", cievents.RetryLater)
		}
		return nil
	})), ciRigOptions{})
	epoch := r.streamEpoch()
	r.parkedAt(epoch, 1)
	r.start()
	testwait.Until(t, "the bind's replay to try the row once", func() (int, bool) { return countReplayed(calls), countReplayed(calls) == 1 })
	for i := range 100 {
		seq := r.publishDelivery(ciTestKind, fmt.Sprintf("delivery-%d", i), `{}`)
		r.awaitAckFloor(seq)
	}
	if n := countReplayed(calls); n != 1 {
		t.Fatalf("over 100 fetches within the backoff the row was tried %d times, want once", n)
	}
	r.tuning.offset.Add(int64(time.Minute))
	seq := r.publishDelivery(ciTestKind, "delivery-after-the-minute", `{}`)
	r.awaitAckFloor(seq)
	row := testwait.Until(t, "the second try after the minute", func() (ciParked, bool) {
		row, _ := r.parked(epoch, 1)
		return row, row.attempts == 2
	})
	if n := countReplayed(calls); n != 2 {
		t.Errorf("with the clock a minute on the row was tried %d times in all, want 2", n)
	}
	if wait := row.notBefore.Sub(r.tuning.now()); wait < 110*time.Second || wait > 2*time.Minute {
		t.Errorf("after its second try the row is due in %s, want about two minutes", wait)
	}
}

// A parked row whose handler needs a hold is published again as one replay message on .repair, and
// deleted only once the stream acknowledged it: a publish that fails leaves the row parked. The
// replay message reaches the handler as the live delivery it stands for, which it holds; it is
// applied once though the stream holds it twice, counted in envoy_dispatch_ci_intake_replayed_total,
// and writes the parked message's own pair and publish time. Mutants: the row deleted before the
// acknowledgement (the failed publish loses it; fails); the replay stamped with the new message's
// pair or publish time (fails); the replay not counted (fails).
func TestAReplayedRowThatNeedsAHoldIsPublishedAgainAndAppliedOnce(t *testing.T) {
	t.Parallel()
	calls := &recordingCI{}
	var acked atomic.Int64
	registry := cievents.NewRegistry(ciHandler(ciTestKind, "ci_rig_needs", calls, func(ctx context.Context, tx pgx.Tx, msg cievents.Message) error {
		if !msg.CanHold() {
			return cievents.NeedsMessage
		}
		if err := writeRow(ctx, tx, msg); err != nil {
			return err
		}
		msg.AfterCommit(func(h cievents.HeldMessage) {
			if h.Ack() == nil {
				acked.Add(1)
			}
		})
		return cievents.Held
	}))
	r := newCIRig(t, registry, ciRigOptions{})
	r.rowsTable()
	epoch := r.streamEpoch()
	failPublish := func() error { return errors.New("the injected publish failure") }
	r.tuning.beforePublish.Store(&failPublish)
	r.parkedAt(epoch, 7)
	r.start()
	failed := testwait.Until(t, "the failed publish to leave the row parked", func() (ciParked, bool) {
		row, _ := r.parked(epoch, 7)
		return row, row.attempts == 1
	})
	if failed.reason != cievents.ParkedNoHandler || !strings.Contains(failed.errText, "the injected publish failure") {
		t.Fatalf("after a failed publish the row is %+v, want it parked no_handler with the failure", failed)
	}
	r.tuning.beforePublish.Store(nil)
	r.tuning.offset.Add(int64(time.Minute))
	r.publishDelivery(ciTestKind, "delivery-wake", `{}`)
	testwait.Until(t, "the replay message to be applied and acknowledged", func() (int64, bool) {
		_, held := r.parked(epoch, 7)
		return acked.Load(), !held && acked.Load() >= 2
	})
	replayID := fmt.Sprintf("replay:%s:%d:7", ciTestKind, epoch)
	stored, err := r.js.GetLastMsg(topology.CIEventsStream, contracts.GithubCISubject("octo-org", "octo-repo", contracts.GithubCIRepair))
	if err != nil || stored.Header.Get("Nats-Msg-Id") != replayID {
		t.Fatalf("the stream's last .repair message is %+v (%v), want the replay message %s", stored, err, replayID)
	}
	// The stream holds the replay message again, beyond its duplicate window: it is applied once.
	original, err := json.Marshal(ciEnvelope(ciTestKind, "parked-7", `{}`))
	if err != nil {
		t.Fatal(err)
	}
	again, err := cievents.ReplayEnvelope(contracts.GithubCISubject("octo-org", "octo-repo", ciTestKind), original, epoch, 7, parkedPublished(7))
	if err != nil {
		t.Fatal(err)
	}
	last := r.publishWithID(again, replayID+"-after-the-window")
	r.awaitAckFloor(last)
	var replays []rigRow
	for _, row := range r.rows() {
		if row.delivery == "parked-7" {
			replays = append(replays, row)
		}
	}
	if len(replays) != 1 || replays[0].epoch != epoch || replays[0].seq != 7 || !replays[0].publishedAt.Equal(parkedPublished(7)) {
		t.Errorf("the replay wrote %+v, want one row at the parked message's own (%d, 7), published %s", replays, epoch, parkedPublished(7))
	}
	if got := r.metricValue("envoy_dispatch_ci_intake_replayed_total", `kind="`+ciTestKind+`"`); got != "1" {
		t.Errorf("envoy_dispatch_ci_intake_replayed_total{kind=%s} = %q, want 1", ciTestKind, got)
	}
}

// With 1,000 parked rows and a live stream, the live messages are applied while the rows drain: one
// parked batch of at most 100 rows between two fetched batches, each row and each message applied
// once. Mutant: the backlog drained before any fetch (no live message before the last parked row;
// fails).
func TestParkedRowsReplayBetweenFetchedBatches(t *testing.T) {
	t.Parallel()
	calls := &recordingCI{}
	r := newCIRig(t, cievents.NewRegistry(ciHandler(ciTestKind, "ci_rig_mixed", calls, nil)), ciRigOptions{})
	epoch := r.streamEpoch()
	if _, err := r.pool.Exec(context.Background(), `insert into ci_event_parked
			(stream_epoch, stream_seq, kind, subject, delivery, reason, payload, published_at)
		select $1, 100000 + n, $2, $3, 'parked-' || n,
			'no_handler', json_build_object('source', 'github', 'source_event_id', 'parked-' || n, 'topic', $3::text,
				'dedupe_key', 'github.parked-' || n, 'issued_at', 1, 'payload_summary', '', 'trace_id', '', 'payload', '{}')::text, now()
		from generate_series(1, 1000) as n`, epoch, ciTestKind, contracts.GithubCISubject("octo-org", "octo-repo", ciTestKind)); err != nil {
		t.Fatal(err)
	}
	var last uint64
	for i := range 300 {
		last = r.publishDelivery(ciTestKind, fmt.Sprintf("live-%d", i), `{}`)
	}
	r.start()
	r.awaitAckFloor(last)
	testwait.Until(t, "the 1,000 parked rows to drain", func() (int, bool) { return r.parkedCount(""), r.parkedCount("") == 0 })
	seen := map[string]int{}
	lastLive, lastParked, run, longest := -1, -1, 0, 0
	for i, msg := range calls.all() {
		seen[msg.ID]++
		if replayed(msg) {
			lastParked, run = i, run+1
			continue
		}
		lastLive, longest, run = i, max(longest, run), 0
	}
	if len(seen) != 1300 {
		t.Errorf("%d distinct messages applied, want 1,300", len(seen))
	}
	for id, n := range seen {
		if n != 1 {
			t.Errorf("%s was applied %d times, want once", id, n)
		}
	}
	if lastLive > lastParked || longest > cievents.ReplayBatchSize {
		t.Errorf("the last live message was applied at call %d and the last parked row at %d, with a run of %d parked rows between live ones; "+
			"want live messages applied while the rows drain, at most %d rows between two fetched batches", lastLive, lastParked, longest, cievents.ReplayBatchSize)
	}
}
