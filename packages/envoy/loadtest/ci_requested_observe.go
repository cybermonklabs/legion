package main

// The observers of `loadgen ci-requested`, each writing raw evidence the judge reads afterwards:
//
//   - kv.jsonl: every operation on the listener's CI bucket (bus.CIStateBucket), captured by the
//     bucket stream's RePublish as the server stores it. The bucket's default history is 1, and
//     back-to-back writes of a new head's record can replace a revision before a stream consumer
//     reads it. The observer subscribes before adding RePublish and before the first webhook.
//     Each put and delete has its revision (the stream sequence), stored time and key; a verify
//     request's episode (its generation); a record's verified_rev, verified_stream, claim,
//     settlement marks and unfinished runs and suites. Every jump in revisions remains a gap,
//     which makes the evidence incomplete (the judge refuses the run).
//   - notifications.jsonl: every checks settlement the listener published for the fixture's
//     repository on Envoy's notification stream, the message a session would be woken by.
//   - lease.jsonl: who holds Dispatch's ci-verify lease, read from pg_locks joined to
//     pg_stat_activity every crLeasePoll, a line at each change and each minute.

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/contracts"
)

// crJSONL is an evidence file of one JSON value a line, flushed at every line so a run that ends
// at any moment leaves every line it wrote. Its first failure is kept and every later write is
// dropped, so a run can name the file it could not write.
type crJSONL struct {
	mu     sync.Mutex
	path   string
	f      *os.File
	w      *bufio.Writer
	lines  int64
	err    error
	closed bool
}

func crCreateJSONL(path string) (*crJSONL, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, err
	}
	return &crJSONL{path: path, f: f, w: bufio.NewWriterSize(f, 64<<10)}, nil
}

func (j *crJSONL) write(v any) {
	b, err := json.Marshal(v)
	j.mu.Lock()
	defer j.mu.Unlock()
	switch {
	case j.err != nil:
		return
	case j.closed:
		j.err = fmt.Errorf("%s: written after it was closed", j.path)
		return
	case err != nil:
		j.err = fmt.Errorf("%s: %w", j.path, err)
		return
	}
	if _, err := j.w.Write(append(b, '\n')); err != nil {
		j.err = fmt.Errorf("%s: %w", j.path, err)
		return
	}
	if err := j.w.Flush(); err != nil {
		j.err = fmt.Errorf("%s: %w", j.path, err)
		return
	}
	j.lines++
}

func (j *crJSONL) failure() error {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.err
}

func (j *crJSONL) count() int64 {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.lines
}

func (j *crJSONL) close() error {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.closed {
		return j.err
	}
	j.closed = true
	if err := j.w.Flush(); err != nil && j.err == nil {
		j.err = fmt.Errorf("%s: %w", j.path, err)
	}
	if err := j.f.Close(); err != nil && j.err == nil {
		j.err = fmt.Errorf("%s: %w", j.path, err)
	}
	return j.err
}

// The CI bucket's stream, the subject each of its keys is stored under, and the prefix the KV
// observer has the stream republish each stored message under: the harness's alone, under no
// subject a stream of Envoy or Dispatch captures.
const (
	crKVStream          = "KV_" + bus.CIStateBucket
	crKVSubjectPrefix   = "$KV." + bus.CIStateBucket + "."
	crKVRepublishPrefix = "loadgen.ci-requested.kv."
)

// The kinds of key the bucket holds (cistore: verifyKey, readKey, Key).
const (
	crKeyRecord = "record"
	crKeyVerify = "verify"
	crKeyRead   = "read"
	crKeyOther  = "other"
)

// crKVEntry is one line of kv.jsonl.
type crKVEntry struct {
	Rev        uint64           `json:"rev"`
	T          time.Time        `json:"t"`
	Op         string           `json:"op"`
	Key        string           `json:"key"`
	Kind       string           `json:"kind"`
	Bytes      int              `json:"bytes"`
	Value      json.RawMessage  `json:"value,omitempty"`
	Generation uint64           `json:"generation,omitempty"`
	Rec        *crRecordSummary `json:"rec,omitempty"`
	Error      string           `json:"error,omitempty"`
}

// crRecordSummary is what the judge reads of one write of a head's record.
type crRecordSummary struct {
	Owner            string   `json:"owner"`
	Repo             string   `json:"repo"`
	Number           string   `json:"number"`
	SHA              string   `json:"sha"`
	Generation       uint64   `json:"generation"`
	ClaimGeneration  uint64   `json:"claim_generation,omitempty"`
	ClaimVerify      bool     `json:"claim_verify,omitempty"`
	VerifiedRev      uint64   `json:"verified_rev"`
	VerifiedStream   int64    `json:"verified_stream"`
	SettledEmitted   bool     `json:"settled_emitted"`
	EmittedCount     uint64   `json:"emitted_count"`
	VerifyStopped    bool     `json:"verify_stopped,omitempty"`
	VerifyStops      int      `json:"verify_stops,omitempty"`
	VerifyRetryAt    int64    `json:"verify_retry_at,omitempty"`
	Webhook          bool     `json:"webhook"`
	LastEventAt      int64    `json:"last_event_at"`
	Checks           int      `json:"checks"`
	UnfinishedRuns   []uint64 `json:"unfinished_runs,omitempty"`
	Suites           int      `json:"suites"`
	UnfinishedSuites []string `json:"unfinished_suites,omitempty"`
	Statuses         int      `json:"statuses"`
	AllSuccessful    bool     `json:"all_observations_successful"`
}

// crKeyKind classifies a bucket key as cistore builds them: a request is its prefix and the four
// tokens of a record key (cistore's isRequestKey), a record four tokens.
func crKeyKind(key string) string {
	tokens := strings.Split(key, ".")
	switch {
	case len(tokens) == 5 && tokens[0] == "verify":
		return crKeyVerify
	case len(tokens) == 5 && tokens[0] == "read":
		return crKeyRead
	case len(tokens) == 4:
		return crKeyRecord
	}
	return crKeyOther
}

// crRecordKeyOf is the record key a request key asks about.
func crRecordKeyOf(requestKey string) string {
	_, rest, _ := strings.Cut(requestKey, ".")
	return rest
}

// crDecodeKV is the line one stored message of the bucket's stream makes.
func crDecodeKV(rev uint64, stored time.Time, subject string, header nats.Header, data []byte) crKVEntry {
	key := strings.TrimPrefix(subject, crKVSubjectPrefix)
	e := crKVEntry{Rev: rev, T: stored.UTC(), Op: "put", Key: key, Kind: crKeyKind(key), Bytes: len(data)}
	switch header.Get("KV-Operation") {
	case "DEL":
		e.Op = "del"
	case "PURGE":
		e.Op = "purge"
	}
	if e.Op != "put" {
		return e
	}
	e.Value = append(json.RawMessage(nil), data...)
	switch e.Kind {
	case crKeyVerify:
		var request struct {
			Generation uint64 `json:"generation"`
		}
		if err := json.Unmarshal(data, &request); err != nil {
			e.Error = err.Error()
		}
		e.Generation = request.Generation
	case crKeyRecord:
		var st cistore.State
		if err := json.Unmarshal(data, &st); err != nil {
			e.Error = err.Error()
			return e
		}
		e.Rec = crSummarizeRecord(st)
	}
	return e
}

func crSummarizeRecord(st cistore.State) *crRecordSummary {
	s := &crRecordSummary{
		Owner: st.Owner, Repo: st.Repo, Number: st.Number, SHA: st.SHA, Generation: st.Generation,
		VerifiedRev: st.VerifiedRev, VerifiedStream: st.VerifiedStream, SettledEmitted: st.SettledEmitted,
		EmittedCount: st.EmittedCount, VerifyStopped: st.VerifyStopped != "", VerifyStops: st.VerifyStops,
		VerifyRetryAt: st.VerifyRetryAt, Webhook: st.Webhook, LastEventAt: st.LastEventAt,
		Checks: len(st.Checks), Suites: len(st.Suites), Statuses: len(st.Statuses),
		AllSuccessful: len(st.Checks) > 0,
	}
	if st.Claim != nil {
		s.ClaimGeneration, s.ClaimVerify = st.Claim.Generation, st.Claim.Verify
	}
	for _, check := range st.Checks {
		if check.Status != "completed" || cievidence.Conclusion(check.Conclusion).Class() != cievidence.ClassPass {
			s.AllSuccessful = false
		}
		if check.Status != "completed" {
			s.UnfinishedRuns = append(s.UnfinishedRuns, uint64(check.CheckRunID))
		}
	}
	slices.Sort(s.UnfinishedRuns)
	for id, suite := range st.Suites {
		if suite.Status != "completed" || cievidence.Conclusion(suite.Conclusion).Class() != cievidence.ClassPass {
			s.AllSuccessful = false
		}
		if suite.Status != "completed" {
			s.UnfinishedSuites = append(s.UnfinishedSuites, id)
		}
	}
	slices.Sort(s.UnfinishedSuites)
	for _, status := range st.Statuses {
		if status.State != "success" {
			s.AllSuccessful = false
		}
	}
	return s
}

// crNotification is one line of notifications.jsonl.
type crNotification struct {
	Seq       uint64    `json:"seq"`
	T         time.Time `json:"t"`
	Subject   string    `json:"subject"`
	DedupeKey string    `json:"dedupe_key"`
	IssuedAt  int64     `json:"issued_at,omitempty"`
	Error     string    `json:"error,omitempty"`
}

// crSettlementSubjects is the filter of the fixture repository's checks settlements
// (cistore's settlementEnvelope topic).
func crSettlementSubjects() string {
	return contracts.GithubSubject(crOwner, crRepo, "pr.*.checks")
}

func crDecodeNotification(seq uint64, stored time.Time, subject string, header nats.Header, data []byte) crNotification {
	n := crNotification{Seq: seq, T: stored.UTC(), Subject: subject}
	var envelope struct {
		DedupeKey string `json:"dedupe_key"`
		IssuedAt  int64  `json:"issued_at"`
	}
	if err := json.Unmarshal(data, &envelope); err != nil {
		n.Error = err.Error()
	}
	n.DedupeKey, n.IssuedAt = envelope.DedupeKey, envelope.IssuedAt
	if n.DedupeKey == "" {
		n.DedupeKey = header.Get("Nats-Msg-Id")
	}
	return n
}

// crGap is a run of revisions the KV observer never read.
type crGap struct {
	From uint64    `json:"from"`
	To   uint64    `json:"to"`
	At   time.Time `json:"at"`
}

// crObserved is one decoded message on its way to its file.
type crObserved struct {
	seq  uint64
	line any
}

// crStreamObserver reads one stream, in order, from its first message, and writes each message's
// line: the notification stream through an ordered consumer (startCrStreamObserver), the CI
// bucket's stream through the RePublish the KV observer adds to it (startCrKVObserver).
// contiguous says every sequence of the filter is the stream's (the CI bucket's stream holds
// nothing else), so a jump is a message it missed.
type crStreamObserver struct {
	name       string
	stream     jetstream.Stream
	consumer   jetstream.Consumer
	out        *crJSONL
	contiguous bool
	decode     func(seq uint64, stored time.Time, subject string, header nats.Header, data []byte) any

	ch chan crObserved
	cc jetstream.ConsumeContext
	// sub is the KV observer's subscription to the republished messages, and subDone is closed
	// once it has handed on its last message: at the end of its drain, or when its connection
	// closed.
	sub      *nats.Subscription
	subDone  chan struct{}
	done     chan struct{}
	failed   chan error
	sendMu   sync.RWMutex
	stopped  bool
	stopping atomic.Bool

	mu       sync.Mutex
	lastSeq  uint64
	firstSeq uint64
	lines    int64
	gaps     []crGap
	errs     []string
}

// newCrStreamObserver makes an observer of stream and starts the loop that writes its lines.
func newCrStreamObserver(name string, stream jetstream.Stream, contiguous bool, out *crJSONL,
	decode func(seq uint64, stored time.Time, subject string, header nats.Header, data []byte) any) *crStreamObserver {
	o := &crStreamObserver{
		name: name, stream: stream, out: out, contiguous: contiguous, decode: decode,
		ch: make(chan crObserved, 1<<16), done: make(chan struct{}), failed: make(chan error, 1),
	}
	go o.writeLoop()
	return o
}

func startCrStreamObserver(ctx context.Context, js jetstream.JetStream, name, streamName, filter string, out *crJSONL,
	decode func(seq uint64, stored time.Time, subject string, header nats.Header, data []byte) any) (*crStreamObserver, error) {
	stream, err := js.Stream(ctx, streamName)
	if err != nil {
		return nil, fmt.Errorf("%s: stream %s: %w", name, streamName, err)
	}
	consumer, err := stream.OrderedConsumer(ctx, jetstream.OrderedConsumerConfig{
		FilterSubjects: []string{filter},
		DeliverPolicy:  jetstream.DeliverAllPolicy,
	})
	if err != nil {
		return nil, fmt.Errorf("%s: consumer on %s: %w", name, streamName, err)
	}
	o := newCrStreamObserver(name, stream, false, out, decode)
	o.consumer = consumer
	cc, err := consumer.Consume(o.handle, jetstream.PullMaxMessages(4096), jetstream.ConsumeErrHandler(func(_ jetstream.ConsumeContext, err error) {
		o.note("consume: " + err.Error())
	}))
	if err != nil {
		o.closeChannel()
		<-o.done
		return nil, fmt.Errorf("%s: consume %s: %w", name, streamName, err)
	}
	o.cc = cc
	go func() {
		<-cc.Closed()
		if !o.stopping.Load() {
			o.fail(errors.New(name + ": the consumer stopped before the run did"))
		}
	}()
	return o, nil
}

// startCrKVObserver attaches the KV observer to the CI bucket's stream, which must hold no
// revision yet. It subscribes to crKVRepublishPrefix, with no pending limit so the client drops
// nothing, and flushes, so the server holds the subscription before the stream's config gains the
// RePublish that sends there: the first message the stream stores, and every one after it,
// reaches the subscription, in sequence order. Nothing else of the bucket the harness provisioned
// (crProvisionBuckets) changes, its history included. A Dispatch process opens the bucket by lookup
// alone (cistore.OpenWriter, bus.OpenKeyValue), and the listener's bus.EnsureKeyValue and its
// keeper raise copies from the live config, so the RePublish lasts the run.
func startCrKVObserver(ctx context.Context, nc *nats.Conn, js jetstream.JetStream, out *crJSONL) (*crStreamObserver, error) {
	stream, err := js.Stream(ctx, crKVStream)
	if err != nil {
		return nil, fmt.Errorf("%s: stream: %w", crKVStream, err)
	}
	if err := crKVEmpty(stream.CachedInfo()); err != nil {
		return nil, err
	}
	o := newCrStreamObserver(crKVStream, stream, true, out, func(seq uint64, t time.Time, subject string, header nats.Header, b []byte) any {
		return crDecodeKV(seq, t, subject, header, b)
	})
	o.subDone = make(chan struct{})
	abandon := func(err error) (*crStreamObserver, error) {
		o.stopping.Store(true)
		if o.sub != nil {
			_ = o.sub.Unsubscribe()
		}
		o.closeChannel()
		<-o.done
		return nil, err
	}
	republished := crKVRepublishPrefix + ">"
	if o.sub, err = nc.Subscribe(republished, o.handleRepublished); err != nil {
		return abandon(fmt.Errorf("%s: subscribe to %s: %w", crKVStream, republished, err))
	}
	o.sub.SetClosedHandler(func(string) {
		if !o.stopping.Load() {
			o.fail(errors.New(crKVStream + ": the subscription closed before the run did"))
		}
		close(o.subDone)
	})
	if err := o.sub.SetPendingLimits(-1, -1); err != nil {
		return abandon(fmt.Errorf("%s: lift the pending limits of %s: %w", crKVStream, republished, err))
	}
	if err := nc.Flush(); err != nil {
		return abandon(fmt.Errorf("%s: flush the subscription to %s: %w", crKVStream, republished, err))
	}
	config := stream.CachedInfo().Config
	config.RePublish = &jetstream.RePublish{Source: crKVSubjectPrefix + ">", Destination: republished}
	if _, err := js.UpdateStream(ctx, config); err != nil {
		return abandon(fmt.Errorf("%s: republish to %s: %w", crKVStream, republished, err))
	}
	info, err := stream.Info(ctx)
	if err != nil {
		return abandon(fmt.Errorf("%s: stream: %w", crKVStream, err))
	}
	if err := crKVEmpty(info); err != nil {
		return abandon(err)
	}
	return o, nil
}

// crKVEmpty refuses a CI bucket that holds a revision already: the KV observer must receive the
// stream's every message from its first.
func crKVEmpty(info *jetstream.StreamInfo) error {
	if info.State.LastSeq != 0 {
		return fmt.Errorf("CI bucket was not empty before events: last revision %d", info.State.LastSeq)
	}
	return nil
}

func (o *crStreamObserver) note(message string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if len(o.errs) < 100 {
		o.errs = append(o.errs, time.Now().UTC().Format(time.RFC3339Nano)+" "+message)
	}
}

func (o *crStreamObserver) fail(err error) {
	select {
	case o.failed <- err:
	default:
	}
}

func (o *crStreamObserver) handle(msg jetstream.Msg) {
	meta, err := msg.Metadata()
	if err != nil {
		o.note("metadata: " + err.Error())
		o.fail(fmt.Errorf("%s: a message without its metadata: %w", o.name, err))
		return
	}
	o.send(crObserved{seq: meta.Sequence.Stream, line: o.decode(meta.Sequence.Stream, meta.Timestamp, msg.Subject(), msg.Headers(), msg.Data())})
}

// handleRepublished takes one message the CI bucket's stream republished (startCrKVObserver).
func (o *crStreamObserver) handleRepublished(msg *nats.Msg) {
	seq, stored, subject, err := crRepublished(msg.Header)
	if err != nil {
		o.note("republished: " + err.Error())
		o.fail(fmt.Errorf("%s: a republished message without its stored headers: %w", o.name, err))
		return
	}
	o.send(crObserved{seq: seq, line: o.decode(seq, stored, subject, msg.Header, msg.Data)})
}

// crRepublished reads what the server's RePublish adds to a stored message's own headers: its
// stream sequence, the KV revision (Nats-Sequence), its stored time in RFC 3339 with nanoseconds
// (Nats-Time-Stamp) and the subject it was stored under (Nats-Subject), as nats-server v2.15.1
// writes them (stream.go, processJetStreamMsgWithBatch). The server appends them after the
// message's own headers, so each is read from its last value: a message stored under a key can
// carry another stream's Nats-Sequence of its own (bus.KeyValue.NewestFromLeader).
func crRepublished(header nats.Header) (uint64, time.Time, string, error) {
	last := func(name string) (string, error) {
		values := header.Values(name)
		if len(values) == 0 || values[len(values)-1] == "" {
			return "", fmt.Errorf("no %s header", name)
		}
		return values[len(values)-1], nil
	}
	sequence, err := last(nats.JSSequence)
	if err != nil {
		return 0, time.Time{}, "", err
	}
	seq, err := strconv.ParseUint(sequence, 10, 64)
	if err != nil {
		return 0, time.Time{}, "", fmt.Errorf("%s %q: %w", nats.JSSequence, sequence, err)
	}
	stamp, err := last(nats.JSTimeStamp)
	if err != nil {
		return 0, time.Time{}, "", err
	}
	stored, err := time.Parse(time.RFC3339Nano, stamp)
	if err != nil {
		return 0, time.Time{}, "", fmt.Errorf("%s %q: %w", nats.JSTimeStamp, stamp, err)
	}
	subject, err := last(nats.JSSubject)
	if err != nil {
		return 0, time.Time{}, "", err
	}
	return seq, stored, subject, nil
}

func (o *crStreamObserver) send(observed crObserved) {
	o.sendMu.RLock()
	defer o.sendMu.RUnlock()
	if o.stopped {
		return
	}
	o.ch <- observed
}

func (o *crStreamObserver) writeLoop() {
	defer close(o.done)
	for observed := range o.ch {
		o.mu.Lock()
		if observed.seq <= o.lastSeq {
			// The ordered consumer's reset delivers again from the sequence it last handed on.
			o.mu.Unlock()
			continue
		}
		if o.firstSeq == 0 {
			o.firstSeq = observed.seq
		}
		if o.contiguous && observed.seq != o.lastSeq+1 {
			o.gaps = append(o.gaps, crGap{From: o.lastSeq + 1, To: observed.seq - 1, At: time.Now().UTC()})
		}
		o.lastSeq = observed.seq
		o.lines++
		o.mu.Unlock()
		o.out.write(observed.line)
	}
}

func (o *crStreamObserver) closeChannel() {
	o.sendMu.Lock()
	defer o.sendMu.Unlock()
	if !o.stopped {
		o.stopped = true
		close(o.ch)
	}
}

// last is the last sequence written.
func (o *crStreamObserver) last() uint64 {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.lastSeq
}

// catchUp waits, within wait, until the observer has written every message the stream held when
// it was called, and reports whether it did.
func (o *crStreamObserver) catchUp(ctx context.Context, wait time.Duration) (uint64, bool) {
	ctx, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	var target uint64
	for {
		if o.contiguous {
			info, err := o.stream.Info(ctx)
			if err != nil {
				o.note("catch-up: stream info: " + err.Error())
				return target, false
			}
			target = info.State.LastSeq
		} else {
			info, err := o.consumer.Info(ctx)
			if err != nil {
				o.note("catch-up: consumer info: " + err.Error())
				return target, false
			}
			target = info.Delivered.Stream
			if info.NumPending > 0 {
				target++ // At least one matching message still needs delivery.
			}
		}
		if o.last() >= target {
			return target, true
		}
		select {
		case <-ctx.Done():
			return target, false
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// stop ends the reading and writes every line it had read. The KV observer drains its
// subscription and waits for the drain to end, when the subscription has handed on every message
// the server sent it before the drain; the notification observer stops its consumer.
func (o *crStreamObserver) stop() {
	o.stopping.Store(true)
	if o.sub != nil {
		if err := o.sub.Drain(); err != nil {
			o.note("stop: drain: " + err.Error())
		}
		<-o.subDone
	} else {
		o.cc.Stop()
		select {
		case <-o.cc.Closed():
		case <-time.After(10 * time.Second):
			o.note("stop: the consumer did not close within 10s")
		}
	}
	o.closeChannel()
	<-o.done
}

// crObserverRecord is what an observer reports of itself in run.json.
type crObserverRecord struct {
	Stream   string   `json:"stream"`
	Filter   string   `json:"filter"`
	FirstSeq uint64   `json:"first_seq"`
	LastSeq  uint64   `json:"last_seq"`
	Lines    int64    `json:"lines"`
	Gaps     []crGap  `json:"gaps"`
	Errors   []string `json:"errors"`
	// CaughtUp says the observer had written every message the stream held when the run ended,
	// up to EndSeq.
	CaughtUp bool   `json:"caught_up"`
	EndSeq   uint64 `json:"end_seq"`
}

func (o *crStreamObserver) record(filter string) crObserverRecord {
	o.mu.Lock()
	defer o.mu.Unlock()
	return crObserverRecord{
		Stream: o.name, Filter: filter, FirstSeq: o.firstSeq, LastSeq: o.lastSeq, Lines: o.lines,
		Gaps: slices.Clone(o.gaps), Errors: slices.Clone(o.errs),
	}
}

// crLeaseQuery reads the holder of Dispatch's ci-verify lease (cireconcile.VerifyLease): a
// session-level two-key advisory lock whose first key is duty's leaseNamespace, "LOOP"
// (0x4C4F4F50), and whose second is hashtext of the lease's name, in this database
// (duty.leaseHeld), joined to the session's application_name, which each Dispatch process's
// DATABASE_URL sets.
const crLeaseQuery = `select coalesce(a.application_name, ''), l.pid
	from pg_locks l left join pg_stat_activity a on a.pid = l.pid
	where l.locktype = 'advisory' and l.granted and l.objsubid = 2
	  and l.database = (select oid from pg_database where datname = current_database())
	  and l.classid = 1280266064::oid and l.objid = hashtext('ci-verify')::oid`

// crLeasePoll is how often the lease poller reads the holder.
const crLeasePoll = 250 * time.Millisecond

// crLeaseSample is one line of lease.jsonl.
type crLeaseSample struct {
	T          time.Time `json:"t"`
	Holder     string    `json:"holder"`
	BackendPID int32     `json:"backend_pid,omitempty"`
	Holders    int       `json:"holders"`
	Heartbeat  bool      `json:"heartbeat,omitempty"`
	Error      string    `json:"error,omitempty"`
}

// crLeasePoller reads the lease's holder on one connection of its own.
type crLeasePoller struct {
	connMu sync.Mutex
	conn   *pgx.Conn
	out    *crJSONL
	failed chan error
	done   chan struct{}
}

func startCrLeasePoller(ctx context.Context, dsn string, out *crJSONL) (*crLeasePoller, error) {
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		return nil, fmt.Errorf("lease poller: %w", err)
	}
	p := &crLeasePoller{conn: conn, out: out, failed: make(chan error, 1), done: make(chan struct{})}
	if _, err := p.query(ctx); err != nil {
		_ = conn.Close(context.Background())
		return nil, fmt.Errorf("lease poller: the holder query fails: %w", err)
	}
	go p.loop(ctx)
	return p, nil
}

func (p *crLeasePoller) query(ctx context.Context) (crLeaseSample, error) {
	p.connMu.Lock()
	defer p.connMu.Unlock()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	rows, err := p.conn.Query(ctx, crLeaseQuery)
	if err != nil {
		return crLeaseSample{}, err
	}
	defer rows.Close()
	s := crLeaseSample{}
	for rows.Next() {
		var holder string
		var pid int32
		if err := rows.Scan(&holder, &pid); err != nil {
			return crLeaseSample{}, err
		}
		s.Holders++
		if s.Holders == 1 {
			s.Holder, s.BackendPID = holder, pid
		}
	}
	if err := rows.Err(); err != nil {
		return crLeaseSample{}, err
	}
	s.T = time.Now().UTC()
	return s, nil
}

func (p *crLeasePoller) loop(ctx context.Context) {
	defer close(p.done)
	ticker := time.NewTicker(crLeasePoll)
	defer ticker.Stop()
	var last crLeaseSample
	var lastWritten time.Time
	failures := 0
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		s, err := p.query(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			failures++
			if failures == 1 || failures%20 == 0 {
				p.out.write(crLeaseSample{T: time.Now().UTC(), Error: err.Error()})
			}
			// Ten seconds of failed reads: the lease's evidence has a hole the judge cannot see past.
			if failures >= 40 {
				select {
				case p.failed <- fmt.Errorf("lease poller: %d reads in a row failed, the last: %w", failures, err):
				default:
				}
				return
			}
			continue
		}
		failures = 0
		changed := s.Holder != last.Holder || s.BackendPID != last.BackendPID || s.Holders != last.Holders
		if changed || s.T.Sub(lastWritten) >= time.Minute {
			s.Heartbeat = !changed
			p.out.write(s)
			lastWritten, last = s.T, s
		}
	}
}

// holder reads the holder now, waiting within wait for one of the named holders; it answers the
// sample that named one.
func (p *crLeasePoller) holder(ctx context.Context, wait time.Duration, names ...string) (crLeaseSample, error) {
	deadline := time.Now().Add(wait)
	for {
		s, err := p.query(ctx)
		if err == nil && s.Holder != "" {
			if !slices.Contains(names, s.Holder) {
				return s, fmt.Errorf("the ci-verify lease is held by a session named %q, which is neither Dispatch process this run started", s.Holder)
			}
			if s.Holders > 1 {
				return s, fmt.Errorf("pg_locks shows %d holders of the ci-verify lease", s.Holders)
			}
			return s, nil
		}
		if time.Now().After(deadline) {
			if err != nil {
				return s, fmt.Errorf("no holder of the ci-verify lease read within %s: %w", wait, err)
			}
			return s, fmt.Errorf("no process held the ci-verify lease within %s", wait)
		}
		select {
		case <-ctx.Done():
			return s, ctx.Err()
		case <-time.After(50 * time.Millisecond):
		}
	}
}

func (p *crLeasePoller) close() {
	<-p.done
	p.connMu.Lock()
	defer p.connMu.Unlock()
	_ = p.conn.Close(context.Background())
}
