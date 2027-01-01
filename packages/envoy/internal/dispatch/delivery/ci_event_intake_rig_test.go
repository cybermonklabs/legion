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

	"github.com/cybermonklabs/legion/packages/envoy/cievidence"
	"github.com/cybermonklabs/legion/packages/envoy/envoybus/envoybustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/cievents"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/testnatsstream"
	"github.com/cybermonklabs/legion/packages/envoy/topology"
)

const (
	ciRigStream      = cievidence.CopiesStream
	ciRigDurable     = envoybustest.DispatchCIDurable
	ciRigPositionKey = envoybustest.DispatchCICopiesPosition
)

type ciRigOptions struct {
	ackWait       time.Duration
	maxAckPending int
	maxAge        time.Duration
	duplicates    time.Duration
	noDurable     bool
	clientLogs    bool
}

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

func newCIRig(t *testing.T, registry *cievents.Registry, options ciRigOptions) *ciRig {
	t.Helper()
	return newCIRigOn(t, testnats.URL(t), registry, options)
}

func newCIRigOn(t *testing.T, url string, registry *cievents.Registry, options ciRigOptions) *ciRig {
	t.Helper()
	r := &ciRig{t: t, url: url, pool: storetest.Open(t).Pool, options: options, registry: registry,
		metrics: metrics.New(), logs: &lockedBuffer{}}
	r.admin = testnats.Connect(r.t, r.url)
	js, err := r.admin.JetStream()
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	r.js = js
	r.makeNotifications()
	r.makeStream()
	if !options.noDurable {
		r.makeDurable()
	}
	r.tuning = shortCIIntakeWaits()
	r.tuning.retryLaterDelay, r.tuning.failureBackoff = time.Second, 10*time.Millisecond
	r.tuning.log = slog.New(slog.NewJSONHandler(r.logs, nil))
	fetched := func(int) { r.fetches.Add(1) }
	setFetched(t, r.tuning, &fetched)
	watched := func() { r.watches.Add(1) }
	setWatched(t, r.tuning, &watched)
	return r
}

func shortCIIntakeWaits() *ciIntakeTuning {
	tuning := newCIIntakeTuning()
	tuning.fetchWait, tuning.bindEvery = 100*time.Millisecond, 50*time.Millisecond
	return tuning
}

func (r *ciRig) declaredCopies() topology.Store {
	r.t.Helper()
	for _, row := range topology.Declared() {
		if row.Name() == ciRigStream {
			return row
		}
	}
	r.t.Fatalf("the topology declares no %s", ciRigStream)
	return topology.Store{}
}

func (r *ciRig) makeStream() {
	r.t.Helper()
	config := r.declaredCopies().Config()
	config.Replicas, config.MaxBytes = 1, 64<<20
	if r.options.maxAge > 0 {
		config.MaxAge = r.options.maxAge
	}
	if r.options.duplicates > 0 {
		config.Duplicates = r.options.duplicates
	}
	config.Duplicates = min(config.Duplicates, config.MaxAge)
	if _, err := r.js.AddStream(&config); err != nil {
		r.t.Fatalf("make %s: %v", ciRigStream, err)
	}
}

// setMaxAge lets a test say when its messages expire: a stall of the machine is then no loss while
// the test still needs them.
func (r *ciRig) setMaxAge(age time.Duration) {
	r.t.Helper()
	info, err := r.js.StreamInfo(ciRigStream)
	if err != nil {
		r.t.Fatal(err)
	}
	config := info.Config
	config.MaxAge, config.Duplicates = age, min(config.Duplicates, age)
	if _, err := r.js.UpdateStream(&config); err != nil {
		r.t.Fatalf("set the MaxAge of %s to %s: %v", ciRigStream, age, err)
	}
}

func (r *ciRig) makeNotifications() {
	r.t.Helper()
	config := envoybustest.StreamConfig()
	config.Retention, config.Replicas, config.Duplicates, config.MaxAge = natsgo.InterestPolicy, 1, 2*time.Minute, 0
	if r.options.duplicates > 0 {
		config.Duplicates = r.options.duplicates
	}
	if _, err := r.js.AddStream(&config); err != nil {
		r.t.Fatalf("make %s: %v", testnatsstream.NotificationsStream, err)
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
	if _, err := r.js.AddConsumer(testnatsstream.NotificationsStream, &natsgo.ConsumerConfig{
		Durable: "keep-to-max-age", AckPolicy: natsgo.AckExplicitPolicy,
		DeliverPolicy: natsgo.DeliverAllPolicy, MaxDeliver: -1, FilterSubjects: keeperFilters,
	}); err != nil {
		r.t.Fatalf("make retention keeper: %v", err)
	}
}

const standInFilter = "notifications.github.>"

func (r *ciRig) standIn() {
	r.t.Helper()
	if _, err := r.js.AddConsumer(testnatsstream.NotificationsStream, &natsgo.ConsumerConfig{
		Durable: "stand-in", AckPolicy: natsgo.AckExplicitPolicy, FilterSubject: standInFilter,
	}); err != nil {
		r.t.Fatalf("make stand-in: %v", err)
	}
}

func (r *ciRig) makeDurable() {
	r.t.Helper()
	config := r.declaredCopies().Consumers[0].Config
	if r.options.ackWait > 0 {
		config.AckWait = r.options.ackWait
	}
	if r.options.maxAckPending > 0 {
		config.MaxAckPending = r.options.maxAckPending
	}
	if _, err := r.js.AddConsumer(ciRigStream, &config); err != nil {
		r.t.Fatalf("make %s: %v", ciRigDurable, err)
	}
}

func newCIIntake(tuning *ciIntakeTuning, client *envoybustest.Client, pool *store.Pool, leases DurableLeases, registry *cievents.Registry, met *metrics.Registry) *CIIntake {
	if met == nil {
		met = metrics.New()
	}
	lane := dedicatedCILanes[0]
	intake := newCILane(tuning, client, pool, leases, registry, lane.stream, lane.durable, lane.positionKey)
	intake.metrics = registerCIIntakeMetrics(met, intake.replayer.Attempts)
	intake.windowFailures = ciIntakeWindowFailures(met)
	return intake
}

func (r *ciRig) start() (*CIIntake, func()) {
	r.t.Helper()
	return r.startWith(r.registry, r.metrics)
}

func (r *ciRig) startWith(registry *cievents.Registry, met *metrics.Registry) (*CIIntake, func()) {
	r.t.Helper()
	client := r.connectIntake()
	intake := newCIIntake(r.tuning, client, r.pool, storetest.RawLeases(r.t, r.pool), registry, met)
	return intake, r.run(intake, client)
}

func (r *ciRig) startLane(durable string) (*CIIntake, func()) {
	r.t.Helper()
	intake, client := r.openLane(durable)
	return intake, r.run(intake, client)
}

func (r *ciRig) openLane(durable string) (*CIIntake, *envoybustest.Client) {
	r.t.Helper()
	for _, lane := range dedicatedCILanes {
		if lane.durable != durable {
			continue
		}
		client := r.connectIntake()
		intake := newCILane(r.tuning, client, r.pool, storetest.RawLeases(r.t, r.pool), r.registry, lane.stream, lane.durable, lane.positionKey)
		met := metrics.New()
		intake.metrics = registerCIIntakeMetrics(met, func() map[string]int { return nil })
		intake.windowFailures = ciIntakeWindowFailures(met)
		return intake, client
	}
	r.t.Fatalf("no dedicated CI lane binds %s", durable)
	return nil, nil
}

func (r *ciRig) startRepairLane() (stop func()) {
	r.t.Helper()
	_, stop = r.startLane(cievidence.NotificationsDurable)
	r.awaitRepairDurable()
	return stop
}

func (r *ciRig) awaitRepairDurable() {
	r.t.Helper()
	testwait.Until(r.t, "the repair lane's durable", func() (string, bool) {
		_, err := r.js.ConsumerInfo(testnatsstream.NotificationsStream, cievidence.NotificationsDurable)
		if errors.Is(err, natsgo.ErrConsumerNotFound) {
			return "no durable yet", false
		}
		if err != nil {
			r.t.Fatalf("read %s: %v", cievidence.NotificationsDurable, err)
		}
		return "made", true
	})
}

func (r *ciRig) awaitRepairFloor(seq uint64) {
	r.t.Helper()
	r.awaitFloorOf(testnatsstream.NotificationsStream, cievidence.NotificationsDurable, seq)
}

func (r *ciRig) connectIntake() *envoybustest.Client {
	r.t.Helper()
	options := []envoybustest.ConnectOption{envoybustest.WithName(ciIntakeConnectionName)}
	if r.options.clientLogs {
		options = append(options, envoybustest.WithLogger(r.tuning.log))
	}
	client, err := envoybustest.Connect([]string{r.url}, options...)
	if err != nil {
		r.t.Fatalf("connect the CI intake: %v", err)
	}
	return client
}

func (r *ciRig) run(intake *CIIntake, client *envoybustest.Client) func() {
	r.t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		intake.Run(ctx)
	}()
	var stopOnce sync.Once
	stop := func() {
		stopOnce.Do(func() {
			cancel()
			testwait.Receive(r.t, "the CI intake to stop", done)
			client.Close()
		})
	}
	r.t.Cleanup(stop)
	return stop
}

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
	return ciCopySubjectOf(kind, "completed")
}

func ciCopySubjectOf(kind, token string) string {
	return contracts.GitHubCICopyReferenceStreamSubject(contracts.GithubCICopySubject("octo-org", "octo-repo", kind, token))
}

func ciStreamOf(subject string) string {
	if strings.HasPrefix(subject, cievidence.CopiesSubjectPrefix) {
		return ciRigStream
	}
	return testnatsstream.NotificationsStream
}

func ciMessage(t *testing.T, item contracts.Envelope) *natsgo.Msg {
	t.Helper()
	data, err := json.Marshal(item)
	if err != nil {
		t.Fatal(err)
	}
	return &natsgo.Msg{Subject: item.Topic, Data: data, Header: natsgo.Header{natsgo.MsgIdHdr: []string{item.SourceEventID}}}
}

func (r *ciRig) publish(item contracts.Envelope) uint64 {
	r.t.Helper()
	ack, err := r.js.PublishMsg(ciMessage(r.t, item))
	if err != nil {
		r.t.Fatalf("publish %s: %v", item.Topic, err)
	}
	return ack.Sequence
}

func (r *ciRig) awaitExpired(seq uint64) {
	r.t.Helper()
	testwait.Until(r.t, fmt.Sprintf("message %d to expire", seq), func() (error, bool) {
		_, err := r.js.GetMsg(ciRigStream, seq)
		return err, errors.Is(err, natsgo.ErrMsgNotFound)
	})
}

func (r *ciRig) publishDelivery(kind, delivery, body string) uint64 {
	r.t.Helper()
	return r.publish(ciEnvelope(kind, delivery, body))
}

func (r *ciRig) publishDeliveries(kind string, count int) uint64 {
	r.t.Helper()
	futures := make([]natsgo.PubAckFuture, count)
	for i := range futures {
		id := fmt.Sprintf("delivery-%d", i+1)
		future, err := r.js.PublishMsgAsync(ciMessage(r.t, ciEnvelope(kind, id, `{}`)))
		if err != nil {
			r.t.Fatalf("publish %s: %v", id, err)
		}
		futures[i] = future
	}
	ctx := testwait.Context(r.t)
	for i, future := range futures {
		select {
		case ack := <-future.Ok():
			if want := uint64(i + 1); ack.Sequence != want {
				r.t.Fatalf("delivery-%d was stored at sequence %d, want %d", i+1, ack.Sequence, want)
			}
		case err := <-future.Err():
			r.t.Fatalf("publish delivery-%d: %v", i+1, err)
		case <-ctx.Done():
			r.t.Fatalf("await publication of delivery-%d: %v", i+1, ctx.Err())
		}
	}
	return uint64(count)
}

func (r *ciRig) consumer() *natsgo.ConsumerInfo {
	r.t.Helper()
	info, err := r.js.ConsumerInfo(ciRigStream, ciRigDurable)
	if err != nil {
		r.t.Fatalf("read %s: %v", ciRigDurable, err)
	}
	return info
}

func (r *ciRig) awaitNoPull(stream, durable string) {
	r.t.Helper()
	testwait.Until(r.t, fmt.Sprintf("the server to drop the stopped intake's pull of %s", durable), func() (string, bool) {
		info, err := r.js.ConsumerInfo(stream, durable)
		if err != nil {
			r.t.Fatalf("read %s: %v", durable, err)
		}
		return fmt.Sprintf("%d pulls", info.NumWaiting), info.NumWaiting == 0
	})
}

func (r *ciRig) awaitAckFloor(seq uint64) {
	r.t.Helper()
	r.awaitFloorOf(ciRigStream, ciRigDurable, seq)
}

func (r *ciRig) awaitFloorOf(stream, durable string, seq uint64) {
	r.t.Helper()
	testwait.Until(r.t, fmt.Sprintf("the ack floor of %s to reach %d", durable, seq), func() (string, bool) {
		info, err := r.js.ConsumerInfo(stream, durable)
		if errors.Is(err, natsgo.ErrConsumerNotFound) {
			return "no durable yet", false
		}
		if err != nil {
			r.t.Fatalf("read %s: %v", durable, err)
		}
		return fmt.Sprintf("floor %d, ack pending %d, pending %d", info.AckFloor.Stream, info.NumAckPending, info.NumPending),
			info.AckFloor.Stream >= seq && info.NumAckPending == 0
	})
}

func (r *ciRig) awaitLane(lane *CIIntake, seq uint64, created time.Time) {
	r.t.Helper()
	testwait.Until(r.t, fmt.Sprintf("%s to acknowledge and record %d", lane.durable, seq), func() (string, bool) {
		info, err := r.js.ConsumerInfo(lane.stream, lane.durable)
		if err != nil {
			r.t.Fatalf("read %s: %v", lane.durable, err)
		}
		if !info.Created.Equal(created) {
			r.t.Fatalf("%s reads created at %s, want the durable created at %s", lane.durable, info.Created, created)
		}
		position, err := readCIPosition(context.Background(), r.pool, lane.positionKey, false)
		if err != nil {
			r.t.Fatalf("read the position %s: %v", lane.positionKey, err)
		}
		done := info.AckFloor.Stream >= seq && info.NumAckPending == 0 && position.lastAppliedSeq >= seq
		if done && position.consumerCreated != created.UnixMicro() {
			r.t.Fatalf("the position %s names the durable created at %d µs, want %d", lane.positionKey, position.consumerCreated, created.UnixMicro())
		}
		return fmt.Sprintf("floor %d, ack pending %d, recorded %d", info.AckFloor.Stream, info.NumAckPending, position.lastAppliedSeq), done
	})
}

func (r *ciRig) requireHeldBy(lane *CIIntake) {
	r.t.Helper()
	var holder string
	if err := r.pool.QueryRow(context.Background(), `select holder::text from duty_holds where name = $1 and expires_at > now()`,
		intakeHoldName(lane.positionKey)).Scan(&holder); err != nil || holder != lane.holder.String() {
		r.t.Fatalf("the hold of %s names %q (%v), want %s", lane.durable, holder, err, lane.holder)
	}
}

func (r *ciRig) awaitFetches(n int64) {
	r.t.Helper()
	want := r.fetches.Load() + n
	testwait.Until(r.t, fmt.Sprintf("%d fetches", want), func() (int64, bool) {
		got := r.fetches.Load()
		return got, got >= want
	})
}

type ciRigPosition struct {
	epoch, lastApplied, fetched        int64
	oldestOpen, fetchedAt, behindSince *time.Time
}

func (r *ciRig) position() (ciRigPosition, bool) {
	r.t.Helper()
	var p ciRigPosition
	err := r.pool.QueryRow(context.Background(), `select coalesce(stream_epoch, 0), last_applied_seq, coalesce(fetched_seq, 0),
			oldest_open_published_at, fetched_published_at, behind_since
		from ci_event_positions where durable = $1 and worker = 0`, ciRigPositionKey).
		Scan(&p.epoch, &p.lastApplied, &p.fetched, &p.oldestOpen, &p.fetchedAt, &p.behindSince)
	if errors.Is(err, pgx.ErrNoRows) {
		return p, false
	}
	if err != nil {
		r.t.Fatalf("read the position: %v", err)
	}
	return p, true
}

func (r *ciRig) awaitApplied(seq uint64) {
	r.t.Helper()
	testwait.Until(r.t, fmt.Sprintf("the position to reach %d", seq), func() (ciRigPosition, bool) {
		p, ok := r.position()
		return p, ok && p.lastApplied >= int64(seq)
	})
}

func (r *ciRig) awaitBound() {
	r.t.Helper()
	testwait.Until(r.t, "the intake to store a position at its bind", func() (ciRigPosition, bool) {
		return r.position()
	})
}

type ciParked struct {
	kind, reason, errText, payload, delivery string
	attempts                                 int
	notBefore                                time.Time
}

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

func (r *ciRig) parkedCount(reason string) int {
	r.t.Helper()
	var n int
	if err := r.pool.QueryRow(context.Background(), `select count(*) from ci_event_parked where $1 = '' or reason = $1`, reason).
		Scan(&n); err != nil {
		r.t.Fatal(err)
	}
	return n
}

func (r *ciRig) streamEpoch() int64 {
	r.t.Helper()
	return r.epochOf(ciRigStream)
}

func (r *ciRig) epochOf(stream string) int64 {
	r.t.Helper()
	info, err := r.js.StreamInfo(stream)
	if err != nil {
		r.t.Fatal(err)
	}
	return envoybustest.StreamEpoch(info.Created)
}

func (r *ciRig) logged(message string) []map[string]any {
	var found []map[string]any
	for _, record := range loggedRecords(r.logs) {
		if record["msg"] == message {
			found = append(found, record)
		}
	}
	return found
}

func (r *ciRig) metric(name string) string {
	return string(r.metrics.Text(name))
}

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

const ciTestKind = contracts.GithubCheckRun

func (r *ciRig) rowsTable() {
	r.t.Helper()
	if _, err := r.pool.Exec(context.Background(), `create table ci_rig_rows (delivery text not null, stream_epoch bigint not null,
		stream_seq bigint not null, published_at timestamptz not null, txid bigint not null default txid_current())`); err != nil {
		r.t.Fatal(err)
	}
}

func writeRow(ctx context.Context, tx pgx.Tx, msg cievents.Message) error {
	_, err := tx.Exec(ctx, `insert into ci_rig_rows (delivery, stream_epoch, stream_seq, published_at) values ($1, $2, $3, $4)`,
		msg.ID, msg.StreamEpoch, int64(msg.StreamSeq), msg.PublishedAt)
	return err
}

type rigRow struct {
	delivery    string
	epoch       int64
	seq         int64
	publishedAt time.Time
	txid        int64
}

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

func (r *ciRig) republish(item contracts.Envelope) uint64 {
	r.t.Helper()
	if r.options.duplicates == 0 {
		r.t.Fatal("republish waits out the stream's duplicate window, so the rig needs a short duplicates option")
	}
	testwait.Span(r.t, r.options.duplicates+500*time.Millisecond, "the stream's duplicate window to pass")
	return r.publish(item)
}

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
	setBeforeCommit(r.t, r.tuning, &hook)
	return func() { once.Do(func() { close(gate) }) }, count.Load
}
