package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The CI intake's test rig uses an independent notifications stream and database.
// A keeper holds non-CI messages; dispatch-ci holds its own filtered messages.

// ciRigDurable is the durable the rig makes, the CI intake's.
const ciRigDurable = ciIntakeDurable

// ciDurableFilters are the durable's six filter subjects (D19).
var ciDurableFilters = contracts.DispatchCIFilterSubjects()

// ciRigOptions shape the rig's stream copy and its durable: the durable's ack wait (2 minutes, the
// row's, by default) and MaxAckPending (1,000 by default), the stream's MaxAge (none by default) and
// duplicate window (2 minutes, the row's, by default), and whether the durable is made at all.
type ciRigOptions struct {
	ackWait       time.Duration
	maxAckPending int
	maxAge        time.Duration
	duplicates    time.Duration
	noDurable     bool
	limitsTTL     bool
}

// ciRig is one test's notification stream copy, CI durable, database and intakes.
type ciRig struct {
	t        *testing.T
	url      string
	admin    *natsgo.Conn
	js       natsgo.JetStreamContext
	pool     *store.Pool
	options  ciRigOptions
	tuning   *ciIntakeTuning
	logs     *lockedBuffer
	metrics  *metrics.Registry
	registry *cievents.Registry
	fetches  atomic.Int64
	watches  atomic.Int64
}

// newCIRig makes the stream and, unless options.noDurable, the durable, on the test's own account,
// and the tuning the rig's intakes share: fetches that wait 100 ms, binds every 50 ms, a handback
// a second later, and its lines in a buffer of the test's own.
func newCIRig(t *testing.T, registry *cievents.Registry, options ciRigOptions) *ciRig {
	t.Helper()
	r := &ciRig{t: t, url: testnats.URL(t), pool: storetest.Open(t).Pool, options: options, registry: registry,
		metrics: metrics.New(), logs: &lockedBuffer{}}
	r.admin = testnats.Connect(r.t, r.url)
	js, err := r.admin.JetStream()
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	r.js = js
	r.makeStream()
	if !options.noDurable {
		r.makeDurable()
	}
	r.tuning = newCIIntakeTuning()
	r.tuning.fetchWait, r.tuning.bindEvery = 100*time.Millisecond, 50*time.Millisecond
	r.tuning.retryLaterDelay, r.tuning.failureBackoff = time.Second, 10*time.Millisecond
	r.tuning.log = slog.New(slog.NewJSONHandler(r.logs, nil))
	fetched := func(int) { r.fetches.Add(1) }
	r.tuning.fetched.Store(&fetched)
	watched := func() { r.watches.Add(1) }
	r.tuning.watched.Store(&watched)
	return r
}

// makeStream creates a notifications stream with production's interest retention.
func (r *ciRig) makeStream() {
	r.t.Helper()
	duplicates := 2 * time.Minute
	if r.options.duplicates > 0 {
		duplicates = r.options.duplicates
	}
	if r.options.maxAge > 0 {
		duplicates = min(duplicates, r.options.maxAge)
	}
	config := bus.StreamConfig()
	config.Retention, config.Replicas, config.Duplicates, config.MaxAge = natsgo.InterestPolicy, 1, duplicates, r.options.maxAge
	if r.options.limitsTTL {
		config.Retention, config.AllowMsgTTL = natsgo.LimitsPolicy, true
	}
	if _, err := r.js.AddStream(&config); err != nil {
		r.t.Fatalf("make %s: %v", bus.Stream, err)
	}
	var keeperFilters []string
	for _, subject := range config.Subjects {
		if subject != contracts.GithubTopicPrefix+">" {
			keeperFilters = append(keeperFilters, subject)
			continue
		}
		for _, kind := range contracts.GithubTopicKinds {
			if kind != "ci" {
				prefix := contracts.GithubTopicPrefix + "*.*." + kind
				keeperFilters = append(keeperFilters, prefix, prefix+".>")
			}
		}
	}
	if _, err := r.js.AddConsumer(bus.Stream, &natsgo.ConsumerConfig{
		Durable: "keep-to-max-age", AckPolicy: natsgo.AckExplicitPolicy,
		DeliverPolicy: natsgo.DeliverAllPolicy, MaxDeliver: -1, FilterSubjects: keeperFilters,
	}); err != nil {
		r.t.Fatalf("make retention keeper: %v", err)
	}
}

// standInFilter is the stand-in durable's filter, the GitHub lane as ClickHouse's durable reads it.
const standInFilter = "notifications.github.>"

// standIn holds copies independently of dispatch-ci, including while it is absent.
func (r *ciRig) standIn() {
	r.t.Helper()
	if _, err := r.js.AddConsumer(bus.Stream, &natsgo.ConsumerConfig{
		Durable: "stand-in", AckPolicy: natsgo.AckExplicitPolicy, FilterSubject: standInFilter,
	}); err != nil {
		r.t.Fatalf("make stand-in: %v", err)
	}
}

// makeDurable makes dispatch-ci before the intake binds, from the sequence the rig names, so a
// test controls where it starts; a noDurable rig leaves the create to the intake.
func (r *ciRig) makeDurable() {
	r.t.Helper()
	ackWait, maxAckPending := r.options.ackWait, r.options.maxAckPending
	if ackWait == 0 {
		ackWait = 2 * time.Minute
	}
	if maxAckPending == 0 {
		maxAckPending = 1000
	}
	if _, err := r.js.AddConsumer(bus.Stream, &natsgo.ConsumerConfig{
		Durable: ciRigDurable, AckPolicy: natsgo.AckExplicitPolicy, AckWait: ackWait, MaxAckPending: maxAckPending,
		MaxDeliver: -1, DeliverPolicy: natsgo.DeliverAllPolicy, FilterSubjects: ciDurableFilters,
	}); err != nil {
		r.t.Fatalf("make %s: %v", ciRigDurable, err)
	}
}

// start builds an intake on the rig and runs it until the test ends, on a NATS client of its own
// and leases of its own, and answers it with its stop, which returns once it has released its
// hold.
func (r *ciRig) start() (*CIIntake, func()) {
	r.t.Helper()
	return r.startWith(r.registry, r.metrics)
}

// startWith is start with registry in place of the rig's handlers, counting on met.
func (r *ciRig) startWith(registry *cievents.Registry, met *metrics.Registry) (*CIIntake, func()) {
	r.t.Helper()
	client, err := bus.Connect([]string{r.url}, bus.WithName(ciIntakeConnectionName))
	if err != nil {
		r.t.Fatalf("connect the CI intake: %v", err)
	}
	intake := newCIIntake(r.tuning, client, r.pool, storetest.RawLeases(r.t, r.pool), registry, met)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		intake.Run(ctx)
	}()
	stop := sync.OnceFunc(func() {
		cancel()
		testwait.Receive(r.t, "the CI intake to stop", done)
		client.Close()
	})
	r.t.Cleanup(stop)
	return intake, stop
}

// ciEnvelope is a GitHub delivery of kind on the CI lane, with body as its payload.
func ciEnvelope(kind, delivery, body string) contracts.Envelope {
	return contracts.Envelope{
		EventID: "event-" + delivery, Source: "github", SourceEventID: delivery,
		Topic: ciCopySubject(kind), DedupeKey: contracts.GithubCICopyDedupeKey(delivery),
		IssuedAt: 1, PayloadSummary: kind, Payload: body, TraceID: "trace-" + delivery,
	}
}

func ciCopySubject(kind string) string {
	if kind == contracts.GithubCIRepair {
		return contracts.GithubCIRepairSubject("octo-org", "octo-repo")
	}
	return contracts.GithubCICopySubject("octo-org", "octo-repo", kind, "completed")
}

// publish stores item on the stream under its message id, as the listener's publish does, and
// answers its stream sequence.
func (r *ciRig) publish(item contracts.Envelope) uint64 {
	r.t.Helper()
	data, err := json.Marshal(item)
	if err != nil {
		r.t.Fatal(err)
	}
	msg := &natsgo.Msg{Subject: item.Topic, Data: data, Header: natsgo.Header{natsgo.MsgIdHdr: []string{item.SourceEventID}}}
	ack, err := r.js.PublishMsg(msg)
	if err != nil {
		r.t.Fatalf("publish %s: %v", item.Topic, err)
	}
	return ack.Sequence
}

// publishDelivery publishes a delivery of kind and answers its stream sequence.
func (r *ciRig) publishDelivery(kind, delivery, body string) uint64 {
	r.t.Helper()
	return r.publish(ciEnvelope(kind, delivery, body))
}

// consumer reads the durable's state.
func (r *ciRig) consumer() *natsgo.ConsumerInfo {
	r.t.Helper()
	info, err := r.js.ConsumerInfo(bus.Stream, ciRigDurable)
	if err != nil {
		r.t.Fatalf("read %s: %v", ciRigDurable, err)
	}
	return info
}

// awaitAckFloor waits until the durable's acknowledgement floor reaches seq with nothing pending; a
// durable the intake has not created yet reads as not there yet.
func (r *ciRig) awaitAckFloor(seq uint64) {
	r.t.Helper()
	testwait.Until(r.t, fmt.Sprintf("the durable's ack floor to reach %d", seq), func() (string, bool) {
		info, err := r.js.ConsumerInfo(bus.Stream, ciRigDurable)
		if errors.Is(err, natsgo.ErrConsumerNotFound) {
			return "no durable yet", false
		}
		if err != nil {
			r.t.Fatalf("read %s: %v", ciRigDurable, err)
		}
		return fmt.Sprintf("floor %d, ack pending %d, pending %d", info.AckFloor.Stream, info.NumAckPending, info.NumPending),
			info.AckFloor.Stream >= seq && info.NumAckPending == 0
	})
}

// awaitFetches waits for n more fetches of the rig's intakes than when it was called; the fetch
// hook runs once the batch and the replay after it are done.
func (r *ciRig) awaitFetches(n int64) {
	r.t.Helper()
	want := r.fetches.Load() + n
	testwait.Until(r.t, fmt.Sprintf("%d fetches", want), func() (int64, bool) {
		got := r.fetches.Load()
		return got, got >= want
	})
}

// position is the intake's stored position.
type ciRigPosition struct {
	epoch, lastApplied, fetched        int64
	oldestOpen, fetchedAt, behindSince *time.Time
}

// position reads the intake's stored position; ok false where none is stored.
func (r *ciRig) position() (ciRigPosition, bool) {
	r.t.Helper()
	var p ciRigPosition
	err := r.pool.QueryRow(context.Background(), `select coalesce(stream_epoch, 0), last_applied_seq, coalesce(fetched_seq, 0),
			oldest_open_published_at, fetched_published_at, behind_since
		from ci_event_positions where durable = $1 and worker = 0`, ciRigDurable).
		Scan(&p.epoch, &p.lastApplied, &p.fetched, &p.oldestOpen, &p.fetchedAt, &p.behindSince)
	if errors.Is(err, pgx.ErrNoRows) {
		return p, false
	}
	if err != nil {
		r.t.Fatalf("read the position: %v", err)
	}
	return p, true
}

// awaitApplied waits until the stored position's last applied sequence reaches seq.
func (r *ciRig) awaitApplied(seq uint64) {
	r.t.Helper()
	testwait.Until(r.t, fmt.Sprintf("the position to reach %d", seq), func() (ciRigPosition, bool) {
		p, ok := r.position()
		return p, ok && p.lastApplied >= int64(seq)
	})
}

// awaitBound waits until an intake of the rig holds the durable and stored a position.
func (r *ciRig) awaitBound() {
	r.t.Helper()
	testwait.Until(r.t, "the intake to store a position at its bind", func() (ciRigPosition, bool) {
		return r.position()
	})
}

// ciParked is a parked row as a test reads it.
type ciParked struct {
	kind, reason, errText, payload, delivery string
	attempts                                 int
	notBefore                                time.Time
}

// parked reads the parked row at (epoch, seq); ok false where there is none.
func (r *ciRig) parked(epoch int64, seq uint64) (ciParked, bool) {
	r.t.Helper()
	var row ciParked
	err := r.pool.QueryRow(context.Background(), `select kind, reason, error, payload, delivery, attempts, not_before
		from ci_event_parked where stream_epoch = $1 and stream_seq = $2`, epoch, int64(seq)).
		Scan(&row.kind, &row.reason, &row.errText, &row.payload, &row.delivery, &row.attempts, &row.notBefore)
	if errors.Is(err, pgx.ErrNoRows) {
		return row, false
	}
	if err != nil {
		r.t.Fatalf("read the parked row at %d:%d: %v", epoch, seq, err)
	}
	return row, true
}

// parkedCount is how many rows are parked with reason ("" for any).
func (r *ciRig) parkedCount(reason string) int {
	r.t.Helper()
	var n int
	if err := r.pool.QueryRow(context.Background(), `select count(*) from ci_event_parked where $1 = '' or reason = $1`, reason).
		Scan(&n); err != nil {
		r.t.Fatal(err)
	}
	return n
}

// streamEpoch is the stream's epoch now, as the intake reads it.
func (r *ciRig) streamEpoch() int64 {
	r.t.Helper()
	info, err := r.js.StreamInfo(bus.Stream)
	if err != nil {
		r.t.Fatal(err)
	}
	return bus.StreamEpoch(info.Created)
}

// logged reports the records of the rig's intakes' log whose msg is message.
func (r *ciRig) logged(message string) []map[string]any {
	var found []map[string]any
	for _, record := range loggedRecords(r.logs) {
		if record["msg"] == message {
			found = append(found, record)
		}
	}
	return found
}

// metric is the text of the rig's registry's series name.
func (r *ciRig) metric(name string) string {
	return string(r.metrics.Text(name))
}

// metricValue is the value of the sample of name whose labels contain every label of with, as the
// registry renders it, "" where there is none.
func (r *ciRig) metricValue(name string, with ...string) string {
	for _, line := range strings.Split(r.metric(name), "\n") {
		if strings.HasPrefix(line, "#") || !strings.HasPrefix(line, name) {
			continue
		}
		matches := true
		for _, label := range with {
			matches = matches && strings.Contains(line, label)
		}
		if fields := strings.Fields(line); matches && len(fields) == 2 {
			return fields[1]
		}
	}
	return ""
}

// recordingCI is a test handler's record of the messages it was handed.
type recordingCI struct {
	mu       sync.Mutex
	messages []cievents.Message
}

func (c *recordingCI) add(msg cievents.Message) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.messages = append(c.messages, msg)
}

func (c *recordingCI) count() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.messages)
}

func (c *recordingCI) all() []cievents.Message {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]cievents.Message(nil), c.messages...)
}

// ciHandler is a handler of kind under effect that records each message and answers answer's
// error (nil where answer is nil).
func ciHandler(kind, effect string, calls *recordingCI, answer func(context.Context, pgx.Tx, cievents.Message) error) cievents.Handler {
	return cievents.Handler{Kind: kind, Effect: effect, Version: 1,
		Apply: func(ctx context.Context, tx pgx.Tx, msg cievents.Message) (cievents.Applied, error) {
			calls.add(msg)
			if answer == nil {
				return cievents.Applied{}, nil
			}
			return cievents.Applied{}, answer(ctx, tx, msg)
		}}
}

// ciTestKind is the kind the rig's fake handlers register on: check_run, a kind on the durable's
// filters, which no handler of the rig's registry but the test's own applies.
const ciTestKind = contracts.GithubCheckRun

// rowsTable makes ci_rig_rows, where the rig's writing handlers store each message they apply: its
// claim, its pair, its publish time and the transaction that wrote it.
func (r *ciRig) rowsTable() {
	r.t.Helper()
	if _, err := r.pool.Exec(context.Background(), `create table ci_rig_rows (delivery text not null, stream_epoch bigint not null,
		stream_seq bigint not null, published_at timestamptz not null, txid bigint not null default txid_current())`); err != nil {
		r.t.Fatal(err)
	}
}

// writeRow stores msg in ci_rig_rows in tx.
func writeRow(ctx context.Context, tx pgx.Tx, msg cievents.Message) error {
	_, err := tx.Exec(ctx, `insert into ci_rig_rows (delivery, stream_epoch, stream_seq, published_at) values ($1, $2, $3, $4)`,
		msg.ID, msg.StreamEpoch, int64(msg.StreamSeq), msg.PublishedAt)
	return err
}

// rigRow is one row of ci_rig_rows.
type rigRow struct {
	delivery    string
	epoch       int64
	seq         int64
	publishedAt time.Time
	txid        int64
}

// rows reads ci_rig_rows in the order written.
func (r *ciRig) rows() []rigRow {
	r.t.Helper()
	rows, err := r.pool.Query(context.Background(), `select delivery, stream_epoch, stream_seq, published_at, txid from ci_rig_rows order by ctid`)
	if err != nil {
		r.t.Fatal(err)
	}
	defer rows.Close()
	var out []rigRow
	for rows.Next() {
		var row rigRow
		if err := rows.Scan(&row.delivery, &row.epoch, &row.seq, &row.publishedAt, &row.txid); err != nil {
			r.t.Fatal(err)
		}
		out = append(out, row)
	}
	return out
}

// insertParked parks item as the intake parks a message of kind with no handler, at (epoch, seq)
// published at published, as an older build or a replica during a roll would have.
func (r *ciRig) insertParked(kind string, item contracts.Envelope, epoch int64, seq uint64, published time.Time) {
	r.t.Helper()
	data, err := json.Marshal(item)
	if err != nil {
		r.t.Fatal(err)
	}
	if _, err := r.pool.Exec(context.Background(), `insert into ci_event_parked
			(stream_epoch, stream_seq, kind, subject, delivery, reason, payload, published_at)
		values ($1, $2, $3, $4, $5, 'no_handler', $6, $7)`,
		epoch, int64(seq), kind, item.Topic, item.SourceEventID, string(data), published); err != nil {
		r.t.Fatalf("park a row at %d:%d: %v", epoch, seq, err)
	}
}

// publishWithID stores item on the stream under msgID, a message id other than its source_event_id:
// a copy no CI-lane producer makes, since bus.Client.PublishCI sets the id to source_event_id.
func (r *ciRig) publishWithID(item contracts.Envelope, msgID string) uint64 {
	r.t.Helper()
	data, err := json.Marshal(item)
	if err != nil {
		r.t.Fatal(err)
	}
	ack, err := r.js.PublishMsg(&natsgo.Msg{Subject: item.Topic, Data: data, Header: natsgo.Header{natsgo.MsgIdHdr: []string{msgID}}})
	if err != nil {
		r.t.Fatalf("publish %s under %s: %v", item.Topic, msgID, err)
	}
	return ack.Sequence
}

// republish stores item on the stream again under its own message id once the stream's duplicate
// window (options.duplicates, which a test that republishes sets short) has passed, as the stream
// stores a GitHub redelivery the listener publishes again later.
func (r *ciRig) republish(item contracts.Envelope) uint64 {
	r.t.Helper()
	if r.options.duplicates == 0 {
		r.t.Fatal("republish waits out the stream's duplicate window, so the rig needs a short duplicates option")
	}
	testwait.Span(r.t, r.options.duplicates+500*time.Millisecond, "the stream's duplicate window to pass")
	return r.publish(item)
}

// gapRows reads ci_event_gaps in key order.
func (r *ciRig) gapRows() []ciGap {
	r.t.Helper()
	rows, err := r.pool.Query(context.Background(), `select stream_epoch, first_seq, last_seq, gap_from, gap_to from ci_event_gaps
		order by stream_epoch, first_seq`)
	if err != nil {
		r.t.Fatal(err)
	}
	defer rows.Close()
	var gaps []ciGap
	for rows.Next() {
		var gap ciGap
		var first, last int64
		if err := rows.Scan(&gap.epoch, &first, &last, &gap.from, &gap.to); err != nil {
			r.t.Fatal(err)
		}
		gap.firstSeq, gap.lastSeq = uint64(first), uint64(last)
		gaps = append(gaps, gap)
	}
	return gaps
}

// blockCommits makes each batch's commit wait until the returned release is called, with its
// error; the commits after the release run as they would. The second function reports how many
// commits have reached the block.
func (r *ciRig) blockCommits(failWith error) (release func(), reached func() int64) {
	gate := make(chan struct{})
	var count atomic.Int64
	var once sync.Once
	hook := func() error {
		select {
		case <-gate:
			return nil
		default:
		}
		count.Add(1)
		<-gate
		return failWith
	}
	r.tuning.beforeCommit.Store(&hook)
	return func() { once.Do(func() { close(gate) }) }, count.Load
}
