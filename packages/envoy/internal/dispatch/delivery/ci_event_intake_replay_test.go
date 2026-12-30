package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testnatsstream"
)

func (r *ciRig) parkedAt(epoch int64, seq uint64) contracts.Envelope {
	r.t.Helper()
	item := ciEnvelope(ciTestKind, fmt.Sprintf("parked-%d", seq), `{}`)
	r.insertParked(ciTestKind, item, epoch, seq, parkedPublished(seq))
	return item
}

func parkedPublished(seq uint64) time.Time {
	return time.Date(2026, 12, 19, 5, 0, 0, 0, time.UTC).Add(time.Duration(seq) * time.Second)
}

func replayed(msg cievents.Message) bool { return !msg.CanHold() && msg.AfterCommit == nil }

func countReplayed(calls *recordingCI) int {
	n := 0
	for _, msg := range calls.all() {
		if replayed(msg) {
			n++
		}
	}
	return n
}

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

func countingRederive(runs *atomic.Int64) func(context.Context, *store.Pool) error {
	return func(context.Context, *store.Pool) error {
		runs.Add(1)
		return nil
	}
}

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

// A replay batch that fails is tried again no sooner than ciReplayRetryPause after it failed,
// however soon the next fetch returns. A parked row whose apply a deadlock ends on every try is
// tried once by the bind's replay; 100 deliveries, each fetched as soon as it is published, bring
// no second try within the pause, and the row stays parked; with the clock 30 seconds on, the
// replay after the next fetch tries it again. The control: a replay tried again after every fetch
// tries the row about 100 times.
func TestAFailedReplayBatchIsTriedAgainNoSoonerThanItsPause(t *testing.T) {
	t.Parallel()
	calls := &recordingCI{}
	r := newCIRig(t, cievents.NewRegistry(ciHandler(ciTestKind, "ci_rig_replay_pause", calls, func(ctx context.Context, tx pgx.Tx, msg cievents.Message) error {
		if replayed(msg) {
			_, err := tx.Exec(ctx, `do $$ begin raise exception 'the injected 40P01' using errcode = '40P01'; end $$`)
			return err
		}
		return nil
	})), ciRigOptions{})
	epoch := r.streamEpoch()
	r.parkedAt(epoch, 1)
	r.start()
	testwait.Until(t, "the bind's replay to try the row once", func() (int, bool) { return countReplayed(calls), countReplayed(calls) >= 1 })
	for i := range 100 {
		seq := r.publishDelivery(ciTestKind, fmt.Sprintf("delivery-%d", i), `{}`)
		r.awaitAckFloor(seq)
	}
	if n := countReplayed(calls); n != 1 {
		t.Fatalf("over 100 fetches within the %s pause the failed replay batch was tried %d times, want once", ciReplayRetryPause, n)
	}
	if _, held := r.parked(epoch, 1); !held {
		t.Fatalf("the row a deadlock ends on every try is no longer parked")
	}
	r.tuning.offset.Add(int64(ciReplayRetryPause))
	seq := r.publishDelivery(ciTestKind, "delivery-after-the-pause", `{}`)
	r.awaitAckFloor(seq)
	testwait.Until(t, "the second try after the pause", func() (int, bool) { return countReplayed(calls), countReplayed(calls) == 2 })
}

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
	r := newCIRig(t, registry, ciRigOptions{duplicates: time.Second})
	r.standIn()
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
	stored, err := r.js.GetLastMsg(testnatsstream.NotificationsStream, contracts.GithubCIRepairSubject("octo-org", "octo-repo"))
	if err != nil || stored.Header.Get("Nats-Msg-Id") != replayID {
		t.Fatalf("the stream's last .repair message is %+v (%v), want the replay message %s", stored, err, replayID)
	}
	original, err := json.Marshal(ciEnvelope(ciTestKind, "parked-7", `{}`))
	if err != nil {
		t.Fatal(err)
	}
	again, err := cievents.ReplayEnvelope(ciCopySubject(ciTestKind), original, epoch, 7, parkedPublished(7))
	if err != nil {
		t.Fatal(err)
	}
	last := r.republish(again)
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

func TestAKeyedReplayIsStoredOnceDespiteAMessageUnderItsPredictableID(t *testing.T) {
	t.Parallel()
	registry := cievents.NewRegistry(ciHandler(ciTestKind, "ci_rig_keyed_replay", &recordingCI{}, func(ctx context.Context, tx pgx.Tx, msg cievents.Message) error {
		if !msg.CanHold() {
			return cievents.NeedsMessage
		}
		return writeRow(ctx, tx, msg)
	}))
	r := newCIRig(t, registry, ciRigOptions{})
	r.standIn()
	r.rowsTable()
	keyFile := filepath.Join(t.TempDir(), "public-message-id-key")
	if err := os.WriteFile(keyFile, []byte(strings.Repeat("19", 32)), 0o600); err != nil {
		t.Fatalf("write the message id key: %v", err)
	}
	client, err := envoybustest.Connect([]string{r.url}, envoybustest.WithName(ciIntakeConnectionName), envoybustest.WithEnvironment(func(name string) (string, bool) {
		if name == "ENVOY_MESSAGE_ID_KEY_FILE" {
			return keyFile, true
		}
		return "", false
	}))
	if err != nil {
		t.Fatalf("connect a CI intake that holds the message id key: %v", err)
	}
	epoch := r.streamEpoch()
	clearID := fmt.Sprintf("replay:check_run:%d:7", epoch)
	planted := ciEnvelope(ciTestKind, "planted", `{}`)
	planted.Topic = contracts.LegacyAgentSubject("ses_planted")
	r.publishWithID(planted, clearID)
	parked := r.parkedAt(epoch, 7)
	intake := newCIIntake(r.tuning, client, r.pool, storetest.RawLeases(t, r.pool), registry, r.metrics)
	r.run(intake, client)
	testwait.Until(t, "the parked row to be published again and deleted", func() (ciParked, bool) {
		row, held := r.parked(epoch, 7)
		return row, !held
	})
	lastReplay := func() *natsgo.RawStreamMsg {
		t.Helper()
		stored, err := r.js.GetLastMsg(testnatsstream.NotificationsStream, contracts.GithubCIRepairSubject("octo-org", "octo-repo"))
		if err != nil {
			t.Fatalf("read the replay message of the deleted row: %v", err)
		}
		return stored
	}
	first := lastReplay()
	var item contracts.Envelope
	if err := json.Unmarshal(first.Data, &item); err != nil {
		t.Fatalf("decode the replay message: %v", err)
	}
	if item.SourceEventID != clearID {
		t.Errorf("the replay message's source_event_id is %q, want %q", item.SourceEventID, clearID)
	}
	if id := first.Header.Get(natsgo.MsgIdHdr); id == "" || id == clearID || strings.Contains(id, ciTestKind) {
		t.Errorf("the replay message is stored under %q, want an id that tells nothing of %q", id, clearID)
	}

	original, err := json.Marshal(parked)
	if err != nil {
		t.Fatal(err)
	}
	again, err := cievents.ReplayEnvelope(ciCopySubject(ciTestKind), original, epoch, 7, parkedPublished(7))
	if err != nil {
		t.Fatal(err)
	}
	if err := intake.publishReplay(testwait.Context(t), again); err != nil {
		t.Fatalf("publish the same replay again: %v", err)
	}
	if last := lastReplay(); last.Sequence != first.Sequence {
		t.Errorf("the same replay again is stored at %d, want only the first at %d", last.Sequence, first.Sequence)
	}
	r.awaitAckFloor(first.Sequence)
	if rows := r.rows(); len(rows) != 1 || rows[0].delivery != "parked-7" || rows[0].epoch != epoch || rows[0].seq != 7 {
		t.Errorf("the replay wrote %+v, want parked-7 once at its own (%d, 7)", rows, epoch)
	}
}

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
		from generate_series(1, 1000) as n`, epoch, ciTestKind, ciCopySubject(ciTestKind)); err != nil {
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
