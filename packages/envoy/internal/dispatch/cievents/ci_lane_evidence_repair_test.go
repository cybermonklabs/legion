//envoyboundary:allow import github.com/sjawhar/envoy/internal/bus dispatch://INFRA-7349
package cievents

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
	"github.com/sjawhar/envoy/internal/dispatch/lanerepair"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// laneRepairCopyTopic is the subject of the rig's copies: check run completions of the test
// repository.
const laneRepairCopyTopic = cievidence.CopiesSubjectPrefix + "octo-org.octo-repo.check_run.completed"

// laneRepairPause is a query tracer that stops at the first statement match accepts, before the
// statement is sent: it reports the backend's PID on reached and, when it holds, keeps the
// statement until letGo, so a test acts while that connection's transaction is open. A recorder
// (hold false) only reports the PID.
type laneRepairPause struct {
	match   func(sql string) bool
	hold    bool
	armed   atomic.Bool
	reached chan uint32
	release chan struct{}
	once    sync.Once
}

func newLaneRepairPause(match func(sql string) bool, hold bool) *laneRepairPause {
	p := &laneRepairPause{match: match, hold: hold, reached: make(chan uint32, 1), release: make(chan struct{})}
	p.armed.Store(true)
	return p
}

func (p *laneRepairPause) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if !p.match(data.SQL) || !p.armed.CompareAndSwap(true, false) {
		return ctx
	}
	p.reached <- conn.PgConn().PID()
	if p.hold {
		select {
		case <-p.release:
		case <-ctx.Done():
		}
	}
	return ctx
}

func (*laneRepairPause) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (p *laneRepairPause) letGo() { p.once.Do(func() { close(p.release) }) }

// laneRepairPaused opens a pool on pool's database whose connections run p, and lets p's statement
// go at cleanup, before that pool closes (cleanups run last registered first).
func laneRepairPaused(t *testing.T, pool *store.Pool, p *laneRepairPause) *store.Pool {
	t.Helper()
	traced := storetest.Traced(t, pool, p, nil)
	t.Cleanup(p.letGo)
	return traced
}

// laneRepairReached waits until p's statement starts and returns its backend's PID; it fails the
// test when call answers first.
func laneRepairReached[A any](t *testing.T, p *laneRepairPause, call string, answered <-chan A) uint32 {
	t.Helper()
	return testwait.UntilBeforeAnswer(t, "the traced statement to start", call, answered, func() (uint32, bool) {
		select {
		case pid := <-p.reached:
			return pid, true
		default:
			return 0, false
		}
	})
}

func laneRepairExec(t *testing.T, pool *store.Pool, sql string, args ...any) {
	t.Helper()
	if _, err := pool.Exec(t.Context(), sql, args...); err != nil {
		t.Fatalf("seed: %v\n%s", err, sql)
	}
}

func laneRepairInsert(t *testing.T, pool *store.Pool, sql string, args ...any) int64 {
	t.Helper()
	var id int64
	if err := pool.QueryRow(t.Context(), sql, args...).Scan(&id); err != nil {
		t.Fatalf("seed: %v\n%s", err, sql)
	}
	return id
}

// laneRepairWork is one work row of ci_loss_recovery as a test reads it.
type laneRepairWork struct {
	found         bool
	phase, reason string
	earliest      time.Time
	observed      time.Time
	covered       *time.Time
	coveredEpoch  int64
	after         lossPosition
}

func laneRepairRow(t *testing.T, pool *store.Pool, epoch, first, last int64) laneRepairWork {
	t.Helper()
	var r laneRepairWork
	err := pool.QueryRow(t.Context(), `select phase, unknown_reason, earliest_at, observed_at, receipt_covered_at,
			receipt_covered_epoch, after_raw, after_receipt, after_guid
		from ci_loss_recovery where stream_epoch = $1 and first_seq = $2 and last_seq = $3`, epoch, first, last).
		Scan(&r.phase, &r.reason, &r.earliest, &r.observed, &r.covered, &r.coveredEpoch, &r.after.raw, &r.after.receipt, &r.after.guid)
	if errors.Is(err, pgx.ErrNoRows) {
		return r
	}
	if err != nil {
		t.Fatalf("read the work row %d..%d of epoch %d: %v", first, last, epoch, err)
	}
	r.found = true
	return r
}

func laneRepairCursors(t *testing.T, pool *store.Pool) []lossCursor {
	t.Helper()
	cursors, err := collect(t.Context(), pool, pendingLossRanges, lossCursorRow, lossRangesPerPass, false)
	if err != nil {
		t.Fatalf("read the pending work rows: %v", err)
	}
	return cursors
}

func laneRepairClaimed(t *testing.T, pool *store.Pool, delivery string) int64 {
	t.Helper()
	var claimed int64
	if err := pool.QueryRow(t.Context(), `select claimed_through from ci_receipt_debts where delivery_guid = $1`, delivery).Scan(&claimed); err != nil {
		t.Fatalf("read the claim of %s: %v", delivery, err)
	}
	return claimed
}

func laneRepairClock(t *testing.T, pool *store.Pool) time.Time {
	t.Helper()
	var at time.Time
	if err := pool.QueryRow(t.Context(), `select clock_timestamp()`).Scan(&at); err != nil {
		t.Fatalf("read the database clock: %v", err)
	}
	return at
}

// laneRepairTimedOut reports whether err is Postgres's statement_timeout cancel (57014).
func laneRepairTimedOut(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "57014"
}

// laneRepairRig is a copy lane a full repair pass runs on: a copy stream that stored copies 1..14
// and purged them (first sequence 15), a receipt stream with its durable, a copy position at copy 9
// of the copy stream's epoch, a lane activated long ago, and a GitHub that answers every check run
// read. reads counts object reads and requests every GitHub request.
type laneRepairRig struct {
	t        *testing.T
	pool     *store.Pool
	client   *bus.Client
	js       natsgo.JetStreamContext
	epoch    int64     // the copy stream's epoch
	receipts int64     // the receipt stream's epoch
	from     time.Time // the receipt stream's creation: the earliest copy bound its receipts cover
	step     *RepairStep
	reads    atomic.Int32
	requests atomic.Int32
	onRead   atomic.Pointer[func()]
}

type laneRepairDebt struct {
	checkRun int64
	delivery string
	rawSeq   uint64
}

func newLaneRepairRig(t *testing.T) *laneRepairRig {
	t.Helper()
	ctx := t.Context()
	pool, _ := testPool(t)
	_, url := testnats.Start(t)
	client := envoybustest.TestClient(t, url, envoybustest.Answered(t, envoybustest.WithEnvironment(testnats.SeedOnly("")))...)
	js, err := client.Connection().JetStream()
	if err != nil {
		t.Fatal(err)
	}
	if err := envoybustest.ProvisionCIEvidence(js, 1); err != nil {
		t.Fatal(err)
	}
	cfg := bus.StreamConfig()
	cfg.Replicas, cfg.MaxBytes = 1, 1<<20
	if _, err := js.AddStream(&cfg); err != nil {
		t.Fatal(err)
	}
	for seq := uint64(1); seq <= 14; seq++ {
		if ack, err := js.Publish(laneRepairCopyTopic, []byte("copy")); err != nil || ack.Sequence != seq {
			t.Fatalf("store copy %d: %v, %v", seq, ack, err)
		}
	}
	if err := js.PurgeStream(cievidence.CopiesStream, &natsgo.StreamPurgeRequest{Sequence: 15}); err != nil {
		t.Fatal(err)
	}
	copies, err := client.CIStreamInfo(ctx, cievidence.CopiesStream)
	if err != nil || copies.FirstSeq != 15 || copies.LastSeq != 14 {
		t.Fatalf("the purge left the copy stream at %+v, %v; want first sequence 15 and last 14", copies, err)
	}
	receipts, err := client.CIStreamInfo(ctx, cievidence.ReceiptsStream)
	if err != nil || receipts.Epoch == copies.Epoch {
		t.Fatalf("receipt stream %+v (copy epoch %d), %v; want a stream of its own", receipts, copies.Epoch, err)
	}
	rig := &laneRepairRig{t: t, pool: pool, client: client, js: js, epoch: copies.Epoch, receipts: receipts.Epoch,
		from: time.UnixMicro(receipts.Epoch).UTC()}
	rig.exec(`insert into ci_event_positions (durable,worker,stream_epoch,last_applied_seq,last_applied_published_at,last_commit_at)
		values ($1,0,$2,9,now(),now())`, bus.DispatchCICopiesPosition, rig.epoch)
	app := newReaderRig(t, func(w http.ResponseWriter, r *http.Request) {
		rig.requests.Add(1)
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/repos/octo-org/octo-repo/installation":
			fmt.Fprint(w, `{"id":1,"app_slug":"cievents","permissions":{"checks":"read","metadata":"read"}}`)
		case r.Method == http.MethodPost && r.URL.Path == "/app/installations/1/access_tokens":
			w.WriteHeader(http.StatusCreated)
			fmt.Fprintf(w, `{"token":"ghs_cievents","expires_at":%q,"permissions":{"checks":"read","metadata":"read"}}`,
				time.Now().Add(time.Hour).UTC().Format(time.RFC3339))
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/repos/octo-org/octo-repo/check-runs/"):
			rig.reads.Add(1)
			if hook := rig.onRead.Load(); hook != nil {
				(*hook)()
			}
			fmt.Fprintf(w, `{"id":%s,"head_sha":%q,"status":"completed"}`,
				strings.TrimPrefix(r.URL.Path, "/repos/octo-org/octo-repo/check-runs/"), readerSHA)
		default:
			t.Errorf("unexpected repair request: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	})
	rig.step = NewRepairStep(pool, &lanerepair.Publisher{Bus: client, GitHub: app.client, Readers: Readers(),
		RawStream: cievidence.CopiesStream}, nil)
	return rig
}

func (rig *laneRepairRig) exec(sql string, args ...any) {
	rig.t.Helper()
	laneRepairExec(rig.t, rig.pool, sql, args...)
}

// receive stores one receipt of each debt in the receipt stream, in order from receipt 1, applies
// them, lets the receipt durable acknowledge every one and records the receipts position there, so
// the pass reads the receipt window as caught up.
func (rig *laneRepairRig) receive(debts ...laneRepairDebt) {
	t := rig.t
	t.Helper()
	ctx := t.Context()
	raws := make([]Raw, 0, len(debts))
	for i, d := range debts {
		raw := splitReceipt(t, d.checkRun, d.delivery, rig.epoch, d.rawSeq, uint64(i+1), rig.receipts)
		if ack, err := rig.js.Publish(raw.Subject, raw.Data); err != nil || ack.Sequence != raw.StreamSeq {
			t.Fatalf("store the receipt of %s: %v, %v", d.delivery, ack, err)
		}
		raws = append(raws, raw)
	}
	for _, r := range applyCommitted(t, rig.pool, NewRegistry(), raws...) {
		if r.Refused != "" || r.Parked != "" || len(r.Applied) != 1 {
			t.Fatalf("commit a receipt: %+v", r)
		}
	}
	acked := 0
	testwait.Until(t, "the receipt durable to deliver every receipt", func() (int, bool) {
		batch, err := rig.client.FetchCIFrom(ctx, cievidence.ReceiptsStream, cievidence.ReceiptsDurable, len(debts)-acked, time.Second)
		if err != nil {
			t.Fatalf("fetch the receipts: %v", err)
		}
		for _, msg := range batch {
			if err := msg.Ack(); err != nil {
				t.Fatalf("acknowledge a receipt: %v", err)
			}
			acked++
		}
		return acked, acked == len(debts)
	})
	consumer := testwait.Until(t, "the receipt durable's floor at the last receipt", func() (bus.CIConsumerState, bool) {
		state, err := rig.client.CIConsumerInfoOn(ctx, cievidence.ReceiptsStream, cievidence.ReceiptsDurable)
		return state, err == nil && state.AckFloorStreamSeq == uint64(len(debts))
	})
	rig.exec(`insert into ci_event_positions (durable,worker,stream_epoch,last_applied_seq,last_applied_published_at,last_commit_at,consumer_created,ledger_from)
		values ($1,0,$2,$3,now(),now(),$4,0)`, cievidence.ReceiptsDurable, rig.receipts, len(debts), consumer.Created)
}

// retainCopy stores, after the purge, a copy of delivery at sequence want, which the copy stream
// retains.
func (rig *laneRepairRig) retainCopy(delivery string, want uint64) {
	t := rig.t
	t.Helper()
	data, err := json.Marshal(contracts.Envelope{Source: "github", SourceEventID: delivery, Payload: "{}",
		Topic: laneRepairCopyTopic, DedupeKey: contracts.GithubCICopyDedupeKey(delivery)})
	if err != nil {
		t.Fatal(err)
	}
	if ack, err := rig.js.Publish(laneRepairCopyTopic, data); err != nil || ack.Sequence != want {
		t.Fatalf("store the retained copy of %s at %d: %v, %v", delivery, want, ack, err)
	}
}

// pass runs one repair pass under ctx, with a GitHub request budget a pass of the default limit has,
// whatever the step's own limit of reads.
func (rig *laneRepairRig) pass(ctx context.Context) error {
	return rig.step.recoverLoss(githubreads.WithBudget(ctx, CIRepairReadsPerPass))
}

func (rig *laneRepairRig) row(first, last int64) laneRepairWork {
	rig.t.Helper()
	return laneRepairRow(rig.t, rig.pool, rig.epoch, first, last)
}

func (rig *laneRepairRig) count(sql string, args ...any) int {
	rig.t.Helper()
	var n int
	if err := rig.pool.QueryRow(rig.t.Context(), sql, args...).Scan(&n); err != nil {
		rig.t.Fatalf("count: %v\n%s", err, sql)
	}
	return n
}

func TestARequestRangeCanRecoverWhenItsProofWindowIsIncomplete(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	rig := newLaneRepairRig(t)
	rig.receive(laneRepairDebt{checkRun: 101, delivery: "before-range", rawSeq: 10},
		laneRepairDebt{checkRun: 91, delivery: "lost-12", rawSeq: 12})
	rig.exec(`insert into ci_loss_recovery (stream_epoch,first_seq,last_seq,retained_through,earliest_at,observed_at,phase)
		values ($1,10,14,14,$2,$2,'waiting')`, rig.epoch, rig.from)
	if err := rig.pass(ctx); err != nil {
		t.Fatal(err)
	}
	if got := rig.requests.Load(); got != 0 {
		t.Fatalf("the proof-only range sent %d GitHub requests, want 0", got)
	}
	if r := rig.row(10, 14); r.phase != "ready" {
		t.Fatalf("the proof-only range is %+v, want ready", r)
	}
	if err := rig.js.PurgeStream(cievidence.ReceiptsStream, &natsgo.StreamPurgeRequest{Sequence: 2}); err != nil {
		t.Fatal(err)
	}
	receipts, err := rig.client.CIStreamInfo(ctx, cievidence.ReceiptsStream)
	if err != nil || receipts.FirstSeq != 2 || receipts.FirstTime.IsZero() {
		t.Fatalf("after removing receipt 1 the stream is %+v, %v; want receipt 2 at its start", receipts, err)
	}
	bound := receipts.FirstTime.Truncate(time.Microsecond).Add(time.Microsecond)
	rig.exec(`insert into ci_event_gaps (stream_epoch,first_seq,last_seq,gap_from,gap_to,closed_at,operator_purge,unmeasured)
		values ($1,11,14,$2,$3,$3,true,false)`, rig.epoch, bound, receipts.Now)
	if err := rig.pass(ctx); err != nil {
		t.Fatal(err)
	}
	if reads, total := rig.reads.Load(), rig.requests.Load(); reads != 1 || total != 3 {
		t.Fatalf("the authorized range sent %d object reads and %d total GitHub requests, want 1 and 3", reads, total)
	}
	if r := rig.row(11, 14); r.phase != "unknown" || r.reason != CIReceiptWindowIncomplete {
		t.Fatalf("the request recovered under proof %+v, want incomplete receipt coverage", r)
	}
	if n := rig.count(`select count(*) from ci_loss_recovery where stream_epoch=$1 and first_seq=11
		and request_phase='ready' and request_receipt_covered_at >= request_earliest_at and request_receipt_covered_epoch=$2`,
		rig.epoch, rig.receipts); n != 1 {
		t.Fatalf("the pass saved %d covered request windows for 11..14, want 1", n)
	}
	if got := laneRepairClaimed(t, rig.pool, "before-range"); got != 0 {
		t.Errorf("the receipt outside the authorized range was claimed through copy %d", got)
	}
}

// Using the live durable check for both paths suppresses the request. Using the
// committed position for both paths lets the limited durable finish the proof.
func TestACommittedCopyPositionAdmitsARequestWhileProofWaitsForTheDurable(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	rig := newLaneRepairRig(t)
	rig.receive(laneRepairDebt{checkRun: 91, delivery: "lost-12", rawSeq: 12})
	rig.retainCopy("later-15", 15)

	sub, err := rig.js.PullSubscribe(cievidence.CopiesSubjects, "", natsgo.Bind(cievidence.CopiesStream, bus.DispatchCIDurable))
	if err != nil {
		t.Fatal(err)
	}
	defer sub.Unsubscribe()
	copies, err := sub.Fetch(1, natsgo.Context(ctx))
	if err != nil {
		t.Fatal(err)
	}
	if err := copies[0].AckSync(natsgo.Context(ctx)); err != nil {
		t.Fatal(err)
	}
	durable, err := rig.js.ConsumerInfo(cievidence.CopiesStream, bus.DispatchCIDurable)
	if err != nil || durable.AckFloor.Stream != 15 {
		t.Fatalf("the copy durable needs acknowledgement floor 15: %+v, %v", durable, err)
	}
	setLimit := func(limit int) {
		t.Helper()
		config := durable.Config
		config.MaxDeliver = limit
		if _, err := rig.js.UpdateConsumer(cievidence.CopiesStream, &config); err != nil {
			t.Fatal(err)
		}
	}
	setLimit(5)
	rig.exec(`update ci_event_positions set last_applied_seq=15, consumer_created=$2
		where durable=$1 and worker=0`, bus.DispatchCICopiesPosition, durable.Created.UnixMicro())
	rig.exec(`insert into ci_loss_recovery
		(stream_epoch,first_seq,last_seq,retained_through,earliest_at,observed_at,phase,
		 request_retained_through,request_earliest_at)
		values ($1,11,12,15,$2,$3,'waiting',15,$2)`,
		rig.epoch, rig.from, rig.from.Add(-contracts.GitHubCIReceiptTTL-time.Hour))

	for range 2 {
		if err := rig.pass(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if objects, total := rig.reads.Load(), rig.requests.Load(); objects != 1 || total != 3 ||
		laneRepairClaimed(t, rig.pool, "lost-12") == 0 {
		t.Errorf("the committed position should admit one object read and three total requests: got %d object reads and %d total", objects, total)
	}
	if phase := rig.row(11, 12).phase; phase != "ready" {
		t.Errorf("a limited durable cannot finish the range proof: phase = %q, want ready", phase)
	}
	setLimit(-1)
	if err := rig.pass(ctx); err != nil {
		t.Fatal(err)
	}
	if phase := rig.row(11, 12).phase; phase != "finished" {
		t.Errorf("the unlimited durable should finish the proof: phase = %q", phase)
	}
	if total := rig.requests.Load(); total != 3 {
		t.Errorf("finishing proof should make no GitHub requests: got %d total, want 3", total)
	}
}

// TestAnOperatorPurgeInsideAnUnknownRangeIsCapturedAndRead pins A.2 of the design: an operator
// purge record 11..14 inside a measured prefix 10..14, whose work row is unknown because its
// receipt window was incomplete, is its own extent. The pass captures it as a work row of its own
// from the purge's bound F, which the receipt stream covers, so it becomes ready and the receipt
// at copy 12 is read once; the unknown 10..14 row stays unknown. It holds with the re-arm removed:
// no gap row of extent 10..14 is a sound bound, and the captured row's bound is already F.
// Mutant: the capture skips a purge record a work row contains, rather than one of the same extent
// (no 11..14 row, no read; fails).
func TestAnOperatorPurgeInsideAnUnknownRangeIsCapturedAndRead(t *testing.T) {
	t.Parallel()
	rig := newLaneRepairRig(t)
	rig.receive(laneRepairDebt{checkRun: 91, delivery: "lost-12", rawSeq: 12})
	now := time.Now().UTC().Truncate(time.Microsecond)
	t0, t1 := rig.from.Add(-time.Hour), now.Add(time.Hour)
	at := t1.Add(time.Hour)
	rig.exec(`insert into ci_event_gaps (stream_epoch,first_seq,last_seq,gap_from,gap_to,counted_at,unmeasured)
		values ($1,10,14,$2,$3,$3,false)`, rig.epoch, t0, t1)
	rig.exec(`insert into ci_loss_recovery (stream_epoch,first_seq,last_seq,retained_through,earliest_at,observed_at,phase,unknown_reason)
		values ($1,10,14,14,$2,$3,'unknown','receipt_window_incomplete')`, rig.epoch, t0, t1)
	rig.exec(`insert into ci_event_gaps (stream_epoch,first_seq,last_seq,gap_from,gap_to,closed_at,operator_purge,unmeasured)
		values ($1,11,14,$2,$3,$3,true,false)`, rig.epoch, rig.from, at)

	if r := rig.row(10, 14); !r.found || r.phase != "unknown" || !r.earliest.Equal(t0) {
		t.Fatalf("before the pass the work row 10..14 is %+v, want unknown from %v", r, t0)
	}
	if n := rig.count(`select count(*) from ci_event_gaps where stream_epoch = $1 and first_seq = 11 and last_seq = 14 and operator_purge`, rig.epoch); n != 1 {
		t.Fatalf("before the pass %d operator rows name 11..14, want one", n)
	}
	if r := rig.row(11, 14); r.found {
		t.Fatalf("before the pass a work row 11..14 exists: %+v", r)
	}

	if err := rig.pass(t.Context()); err != nil {
		t.Fatalf("the repair pass: %v", err)
	}
	if r := rig.row(11, 14); !r.found || r.phase != "ready" || !r.earliest.Equal(rig.from) || !r.observed.Equal(at) {
		t.Errorf("after the pass the work row 11..14 is %+v, want ready from the purge's bound %v, observed %v", r, rig.from, at)
	}
	if got := rig.reads.Load(); got != 1 {
		t.Errorf("the pass sent %d GitHub object reads, want the one of check run 91", got)
	}
	if r := rig.row(10, 14); r.phase != "unknown" || !r.earliest.Equal(t0) {
		t.Errorf("after the pass the work row 10..14 is %+v, want it still unknown from %v", r, t0)
	}
}

// TestAnOperatorPurgeOfAnUnknownRangesExtentRearmsAndReadsIt pins A.2′ of the design: an operator
// purge record of exactly the extent 10..14 of an unknown work row is captured as nothing new (the
// key exists), but it is a sound newer bound of that extent: the re-arm moves the row back to
// waiting from the purge's bound F, the receipt window from F is complete, and the receipt at copy
// 12 is read once. The re-arm marks no open head owed, since the row was not covered.
// Mutant: recoverLoss without its re-arm (the row stays unknown and nothing is read; fails).
func TestAnOperatorPurgeOfAnUnknownRangesExtentRearmsAndReadsIt(t *testing.T) {
	t.Parallel()
	rig := newLaneRepairRig(t)
	rig.receive(laneRepairDebt{checkRun: 91, delivery: "lost-12", rawSeq: 12})
	lane := &world{t: t, pool: rig.pool}
	lane.issue("GVUP-64")
	lane.exec(`insert into pull_request_heads (repo, number, head_sha, state, issue_key) values ($1, 64, $2, 'open', 'GVUP-64')`, testRepo, headSHA(64))
	now := time.Now().UTC().Truncate(time.Microsecond)
	t0, t1 := rig.from.Add(-time.Hour), now.Add(time.Hour)
	at := t1.Add(time.Hour)
	rig.exec(`insert into ci_event_gaps (stream_epoch,first_seq,last_seq,gap_from,gap_to,counted_at,unmeasured)
		values ($1,10,14,$2,$3,$3,false)`, rig.epoch, t0, t1)
	rig.exec(`insert into ci_event_gaps (stream_epoch,first_seq,last_seq,gap_from,gap_to,closed_at,operator_purge,unmeasured)
		values ($1,10,14,$2,$3,$3,true,false)`, rig.epoch, rig.from, at)
	rig.exec(`insert into ci_loss_recovery (stream_epoch,first_seq,last_seq,retained_through,earliest_at,observed_at,phase,unknown_reason)
		values ($1,10,14,14,$2,$3,'unknown','receipt_window_incomplete')`, rig.epoch, t0, t1)

	if r := rig.row(10, 14); !r.found || r.phase != "unknown" || !r.earliest.Equal(t0) {
		t.Fatalf("before the pass the work row 10..14 is %+v, want unknown from %v", r, t0)
	}
	if n := rig.count(`select count(*) from ci_event_gaps where stream_epoch = $1 and first_seq = 10 and last_seq = 14 and operator_purge
		and gap_from = $2`, rig.epoch, rig.from); n != 1 {
		t.Fatalf("before the pass %d operator rows name 10..14 from %v, want one", n, rig.from)
	}
	lane.exec(`delete from check_states_owed`)

	if err := rig.pass(t.Context()); err != nil {
		t.Fatalf("the repair pass: %v", err)
	}
	if r := rig.row(10, 14); r.phase != "ready" || !r.earliest.Equal(rig.from) {
		t.Errorf("after the pass the work row 10..14 is %+v, want ready from the purge's bound %v", r, rig.from)
	}
	if got := rig.reads.Load(); got != 1 {
		t.Errorf("the pass sent %d GitHub object reads, want the one of check run 91", got)
	}
	if n := lane.owed("GVUP-64"); n != 0 {
		t.Errorf("the pass marked the open head owed %d times; the re-armed row was not covered, so want none", n)
	}
}

// TestARepairPassWritesNothingWhileANewerWriterHoldsTheCopyLane pins the repair's writer fence: a
// repair pass while a writer of generation 2 holds the copy lane on a live duty hold answers
// ErrCILaneHeldByNewerWriter and writes nothing: no work row is captured, none is re-armed, no
// debt is claimed and GitHub is not asked. Control: once the hold lapses the next pass captures
// 11..14, re-arms 10..14 and reads the receipt once.
// Mutant: recoverLoss without takeCILane (the first pass captures, re-arms and reads; fails).
func TestARepairPassWritesNothingWhileANewerWriterHoldsTheCopyLane(t *testing.T) {
	t.Parallel()
	rig := newLaneRepairRig(t)
	rig.receive(laneRepairDebt{checkRun: 91, delivery: "lost-12", rawSeq: 12})
	now := time.Now().UTC().Truncate(time.Microsecond)
	t0, t1 := rig.from.Add(-time.Hour), now.Add(time.Hour)
	at := t1.Add(time.Hour)
	rig.exec(`insert into ci_event_gaps (stream_epoch,first_seq,last_seq,gap_from,gap_to,counted_at,unmeasured)
		values ($1,10,14,$2,$3,$3,false)`, rig.epoch, t0, t1)
	rig.exec(`insert into ci_event_gaps (stream_epoch,first_seq,last_seq,gap_from,gap_to,closed_at,operator_purge,unmeasured)
		values ($1,10,14,$2,$3,$3,true,false), ($1,11,14,$2,$3,$3,true,false)`, rig.epoch, rig.from, at)
	rig.exec(`insert into ci_loss_recovery (stream_epoch,first_seq,last_seq,retained_through,earliest_at,observed_at,phase,unknown_reason)
		values ($1,10,14,14,$2,$3,'unknown','receipt_window_incomplete')`, rig.epoch, t0, t1)
	const hold = "ci-lane-writer-fence"
	rig.exec(`with hold as (
			insert into duty_holds (name, holder, expires_at) values ($1, gen_random_uuid(), now() + interval '1 hour')
			returning name, holder
		)
		insert into ci_lane_writers (lane, generation, writer, holder, hold_name, taken_at)
		select $2, $3, $4, holder, name, now() from hold`, hold, bus.DispatchCICopiesPosition, CILaneGeneration+1, CILaneIntake)

	if err := rig.pass(t.Context()); !errors.Is(err, ErrCILaneHeldByNewerWriter) {
		t.Fatalf("a repair pass under a live hold of generation 2 answered %v, want ErrCILaneHeldByNewerWriter", err)
	}
	if r := rig.row(11, 14); r.found {
		t.Errorf("the refused pass captured the work row 11..14: %+v", r)
	}
	if r := rig.row(10, 14); r.phase != "unknown" || !r.earliest.Equal(t0) {
		t.Errorf("the refused pass changed the work row 10..14 to %+v, want it unknown from %v", r, t0)
	}
	if got := laneRepairClaimed(t, rig.pool, "lost-12"); got != 0 {
		t.Errorf("the refused pass claimed the debt of lost-12 through %d", got)
	}
	if got := rig.requests.Load(); got != 0 {
		t.Errorf("the refused pass sent %d GitHub requests, want none", got)
	}
	var generation int64
	var writer string
	if err := rig.pool.QueryRow(t.Context(), `select generation, writer from ci_lane_writers where lane = $1`, bus.DispatchCICopiesPosition).
		Scan(&generation, &writer); err != nil || generation != CILaneGeneration+1 || writer != CILaneIntake {
		t.Errorf("after the refused pass the lane's writer record is %s at generation %d (%v), want the intake's at %d", writer, generation, err, CILaneGeneration+1)
	}

	rig.exec(`update duty_holds set expires_at = now() - interval '1 second' where name = $1`, hold)
	if err := rig.pass(t.Context()); err != nil {
		t.Fatalf("a repair pass once the hold lapsed: %v", err)
	}
	if r := rig.row(11, 14); !r.found || !r.earliest.Equal(rig.from) {
		t.Errorf("once the hold lapsed the pass left the work row 11..14 at %+v, want it captured from %v", r, rig.from)
	}
	if r := rig.row(10, 14); r.phase == "unknown" || !r.earliest.Equal(rig.from) {
		t.Errorf("once the hold lapsed the pass left the work row 10..14 at %+v, want it re-armed from %v", r, rig.from)
	}
	if got := rig.reads.Load(); got != 1 {
		t.Errorf("once the hold lapsed the pass sent %d GitHub object reads, want one", got)
	}
}

// TestACapturedPurgeTakesTheNewestBoundOfItsExtent pins R-1 of the design: two operator purge
// records of the extent 11..14, the older bound F1 first in id order, capture one work row from the
// newest first-copy time F2 and the latest inspection time, which come from different records.
// Mutant: one work row per record in id order with no grouping (earliest F1; fails).
func TestACapturedPurgeTakesTheNewestBoundOfItsExtent(t *testing.T) {
	t.Parallel()
	pool := storetest.Open(t).Pool
	now := time.Now().UTC().Truncate(time.Microsecond)
	f1, f2 := now.Add(-3*time.Hour), now.Add(-2*time.Hour)
	inspectedEarly, inspectedLate := now.Add(-90*time.Minute), now.Add(-time.Hour)
	laneRepairExec(t, pool, `insert into ci_event_gaps (stream_epoch,first_seq,last_seq,gap_from,gap_to,closed_at,operator_purge,unmeasured)
		values (7,11,14,$1,$2,$2,true,false)`, f1, inspectedLate)
	laneRepairExec(t, pool, `insert into ci_event_gaps (stream_epoch,first_seq,last_seq,gap_from,gap_to,closed_at,operator_purge,unmeasured)
		values (7,11,14,$1,$2,$2,true,false)`, f2, inspectedEarly)
	step := &RepairStep{Pool: pool}
	if err := step.captureRecordedPurges(t.Context(), bus.NotificationStreamState{Epoch: 7, FirstSeq: 15, LastSeq: 20, Now: now}); err != nil {
		t.Fatalf("capture the recorded purges: %v", err)
	}
	var rows int
	if err := pool.QueryRow(t.Context(), `select count(*) from ci_loss_recovery where stream_epoch = 7`).Scan(&rows); err != nil || rows != 1 {
		t.Fatalf("the capture wrote %d work rows (%v), want one for the extent 11..14", rows, err)
	}
	if r := laneRepairRow(t, pool, 7, 11, 14); r.phase != "waiting" || !r.earliest.Equal(f2) || !r.observed.Equal(inspectedLate) {
		t.Errorf("the captured work row is %+v, want waiting from the newest bound %v, observed %v", r, f2, inspectedLate)
	}
	var requestBound time.Time
	var requestWatermark int64
	if err := pool.QueryRow(t.Context(), `select request_earliest_at, request_retained_through
		from ci_loss_recovery where stream_epoch=7`).Scan(&requestBound, &requestWatermark); err != nil {
		t.Fatal(err)
	}
	if !requestBound.Equal(f1) || requestWatermark != 20 {
		t.Errorf("request authority starts from %v and reaches copy %d, want the first purge bound %v and copy 20", requestBound, requestWatermark, f1)
	}
}

// TestAStaleRearmLosesToACoverCommittedFirst pins R-2 of the design: the re-arm judges the rows it
// holds locked again after the lock. Connection A proves the receipt coverage of the waiting range
// 10..14 through X, past the newer bound F an operator purge record names, and holds its
// transaction open; connection B's re-arm waits on A's backend (pg_blocking_pids); once A commits,
// B re-arms nothing: the range stays ready at X, and only A's cover marked the open head owed.
// Variant: a cover through X' before F does not reach the bound, so the re-arm moves the covered
// range back to waiting from F, clears its coverage and marks the open head owed.
// Mutant: the re-arm as one update joined to a snapshot of the candidates, with its guards on that
// snapshot and no lock step (B clears the coverage A committed; fails).
func TestAStaleRearmLosesToACoverCommittedFirst(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	pool := database.Pool
	activatedLongAgo(t, pool)
	lane := &world{t: t, pool: pool}
	ctx := t.Context()
	lane.issue("GVUP-63")
	lane.exec(`insert into pull_request_heads (repo, number, head_sha, state, issue_key) values ($1, 63, $2, 'open', 'GVUP-63')`, testRepo, headSHA(63))
	now := time.Now().UTC().Truncate(time.Microsecond)
	t0 := now.Add(-2 * time.Hour)
	observed, bound := t0.Add(10*time.Minute), t0.Add(30*time.Minute)
	receipts := now.Add(-3 * time.Hour).UnixMicro()
	coverage := func(at time.Time) receiptCoverage {
		return receiptCoverage{stream: bus.NotificationStreamState{Epoch: receipts, FirstSeq: 1, LastSeq: 1, Now: at}, caughtUp: true, coveredAt: at}
	}
	work := func(first, last int64) int64 {
		t.Helper()
		id := laneRepairInsert(t, pool, `insert into ci_loss_recovery (stream_epoch,first_seq,last_seq,retained_through,earliest_at,observed_at,phase)
			values (701,$1,$2,$2,$3,$4,'waiting') returning id`, first, last, t0, observed)
		laneRepairExec(t, pool, `insert into ci_event_gaps (stream_epoch,first_seq,last_seq,gap_from,gap_to,closed_at,operator_purge,unmeasured)
			values (701,$1,$2,$3,$4,$4,true,false)`, first, last, bound, now)
		return id
	}
	id := work(10, 14)
	lane.exec(`delete from check_states_owed`)

	covered := bound.Add(10 * time.Minute)
	pause := newLaneRepairPause(func(sql string) bool { return sql == "commit" }, true)
	covering := &RepairStep{Pool: laneRepairPaused(t, pool, pause)}
	coverDone := make(chan error, 1)
	go func() {
		_, err := covering.dedicatedReceiptsReady(ctx, lossCursor{id: id, epoch: 701, first: 10, last: 14, earliest: t0, phase: "waiting"}, coverage(covered))
		coverDone <- err
	}()
	coverPID := laneRepairReached(t, pause, "the cover", coverDone)
	record := newLaneRepairPause(func(sql string) bool { return strings.Contains(sql, "ci_loss_bound(") }, false)
	rearming := &RepairStep{Pool: laneRepairPaused(t, pool, record)}
	rearmDone := make(chan error, 1)
	go func() { rearmDone <- rearming.rearmLossBounds(ctx) }()
	rearmPID := laneRepairReached(t, record, "the re-arm", rearmDone)
	if err, early := storetest.WaitForQueuedBehindBackend(t, database, coverPID, rearmPID, rearmDone); early {
		t.Fatalf("the re-arm (backend %d) answered %v before it waited on the cover's open transaction (backend %d)", rearmPID, err, coverPID)
	}
	pause.letGo()
	if err := testwait.Receive(t, "the cover to commit", coverDone); err != nil {
		t.Fatalf("the cover: %v", err)
	}
	if err := testwait.Receive(t, "the re-arm to answer once the cover committed", rearmDone); err != nil {
		t.Fatalf("the re-arm: %v", err)
	}
	if r := laneRepairRow(t, pool, 701, 10, 14); r.phase != "ready" || !sameTime(r.covered, covered) || !r.earliest.Equal(t0) {
		t.Errorf("after a re-arm that waited on a cover through %v the range is %+v, want it ready, covered through %v, from %v", covered, r, covered, t0)
	}
	if n := lane.owed("GVUP-63"); n != 1 {
		t.Errorf("the open head was marked owed %d times, want once, by the cover alone", n)
	}

	id = work(20, 24)
	short := bound.Add(-5 * time.Minute)
	if ready, err := (&RepairStep{Pool: pool}).dedicatedReceiptsReady(ctx, lossCursor{id: id, epoch: 701, first: 20, last: 24, earliest: t0, phase: "waiting"}, coverage(short)); err != nil || !ready {
		t.Fatalf("cover the range 20..24 through %v: ready=%t, %v", short, ready, err)
	}
	lane.exec(`delete from check_states_owed`)
	if err := (&RepairStep{Pool: pool}).rearmLossBounds(ctx); err != nil {
		t.Fatalf("re-arm the range covered before its newer bound: %v", err)
	}
	if r := laneRepairRow(t, pool, 701, 20, 24); r.phase != "waiting" || !r.earliest.Equal(bound) || r.covered != nil || r.coveredEpoch != 0 {
		t.Errorf("a range covered through %v, before its newer bound %v, is %+v after the re-arm; want waiting from the bound with no coverage", short, bound, r)
	}
	if lane.owed("GVUP-63") == 0 {
		t.Errorf("the re-arm moved a covered range and marked no open head owed")
	}
	if r := laneRepairRow(t, pool, 701, 10, 14); r.phase != "ready" || !sameTime(r.covered, covered) {
		t.Errorf("the second re-arm changed the range 10..14 covered past its bound: %+v", r)
	}
}

// TestTheRearmRaisesAPurgeCapturedInTheSamePass distinguishes a newer receipt-coverage bound
// from the purge's original request bound. The pass re-arms after capture, so the newer bound
// enables receipt coverage. The repair can read only if the old bound is in the receipt window.
func TestTheRearmRaisesAPurgeCapturedInTheSamePass(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name      string
		offset    time.Duration
		wantReads int32
	}{
		{"purge before the receipt epoch", -time.Hour, 0},
		{"purge inside the receipt epoch", 0, 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newLaneRepairRig(t)
			rig.receive(laneRepairDebt{checkRun: 91, delivery: "lost-12", rawSeq: 12})
			now := time.Now().UTC().Truncate(time.Microsecond)
			older, newer := rig.from.Add(row.offset), rig.from.Add(time.Microsecond)
			rig.exec(`insert into ci_event_gaps (stream_epoch,first_seq,last_seq,gap_from,gap_to,closed_at,operator_purge,unmeasured)
				values ($1,11,14,$2,$3,$3,true,false)`, rig.epoch, older, now)
			rig.exec(`insert into ci_event_gaps (stream_epoch,first_seq,last_seq,gap_from,gap_to,counted_at,unmeasured,reason)
				values ($1,11,14,$2,$3,$3,false,$4)`, rig.epoch, newer, now, CIGapMetadataPrefix)
			if r := rig.row(11, 14); r.found {
				t.Fatalf("before the pass a work row 11..14 exists: %+v", r)
			}

			if err := rig.pass(t.Context()); err != nil {
				t.Fatalf("the repair pass: %v", err)
			}
			if r := rig.row(11, 14); r.phase != "ready" || !r.earliest.Equal(newer) || r.covered == nil {
				t.Errorf("after the pass the work row 11..14 is %+v, want coverage under the newer bound %v", r, newer)
			}
			if got := rig.reads.Load(); got != row.wantReads {
				t.Errorf("the purge with original bound %v sent %d GitHub object reads, want %d", older, got, row.wantReads)
			}
			if charged := rig.requests.Load(); charged != row.wantReads*3 {
				t.Errorf("the purge with original bound %v sent %d total HTTP requests, want %d", older, charged, row.wantReads*3)
			}
		})
	}
}

// TestAClaimHoldsOnlyWhileItsOwnRangeIsReadyUnderItsBound pins R-4 of the design: a prefix claim
// takes its authorizing range for share. Connection 2 re-arms the ready range 10..14 and holds its
// transaction; connection 1's claim of the aged debt at copy 12 under 10..14's authority waits on
// connection 2's backend, and once the re-arm commits it claims nothing. The overlapping range
// 12..20, still ready, does not authorize the claim made under 10..14; a claim under 12..20's own
// authority takes the debt. A debt at copy 5 falls outside both ranges and cannot be claimed.
// Mutant: the authorizing range read without for share (the claim does not wait and claims under
// a range the re-arm moved; fails).
func TestAClaimHoldsOnlyWhileItsOwnRangeIsReadyUnderItsBound(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	pool := database.Pool
	ctx := t.Context()
	now := time.Now().UTC().Truncate(time.Microsecond)
	t0 := now.Add(-2 * time.Hour)
	laneRepairExec(t, pool, `insert into ci_event_positions (durable,worker,stream_epoch,last_applied_seq,last_applied_published_at,last_commit_at)
		values ($1,0,701,20,now(),now())`, bus.DispatchCICopiesPosition)
	for _, r := range applyCommitted(t, pool, NewRegistry(), splitReceipt(t, 91, "aged-12", 701, 12, 1, 900),
		splitReceipt(t, 93, "below-first-5", 701, 5, 2, 900)) {
		if r.Refused != "" || r.Parked != "" || len(r.Applied) != 1 {
			t.Fatalf("commit a receipt: %+v", r)
		}
	}
	own := laneRepairInsert(t, pool, `insert into ci_loss_recovery
		(stream_epoch,first_seq,last_seq,retained_through,earliest_at,observed_at,phase,receipt_covered_at,receipt_covered_epoch,
		 request_retained_through,request_earliest_at,request_receipt_covered_at,request_receipt_covered_epoch,request_phase)
		values (701,10,14,14,$1,$2,'ready',$3,900,14,$1,$3,900,'ready') returning id`, t0, t0.Add(2*time.Minute), t0.Add(time.Minute))
	overlapping := laneRepairInsert(t, pool, `insert into ci_loss_recovery
		(stream_epoch,first_seq,last_seq,retained_through,earliest_at,observed_at,phase,
		 request_retained_through,request_earliest_at,request_receipt_covered_at,request_receipt_covered_epoch,request_phase)
		values (701,12,20,20,$1,$2,'ready',20,$1,$2,900,'ready') returning id`, t0, t0.Add(2*time.Minute))
	laneRepairExec(t, pool, `insert into ci_event_gaps (stream_epoch,first_seq,last_seq,gap_from,gap_to,closed_at,operator_purge,unmeasured)
		values (701,10,14,$1,$2,$2,true,false)`, t0.Add(30*time.Minute), now)
	publisher := &lanerepair.Publisher{RawStream: cievidence.CopiesStream}
	step := &RepairStep{Pool: pool, Publisher: publisher}
	page, err := step.receiptPage(ctx, 701, 1, 20, lossPosition{}, 10)
	if err != nil || len(page) != 2 || page[0].delivery != "below-first-5" || page[1].delivery != "aged-12" {
		t.Fatalf("the receipt page of 1..20 is %+v (%v), want the debts at copies 5 and 12", page, err)
	}
	ownAuthority := lossAuthority{id: own, earliest: t0, requestEarliest: &t0}
	overlappingAuthority := lossAuthority{id: overlapping, earliest: t0, requestEarliest: &t0}
	below, aged := page[0].receiptDebt, page[1].receiptDebt
	type claimAnswer struct {
		claimed bool
		err     error
	}
	claim := func(s *RepairStep, d receiptDebt, through int64, auth lossAuthority) claimAnswer {
		claimed, err := s.claimExpiredReceipt(ctx, d, through, false, auth)
		return claimAnswer{claimed, err}
	}

	pause := newLaneRepairPause(func(sql string) bool { return sql == "commit" }, true)
	rearming := &RepairStep{Pool: laneRepairPaused(t, pool, pause)}
	rearmDone := make(chan error, 1)
	go func() { rearmDone <- rearming.rearmLossBounds(ctx) }()
	rearmPID := laneRepairReached(t, pause, "the re-arm", rearmDone)
	record := newLaneRepairPause(func(sql string) bool { return strings.Contains(sql, "with authorizing as materialized") }, false)
	claiming := &RepairStep{Pool: laneRepairPaused(t, pool, record), Publisher: publisher}
	claimDone := make(chan claimAnswer, 1)
	go func() { claimDone <- claim(claiming, aged, 14, ownAuthority) }()
	claimPID := laneRepairReached(t, record, "the claim", claimDone)
	if answer, early := storetest.WaitForQueuedBehindBackend(t, database, rearmPID, claimPID, claimDone); early {
		t.Fatalf("the claim (backend %d) answered %+v before it waited on the re-arm's open transaction (backend %d)", claimPID, answer, rearmPID)
	}
	pause.letGo()
	if err := testwait.Receive(t, "the re-arm to commit", rearmDone); err != nil {
		t.Fatalf("the re-arm: %v", err)
	}
	if answer := testwait.Receive(t, "the claim to answer once the re-arm committed", claimDone); answer.err != nil || answer.claimed {
		t.Errorf("the claim under 10..14's authority, once the re-arm committed, answered %+v; want no claim", answer)
	}
	if r := laneRepairRow(t, pool, 701, 10, 14); r.phase != "waiting" {
		t.Fatalf("the re-arm left 10..14 at %+v, want waiting", r)
	}
	if got := laneRepairClaimed(t, pool, "aged-12"); got != 0 {
		t.Errorf("the debt at copy 12 is claimed through %d under a range the re-arm moved", got)
	}

	if answer := claim(step, aged, 14, ownAuthority); answer.err != nil || answer.claimed {
		t.Errorf("a claim under 10..14's authority while 12..20 is still ready answered %+v; want no claim", answer)
	}
	if answer := claim(step, aged, 20, overlappingAuthority); answer.err != nil || !answer.claimed {
		t.Errorf("a claim under 12..20's own authority answered %+v; want the claim", answer)
	}
	if got := laneRepairClaimed(t, pool, "aged-12"); got != 20 {
		t.Errorf("the debt at copy 12 is claimed through %d, want 20", got)
	}
	if answer := claim(step, below, 20, overlappingAuthority); answer.err != nil || answer.claimed {
		t.Errorf("a claim of the debt at copy 5 under 12..20's authority answered %+v; want no claim", answer)
	}
	if got := laneRepairClaimed(t, pool, "below-first-5"); got != 0 {
		t.Errorf("the debt at copy 5 is claimed through %d, want no claim", got)
	}
}

// TestAnInteriorClaimWithNoAuthorityStillTakesItsRange pins the other side of R-4: the interior
// scan names no work range, so its claim passes the authority gate on `interior` alone and takes
// the debt. Two controls in the same test keep the gate live: a prefix claim of the same kind with
// no authority takes nothing, and a prefix claim under a range that is not ready takes nothing,
// while the same claim under that range once it is ready takes the debt.
// Mutant: the authority gate admitting every claim (the two refusals claim; fails). Mutant: the
// gate reading `not interior` where it reads `interior` (the interior claim takes nothing; fails).
func TestAnInteriorClaimWithNoAuthorityStillTakesItsRange(t *testing.T) {
	t.Parallel()
	pool := storetest.Open(t).Pool
	ctx := t.Context()
	now := time.Now().UTC().Truncate(time.Microsecond)
	t0 := now.Add(-2 * time.Hour)
	laneRepairExec(t, pool, `insert into ci_event_positions (durable,worker,stream_epoch,last_applied_seq,last_applied_published_at,last_commit_at)
		values ($1,0,701,20,now(),now())`, bus.DispatchCICopiesPosition)
	// The interior debt's receipt sequence is above its copy sequence: the claim's uncovered check
	// asks for that on the interior path alone.
	for _, r := range applyCommitted(t, pool, NewRegistry(), splitReceipt(t, 91, "prefix-12", 701, 12, 1, 900),
		splitReceipt(t, 94, "interior-5", 701, 5, 9, 900)) {
		if r.Refused != "" || r.Parked != "" || len(r.Applied) != 1 {
			t.Fatalf("commit a receipt: %+v", r)
		}
	}
	waiting := laneRepairInsert(t, pool, `insert into ci_loss_recovery
		(stream_epoch,first_seq,last_seq,retained_through,earliest_at,observed_at,phase,request_retained_through,request_earliest_at)
		values (701,10,20,20,$1,$2,'ready',20,$1) returning id`, t0, t0.Add(2*time.Minute))
	ready := laneRepairInsert(t, pool, `insert into ci_loss_recovery
		(stream_epoch,first_seq,last_seq,retained_through,earliest_at,observed_at,phase)
		values (701,10,14,14,$1,$2,'ready') returning id`, t0, t0.Add(2*time.Minute))
	publisher := &lanerepair.Publisher{RawStream: cievidence.CopiesStream}
	step := &RepairStep{Pool: pool, Publisher: publisher}
	page, err := step.receiptPage(ctx, 701, 1, 20, lossPosition{}, 10)
	if err != nil || len(page) != 2 || page[0].delivery != "interior-5" || page[1].delivery != "prefix-12" {
		t.Fatalf("the receipt page of 1..20 is %+v (%v), want the debts at copies 5 and 12", page, err)
	}
	interior, prefix := page[0].receiptDebt, page[1].receiptDebt

	if claimed, err := step.claimExpiredReceipt(ctx, interior, 20, true, lossAuthority{}); err != nil || !claimed {
		t.Errorf("the interior claim of the debt at copy 5 under no authority answered %t, %v; want the claim", claimed, err)
	}
	if got := laneRepairClaimed(t, pool, "interior-5"); got != 20 {
		t.Errorf("the debt at copy 5 is claimed through %d, want 20", got)
	}
	if claimed, err := step.claimExpiredReceipt(ctx, prefix, 14, false, lossAuthority{}); err != nil || claimed {
		t.Errorf("control: a prefix claim of the debt at copy 12 under no authority answered %t, %v; want no claim", claimed, err)
	}
	if claimed, err := step.claimExpiredReceipt(ctx, prefix, 20, false,
		lossAuthority{id: waiting, earliest: t0, requestEarliest: &t0}); err != nil || claimed {
		t.Errorf("control: a prefix claim under a range that is not ready answered %t, %v; want no claim", claimed, err)
	}
	if got := laneRepairClaimed(t, pool, "prefix-12"); got != 0 {
		t.Errorf("the debt at copy 12 is claimed through %d under no ready range of its own", got)
	}
	authority := lossAuthority{id: ready, earliest: t0, requestEarliest: &t0}
	if claimed, err := step.claimExpiredReceipt(ctx, prefix, 14, false, authority); err != nil || claimed {
		t.Errorf("a ready range without request authority claimed=%t, err=%v, want no claim", claimed, err)
	}
	laneRepairExec(t, pool, `update ci_loss_recovery set phase='unknown', request_retained_through=14, request_earliest_at=$2,
		request_phase='ready', request_receipt_covered_epoch=900 where id=$1`, ready, t0)
	if claimed, err := step.claimExpiredReceipt(ctx, prefix, 14, false, authority); err != nil || claimed {
		t.Fatalf("a prefix claim without a checked request window answered %t, %v; want no claim", claimed, err)
	}
	laneRepairExec(t, pool, `update ci_loss_recovery set request_receipt_covered_at=$2 where id=$1`, ready, now)
	if claimed, err := step.claimExpiredReceipt(ctx, prefix, 14, false, authority); err != nil || !claimed {
		t.Errorf("control: a prefix claim under its own ready range answered %t, %v; want the claim", claimed, err)
	}
	if got := laneRepairClaimed(t, pool, "prefix-12"); got != 14 {
		t.Errorf("the debt at copy 12 is claimed through %d, want 14", got)
	}
}

// TestAnUnknownWindowOfAnotherExtentIsANewRowWithoutASecondLogLine pins R-5 of the design: work
// rows have exact keys. An incomplete receipt window captured unknown for 10..12 and then for
// 10..14 (same first copy, same reason) leaves two work rows, and only the first capture reports
// CIReceiptWindowIncomplete, so the caller writes one ERROR line. It holds on the legacy lane
// (CaptureCILoss) and on the copy lane (CaptureCILossRange).
// Mutant: every unknown capture of an incomplete window reports it (two ERROR lines; fails).
func TestAnUnknownWindowOfAnotherExtentIsANewRowWithoutASecondLogLine(t *testing.T) {
	t.Parallel()
	pool := storetest.Open(t).Pool
	ctx := t.Context()
	now := time.Now().UTC().Truncate(time.Microsecond)
	old := now.Add(-contracts.GitHubCIReceiptTTL - time.Hour)
	extents := func(epoch int64) []string {
		t.Helper()
		rows, err := pool.Query(ctx, `select first_seq, last_seq, phase from ci_loss_recovery where stream_epoch = $1 order by first_seq, last_seq`, epoch)
		if err != nil {
			t.Fatal(err)
		}
		got, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (string, error) {
			var first, last int64
			var phase string
			err := row.Scan(&first, &last, &phase)
			return fmt.Sprintf("%d..%d %s", first, last, phase), err
		})
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	want := []string{"10..12 unknown", "10..14 unknown"}
	wantReported := []string{CIReceiptWindowIncomplete, ""}

	var legacy []string
	for _, firstSeq := range []uint64{13, 15} {
		if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
			unknown, err := CaptureCILoss(ctx, tx, bus.DispatchCIDurable, 701, 9, old,
				bus.NotificationStreamState{Epoch: 701, FirstSeq: firstSeq, LastSeq: 20, Now: now})
			legacy = append(legacy, unknown)
			return err
		}); err != nil {
			t.Fatalf("capture the legacy lane's loss before %d: %v", firstSeq, err)
		}
	}
	if got := extents(701); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("the legacy lane's work rows are %v, want %v", got, want)
	}
	if fmt.Sprint(legacy) != fmt.Sprint(wantReported) {
		t.Errorf("the legacy lane's captures reported %q, want %q: one ERROR line", legacy, wantReported)
	}

	var copyLane []string
	for _, last := range []uint64{12, 14} {
		if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
			unknown, err := CaptureCILossRange(ctx, tx, CILossObservation{Epoch: 702, First: 10, Last: last, RetainedThrough: 20,
				Earliest: old, Observed: now, Now: now})
			copyLane = append(copyLane, unknown)
			return err
		}); err != nil {
			t.Fatalf("capture the copy lane's loss 10..%d: %v", last, err)
		}
	}
	if got := extents(702); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("the copy lane's work rows are %v, want %v", got, want)
	}
	if fmt.Sprint(copyLane) != fmt.Sprint(wantReported) {
		t.Errorf("the copy lane's captures reported %q, want %q: one ERROR line", copyLane, wantReported)
	}
}

// TestAScanThatPagedBeforeARearmChangesNothing pins R-8 of the design: the final update of a scan
// holds only while the range keeps the bound the scan paged under. Pass A pages the ready range
// 10..14 at a zero cursor and finds no receipt, past observed + TTL, so it would finish the range;
// it stops before its final update. Connection B re-arms the range from a newer bound F, and pass C
// makes it ready again at the same cursor. Resumed, A's update changes nothing: the range stays
// ready from F. Control: the range 20..24 with no newer bound, which the same pass A pages next,
// finishes. No tuning hook stops a pass before its final update; the seam is a query tracer on
// pass A's pool, stopping the statement that sets after_raw.
// Mutant: the final update without its earliest_at guard (A finishes the re-armed range; fails).
func TestAScanThatPagedBeforeARearmChangesNothing(t *testing.T) {
	t.Parallel()
	pool := storetest.Open(t).Pool
	ctx := t.Context()
	now := time.Now().UTC().Truncate(time.Microsecond)
	t0 := now.Add(-2 * time.Hour)
	observed, bound := t0.Add(10*time.Minute), t0.Add(30*time.Minute)
	id := laneRepairInsert(t, pool, `insert into ci_loss_recovery (stream_epoch,first_seq,last_seq,retained_through,earliest_at,observed_at,phase)
		values (701,10,14,14,$1,$2,'ready') returning id`, t0, observed)
	laneRepairInsert(t, pool, `insert into ci_loss_recovery (stream_epoch,first_seq,last_seq,retained_through,earliest_at,observed_at,phase)
		values (701,20,24,24,$1,$2,'ready') returning id`, t0, observed)
	cursors := laneRepairCursors(t, pool)
	if len(cursors) != 2 || cursors[0].id != id {
		t.Fatalf("pending work rows %+v, want 10..14 then 20..24", cursors)
	}
	pause := newLaneRepairPause(func(sql string) bool { return strings.Contains(sql, "set after_raw=$2") }, true)
	scanning := &RepairStep{Pool: laneRepairPaused(t, pool, pause), Publisher: &lanerepair.Publisher{RawStream: bus.Stream}}
	scanDone := make(chan error, 1)
	go func() {
		scanDone <- scanning.recoverPrefixes(ctx, cursors, bus.NotificationStreamState{Epoch: 701, FirstSeq: 15, LastSeq: 30,
			Now: observed.Add(contracts.GitHubCIReceiptTTL + time.Minute)}, lossReceiptScanLimit, 10, map[lanerepair.Object]bool{}, true)
	}()
	laneRepairReached(t, pause, "pass A", scanDone)

	laneRepairExec(t, pool, `insert into ci_event_gaps (stream_epoch,first_seq,last_seq,gap_from,gap_to,closed_at,operator_purge,unmeasured)
		values (701,10,14,$1,$2,$2,true,false)`, bound, now)
	step := &RepairStep{Pool: pool}
	if err := step.rearmLossBounds(ctx); err != nil {
		t.Fatalf("connection B's re-arm: %v", err)
	}
	if r := laneRepairRow(t, pool, 701, 10, 14); r.phase != "waiting" || !r.earliest.Equal(bound) {
		t.Fatalf("connection B's re-arm left the range at %+v, want waiting from %v", r, bound)
	}
	if ready, err := step.markLossReady(ctx, lossCursor{id: id}); err != nil || !ready {
		t.Fatalf("pass C's ready: %t, %v", ready, err)
	}
	if r := laneRepairRow(t, pool, 701, 10, 14); r.phase != "ready" || r.after != (lossPosition{}) || !r.earliest.Equal(bound) {
		t.Fatalf("pass C left the range at %+v, want ready at the zero cursor from %v", r, bound)
	}
	pause.letGo()
	if err := testwait.Receive(t, "pass A to end", scanDone); err != nil {
		t.Fatalf("pass A: %v", err)
	}
	if r := laneRepairRow(t, pool, 701, 10, 14); r.phase != "ready" || !r.earliest.Equal(bound) {
		t.Errorf("pass A, which paged before the re-arm, left the range at %+v; want it ready from %v", r, bound)
	}
	if r := laneRepairRow(t, pool, 701, 20, 24); r.phase != "finished" {
		t.Errorf("pass A left the range 20..24, with no newer bound, at %+v; want it finished", r)
	}
}

// TestARearmBehindAHeldRowFailsAtTheRoleDefaultAndChangesNothing pins T-1 of the design: under
// storetest's 200 ms role default, another connection holds the work row a for update past it; the
// re-arm, which locks its candidates in id order, takes b and fails with 57014 waiting for a, and
// neither a nor b changes. Once the holder lets go, the next re-arm moves both.
// Mutant: the re-arm skips locked candidates (it re-arms b and answers nil; fails).
//
//nolint:paralleltest // it runs the re-arm under the 200 ms role default storetest.SetRoleDefault sets, a wall-clock bound parallel tests' load could push past.
func TestARearmBehindAHeldRowFailsAtTheRoleDefaultAndChangesNothing(t *testing.T) {
	database := storetest.Open(t)
	ctx := t.Context()
	now := time.Now().UTC().Truncate(time.Microsecond)
	t0 := now.Add(-2 * time.Hour)
	bound := t0.Add(30 * time.Minute)
	storetest.SetRoleDefault(t, database, storetest.LockWaitRoleDefault)
	slow := storetest.SingleConnection(t, database)
	if d := storetest.StatementTimeoutIn(t, slow.Pool, "on the re-arm's connection"); d != storetest.LockWaitRoleDefault {
		t.Fatalf("the re-arm's connection starts at statement_timeout %s, want the role's default %s, or this test reads nothing", d, storetest.LockWaitRoleDefault)
	}
	step := &RepairStep{Pool: slow.Pool}
	if err := step.rearmLossBounds(ctx); err != nil {
		t.Fatalf("warm the re-arm's connection: %v", err)
	}
	candidate := func(first, last int64) int64 {
		t.Helper()
		id := laneRepairInsert(t, database.Pool, `insert into ci_loss_recovery (stream_epoch,first_seq,last_seq,retained_through,earliest_at,observed_at,phase)
			values (701,$1,$2,$2,$3,$3,'waiting') returning id`, first, last, t0)
		laneRepairExec(t, database.Pool, `insert into ci_event_gaps (stream_epoch,first_seq,last_seq,gap_from,gap_to,closed_at,operator_purge,unmeasured)
			values (701,$1,$2,$3,$4,$4,true,false)`, first, last, bound, now)
		return id
	}
	candidate(10, 14)
	a := candidate(20, 24)
	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = holder.Rollback(context.Background()) })
	if _, err := holder.Exec(ctx, `select id from ci_loss_recovery where id = $1 for update`, a); err != nil {
		t.Fatalf("hold the work row a: %v", err)
	}

	if err := step.rearmLossBounds(ctx); !laneRepairTimedOut(err) {
		t.Fatalf("the re-arm behind the held row a answered %v, want the statement_timeout cancel 57014", err)
	}
	for _, first := range []int64{10, 20} {
		if r := laneRepairRow(t, database.Pool, 701, first, first+4); r.phase != "waiting" || !r.earliest.Equal(t0) {
			t.Errorf("the failed re-arm changed the candidate %d..%d to %+v, want it waiting from %v", first, first+4, r, t0)
		}
	}
	if err := holder.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if err := step.rearmLossBounds(ctx); err != nil {
		t.Fatalf("the re-arm once the holder let go: %v", err)
	}
	for _, first := range []int64{10, 20} {
		if r := laneRepairRow(t, database.Pool, 701, first, first+4); r.phase != "waiting" || !r.earliest.Equal(bound) {
			t.Errorf("the next re-arm left the candidate %d..%d at %+v, want it waiting from %v", first, first+4, r, bound)
		}
	}
}

// TestAClaimBehindAHeldRangeFailsAtTheRoleDefaultAndClaimsNothing pins T-2 of the design: under
// storetest's 200 ms role default, another connection holds the authorizing range for update past
// it; the claim fails with 57014 and the debt's claimed_through does not change. Once the holder
// lets go, the next claim takes the debt.
// Mutant: the claim skips a locked authorizing range (it answers no claim and no error; fails).
//
//nolint:paralleltest // it runs the claim under the 200 ms role default storetest.SetRoleDefault sets, a wall-clock bound parallel tests' load could push past.
func TestAClaimBehindAHeldRangeFailsAtTheRoleDefaultAndClaimsNothing(t *testing.T) {
	database := storetest.Open(t)
	ctx := t.Context()
	now := time.Now().UTC().Truncate(time.Microsecond)
	t0 := now.Add(-2 * time.Hour)
	laneRepairExec(t, database.Pool, `insert into ci_event_positions (durable,worker,stream_epoch,last_applied_seq,last_applied_published_at,last_commit_at)
		values ($1,0,701,14,now(),now())`, bus.DispatchCICopiesPosition)
	if r := applyCommitted(t, database.Pool, NewRegistry(), splitReceipt(t, 91, "held-12", 701, 12, 1, 900))[0]; r.Refused != "" || r.Parked != "" || len(r.Applied) != 1 {
		t.Fatalf("commit the receipt: %+v", r)
	}
	id := laneRepairInsert(t, database.Pool, `insert into ci_loss_recovery
		(stream_epoch,first_seq,last_seq,retained_through,earliest_at,observed_at,phase,
		 request_retained_through,request_earliest_at,request_receipt_covered_at,request_receipt_covered_epoch,request_phase)
		values (701,10,14,14,$1,$1,'ready',14,$1,$1,900,'ready') returning id`, t0)
	storetest.SetRoleDefault(t, database, storetest.LockWaitRoleDefault)
	slow := storetest.SingleConnection(t, database)
	if d := storetest.StatementTimeoutIn(t, slow.Pool, "on the claim's connection"); d != storetest.LockWaitRoleDefault {
		t.Fatalf("the claim's connection starts at statement_timeout %s, want the role's default %s, or this test reads nothing", d, storetest.LockWaitRoleDefault)
	}
	step := &RepairStep{Pool: slow.Pool, Publisher: &lanerepair.Publisher{RawStream: cievidence.CopiesStream}}
	page, err := step.receiptPage(ctx, 701, 1, 14, lossPosition{}, 10)
	if err != nil || len(page) != 1 {
		t.Fatalf("the receipt page of 1..14 is %+v (%v), want the debt at copy 12", page, err)
	}
	debt := page[0].receiptDebt
	authority := lossAuthority{id: id, earliest: t0, requestEarliest: &t0}
	if claimed, err := step.claimExpiredReceipt(ctx, debt, 14, false, lossAuthority{id: -1, earliest: t0}); err != nil || claimed {
		t.Fatalf("warm the claim's connection under no range: claimed=%t, %v", claimed, err)
	}
	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = holder.Rollback(context.Background()) })
	if _, err := holder.Exec(ctx, `select id from ci_loss_recovery where id = $1 for update`, id); err != nil {
		t.Fatalf("hold the authorizing range: %v", err)
	}

	claimed, err := step.claimExpiredReceipt(ctx, debt, 14, false, authority)
	if !laneRepairTimedOut(err) || claimed {
		t.Fatalf("the claim behind the held range answered claimed=%t, %v; want the statement_timeout cancel 57014", claimed, err)
	}
	if got := laneRepairClaimed(t, database.Pool, "held-12"); got != 0 {
		t.Errorf("the failed claim left the debt claimed through %d, want 0", got)
	}
	if err := holder.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if claimed, err := step.claimExpiredReceipt(ctx, debt, 14, false, authority); err != nil || !claimed {
		t.Fatalf("the claim once the holder let go: claimed=%t, %v; want the claim", claimed, err)
	}
	if got := laneRepairClaimed(t, database.Pool, "held-12"); got != 14 {
		t.Errorf("the next claim left the debt claimed through %d, want 14", got)
	}
}

// TestARangeThePassCannotServeDoesNotStarveALaterRange pins POLL ruling D's rotation: every range a
// pass visits moves to the back of the next pass's order, also one it passes by. Eight waiting
// ranges, as many as a pass takes, still hold copies the stream retains, so no pass can serve
// them; a ninth range with an eligible receipt comes after them. The first pass visits the eight
// and reads nothing; the second takes the ninth first and reads its receipt. The visit moves the
// ninth range's checked_at also when the pass's context ends during its read (a cancel, which ends
// the pass as its deadline does), since that update runs on a context of its own.
// Mutants: no checked_at update for the ranges a pass visits (the second pass takes the same eight
// and reads nothing; fails); that update on the pass's context (the ninth range's checked_at stays;
// fails).
func TestARangeThePassCannotServeDoesNotStarveALaterRange(t *testing.T) {
	t.Parallel()
	rig := newLaneRepairRig(t)
	rig.receive(laneRepairDebt{checkRun: 91, delivery: "lost-12", rawSeq: 12})
	now := time.Now().UTC().Truncate(time.Microsecond)
	for first := int64(15); first < 15+lossRangesPerPass; first++ {
		rig.exec(`insert into ci_loss_recovery (stream_epoch,first_seq,last_seq,retained_through,earliest_at,observed_at,phase)
			values ($1,$2,$2,$2,$3,$4,'waiting')`, rig.epoch, first, rig.from, now.Add(time.Hour))
	}
	proofRepairWork(rig, 11, 14, 14, now.Add(time.Hour))
	cursors := laneRepairCursors(t, rig.pool)
	if len(cursors) != lossRangesPerPass {
		t.Fatalf("a pass takes %d ranges, want %d", len(cursors), lossRangesPerPass)
	}
	for _, c := range cursors {
		if c.first < 15 {
			t.Fatalf("the first pass's ranges %+v include the servable range 11..14; it must come after them", cursors)
		}
	}
	visited := func(since time.Time) (blocked int, servable bool) {
		t.Helper()
		if err := rig.pool.QueryRow(t.Context(), `select count(*) filter (where first_seq >= 15 and checked_at >= $2),
				coalesce(bool_or(first_seq = 11 and checked_at >= $2), false)
			from ci_loss_recovery where stream_epoch = $1`, rig.epoch, since).Scan(&blocked, &servable); err != nil {
			t.Fatal(err)
		}
		return blocked, servable
	}

	before := laneRepairClock(t, rig.pool)
	if err := rig.pass(t.Context()); err != nil {
		t.Fatalf("the first pass: %v", err)
	}
	if got := rig.reads.Load(); got != 0 {
		t.Errorf("the first pass sent %d GitHub object reads, want none", got)
	}
	if blocked, servable := visited(before); blocked != lossRangesPerPass || servable {
		t.Errorf("the first pass moved %d of the %d ranges it passed by (and the servable range: %t); want all of them and not the servable range",
			blocked, lossRangesPerPass, servable)
	}

	passCtx, cancel := context.WithCancel(t.Context())
	defer cancel()
	endPass := func() { cancel() }
	rig.onRead.Store(&endPass)
	before = laneRepairClock(t, rig.pool)
	err := rig.pass(passCtx)
	if got := rig.reads.Load(); got != 1 {
		t.Errorf("after two passes the repair sent %d GitHub object reads, want the one of the range after the eight it cannot serve", got)
	}
	if !errors.Is(err, context.Canceled) {
		t.Errorf("the second pass, whose context ended during its read, answered %v; want the context's end", err)
	}
	if _, servable := visited(before); !servable {
		t.Errorf("the second pass, whose context ended during the read of the range 11..14, left that range's checked_at; want it moved")
	}
}

func TestDeclinedDebtsEarlyInAPageDoNotKeepALaterDebtFromBeingServed(t *testing.T) {
	t.Parallel()
	rig := newLaneRepairRig(t)
	rig.step.ReadsPerPass = 2
	rig.receive(laneRepairDebt{checkRun: 101, delivery: "held-11", rawSeq: 11},
		laneRepairDebt{checkRun: 102, delivery: "held-12", rawSeq: 12},
		laneRepairDebt{checkRun: 91, delivery: "lost-13", rawSeq: 13})
	rig.retainCopy("held-11", 15)
	rig.retainCopy("held-12", 16)
	now := time.Now().UTC().Truncate(time.Microsecond)
	proofRepairWork(rig, 11, 14, 14, now.Add(time.Hour))

	if err := rig.pass(t.Context()); err != nil {
		t.Fatalf("the first pass: %v", err)
	}
	if got := rig.requests.Load(); got != 0 {
		t.Errorf("the first pass sent %d GitHub requests while the tail was retained, want none", got)
	}
	if r := rig.row(11, 14); r.phase != "ready" || r.after.raw != 12 || r.after.guid != "held-12" {
		t.Errorf("after the first pass the range is %+v, want it ready with its cursor after the debt held-12 at copy 12", r)
	}
	if got := laneRepairClaimed(t, rig.pool, "lost-13"); got != 0 {
		t.Errorf("the first pass claimed the debt of lost-13 through %d, want no claim", got)
	}

	if err := rig.pass(t.Context()); err != nil {
		t.Fatalf("the second pass: %v", err)
	}
	if got := rig.requests.Load(); got != 0 {
		t.Errorf("the second pass sent %d GitHub requests while the tail was retained, want none", got)
	}
	if count := rig.count(`select count(*) from ci_receipt_debts
		where stream_epoch=$1 and delivery_guid='lost-13' and copy_wait_through=16`, rig.epoch); count != 1 {
		t.Errorf("the second pass did not save the copy wait through 16 for lost-13")
	}

	if err := rig.pass(t.Context()); err != nil {
		t.Fatalf("the third pass: %v", err)
	}
	if got := rig.requests.Load(); got != 0 {
		t.Errorf("the third pass sent %d GitHub requests while the tail was retained, want none", got)
	}
	if err := rig.js.PurgeStream(cievidence.CopiesStream, &natsgo.StreamPurgeRequest{Sequence: 17}); err != nil {
		t.Fatalf("clear the saved tail: %v", err)
	}
	rig.retainCopy("unrelated-17", 17)
	state, err := rig.client.CIStreamInfo(t.Context(), cievidence.CopiesStream)
	if err != nil || state.Epoch != rig.epoch || state.FirstSeq != 17 || state.LastSeq != 17 {
		t.Fatalf("the copy stream after clearing the saved tail is %+v, %v, want only copy 17 of the same epoch", state, err)
	}
	if err := rig.pass(t.Context()); err != nil {
		t.Fatalf("the pass after clearing the saved tail: %v", err)
	}
	if reads, total := rig.reads.Load(), rig.requests.Load(); reads != 1 || total != 3 {
		t.Errorf("after clearing the saved tail the repair sent %d GitHub object reads and %d total requests, want the one of lost-13 and two credential requests", reads, total)
	}
	if got := laneRepairClaimed(t, rig.pool, "lost-13"); got == 0 {
		t.Error("the pass after clearing the saved tail left lost-13 unclaimed")
	}
	for _, delivery := range []string{"held-11", "held-12"} {
		if got := laneRepairClaimed(t, rig.pool, delivery); got != 0 {
			t.Errorf("the repair claimed %s through %d, want no claim before the cursor returns to it", delivery, got)
		}
	}
}
