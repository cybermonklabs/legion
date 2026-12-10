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

// The summary loop's debounce and tick in the replay. A claim stays fresh for twice the debounce
// (claimWindow), long enough that the next process of a crashing pass starts while the claim the
// one before it left is fresh, and passes it over; a claim a crash left is published again once it
// is stale.
const (
	settleDebounce = 500 * time.Millisecond
	settleTick     = 5 * time.Millisecond
)

// expiryStep is how far the replay moves the listener's clock to bring the record's expiry: past
// the seven days a series lives after its last change (D3, D15), whose deadline the stream leader's
// stored time sets.
const expiryStep = 7*24*time.Hour + 2*time.Minute

// sweepEvery is how often the revision loop's expiry sweep reads its index for series due
// (internal/cistore/revision_accounting.go, expirySweepEvery): moving the loop's clock that far
// runs one sweep.
const sweepEvery = time.Minute

// moment is the base of every time the replay gives GitHub's runs and reads.
var moment = time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)

// startedAt and completedAt are run id's start and completion: one each, so an observation of a
// status and conclusion is one observation, as the model has it ("What it leaves out", times).
func startedAt(id int64) time.Time   { return moment.Add(time.Duration(id) * time.Hour) }
func completedAt(id int64) time.Time { return startedAt(id).Add(10 * time.Minute) }

// readAt is the read time of the model's read of time t: the model orders read times alone.
func readAt(t int64) time.Time { return moment.Add(48*time.Hour + time.Duration(t)*time.Minute) }

var statusWords = map[int64]string{statusQueued: "queued", statusInProgress: "in_progress", statusCompleted: "completed"}

// observation is GitHub's observation of run id at status and conclusion, as the webhook maps a
// check run (contracts.GithubCIObservation), with every field a revision's run carries, naming
// pull request number ("" for none).
func observation(id, status int64, conclusion, number string) contracts.CIObservation {
	o := contracts.CIObservation{
		Owner: replayHead.Owner, Repo: replayHead.Repo, Number: number, SHA: replayHead.SHA,
		AppID: "4242", AppSlug: "fold-ci", CheckName: checkName, CheckRunID: uint64(id), CheckSuiteID: "70",
		URL: fmt.Sprintf("https://github.com/%s/%s/runs/%d", replayHead.Owner, replayHead.Repo, id), Status: statusWords[status], Conclusion: conclusion,
	}
	if status >= statusInProgress {
		o.StartedAt = startedAt(id).Format(time.RFC3339)
		o.ObservedAt = o.StartedAt
	}
	if status == statusCompleted {
		o.CompletedAt = completedAt(id).Format(time.RFC3339)
		o.ObservedAt = o.CompletedAt
	}
	return o
}

// rig is one trace's Go side, on an account of its own on the package's NATS server: the listener's
// store with its revision loop, Dispatch's writer, the revisions stream behind a gate the replay
// opens one send at a time, and the summary loop's process, which runs for a settlement step alone.
type rig struct {
	t      *testing.T
	url    string
	conn   *nats.Conn
	legacy nats.JetStreamContext
	logs   *logtest.Buffer
	logger *logging.Logger
	// offset moves the listener's and the writer's clock past a series' deadline for the expiry
	// step alone; their waits run on the real clock.
	offset atomic.Int64
	store  *cistore.Store
	writer *cistore.Writer
	reader *cistore.Reader
	gate   *revisionGate
	loop   *revisionLoop
	// summary is the process the summary loop runs in, nil until a settlement step opens one, and
	// again once a crash ended it.
	summary *summaryProcess
	// settlements is every settlement envelope the summary loops published, in order.
	settlements *settlementLog
}

func newRig(t *testing.T) *rig {
	t.Helper()
	r := &rig{t: t, url: testnats.URL(t), logs: &logtest.Buffer{}, settlements: &settlementLog{}}
	r.logger = logging.NewWithWriter("cifold", r.logs)
	t.Cleanup(func() {
		if t.Failed() {
			lines := strings.Split(strings.TrimSpace(r.logs.String()), "\n")
			t.Logf("the Go side's last log lines:\n%s", strings.Join(lines[max(0, len(lines)-60):], "\n"))
		}
	})
	r.conn = testnats.Connect(t, r.url)
	var err error
	if r.legacy, err = r.conn.JetStream(testnats.MaxWait(t)); err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	js, err := jetstream.New(r.conn, testnats.RequestTimeout(t))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), callWait)
	defer cancel()
	bucket := cistore.EvidenceBucketConfig()
	bucket.Replicas, bucket.MaxBytes = 1, 64<<20
	if _, err := js.CreateKeyValue(ctx, bucket); err != nil {
		t.Fatalf("make the evidence bucket: %v", err)
	}
	if _, err := js.CreateStream(ctx, jetstream.StreamConfig{
		Name: cievidence.RevisionsStream, Subjects: []string{cievidence.RevisionsSubjects},
		Storage: jetstream.MemoryStorage, Duplicates: 2 * time.Minute,
	}); err != nil {
		t.Fatalf("make the revisions stream: %v", err)
	}
	handle, err := cistore.OpenEvidenceBucket(ctx, r.conn, r.legacy)
	if err != nil {
		t.Fatalf("open the evidence bucket: %v", err)
	}
	listener := clocktest.WithNow(clock.Real(), func() time.Time { return time.Now().Add(time.Duration(r.offset.Load())) })
	if r.store, err = cistore.Open(ctx, r.conn, r.logger, cistore.WithReplicas(1), cistore.WithTTL(time.Hour),
		cistore.WithEvidenceBucket(handle), cistore.WithClock(listener)); err != nil {
		t.Fatalf("open the listener's store: %v", err)
	}
	t.Cleanup(r.store.StopWatch)
	if err := r.store.WaitForCacheReady(ctx); err != nil {
		t.Fatalf("the listener's cache: %v", err)
	}
	if r.writer, err = cistore.OpenWriter(r.conn, r.legacy, r.logger, nil, cistore.WithWriterEvidenceBucket(handle), cistore.WithWriterClock(listener)); err != nil {
		t.Fatalf("open Dispatch's writer: %v", err)
	}
	if r.reader, err = cistore.OpenReader(r.conn, r.legacy); err != nil {
		t.Fatalf("open a reader: %v", err)
	}
	r.gate = &revisionGate{JetStream: js, calls: make(chan *pendingSend, 4)}
	if err := r.startLoop(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		r.stopLoop()
		if r.summary != nil {
			r.summary.end()
		}
	})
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

// publishedRevision is a revision the stream took: its sequence, its text decoded, and whether the
// stream took it as a duplicate of a send before it (its message id).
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

// pendingSend is one send of the loop waiting in the gate: its revision decoded, and the channel
// the replay's decision goes to, and done, closed once PublishMsg returns.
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

// settlementLog is every settlement envelope the summary loops published, decoded.
type settlementLog struct {
	mu        sync.Mutex
	published []publishedSettlement
}

type publishedSettlement struct {
	number     string
	generation uint64
	checkRuns  []cistore.CheckRunRef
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

// summaryProcess is the process the summary loop runs in: a listener's store of its own, on a
// connection of its own, which a crash closes.
type summaryProcess struct {
	conn  *nats.Conn
	store *cistore.Store
}

func (r *rig) openSummary() (*summaryProcess, error) {
	conn := testnats.Connect(r.t, r.url)
	legacy, err := conn.JetStream(testnats.MaxWait(r.t))
	if err != nil {
		return nil, err
	}
	ctx, cancel := call()
	defer cancel()
	handle, err := cistore.OpenEvidenceBucket(ctx, conn, legacy)
	if err != nil {
		return nil, fmt.Errorf("open the evidence bucket for the summary loop: %w", err)
	}
	store, err := cistore.Open(ctx, conn, r.logger, cistore.WithReplicas(1), cistore.WithTTL(time.Hour), cistore.WithEvidenceBucket(handle))
	if err != nil {
		return nil, fmt.Errorf("open the summary loop's store: %w", err)
	}
	if err := store.WaitForCacheReady(ctx); err != nil {
		return nil, fmt.Errorf("the summary loop's cache: %w", err)
	}
	return &summaryProcess{conn: conn, store: store}, nil
}

func (p *summaryProcess) end() {
	p.store.StopWatch()
	p.conn.Close()
}

// settlementPublisher is the publisher of one pass of the summary loop: it decodes each envelope
// into the log, and where the pass crashes, closes the process's connection once it has published,
// so the mark that follows fails as a crashed process's would.
type settlementPublisher struct {
	log   *settlementLog
	crash bool
	conn  *nats.Conn
}

func (p *settlementPublisher) Publish(env contracts.Envelope) error {
	var summary cistore.Summary
	if err := json.Unmarshal([]byte(env.Payload), &summary); err != nil {
		return fmt.Errorf("the replay read no summary: %w", err)
	}
	p.log.add(publishedSettlement{number: summary.Number, generation: summary.Generation, checkRuns: summary.CheckRuns})
	if p.crash {
		p.conn.Close()
	}
	return nil
}

// runSummaryPass runs the summary loop in process until done reports true, then stops it.
func (r *rig) runSummaryPass(process *summaryProcess, crash bool, done func() (bool, error)) error {
	ctx, cancel := context.WithCancel(context.Background())
	stopped := cistore.StartSummaryLoop(ctx, process.store, &settlementPublisher{log: r.settlements, crash: crash, conn: process.conn},
		settleDebounce, settleTick, nil, r.logger)
	err := within("settle the pull requests the model settles", done)
	cancel()
	select {
	case <-stopped:
	case <-time.After(stepWait):
		return errors.Join(err, fmt.Errorf("the summary loop did not stop within %s", stepWait))
	}
	return err
}
