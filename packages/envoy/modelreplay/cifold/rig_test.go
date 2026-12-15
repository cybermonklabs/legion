package cifold

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
)

// replayHead is the one head of the model.
var replayHead = cievidence.Head{Owner: "octo", Repo: "fold", SHA: "5e1f0c2a9b8d7e6f5a4b3c2d1e0f9a8b7c6d5e4f"}

// checkName is the one name of both runs.
const checkName = "build"

// The bounds of the replay's waits on Go: a call of the store, and a loop's work after a step,
// both answered in milliseconds in a correct run.
const (
	callWait = 20 * time.Second
	stepWait = 20 * time.Second
	pollWait = 2 * time.Millisecond
)

// The summary loop's debounce and the grid of its passes in the replay, both on the replay's own
// moments (virtualClock), which move only where the replay moves them: a claim stays fresh for twice
// the debounce (claimWindow), so every replica of one crashing pass, which runs at one moment, finds
// the claims the replicas before it left fresh, and the replay moves the moments past both before
// each pass, so every record is quiet and every claim a crash left is stale.
const (
	settleDebounce = 30 * time.Second
	settleTick     = time.Millisecond
	beforePass     = 3*settleDebounce + time.Millisecond
	// passOver is how far past the replay's moment a replica's clock reads once its one pass has
	// ended, so no wake of its loop arms another pass before the replay stops the loop.
	passOver = 1000 * time.Hour
)

// expiryStep is how far the replay moves the listener's moment, for the expiry step alone, to bring
// the record's expiry: past the seven days a series lives after its last change (D3, D15), whose
// deadline the stream leader's stored time sets, with an hour more than the run itself can take.
const expiryStep = 7*24*time.Hour + time.Hour

// sweepEvery is how often the revision loop's expiry sweep reads its index for series due
// (internal/cistore/revision_accounting.go, expirySweepEvery): moving the loop's clock that far
// runs one sweep.
const sweepEvery = time.Minute

// moment is the base of every time the replay gives GitHub's runs and reads.
var moment = time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)

// startedAt and completedAt are run id's start and completion: one each, whatever its conclusion,
// so an observation of a status and conclusion is one observation, as the model has it.
func startedAt(id int64) time.Time   { return moment.Add(time.Duration(id) * time.Hour) }
func completedAt(id int64) time.Time { return startedAt(id).Add(10 * time.Minute) }

// readAt is the read time of the model's read of time t: the model orders read times alone.
func readAt(t int64) time.Time { return moment.Add(48*time.Hour + time.Duration(t)*time.Minute) }

var statusWords = map[int64]string{statusQueued: "queued", statusInProgress: "in_progress", statusCompleted: "completed"}

// The two Apps of the head: App A makes run 1, and run 2 where it reruns run 1; App B makes run 2
// where a second App runs a check of the same name (secondApp, github.shared).
type app struct{ id, slug, suite string }

var (
	appA = app{id: "4242", slug: "fold-ci", suite: "70"}
	appB = app{id: "5353", slug: "fold-ci-b", suite: "71"}
)

// runURL is run id's link on GitHub.
func runURL(id int64) string {
	return fmt.Sprintf("https://github.com/%s/%s/runs/%d", replayHead.Owner, replayHead.Repo, id)
}

// observationOf is GitHub's observation of run id at s, as the webhook maps a check run
// (contracts.GithubCIObservation), with every field a revision's run carries, naming pull request
// number ("" for a read answer's run, which names none). shared says run 2 is App B's.
func observationOf(id int64, s modelRunState, number string, shared bool) contracts.CIObservation {
	by := appA
	if id == 2 && shared {
		by = appB
	}
	o := contracts.CIObservation{
		Owner: replayHead.Owner, Repo: replayHead.Repo, Number: number, SHA: replayHead.SHA,
		AppID: by.id, AppSlug: by.slug, CheckName: checkName, CheckRunID: uint64(id), CheckSuiteID: by.suite,
		URL: runURL(id), Status: statusWords[s.Status], Conclusion: s.Conclusion,
	}
	if s.Status >= statusInProgress {
		o.StartedAt = startedAt(id).Format(time.RFC3339)
		o.ObservedAt = o.StartedAt
	}
	if s.Status == statusCompleted {
		o.CompletedAt = completedAt(id).Format(time.RFC3339)
		o.ObservedAt = o.CompletedAt
	}
	return o
}

// virtualClock is the moment every store, writer and summary pass of the rig stamps and judges by:
// a base it took at its start and the offset the replay moved it by, which only grows, plus, for
// the expiry step alone, expiryStep. No wall time moves it, so a debounce, a claim's freshness and a
// series' deadline end only where the replay moves the moment past them.
type virtualClock struct {
	base   time.Time
	offset atomic.Int64
	jump   atomic.Int64
}

func (v *virtualClock) now() time.Time {
	return v.base.Add(time.Duration(v.offset.Load() + v.jump.Load()))
}

func (v *virtualClock) advance(d time.Duration) { v.offset.Add(int64(d)) }

// stamps is a clock whose moments are v's and whose waits are the wall clock's, so a write's
// backoff after a lost compare-and-swap ends by itself.
func (v *virtualClock) stamps() clock.Clock { return clocktest.WithNow(clock.Real(), v.now) }

// passClock is a summary replica's clock: its moments are now's, its waits the wall clock's, and
// the grid of its summary loop's passes (the one timer it makes) a fake the replay moves, so the loop
// runs exactly the one pass the replay starts.
type passClock struct {
	clock.Clock
	grid *clocktest.Fake
	now  func() time.Time
}

func (c passClock) Now() time.Time { return c.now() }

func (c passClock) NewTimer(d time.Duration) clock.Timer { return c.grid.NewTimer(d) }

// rig is one trace's Go side, on an account of its own on the package's NATS server: the
// listener's store with its revision loop, Dispatch's writer, the revisions stream behind a gate
// the replay opens one send at a time, and the summary loop's replicas, each a store of its own
// on a connection of its own that runs one pass. Frozen old-build writes go directly to records.
type rig struct {
	t       *testing.T
	url     string
	conn    *nats.Conn
	js      jetstream.JetStream
	logs    *logtest.Buffer
	logger  *logging.Logger
	virtual *virtualClock
	store   *cistore.Store
	writer  *cistore.Writer
	reader  *cistore.Reader
	records jetstream.KeyValue
	gate    *revisionGate
	loop    *revisionLoop
	// settlements is every settlement envelope this build's summary replicas published, in order.
	settlements *settlementLog
}

func newRig(t *testing.T) *rig {
	t.Helper()
	r := &rig{t: t, url: testnats.URL(t), logs: &logtest.Buffer{}, settlements: &settlementLog{},
		virtual: &virtualClock{base: time.Now().UTC().Truncate(time.Millisecond)}}
	r.logger = logging.NewWithWriter("cifold", r.logs)
	t.Cleanup(func() {
		if t.Failed() {
			lines := strings.Split(strings.TrimSpace(r.logs.String()), "\n")
			t.Logf("the Go side's last log lines:\n%s", strings.Join(lines[max(0, len(lines)-80):], "\n"))
		}
	})
	r.conn = bustest.Connect(t, r.url)
	legacy, err := r.conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	if r.js, err = jetstream.New(r.conn, testnats.RequestTimeout(t)); err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	ctx, cancel := call()
	defer cancel()
	bucket := cistore.EvidenceBucketConfig()
	bucket.Replicas, bucket.MaxBytes = 1, 64<<20
	if _, err := r.js.CreateKeyValue(ctx, bucket); err != nil {
		t.Fatalf("make the evidence bucket: %v", err)
	}
	if _, err := r.js.CreateStream(ctx, jetstream.StreamConfig{
		Name: cievidence.RevisionsStream, Subjects: []string{cievidence.RevisionsSubjects},
		Storage: jetstream.MemoryStorage, Duplicates: 2 * time.Minute,
	}); err != nil {
		t.Fatalf("make the revisions stream: %v", err)
	}
	// Provisioning makes Dispatch's durable beside the stream, and the revision loop sends nothing
	// to a revisions stream no consumer reads.
	if _, err := r.js.CreateOrUpdateConsumer(ctx, cievidence.RevisionsStream, jetstream.ConsumerConfig{
		Durable: cievidence.DispatchDurable, AckPolicy: jetstream.AckExplicitPolicy, FilterSubject: cievidence.RevisionsSubjects,
	}); err != nil {
		t.Fatalf("make Dispatch's durable: %v", err)
	}
	handle, err := cistore.OpenEvidenceBucket(ctx, r.conn, legacy)
	if err != nil {
		t.Fatalf("open the evidence bucket: %v", err)
	}
	if r.store, err = cistore.Open(ctx, r.conn, r.logger, cistore.WithReplicas(1), cistore.WithTTL(time.Hour),
		cistore.WithEvidenceBucket(handle), cistore.WithClock(r.virtual.stamps())); err != nil {
		t.Fatalf("open the listener's store: %v", err)
	}
	t.Cleanup(r.store.StopWatch)
	if err := r.store.WaitForCacheReady(ctx); err != nil {
		t.Fatalf("the listener's cache: %v", err)
	}
	if r.writer, err = cistore.OpenWriter(r.conn, legacy, r.logger, nil, cistore.WithWriterEvidenceBucket(handle),
		cistore.WithWriterClock(r.virtual.stamps())); err != nil {
		t.Fatalf("open Dispatch's writer: %v", err)
	}
	if r.reader, err = cistore.OpenReader(r.conn, legacy); err != nil {
		t.Fatalf("open a reader: %v", err)
	}
	if r.records, err = r.js.KeyValue(ctx, cievidence.BucketName); err != nil {
		t.Fatalf("open the CI bucket: %v", err)
	}
	r.gate = &revisionGate{JetStream: r.js, calls: make(chan *pendingSend, 4)}
	if err := r.startLoop(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(r.stopLoop)
	return r
}

// call is a context for one call of the store.
func call() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), callWait)
}

// head reads the head's state from the evidence bucket.
func (r *rig) head() (storedHead, error) {
	ctx, cancel := call()
	defer cancel()
	return readStoredHead(ctx, r.conn, replayHead)
}

// pullRecord is pull request p's record of the head, as main's readers read it (cistore.Reader).
func (r *rig) pullRecord(p int64) (cistore.State, bool, error) {
	ctx, cancel := call()
	defer cancel()
	return r.reader.Head(ctx, replayHead.Owner, replayHead.Repo, fmt.Sprint(p), replayHead.SHA)
}

// within polls holds until it reports true, or answers an error naming what once stepWait has
// passed or holds fails.
func within(what string, holds func() (bool, error)) error {
	deadline := time.Now().Add(stepWait)
	for {
		ok, err := holds()
		if err != nil {
			return fmt.Errorf("%s: %w", what, err)
		}
		if ok {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("Go did not %s within %s", what, stepWait)
		}
		time.Sleep(pollWait)
	}
}

// revisionLoop is one run of the listener's revision loop: a process's, which a crash ends and a
// start begins again. Its clock moves only when the replay moves it, so none of its waits (a
// send's acknowledgement, a failed send's retry, its expiry sweep) ends by itself.
type revisionLoop struct {
	cancel context.CancelFunc
	loop   *cistore.RevisionLoop
	clock  *clocktest.Fake
}

func (r *rig) startLoop() error {
	ctx, cancel := context.WithCancel(context.Background())
	fake := clocktest.Held()
	r.gate.setCancel(cancel)
	loop, err := cistore.StartRevisionLoop(ctx, r.store, cistore.RevisionLoopConfig{Revisions: r.gate, Send: true, Clock: fake})
	if err != nil {
		cancel()
		return fmt.Errorf("start the revision loop: %w", err)
	}
	r.loop = &revisionLoop{cancel: cancel, loop: loop, clock: fake}
	return nil
}

// stopLoop ends the revision loop's run and waits until it has stopped.
func (r *rig) stopLoop() {
	if r.loop == nil {
		return
	}
	r.loop.cancel()
	select {
	case <-r.loop.loop.Done():
	case <-time.After(stepWait):
		r.t.Errorf("the revision loop did not stop within %s", stepWait)
	}
	r.loop = nil
}

// revisionGate is the revisions stream as the revision loop publishes to it: each send waits in
// PublishMsg until the replay decides it, so a revision is published when the model publishes it
// and the loop's send of the next one begins only after.
type revisionGate struct {
	jetstream.JetStream
	calls chan *pendingSend

	mu        sync.Mutex
	cancel    context.CancelFunc
	published []publishedRevision
}

// publishedRevision is a revision the stream took: its text decoded, and whether the stream took it
// as a duplicate of a send before it (its message id).
type publishedRevision struct {
	revision  cievidence.Revision
	duplicate bool
}

// sendDecision is what the replay does with a send.
type sendDecision int

const (
	// sendPublish publishes the revision and answers the stream's acknowledgement.
	sendPublish sendDecision = iota
	// sendCrash publishes the revision and ends the loop before it marks the acknowledgement: the
	// process crashed between the two.
	sendCrash
	// sendDrop ends the loop before it publishes: the process stopped with the send in flight.
	sendDrop
)

// pendingSend is one send of the loop waiting in the gate: its revision decoded, the channel the
// replay's decision goes to, and done, closed once PublishMsg returns.
type pendingSend struct {
	revision cievidence.Revision
	decide   chan sendDecision
	done     chan struct{}
}

func (g *revisionGate) setCancel(cancel context.CancelFunc) {
	g.mu.Lock()
	g.cancel = cancel
	g.mu.Unlock()
}

func (g *revisionGate) PublishMsg(ctx context.Context, msg *nats.Msg, opts ...jetstream.PublishOpt) (*jetstream.PubAck, error) {
	revision, err := cievidence.DecodeRevision(msg.Subject, msg.Data)
	if err != nil {
		return nil, fmt.Errorf("the gate read no revision: %w", err)
	}
	p := &pendingSend{revision: revision, decide: make(chan sendDecision, 1), done: make(chan struct{})}
	defer close(p.done)
	select {
	case g.calls <- p:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	var decision sendDecision
	select {
	case decision = <-p.decide:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	if decision == sendDrop {
		g.endLoop()
		return nil, context.Canceled
	}
	publish, cancel := context.WithTimeout(context.Background(), callWait)
	defer cancel()
	ack, err := g.JetStream.PublishMsg(publish, msg, opts...)
	if err == nil {
		g.mu.Lock()
		g.published = append(g.published, publishedRevision{revision: revision, duplicate: ack.Duplicate})
		g.mu.Unlock()
	}
	if decision == sendCrash {
		g.endLoop()
		return nil, context.Canceled
	}
	return ack, err
}

// endLoop ends the run of the loop whose send waits in the gate.
func (g *revisionGate) endLoop() {
	g.mu.Lock()
	cancel := g.cancel
	g.mu.Unlock()
	cancel()
}

// publishedLog is each revision the stream took, in order.
func (g *revisionGate) publishedLog() []publishedRevision {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]publishedRevision(nil), g.published...)
}

// settlementLog is every settlement envelope this build's summary replicas published, whole, with
// its payload decoded.
type settlementLog struct {
	mu        sync.Mutex
	published []publishedSettlement
}

type publishedSettlement struct {
	number   string
	envelope contracts.Envelope
	summary  cistore.Summary
}

func (l *settlementLog) add(s publishedSettlement) {
	l.mu.Lock()
	l.published = append(l.published, s)
	l.mu.Unlock()
}

func (l *settlementLog) since(n int) []publishedSettlement {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]publishedSettlement(nil), l.published[n:]...)
}

func (l *settlementLog) count() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.published)
}

// last is the last settlement published for pull request number, false for none.
func (l *settlementLog) last(number string) (publishedSettlement, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for i := len(l.published) - 1; i >= 0; i-- {
		if l.published[i].number == number {
			return l.published[i], true
		}
	}
	return publishedSettlement{}, false
}

// settlementPublisher is the publisher of one replica's pass: it keeps each envelope whole in the
// log, and where the pass crashes, closes the replica's connection once it has published, so the
// mark that follows fails as a crashed process's would.
type settlementPublisher struct {
	log       *settlementLog
	crash     bool
	conn      *nats.Conn
	published atomic.Int64
	err       atomic.Pointer[error]
}

func (p *settlementPublisher) Publish(env contracts.Envelope) error {
	var summary cistore.Summary
	if err := json.Unmarshal([]byte(env.Payload), &summary); err != nil {
		failed := fmt.Errorf("the replay read no summary in %q: %w", env.Payload, err)
		p.err.Store(&failed)
		return failed
	}
	p.log.add(publishedSettlement{number: summary.Number, envelope: env, summary: summary})
	p.published.Add(1)
	if p.crash {
		p.conn.Close()
	}
	return nil
}

// passObserver is a replica's summary observer: it says when the replica's one pass ended, and
// from then on the replica's clock reads passOver ahead, so the loop's wakes arm no other pass.
type passObserver struct {
	over      atomic.Bool
	ended     chan struct{}
	mu        sync.Mutex
	scheduled []string
}

func (o *passObserver) SummaryScheduled(key string, revision uint64, reason string) {
	o.mu.Lock()
	o.scheduled = append(o.scheduled, fmt.Sprintf("%s@%d:%s", key, revision, reason))
	o.mu.Unlock()
}

func (o *passObserver) SummaryPassEnded() {
	if o.over.CompareAndSwap(false, true) {
		o.ended <- struct{}{}
	}
}

// runPass runs one pass of the summary loop in a replica of the listener of its own: a store on a
// connection of its own, its cache read whole, its loop started and its grid moved to the loop's
// first pass, and stopped once that pass ended. Where crash is set the replica crashes after its
// first publication, before the mark. It answers how many settlements the pass published.
func (r *rig) runPass(crash bool) (int64, error) {
	conn := testnats.Connect(r.t, r.url)
	defer conn.Close()
	legacy, err := conn.JetStream(testnats.MaxWait(r.t))
	if err != nil {
		return 0, err
	}
	ctx, cancel := call()
	defer cancel()
	handle, err := cistore.OpenEvidenceBucket(ctx, conn, legacy)
	if err != nil {
		return 0, fmt.Errorf("open the evidence bucket for a summary replica: %w", err)
	}
	observer := &passObserver{ended: make(chan struct{}, 1)}
	grid := clocktest.New(r.virtual.now())
	clk := passClock{Clock: clock.Real(), grid: grid, now: func() time.Time {
		if observer.over.Load() {
			return r.virtual.now().Add(passOver)
		}
		return r.virtual.now()
	}}
	store, err := cistore.Open(ctx, conn, r.logger, cistore.WithReplicas(1), cistore.WithTTL(time.Hour),
		cistore.WithEvidenceBucket(handle), cistore.WithClock(clk), cistore.WithSummaryObserver(observer))
	if err != nil {
		return 0, fmt.Errorf("open a summary replica's store: %w", err)
	}
	defer store.StopWatch()
	if err := store.WaitForCacheReady(ctx); err != nil {
		return 0, fmt.Errorf("a summary replica's cache: %w", err)
	}
	pub := &settlementPublisher{log: r.settlements, crash: crash, conn: conn}
	loopCtx, stopLoop := context.WithCancel(context.Background())
	stopped := cistore.StartSummaryLoop(loopCtx, store, pub, settleDebounce, settleTick, nil, r.logger)
	grid.AwaitArmed(r.t, "the summary loop's first pass", 1)
	grid.Advance(settleTick)
	var waitErr error
	select {
	case <-observer.ended:
	case <-time.After(stepWait):
		waitErr = fmt.Errorf("the summary replica's pass did not end within %s", stepWait)
	}
	stopLoop()
	select {
	case <-stopped:
	case <-time.After(stepWait):
		waitErr = errors.Join(waitErr, fmt.Errorf("the summary loop did not stop within %s", stepWait))
	}
	if failed := pub.err.Load(); failed != nil {
		waitErr = errors.Join(waitErr, *failed)
	}
	return pub.published.Load(), waitErr
}
