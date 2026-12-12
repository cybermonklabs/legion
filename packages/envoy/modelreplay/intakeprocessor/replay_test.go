//go:build unix

package intakeprocessor_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/intake/delivery"
	"github.com/sjawhar/envoy/internal/intake/held"
	"github.com/sjawhar/envoy/internal/intake/intaketest"
	"github.com/sjawhar/envoy/internal/intake/lease"
	"github.com/sjawhar/envoy/internal/intake/pending"
	"github.com/sjawhar/envoy/internal/intake/processor"
	"github.com/sjawhar/envoy/internal/intake/proctest"
	"github.com/sjawhar/envoy/internal/intake/receiver"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/modelreplay"
)

func TestMain(m *testing.M) { os.Exit(testnats.Main(m)) }

// replayRun is the Quint run the replay's traces come from: the main module of
// tests/models/intake-processor/intake_processor.qnt, at a fixed seed and bounds whose traces take
// every action of the model's step (modelActions) and end a verify request each way
// (requestEnds).
var replayRun = modelreplay.RunOptions{
	Main: "tests/models/intake-processor/intake_processor.qnt", Module: "intake_processor",
	Seed: "0x853d", Traces: 8, Samples: 8, Steps: 24,
}

// modelActions is each action of the model's step, each of which some trace must take, so every
// row of the model is replayed.
var modelActions = []string{
	"receive", "publish", "laneTry", "copy", "countGap", "ack", "drain", "restoreLane", "crash",
	"ask", "prMoves", "suiteEnds", "readVerify",
}

// requestEnds is each way a pass of the reads ends a verify request, each of which some trace must
// reach, so the replay holds the reads' answer and their retirement under the request's fence.
var requestEnds = []string{"answered", "retired"}

// The processor agrees with the model intake-processor (R22 of dispatch://INFRA-8421): each trace
// the model makes at a fixed seed runs on a webhook intake of its own (proctest.Rig), each action in
// the processor's code, and after each action the streams, the held bucket, the gap lines and the
// verify request are the model's. A trace's deliveries reach the processor through the receiver, a
// crash kills the processor and starts another, and each publish, each try of the CI lane, each
// copy's write and each acknowledgement waits for the action that takes it. The verify requests are
// answered by the processor's reads over a fake GitHub. An action the replay has no Go step for
// fails the trace, naming it.
func TestTheProcessorAgreesWithTheIntakeProcessorModel(t *testing.T) {
	opts := replayRun
	t.Logf("Quint replay seed=%s, traces=%d, samples=%d, steps=%d", opts.Seed, opts.Traces, opts.Samples, opts.Steps)
	traces := modelreplay.Quint(t).Run(t, opts)
	if len(traces) != opts.Traces {
		t.Fatalf("read %d traces, want %d", len(traces), opts.Traces)
	}
	taken := map[string]int{}
	for _, trace := range traces {
		for _, state := range trace.States {
			taken[state.Action]++
			if m, err := readModel(state); err == nil {
				taken["request "+m.request.status]++
			}
		}
	}
	t.Logf("actions the traces take, and the verify request's states they reach: %v", taken)
	for _, action := range modelActions {
		if taken[action] == 0 {
			t.Fatalf("no trace takes the model's action %s, so the replay checks no Go step of it: change the run's seed or bounds", action)
		}
	}
	for _, end := range requestEnds {
		if taken["request "+end] == 0 {
			t.Fatalf("no trace reaches a verify request %s, so the replay checks no Go step of it: change the run's seed or bounds", end)
		}
	}
	for _, trace := range traces {
		t.Run(trace.Name, func(t *testing.T) {
			t.Parallel()
			w := &world{t: t}
			modelreplay.Replay(t, trace, w.step)
		})
	}
}

// workflowRun is a synthetic workflow_run delivery of a default branch's push, shaped like
// scripts/fixtures/github/workflow-run-default-branch-push.json with the repository id
// the CI lane's routing identity needs: it maps to two envelopes of the GitHub lane and one CI-lane
// publication, as each of the model's deliveries does.
const workflowRun = `{"action":"completed","workflow_run":{"id":4000000005,"name":"Release Envoy Listener",` +
	`"path":".github/workflows/release-envoy-listener.yaml","event":"push","head_branch":"main",` +
	`"head_sha":"b45ed05c4f8599f408bb67f225778922c4c64e33","status":"completed","conclusion":"cancelled",` +
	`"run_attempt":1,"run_started_at":"2026-11-27T17:19:57Z","updated_at":"2026-11-27T17:28:57Z",` +
	`"html_url":"https://example.invalid/example-owner/example-repo/actions/runs/4000000005","pull_requests":[],` +
	`"head_repository":{"full_name":"example-owner/example-repo"}},"repository":{"id":9007199254740997,"name":"example-repo",` +
	`"full_name":"example-owner/example-repo","default_branch":"main","owner":{"login":"example-owner"}}}`

const workflowRunEvent = "workflow_run"

// replayDelivery is one of the model's deliveries as GitHub sends it: its sender's id, the topics
// of its envelopes in the order the processor publishes them and their publication ids, and the
// processor's publish of its last envelope, held after its answer until the step of its CI-lane
// publication lets the handling go on.
type replayDelivery struct {
	name, id string
	topics   []string
	ids      []string
	release  chan struct{}
}

// subjects filters the delivery stream's messages of d.
func (d *replayDelivery) subjects() string {
	return bus.IntakeDeliverySubjects + "." + string(delivery.GitHub) + "." + bus.SenderToken(d.id) + ".>"
}

// world is one trace's webhook intake: the rig, the wire proxy the processor reaches it through,
// the processor's clock, the receiver, the processor running now, what the processor holds for the
// steps, and the verify requests' world.
type world struct {
	t          *testing.T
	model      modelState
	rig        *proctest.Rig
	proxy      *proctest.WireProxy
	clock      *clocktest.Fake
	receiver   *intaketest.Receiver
	running    *proctest.Processor
	started    int
	calls      calls
	wire       wire
	deliveries map[string]*replayDelivery
	verify     *verifyWorld
}

// step applies one action of the trace in Go, and compares what Go holds then with the model.
func (w *world) step(state modelreplay.State) error {
	next, err := readModel(state)
	if err != nil {
		return err
	}
	var picks []string
	for _, name := range slices.Sorted(maps.Keys(state.NondetPicks)) {
		if variant, ok := state.NondetPicks[name].(modelreplay.Variant); ok && variant.Tag == "Some" {
			picks = append(picks, fmt.Sprintf("%s=%v", name, variant.Value))
		}
	}
	w.t.Logf("state %d: %s %s", state.Index, state.Action, strings.Join(picks, " "))
	if state.Action == "init" {
		err = w.start(next)
	} else {
		err = w.act(state)
	}
	if err != nil {
		return err
	}
	if err := w.compare(next); err != nil {
		return err
	}
	w.model = next
	return nil
}

// act applies an action of the model's step to the processor.
func (w *world) act(state modelreplay.State) error {
	switch state.Action {
	case "receive", "publish", "laneTry", "copy", "countGap", "ack":
		name, err := pick[string](state, "d")
		if err != nil {
			return err
		}
		d := w.deliveries[name]
		if d == nil {
			return fmt.Errorf("the model's delivery %q is none of the replay's", name)
		}
		return w.handle(state, d)
	case "drain":
		outcome, err := pick[string](state, "drainOutcome")
		if err != nil {
			return err
		}
		return w.drain(outcome)
	case "restoreLane":
		return w.restoreLane()
	case "crash":
		w.crash()
		return nil
	case "ask":
		return w.verify.ask()
	case "prMoves":
		pull, err := pick[string](state, "pullState")
		if err != nil {
			return err
		}
		return w.verify.movePull(pull)
	case "suiteEnds":
		w.verify.endSuite()
		return nil
	case "readVerify":
		conclusive, err := pick[bool](state, "conclusive")
		if err != nil {
			return err
		}
		w.verify.pass(conclusive)
		return nil
	}
	return fmt.Errorf("the model took the action %q, which the replay has no Go step for", state.Action)
}

// handle applies an action of the model on one delivery.
func (w *world) handle(state modelreplay.State, d *replayDelivery) error {
	switch state.Action {
	case "receive":
		outcome, err := pick[string](state, "receiveOutcome")
		if err != nil {
			return err
		}
		return w.receive(d, outcome)
	case "publish":
		outcome, err := pick[string](state, "publishOutcome")
		if err != nil {
			return err
		}
		return w.publish(d, outcome)
	case "laneTry":
		outcome, err := pick[string](state, "laneOutcome")
		if err != nil {
			return err
		}
		return w.laneTry(d, outcome)
	case "copy":
		return w.copy(d)
	case "countGap":
		failsNow, err := pick[bool](state, "laneFailsNow")
		if err != nil {
			return err
		}
		return w.countGap(d, failsNow)
	default:
		return w.ack(d)
	}
}

// start makes the trace's webhook intake for the model's initial state, and starts its processor.
func (w *world) start(initial modelState) error {
	t := w.t
	// The durables' acknowledgement wait is a second, so what a killed processor held comes back
	// within the step that waits for it.
	w.rig = proctest.NewRig(t, intaketest.AckWait(time.Second))
	w.clock = clocktest.New(time.Now())
	w.proxy = proctest.StartWireProxy(t, w.rig.URL)
	w.proxy.Set(w.wire.before, nil)
	if err := w.holdTheHeldTimersLease(); err != nil {
		return err
	}
	w.receiver = w.rig.StartReceiver(t, intaketest.ReceiverSetup{})
	w.deliveries = map[string]*replayDelivery{}
	for i, name := range slices.Sorted(maps.Keys(initial.deliveries)) {
		d, err := newDelivery(name, fmt.Sprintf("8421d%03d-0000-4000-8000-000000008421", i+1))
		if err != nil {
			return err
		}
		w.deliveries[name] = d
	}
	w.startProcessor()
	var err error
	w.verify, err = newVerifyWorld(t)
	return err
}

// newDelivery is the delivery name of the model with the sender's id id, and its envelopes as the
// listener's mappers make them.
func newDelivery(name, id string) (*replayDelivery, error) {
	var body map[string]any
	if err := json.Unmarshal([]byte(workflowRun), &body); err != nil {
		return nil, err
	}
	d := &replayDelivery{name: name, id: id}
	for _, item := range contracts.GithubEnvelopes(contracts.GithubEnvelopeInput{Event: workflowRunEvent, Delivery: id, Body: body, EventID: "e", TraceID: "t"}, "") {
		d.topics = append(d.topics, item.Topic)
		d.ids = append(d.ids, bus.ForwardMsgID(item.DedupeKey, item.Topic))
	}
	if len(d.topics) != 2 {
		return nil, fmt.Errorf("the delivery maps to %d envelopes, where each of the model's has 2", len(d.topics))
	}
	return d, nil
}

// holdTheHeldTimersLease writes the held records' timer's lease as another process holds it, to
// past any moment the trace's processor clock reaches: the model leaves the timer out, and a held
// record stays owed.
func (w *world) holdTheHeldTimersLease() error {
	state, err := w.rig.JS.KeyValue(bus.IntakeStateBucket)
	if err != nil {
		return err
	}
	value, err := json.Marshal(map[string]any{"holder": "another intake processor", "deadline": w.clock.Now().AddDate(100, 0, 0)})
	if err != nil {
		return err
	}
	_, err = state.Put(lease.Key(held.LeaseName), value)
	return err
}

// startProcessor starts a processor on the rig through the wire proxy, on the trace's clock, with
// its publishers held.
func (w *world) startProcessor() {
	w.started++
	w.running = w.rig.StartProcessor(w.t, proctest.ProcessorSetup{
		Holder:      fmt.Sprintf("replay-processor-%d", w.started),
		URL:         w.proxy.URL(),
		Clock:       w.clock,
		Publisher:   func(under processor.Publisher) processor.Publisher { return heldPublisher{under: under, w: w} },
		CIPublisher: func(under pending.Publisher) pending.Publisher { return heldLane{under: under, w: w} },
	})
}

func (w *world) deliveryOfKey(dedupeKey string) *replayDelivery {
	for _, d := range w.deliveries {
		if dedupeKey == string(delivery.GitHub)+"."+d.id {
			return d
		}
	}
	return nil
}

func (w *world) deliveryOfGUID(guid string) *replayDelivery {
	for _, d := range w.deliveries {
		if guid == d.id {
			return d
		}
	}
	return nil
}

func (w *world) deliveryOfToken(token string) *replayDelivery {
	for _, d := range w.deliveries {
		if token == bus.SenderToken(d.id) {
			return d
		}
	}
	return nil
}

// receive sends d to a receiver: the running one, which answers 2xx, or one killed before or after
// the delivery stream's acknowledgement, which stores what it stores and answers no 2xx.
func (w *world) receive(d *replayDelivery, outcome string) error {
	to := w.receiver
	if outcome != "answered" {
		to = w.rig.StartReceiver(w.t, intaketest.ReceiverSetup{Store: killedAt(w.t, outcome == "killedAfterStore"), GitHubBound: time.Second})
	}
	ctx, cancel := context.WithTimeout(w.t.Context(), 5*time.Second)
	defer cancel()
	request := intaketest.GitHubRequest(w.t, to.URL(w.t, delivery.GitHub), workflowRunEvent, d.id, []byte(workflowRun), nil)
	status := intaketest.Send(w.t, request.WithContext(ctx))
	if answered := status >= 200 && status < 300; answered != (outcome == "answered") {
		return fmt.Errorf("the receiver %s answered %s with %d", outcome, d.name, status)
	}
	return nil
}

// blockingStore is a receiver's store whose publish stands for a receiver killed at a point: it
// never returns until the test ends, after the stream's acknowledgement where stored, so the
// receiver answers no 2xx and deletes nothing.
type blockingStore struct {
	receiver.Store
	stored bool
	ended  <-chan struct{}
}

func (s blockingStore) Publish(ctx context.Context, msg *natsgo.Msg) (bool, error) {
	if s.stored {
		if _, err := s.Store.Publish(ctx, msg); err != nil {
			return false, err
		}
	}
	<-s.ended
	return false, context.Canceled
}

// killedAt is a receiver's store standing for a receiver killed before the delivery stream's
// acknowledgement, or after it where stored (blockingStore).
func killedAt(t *testing.T, stored bool) func(receiver.Store) receiver.Store {
	ended := make(chan struct{})
	t.Cleanup(func() { close(ended) })
	return func(under receiver.Store) receiver.Store {
		return blockingStore{Store: under, stored: stored, ended: ended}
	}
}

// publish answers the processor's publish of d's next envelope: taken from its durable for the
// first, and stored or refused for good. The publish of the last envelope, or of a refused one, is
// held after its answer until the step of d's CI-lane publication.
func (w *world) publish(d *replayDelivery, outcome string) error {
	k := 0
	if w.model.deliveries[d.name].stage == stageSecond {
		k = 1
	}
	answer := outcomeStore
	if outcome != "stored" {
		answer = outcomeRefuse
	}
	a, err := w.calls.answerCall(publishCall, d.name, d.topics[k], answer)
	if err != nil {
		return err
	}
	if answer == outcomeStore && k+1 < len(d.topics) {
		close(a.release)
		return nil
	}
	d.release = a.release
	return nil
}

// leaveEnvelopes lets the processor's held publish of d's last envelope return, so its handling
// goes on to the CI lane.
func (w *world) leaveEnvelopes(d *replayDelivery) error {
	if d.release == nil {
		return fmt.Errorf("the replay holds no publish of %s that ends its envelopes", d.name)
	}
	close(d.release)
	d.release = nil
	return nil
}

// laneTry answers the working lane's try of d: published, or failed, its copy then stored in the
// pending stream.
func (w *world) laneTry(d *replayDelivery, outcome string) error {
	if err := w.leaveEnvelopes(d); err != nil {
		return err
	}
	if outcome == "published" {
		if _, err := w.calls.answerCall(laneCall, d.name, "", outcomePublish); err != nil {
			return err
		}
		return w.awaitAck(d)
	}
	if _, err := w.calls.answerCall(laneCall, d.name, "", outcomeFail); err != nil {
		return err
	}
	if err := w.writeCopy(d, true); err != nil {
		return err
	}
	return w.awaitAck(d)
}

// copy stores the copy the processor writes of d, with no try, while the lane fails or drains.
func (w *world) copy(d *replayDelivery) error {
	if err := w.leaveEnvelopes(d); err != nil {
		return err
	}
	if err := w.writeCopy(d, true); err != nil {
		return err
	}
	return w.awaitAck(d)
}

// countGap makes the CI lane count d's publication as a gap: a working lane's try refused for
// good, or failed with its copy then refused, or a failed or draining lane's copy refused.
func (w *world) countGap(d *replayDelivery, failsNow bool) error {
	if err := w.leaveEnvelopes(d); err != nil {
		return err
	}
	switch {
	case w.model.lane != "working":
		if err := w.writeCopy(d, false); err != nil {
			return err
		}
	case failsNow:
		if _, err := w.calls.answerCall(laneCall, d.name, "", outcomeFail); err != nil {
			return err
		}
		if err := w.writeCopy(d, false); err != nil {
			return err
		}
	default:
		if _, err := w.calls.answerCall(laneCall, d.name, "", outcomeRefuse); err != nil {
			return err
		}
	}
	return w.awaitAck(d)
}

// writeCopy sends the processor's write of d's copy to the pending stream, which the wire proxy
// held: as written, or naming a stream other than the pending one, which the server refuses.
func (w *world) writeCopy(d *replayDelivery, store bool) error {
	token := bus.SenderToken(d.id)
	msg, err := w.wire.take(fmt.Sprintf("the processor's write of a copy of %s", d.name), &w.wire.copies, func(msg *natsgo.Msg) bool {
		return strings.HasPrefix(msg.Subject, copyPrefix+token+".")
	})
	if err != nil {
		return err
	}
	header := natsgo.Header{}
	for name, values := range msg.Header {
		header[name] = slices.Clone(values)
	}
	if !store {
		header.Set(natsgo.ExpectedStreamHdr, "ENVOY_INTAKE_CI_PENDING_REFUSED")
	}
	return w.send(&natsgo.Msg{Subject: msg.Subject, Reply: msg.Reply, Header: header, Data: msg.Data})
}

// send publishes msg from the rig's own connection.
func (w *world) send(msg *natsgo.Msg) error {
	if err := w.rig.Conn.PublishMsg(msg); err != nil {
		return err
	}
	return w.rig.Conn.Flush()
}

// awaitAck waits until the processor has sent its acknowledgement of d, which the wire proxy holds:
// its handling is done.
func (w *world) awaitAck(d *replayDelivery) error {
	_, err := w.ackOf(d, false)
	return err
}

// ackOf waits for the processor's acknowledgement of d's stored message, and takes it where take
// says so.
func (w *world) ackOf(d *replayDelivery, take bool) (*natsgo.Msg, error) {
	stored, err := w.rig.JS.GetLastMsg(bus.IntakeDeliveriesStream, d.subjects())
	if err != nil {
		return nil, fmt.Errorf("read %s's stored message: %w", d.name, err)
	}
	sequence := fmt.Sprint(stored.Sequence)
	of := func(msg *natsgo.Msg) bool {
		got, ok := ackSequence(msg.Subject)
		return ok && got == sequence
	}
	what := fmt.Sprintf("the processor's acknowledgement of %s", d.name)
	if take {
		return w.wire.take(what, &w.wire.acks, of)
	}
	return nil, within(what, func() bool {
		w.wire.mu.Lock()
		defer w.wire.mu.Unlock()
		return slices.ContainsFunc(w.wire.acks, of)
	})
}

// ack sends the processor's acknowledgement of d, and waits until its durable has let d go.
func (w *world) ack(d *replayDelivery) error {
	msg, err := w.ackOf(d, true)
	if err != nil {
		return err
	}
	if err := w.send(&natsgo.Msg{Subject: msg.Subject, Reply: msg.Reply, Data: msg.Data}); err != nil {
		return err
	}
	return within(fmt.Sprintf("the delivery stream to let %s go", d.name), func() bool {
		n, err := w.storedOf(d)
		return err == nil && n == 0
	})
}

// drain answers the pending durable's try of its oldest copy, once the processor's clock has
// passed the probe's pace: published, and the copy let go, and, where it was the last copy of a
// lane that failed or drained, the lane restored; or failed, the lane failed.
func (w *world) drain(outcome string) error {
	if len(w.model.pending) == 0 {
		return errors.New("the model drained an empty pending stream")
	}
	d := w.deliveries[w.model.pending[0]]
	copies, err := w.copies()
	if err != nil {
		return err
	}
	restored := len(intaketest.LinesOf(w.t, w.rig.Logs, pending.LaneRestoredLine))
	failed := len(intaketest.LinesOf(w.t, w.rig.Logs, pending.LaneFailedLine))
	if w.model.lane == "failed" {
		if err := within("the failed CI lane to arm its probe timer", func() bool {
			_, moved := w.clock.SetWhen(func(now time.Time, armed []time.Time) (time.Time, bool) {
				due := now.Add(pending.ProbeInterval)
				if slices.ContainsFunc(armed, due.Equal) {
					return due, true
				}
				return time.Time{}, false
			})
			return moved
		}); err != nil {
			return err
		}
	} else {
		w.clock.Advance(pending.ProbeInterval)
	}
	if outcome == "failed" {
		if _, err := w.calls.answerCall(drainCall, d.name, "", outcomeFail); err != nil {
			return err
		}
		if w.model.lane == "failed" {
			return nil
		}
		return within("the lane to fail", func() bool {
			return len(intaketest.LinesOf(w.t, w.rig.Logs, pending.LaneFailedLine)) > failed
		})
	}
	if _, err := w.calls.answerCall(drainCall, d.name, "", outcomePublish); err != nil {
		return err
	}
	if err := within(fmt.Sprintf("the pending durable to let the copy of %s go", d.name), func() bool {
		left, err := w.copies()
		return err == nil && len(left) == len(copies)-1
	}); err != nil {
		return err
	}
	if len(copies) > 1 || w.model.lane == "working" {
		return nil
	}
	return within("the lane to be restored once its copies drained", func() bool {
		return len(intaketest.LinesOf(w.t, w.rig.Logs, pending.LaneRestoredLine)) > restored
	})
}

// restoreLane moves the processor's clock past the probe's pace of a failed lane none of whose
// copies is left, and waits until the lane is restored.
func (w *world) restoreLane() error {
	restored := len(intaketest.LinesOf(w.t, w.rig.Logs, pending.LaneRestoredLine))
	w.clock.Advance(pending.ProbeInterval)
	return within("the failed lane to be restored with no copy left", func() bool {
		return len(intaketest.LinesOf(w.t, w.rig.Logs, pending.LaneRestoredLine)) > restored
	})
}

// crash kills the processor wherever its handlings are, and starts another on the same rig.
func (w *world) crash() {
	w.running.Kill(w.t)
	w.wire.reset()
	for _, d := range w.deliveries {
		d.release = nil
	}
	w.startProcessor()
}

// storedOf is how many messages of d the delivery stream holds.
func (w *world) storedOf(d *replayDelivery) (int, error) {
	info, err := w.rig.JS.StreamInfo(bus.IntakeDeliveriesStream, &natsgo.StreamInfoRequest{SubjectsFilter: d.subjects()})
	if err != nil {
		return 0, err
	}
	n := 0
	for _, count := range info.State.Subjects {
		n += int(count)
	}
	return n, nil
}

// copies is the delivery of each copy the pending stream holds, in stored order.
func (w *world) copies() ([]string, error) {
	info, err := w.rig.JS.StreamInfo(bus.IntakeCIPendingStream)
	if err != nil {
		return nil, err
	}
	var names []string
	for seq := info.State.FirstSeq; info.State.Msgs > 0 && seq <= info.State.LastSeq; seq++ {
		msg, err := w.rig.JS.GetMsg(bus.IntakeCIPendingStream, seq)
		if errors.Is(err, natsgo.ErrMsgNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if !strings.HasPrefix(msg.Subject, copyPrefix) {
			continue
		}
		token, _, _ := strings.Cut(strings.TrimPrefix(msg.Subject, copyPrefix), ".")
		d := w.deliveryOfToken(token)
		if d == nil {
			return nil, fmt.Errorf("the pending stream holds a copy %s of none of the model's deliveries", msg.Subject)
		}
		names = append(names, d.name)
	}
	return names, nil
}

// compare requires that what the streams, the held bucket, the gap lines and the verify request
// hold is the model's state.
func (w *world) compare(want modelState) error {
	published := w.rig.PublicationIDs(w.t)
	ci := map[string]int{}
	for _, msg := range w.rig.CIPublished(w.t) {
		ci[msg.Header.Get(natsgo.MsgIdHdr)]++
	}
	heldKeys := w.rig.HeldKeys(w.t)
	gaps := map[string]int{}
	for _, line := range intaketest.LinesOf(w.t, w.rig.Logs, pending.GapLine) {
		if id, ok := line["delivery"].(string); ok {
			gaps[id]++
		}
	}
	for name, m := range want.deliveries {
		d := w.deliveries[name]
		stored, err := w.storedOf(d)
		if err != nil {
			return err
		}
		if stored > 1 || (stored == 1) != m.stored {
			return fmt.Errorf("the delivery stream holds %d messages of %s, the model's stored %t", stored, name, m.stored)
		}
		for i, id := range d.ids {
			if published[id] > 1 || (published[id] == 1) != (i < m.notified) {
				return fmt.Errorf("ENVOY_NOTIFICATIONS holds %d copies of %s's envelope on %s, the model %d of its envelopes", published[id], name, d.topics[i], m.notified)
			}
		}
		publications := ci[string(delivery.GitHub)+"."+d.id]
		if publications > 1 || (publications == 1) != m.ci {
			return fmt.Errorf("ENVOY_CI_EVENTS holds %d publications of %s, the model's ci %t", publications, name, m.ci)
		}
		if isHeld := slices.Contains(heldKeys, "github."+bus.SenderToken(d.id)); isHeld != m.held {
			return fmt.Errorf("the held bucket holds %s: %t, the model's held %t", name, isHeld, m.held)
		}
		if (gaps[d.id] > 0) != m.gap {
			return fmt.Errorf("the CI lane logged %d gaps of %s, the model's gap %t", gaps[d.id], name, m.gap)
		}
	}
	copies, err := w.copies()
	if err != nil {
		return err
	}
	if !slices.Equal(copies, want.pending) {
		return fmt.Errorf("the pending stream holds copies of %v, the model's %v", copies, want.pending)
	}
	return w.verify.compare(w.t, want.request)
}
