package main

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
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

type crJSONL struct {
	mu       sync.Mutex
	path     string
	f        *os.File
	w        *bufio.Writer
	bytes    int64
	lines    int64
	sha      hash.Hash
	err      error
	failedAt time.Time
	closed   bool
	now      func() time.Time
	onFail   func(crFault)
	stateMu  sync.Mutex
	states   []crWriterState
	base     int
	holds    []int
	open     []time.Time
}

type crMessage struct {
	seq    uint64
	stored time.Time
}

type crWriterState struct {
	crSealedSource
	writing bool
	stamp   time.Time
	last    crMessage
	flight  crMessage
}

func (s crWriterState) source(file string) crSealedSource {
	src := s.crSealedSource
	src.File = file
	return src
}

func crCreateJSONL(path string) (*crJSONL, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, err
	}
	return newCrJSONL(path, f, f), nil
}

func newCrJSONL(path string, f *os.File, w io.Writer) *crJSONL {
	j := &crJSONL{path: path, f: f, w: bufio.NewWriterSize(w, 64<<10), sha: sha256.New(), now: func() time.Time { return time.Now().UTC() }}
	j.states = []crWriterState{{crSealedSource: crSealedSource{SHA256: hex.EncodeToString(j.sha.Sum(nil)), Reached: j.now()}}}
	return j
}

func (j *crJSONL) fail(err error) bool {
	if j.err != nil {
		return false
	}
	j.err = fmt.Errorf("%s: %w", j.path, err)
	j.reach(func(s *crWriterState) {
		at := s.Reached
		if s.writing {
			at = s.stamp
		}
		j.failedAt = at
		s.Failed, s.Error = at, j.err.Error()
	})
	return true
}

func (j *crJSONL) reach(change func(s *crWriterState)) {
	j.stateMu.Lock()
	defer j.stateMu.Unlock()
	s := j.states[len(j.states)-1]
	s.Reached = j.now()
	change(&s)
	s.writing, s.stamp = len(j.open) > 0, time.Time{}
	if s.writing {
		s.stamp = slices.MinFunc(j.open, time.Time.Compare)
	}
	j.states = append(j.states, s)
	j.prune()
}

func (j *crJSONL) settle(stamp time.Time) {
	i := slices.IndexFunc(j.open, stamp.Equal)
	j.open = slices.Delete(j.open, i, i+1)
}

func (j *crJSONL) prune() {
	keep := j.base + len(j.states) - 1
	for _, from := range j.holds {
		keep = min(keep, from)
	}
	j.states = slices.Delete(j.states, 0, keep-j.base)
	j.base = keep
}

func (j *crJSONL) hold() func() {
	j.stateMu.Lock()
	defer j.stateMu.Unlock()
	from := j.base + len(j.states) - 1
	j.holds = append(j.holds, from)
	return func() {
		j.stateMu.Lock()
		defer j.stateMu.Unlock()
		i := slices.Index(j.holds, from)
		j.holds = slices.Delete(j.holds, i, i+1)
		j.prune()
	}
}

func (j *crJSONL) write(row func(at time.Time) any) { j.writeAt(time.Time{}, row) }

func (j *crJSONL) writeAt(stamp time.Time, row func(at time.Time) any) {
	j.writeRow(stamp, false, crMessage{}, row)
}

func (j *crJSONL) event() (time.Time, func(row func(at time.Time) any)) {
	var at time.Time
	j.reach(func(s *crWriterState) {
		at = s.Reached
		j.open = append(j.open, at)
	})
	return at, func(row func(time.Time) any) { j.writeRow(at, true, crMessage{}, row) }
}

func (j *crJSONL) writeMessage(m crMessage, line any) {
	j.writeRow(time.Time{}, false, m, func(time.Time) any { return line })
}

func (j *crJSONL) writeRow(stamp time.Time, opened bool, m crMessage, row func(at time.Time) any) {
	if j.appendRow(stamp, opened, m, row) && j.onFail != nil {
		j.onFail(j.fault())
	}
}

func (j *crJSONL) appendRow(stamp time.Time, opened bool, m crMessage, row func(at time.Time) any) bool {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.err != nil {
		if stamp.IsZero() {
			stamp = j.now()
		}
		if opened {
			j.reach(func(*crWriterState) { j.settle(stamp) })
		}
		row(stamp)
		return false
	}
	j.reach(func(s *crWriterState) {
		if stamp.IsZero() {
			stamp = s.Reached
		}
		if !opened {
			j.open = append(j.open, stamp)
		}
		s.flight = m
	})
	v := row(stamp)
	if j.closed {
		return j.fail(errors.New("written after it was closed"))
	}
	b, err := json.Marshal(v)
	if err != nil {
		return j.fail(err)
	}
	b = append(b, '\n')
	if _, err := j.w.Write(b); err != nil {
		return j.fail(err)
	}
	if err := j.w.Flush(); err != nil {
		return j.fail(err)
	}
	j.sha.Write(b)
	j.bytes += int64(len(b))
	j.lines++
	j.reach(func(s *crWriterState) {
		j.settle(stamp)
		s.Bytes, s.Lines, s.SHA256 = j.bytes, j.lines, hex.EncodeToString(j.sha.Sum(nil))
		s.last, s.flight = m, crMessage{}
	})
	return false
}

func (j *crJSONL) reached(deadline time.Time) crWriterState {
	j.stateMu.Lock()
	defer j.stateMu.Unlock()
	i := len(j.states) - 1
	for i > 0 && j.states[i].Reached.After(deadline) {
		i--
	}
	return j.states[i]
}

func (j *crJSONL) sealed(at, deadline time.Time, now func() time.Time) crWriterState {
	for {
		past := now().After(deadline)
		s := j.reached(deadline)
		switch {
		case s.Error != "" || !s.writing || s.stamp.After(at):
			return s
		case past:
			s.Failed, s.Error, s.Stalled = s.stamp, fmt.Sprintf("%s: the writer was still writing a row stamped by the seal's moment at its bound, so its rows end at its last whole write", j.path), true
			return s
		}
		time.Sleep(time.Millisecond)
	}
}

func (j *crJSONL) failure() error {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.err
}

func (j *crJSONL) fault() crFault {
	j.mu.Lock()
	defer j.mu.Unlock()
	return crFault{At: j.failedAt, Err: j.err}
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
	if err := j.w.Flush(); err != nil {
		j.fail(err)
	}
	if err := j.f.Close(); err != nil {
		j.fail(err)
	}
	return j.err
}

const (
	crKVStream          = "KV_" + bus.CIStateBucket
	crKVSubjectPrefix   = "$KV." + bus.CIStateBucket + "."
	crKVRepublishPrefix = "loadgen.ci-requested.kv."
)

const (
	crKeyRecord = "record"
	crKeyVerify = "verify"
	crKeyRead   = "read"
	crKeyOther  = "other"
)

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

func crRecordKeyOf(requestKey string) string {
	_, rest, _ := strings.Cut(requestKey, ".")
	return rest
}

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

type crNotification struct {
	Seq       uint64    `json:"seq"`
	T         time.Time `json:"t"`
	Subject   string    `json:"subject"`
	DedupeKey string    `json:"dedupe_key"`
	IssuedAt  int64     `json:"issued_at,omitempty"`
	Error     string    `json:"error,omitempty"`
}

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

type crGap struct {
	From  uint64    `json:"from"`
	To    uint64    `json:"to"`
	At    time.Time `json:"at"`
	After time.Time `json:"after_stored"`
}

type crObserved struct {
	seq    uint64
	stored time.Time
	line   any
}

type crStreamObserver struct {
	name       string
	stream     jetstream.Stream
	consumer   jetstream.Consumer
	conn       *nats.Conn
	filter     string
	out        *crJSONL
	rows       *crJSONL
	contiguous bool
	decode     func(seq uint64, stored time.Time, subject string, header nats.Header, data []byte) any

	ch       chan crObserved
	cc       jetstream.ConsumeContext
	sub      *nats.Subscription
	subDone  chan struct{}
	done     chan struct{}
	failed   chan crFault
	sendMu   sync.RWMutex
	stopped  bool
	stopping atomic.Bool

	mu       sync.Mutex
	lastSeq  uint64
	stored   time.Time
	firstSeq uint64
	lines    int64
	failure  error
	gaps     []crGap
	errs     []crFaultRecord
}

func newCrStreamObserver(name string, stream jetstream.Stream, contiguous bool, out, rows *crJSONL,
	decode func(seq uint64, stored time.Time, subject string, header nats.Header, data []byte) any) *crStreamObserver {
	o := &crStreamObserver{
		name: name, stream: stream, out: out, rows: rows, contiguous: contiguous, decode: decode,
		ch: make(chan crObserved, 1<<16), done: make(chan struct{}), failed: make(chan crFault, 1),
	}
	go o.writeLoop()
	return o
}

func startCrStreamObserver(ctx context.Context, js jetstream.JetStream, name, streamName, filter string, out, rows *crJSONL,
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
	o := newCrStreamObserver(name, stream, false, out, rows, decode)
	o.consumer, o.conn, o.filter = consumer, js.Conn(), filter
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

func startCrKVObserver(ctx context.Context, nc *nats.Conn, js jetstream.JetStream, out, rows *crJSONL) (*crStreamObserver, error) {
	stream, err := js.Stream(ctx, crKVStream)
	if err != nil {
		return nil, fmt.Errorf("%s: stream: %w", crKVStream, err)
	}
	if err := crKVEmpty(stream.CachedInfo()); err != nil {
		return nil, err
	}
	o := newCrStreamObserver(crKVStream, stream, true, out, rows, func(seq uint64, t time.Time, subject string, header nats.Header, b []byte) any {
		return crDecodeKV(seq, t, subject, header, b)
	})
	o.subDone, o.conn, o.filter = make(chan struct{}), nc, crKVSubjectPrefix+">"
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

func crKVEmpty(info *jetstream.StreamInfo) error {
	if info.State.LastSeq != 0 {
		return fmt.Errorf("CI bucket was not empty before events: last revision %d", info.State.LastSeq)
	}
	return nil
}

func (o *crStreamObserver) note(message string) {
	o.mu.Lock()
	full := len(o.errs) >= 100
	if !full {
		o.errs = append(o.errs, crFaultRecord{At: time.Now().UTC(), Error: message})
	}
	o.mu.Unlock()
	if !full {
		o.row(crRecordRow{Stream: o.name, Note: &crFaultRecord{Error: message}})
	}
}

func (o *crStreamObserver) row(r crRecordRow) {
	if o.rows != nil {
		o.rows.write(func(at time.Time) any {
			r.T = at
			if r.Note != nil {
				r.Note.At = at
			}
			return r
		})
	}
}

func (o *crStreamObserver) fail(err error) {
	select {
	case o.failed <- crFault{At: time.Now().UTC(), Err: err}:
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
	o.send(crObserved{seq: meta.Sequence.Stream, stored: meta.Timestamp, line: o.decode(meta.Sequence.Stream, meta.Timestamp, msg.Subject(), msg.Headers(), msg.Data())})
}

func (o *crStreamObserver) handleRepublished(msg *nats.Msg) {
	seq, stored, subject, err := crRepublished(msg.Header)
	if err != nil {
		o.note("republished: " + err.Error())
		o.fail(fmt.Errorf("%s: a republished message without its stored headers: %w", o.name, err))
		return
	}
	o.send(crObserved{seq: seq, stored: stored, line: o.decode(seq, stored, subject, msg.Header, msg.Data)})
}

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
		if observed.seq <= o.lastSeq || o.failure != nil {
			o.mu.Unlock()
			continue
		}
		var gap *crGap
		if o.contiguous && observed.seq != o.lastSeq+1 {
			gap = &crGap{From: o.lastSeq + 1, To: observed.seq - 1, At: time.Now().UTC(), After: o.stored}
			o.gaps = append(o.gaps, *gap)
		}
		o.mu.Unlock()
		if gap != nil {
			o.row(crRecordRow{Stream: o.name, Gap: gap})
		}
		o.out.writeMessage(crMessage{seq: observed.seq, stored: observed.stored}, observed.line)
		err := o.out.failure()
		o.mu.Lock()
		if err != nil {
			o.failure = err
		} else {
			if o.firstSeq == 0 {
				o.firstSeq = observed.seq
			}
			o.lastSeq, o.stored = observed.seq, observed.stored
			o.lines++
		}
		o.mu.Unlock()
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

func (o *crStreamObserver) last() uint64 {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.lastSeq
}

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
				target++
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

type crBoundaryObserver struct {
	Stream              string          `json:"stream"`
	Filter              string          `json:"filter"`
	TargetSeq           uint64          `json:"target_seq"`
	TargetStreamCreated int64           `json:"target_stream_created,omitempty"`
	WrittenSeq          uint64          `json:"written_seq"`
	WrittenStored       time.Time       `json:"written_stored"`
	CaughtUp            bool            `json:"caught_up"`
	Missed              bool            `json:"missed"`
	HeldSeq             uint64          `json:"held_seq"`
	HeldStored          time.Time       `json:"held_stored"`
	Error               string          `json:"error,omitempty"`
	Gaps                []crGap         `json:"gaps,omitempty"`
	Errors              []crFaultRecord `json:"-"`
	prefix              *crKVPrefix
	proven              time.Time
	writer              *crJSONL
}

func (o *crBoundaryObserver) take(s crWriterState, at time.Time) {
	o.WrittenSeq, o.WrittenStored, o.HeldSeq, o.HeldStored = s.last.seq, s.last.stored, s.flight.seq, s.flight.stored
	o.CaughtUp = o.Error == "" && o.WrittenSeq >= o.TargetSeq
	o.Missed = !o.covers(at)
}

type crPosition struct {
	written      uint64
	wholeThrough time.Time
	caughtUp     bool
	held         uint64
	heldStored   time.Time
}

func (o crBoundaryObserver) position() crPosition {
	p := crPosition{written: o.WrittenSeq, caughtUp: o.CaughtUp && o.WrittenSeq >= o.TargetSeq, held: o.HeldSeq, heldStored: o.HeldStored}
	if o.Stream == crKVStream {
		switch {
		case o.prefix == nil:
			p.wholeThrough = o.WrittenStored
		case o.WrittenSeq >= o.prefix.last:
			p.written, p.wholeThrough = o.prefix.last, o.prefix.stored
		default:
			p.wholeThrough = o.prefix.writtenStored
		}
		p.caughtUp = p.written >= o.TargetSeq
		if p.held != p.written+1 {
			p.held, p.heldStored = 0, time.Time{}
		}
	} else if !o.WrittenStored.IsZero() {
		p.wholeThrough = o.WrittenStored.Add(-time.Nanosecond)
	}
	p.caughtUp = p.caughtUp && o.Error == ""
	return p
}

func (o crBoundaryObserver) cut() uint64 {
	written := o.position().written
	if o.Error != "" {
		return written
	}
	return min(o.TargetSeq, written)
}

func (o crBoundaryObserver) tailFrom(at time.Time) time.Time {
	p := o.position()
	tail := p.wholeThrough.Add(time.Nanosecond)
	switch {
	case p.caughtUp:
		tail = at.Add(time.Nanosecond)
	case o.Error == "" && p.held != 0:
		tail = p.heldStored
	}
	if o.proven.After(tail) {
		return o.proven
	}
	return tail
}

func (o crBoundaryObserver) covers(m time.Time) bool {
	return o.tailFrom(m).After(m)
}

func (o crBoundaryObserver) catchUpProblems(at time.Time) []string {
	p := o.position()
	switch {
	case o.Error != "":
		return []string{fmt.Sprintf("observer %s did not read its target within %s of %s (%s), so it is cut at sequence %d, its own written position", o.Stream, crCatchUpBound, crTimeText(at), o.Error, p.written)}
	case !o.covers(at):
		return []string{fmt.Sprintf("observer %s did not write every message its filter %s selects that was stored by %s within %s of it: its target was sequence %d and it wrote up to sequence %d", o.Stream, o.Filter, crTimeText(at), crCatchUpBound, o.TargetSeq, p.written)}
	default:
		return nil
	}
}

func (o crBoundaryObserver) gapProblems(at time.Time) []string {
	if len(o.Gaps) == 0 && len(o.Errors) == 0 {
		return nil
	}
	return []string{fmt.Sprintf("observer %s recorded gaps=%d %+v among the sequences up to %d, and errors=%v up to %s", o.Stream, len(o.Gaps), o.Gaps, o.cut(), o.Errors, crTimeText(at))}
}

func (o crBoundaryObserver) problems(at time.Time) []string {
	return append(o.catchUpProblems(at), o.gapProblems(at)...)
}

func crKVAt(observers []crBoundaryObserver) (crBoundaryObserver, bool) {
	for _, o := range observers {
		if o.Stream == crKVStream {
			return o, true
		}
	}
	return crBoundaryObserver{}, false
}

const crNoMessageFound = 10037

func (o *crStreamObserver) lastSelected(ctx context.Context) (uint64, int64, error) {
	if o.contiguous {
		info, err := o.stream.Info(ctx)
		if err != nil {
			return 0, 0, err
		}
		var created int64
		if o.name == crKVStream && info.Created.UnixNano() > 0 {
			created = info.Created.UnixNano()
		}
		return info.State.LastSeq, created, nil
	}
	request, err := json.Marshal(map[string]string{"last_by_subj": o.filter})
	if err != nil {
		return 0, 0, err
	}
	msg, err := o.conn.RequestWithContext(ctx, "$JS.API.STREAM.MSG.GET."+o.stream.CachedInfo().Config.Name, request)
	if err != nil {
		return 0, 0, err
	}
	var answer struct {
		Message *struct {
			Seq uint64 `json:"seq"`
		} `json:"message"`
		Error *struct {
			ErrCode     int    `json:"err_code"`
			Description string `json:"description"`
		} `json:"error"`
	}
	if err := json.Unmarshal(msg.Data, &answer); err != nil {
		return 0, 0, err
	}
	switch {
	case answer.Error != nil && answer.Error.ErrCode == crNoMessageFound:
		return 0, 0, nil
	case answer.Error != nil:
		return 0, 0, fmt.Errorf("last message of %s: %s (%d)", o.filter, answer.Error.Description, answer.Error.ErrCode)
	case answer.Message == nil:
		return 0, 0, fmt.Errorf("last message of %s: an answer with no message", o.filter)
	}
	return answer.Message.Seq, 0, nil
}

func (o *crStreamObserver) snapshot(at, deadline time.Time, catchUp bool) crBoundaryObserver {
	ctx, cancel := context.WithDeadline(context.Background(), deadline)
	defer cancel()
	s := crBoundaryObserver{Stream: o.name, Filter: o.filter, writer: o.out}
	target, created, err := o.lastSelected(ctx)
	if err != nil {
		s.Error = "read the target: " + err.Error()
	} else {
		s.TargetStreamCreated = created
	}
	s.TargetSeq = target
	s.take(o.out.reached(deadline), at)
	for catchUp && s.Missed && ctx.Err() == nil {
		select {
		case <-ctx.Done():
		case <-time.After(10 * time.Millisecond):
		}
		s.take(o.out.reached(deadline), at)
	}
	return s
}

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

type crObserverRecord struct {
	Stream   string          `json:"stream"`
	Filter   string          `json:"filter"`
	FirstSeq uint64          `json:"first_seq"`
	LastSeq  uint64          `json:"last_seq"`
	Lines    int64           `json:"lines"`
	Gaps     []crGap         `json:"gaps"`
	Errors   []crFaultRecord `json:"errors"`
	CaughtUp bool            `json:"caught_up"`
	EndSeq   uint64          `json:"end_seq"`
}

func (o *crStreamObserver) record(filter string) crObserverRecord {
	o.mu.Lock()
	defer o.mu.Unlock()
	return crObserverRecord{
		Stream: o.name, Filter: filter, FirstSeq: o.firstSeq, LastSeq: o.lastSeq, Lines: o.lines,
		Gaps: slices.Clone(o.gaps), Errors: slices.Clone(o.errs),
	}
}

const crLeaseQuery = `select coalesce(split_part(a.application_name, '/', 1), ''), l.pid
	from pg_locks l left join pg_stat_activity a on a.pid = l.pid
	where l.locktype = 'advisory' and l.granted and l.objsubid = 2
	  and l.database = (select oid from pg_database where datname = current_database())
	  and l.classid = 1280266064::oid and l.objid = hashtext('ci-verify')::oid`

const crLeasePoll = 250 * time.Millisecond

type crLeaseSample struct {
	T          time.Time `json:"t"`
	Holder     string    `json:"holder"`
	BackendPID int32     `json:"backend_pid,omitempty"`
	Holders    int       `json:"holders"`
	Heartbeat  bool      `json:"heartbeat,omitempty"`
	Error      string    `json:"error,omitempty"`
}

type crLeasePoller struct {
	connMu sync.Mutex
	conn   *pgx.Conn
	out    *crJSONL
	failed chan crFault
	done   chan struct{}
}

func startCrLeasePoller(ctx context.Context, dsn string, out *crJSONL) (*crLeasePoller, error) {
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		return nil, fmt.Errorf("lease poller: %w", err)
	}
	p := &crLeasePoller{conn: conn, out: out, failed: make(chan crFault, 1), done: make(chan struct{})}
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
				p.out.write(func(at time.Time) any { return crLeaseSample{T: at, Error: err.Error()} })
			}
			if failures >= 40 {
				select {
				case p.failed <- crFault{At: time.Now().UTC(), Err: fmt.Errorf("lease poller: %d reads in a row failed, the last: %w", failures, err)}:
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
			p.out.write(func(at time.Time) any {
				s.T = at
				return s
			})
			lastWritten, last = s.T, s
		}
	}
}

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
