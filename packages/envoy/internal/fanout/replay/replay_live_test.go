//go:build natslive

// Package replay replays the delivery-promise model of tests/models/delivery-promise against each
// fan-out prototype: each trace's every action becomes the arm's operation (actions), and after
// each state the model's fanout record and each mailbox's copies are compared with the arm's
// (compare). A trace fails at its first state whose comparison differs.
package replay_test

import (
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/router"
	"github.com/sjawhar/envoy/internal/fanout/scan"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/modelreplay"
)

// model is the delivery-promise model.
const model = "tests/models/delivery-promise/delivery_promise.qnt"

// seed is every Quint run's seed.
const seed = "0x51a7"

// traceModules are the model's trace modules, each of which starts from one profile and stops once
// a settled session holds a message with its outcome.
var traceModules = []string{"deliveredTrace", "retentionTrace", "storeLossTrace", "contextRetiredTrace", "repositoryWithheldTrace", "restartTrace"}

// profiles are the model's profiles, each of which the sampled traces cover.
var profiles = []string{"window", "takeover", "move", "restore", "restartRestore", "restartFanoutRestore", "authority", "absence"}

// perProfile is how many sampled traces of deliveryPromise each profile replays: at the model's
// ci depth, which formal-models runs within the model's limit, and at deep, which samples more.
func perProfile() int {
	if os.Getenv("MODELS_DEPTH") == "deep" {
		return 8
	}
	return 2
}

// traces are the traces an arm replays: one of each trace module, and perProfile sampled traces
// of deliveryPromise for each profile, the first of each profile among the sampled traces.
func traces(t *testing.T) []modelreplay.Trace {
	t.Helper()
	quint := modelreplay.Quint(t)
	var out []modelreplay.Trace
	for _, module := range traceModules {
		out = append(out, quint.Run(t, modelreplay.RunOptions{Main: model, Module: module, Seed: seed, Traces: 1, Samples: 300, Steps: 60})...)
	}
	sampled := quint.Run(t, modelreplay.RunOptions{Main: model, Module: "deliveryPromise", Seed: seed, Traces: 60 * perProfile(), Samples: 60 * perProfile(), Steps: 40})
	taken := map[string]int{}
	for _, trace := range sampled {
		first, err := decodeState(trace.States[0])
		if err != nil {
			t.Fatalf("%s: %v", trace.Name, err)
		}
		if taken[first.profile] < perProfile() {
			taken[first.profile]++
			out = append(out, trace)
		}
	}
	for _, p := range profiles {
		if taken[p] < perProfile() {
			t.Fatalf("the %d sampled traces hold %d of profile %s, want %d", len(sampled), taken[p], p, perProfile())
		}
	}
	return out
}

func TestTheScanArmAgreesWithTheDeliveryPromiseModel(t *testing.T) {
	replayAll(t, "scan")
}

func TestTheRouterArmAgreesWithTheDeliveryPromiseModel(t *testing.T) {
	replayAll(t, "router")
}

func TestARestoredOldFenceAgreesWithTheRestartTrace(t *testing.T) {
	quint := modelreplay.Quint(t)
	all := quint.Run(t, modelreplay.RunOptions{Main: model, Module: "restartTrace", Seed: seed, Traces: 1, Samples: 300, Steps: 60})
	for _, kind := range []string{"scan", "router"} {
		t.Run(kind, func(t *testing.T) {
			for _, trace := range all {
				replayTrace(t, kind, trace)
			}
		})
	}
}

// replayAll replays every trace against the arm of kind, each in a subtest of its own on a rig of
// its own.
func replayAll(t *testing.T, kind string) {
	all := traces(t)
	start := time.Now()
	ran := 0
	for i, trace := range all {
		first, err := decodeState(trace.States[0])
		if err != nil {
			t.Fatalf("%s: %v", trace.Name, err)
		}
		t.Run(strconv.Itoa(i)+"_"+first.profile+"_"+trace.Name, func(t *testing.T) {
			ran++
			began := time.Now()
			replayTrace(t, kind, trace)
			t.Logf("replayed %d states of %s in %s", len(trace.States), trace.Name, time.Since(began).Round(time.Millisecond))
		})
	}
	t.Logf("replayed %d traces against the %s arm in %s", ran, kind, time.Since(start).Round(time.Millisecond))
}

// position is a record of ENVOY_NOTIFICATIONS: its stream's identity and its sequence there.
type position struct {
	identity string
	seq      uint64
}

// replay is one trace's replay against an arm.
type replay struct {
	t       *testing.T
	w       *world
	arm     arm
	kind    string
	profile string
	trace   []modelState
	// records are the arm's record that stands for each record of the model's stream, by the
	// model's position less one; links are the restores of ENVOY_NOTIFICATIONS the replay made.
	records []position
	links   []listenerwire.RecoveryLink
	// baseline are the mailbox messages the setup stored before the trace's first state, and
	// expired the mailbox messages expire deleted.
	baseline, expired map[uint64]bool
	// terms is the model term of each arm term, and orev the owner key's revision each model term's
	// process conditions its state batches on.
	terms map[uint64]int
	orev  map[int]uint64
	// rebuilding is each model term whose owner runs a rebuild the replay steps, and starting each
	// of those whose activation starts its owner once that rebuild ends (reactivate).
	rebuilding, starting map[int]bool
	// absorbed is set while the router arm's owner has run, within its own run, a rebuild the model
	// is still stepping: the comparison waits for the model's rebuild to end.
	absorbed bool
	// mailboxSnaps, notificationSnaps and stateSnaps are snapshots of ENVOY_MAILBOXES by the model's
	// count of mailbox messages, of ENVOY_NOTIFICATIONS by the model's count of records and of
	// envoy_fanout's stream by the model's checkpoint, taken in the restore profile before its
	// restore.
	mailboxSnaps, notificationSnaps, stateSnaps map[int]testnats.StreamSnapshot
	// mailboxSeqs are the arm's mailbox message that stands for each model mailbox message taken at
	// each snapshot, so a restore of a count between two snapshots deletes the rest.
	mailboxSeqs map[int][]uint64
	// epoch is the stored time of the first record of the authority profile's current epoch.
	epoch time.Time
	// copied is the newest model record whose copy step an owner of the arm has completed so far:
	// an owner's settled source moves back to its rebuild's start at a recovery, while the model's
	// set of copied records never shrinks.
	copied int
	// floor is the arm's acknowledgement floor the last comparison read, and fences the first arm
	// version of each fence under each model term (fenceAt).
	floor  uint64
	fences map[fenceKey]uint64
}

// replayTrace replays trace against the arm of kind.
func replayTrace(t *testing.T, kind string, trace modelreplay.Trace) {
	states := make([]modelState, 0, len(trace.States))
	for _, s := range trace.States {
		st, err := decodeState(s)
		if err != nil {
			t.Fatalf("%s state %d: %v", trace.Name, s.Index, err)
		}
		states = append(states, st)
	}
	if states[0].action != "init" {
		t.Fatalf("%s starts with %s, not init", trace.Name, states[0].action)
	}
	durable := scan.ConsumerConfig(0)
	if kind == "router" {
		durable = router.ConsumerConfig()
	}
	w := startWorld(t, durable)
	r := &replay{
		t: t, w: w, kind: kind, profile: states[0].profile, trace: states,
		baseline: map[uint64]bool{}, expired: map[uint64]bool{}, terms: map[uint64]int{}, orev: map[int]uint64{},
		rebuilding: map[int]bool{}, starting: map[int]bool{}, mailboxSnaps: map[int]testnats.StreamSnapshot{},
		notificationSnaps: map[int]testnats.StreamSnapshot{}, stateSnaps: map[int]testnats.StreamSnapshot{},
		mailboxSeqs: map[int][]uint64{}, fences: map[fenceKey]uint64{},
	}
	if kind == "router" {
		r.arm = newRouterArm(w)
	} else {
		r.arm = newScanArm(w)
	}
	r.setup()
	if diff := r.compare(states[0]); diff != "" {
		t.Fatalf("%s: the arm's state after the setup differs from the model's initial state of profile %s:\n%s", trace.Name, r.profile, diff)
	}
	for i := 1; i < len(states); i++ {
		before, after := states[i-1], states[i]
		row, ok := actions[after.action]
		if !ok {
			t.Fatalf("%s state %d: the model's action %s has no replay row", trace.Name, after.index, after.action)
		}
		if err := row.apply(r, before, after); err != nil {
			t.Fatalf("%s state %d (%s, picks %v): the arm's operation failed: %v", trace.Name, after.index, after.action, after.picks, err)
		}
		r.snapshotAfter(after)
		if diff := r.compare(after); diff != "" {
			t.Fatalf("%s state %d (%s, picks %v): the arm's state differs from the model's:\n%s", trace.Name, after.index, after.action, after.picks, diff)
		}
	}
}

// initialTopics are the topics the model's contexts follow at the start of profile, by context
// (promise's initialTopics): a context with none is not registered at the start.
func initialTopics(profile, c string) []string {
	switch {
	case profile == "window" && c != "N":
		return []string{"A"}
	case profile == "authority" && c == "R":
		return []string{"G"}
	case profile != "window" && profile != "authority" && c == "O":
		return []string{"A"}
	}
	return nil
}

// restoreProfile reports whether profile starts after O handled two direct messages and takes one
// restore (promise's restoreProfile).
func restoreProfile(profile string) bool {
	return profile == "restore" || profile == "restartRestore" || profile == "restartFanoutRestore"
}

// setup brings the arm to the model's initial state of the first state's profile: each context the
// profile registers at the start registered as catch-up commits it, model term 1's owner acquired
// in every step and its sources so far decided and committed; for the authority profile a pass of
// the authority writer that makes the repository's set in force, stored a freshness window before
// the trace; for a restore profile the two direct messages O handled, with the snapshots a restore
// takes; for the absence profile the owner's first check of absence, which starts the absence
// clocks. The mailbox messages the setup stored for none of these are the baseline the comparison
// leaves out.
func (r *replay) setup() {
	t := r.t
	for _, c := range modelContexts {
		if topics := initialTopics(r.profile, c); len(topics) > 0 {
			r.w.register(c, topics)
		}
	}
	if ra, ok := r.arm.(*routerArm); ok {
		if err := ra.activateRouter(); err != nil {
			t.Fatalf("activate the router: %v", err)
		}
	}
	r.must("acquire model term 1's owner", r.acquire(1))
	r.must("decide the setup's sources", r.settleAll(1))
	if r.profile == "authority" {
		if _, ok := r.arm.(*scanArm); ok {
			r.must("run the setup's authority pass", r.arm.pass(1))
		}
		pass := r.w.awaitStored("the setup's authority pass", bus.Stream, native.AuthorityPassSubject, 0)
		r.must("decide the setup's pass", r.settleAll(1))
		waitPast(pass.Time, freshnessWindow+time.Second)
	}
	if r.profile == "absence" {
		// A registration starts its absence clock at its stored time, and a routed owner checks
		// absence only at its run's interval, which is past the limit: the setup's router owner
		// takes the router's tail and leaves its clock unmoved.
		if ra, ok := r.arm.(*routerArm); ok {
			r.must("take the router's tail of envoy_presence", ra.awaitTail(1))
		} else {
			r.must("check absence once at the owner's clock", r.arm.checkAbsence(1))
		}
		r.must("decide the setup's sources", r.settleAll(1))
		if requests := r.w.messagesOn(bus.Stream, native.RetirementRequestSubject(0)); len(requests) > 0 {
			t.Fatalf("the setup stored retirement requests before the model began: %+v", requests)
		}
	}
	if restoreProfile(r.profile) {
		r.addBaseline()
		r.snapshotAt(0, 0, 0)
		for i := 1; i <= 2; i++ {
			r.records = append(r.records, position{r.w.identity(bus.Stream), r.w.publish("D")})
			r.must("decide a direct message O handled before the trace", r.settleAll(1))
			r.snapshotAt(i, i, i)
		}
	}
	r.addBaseline()
}

// addBaseline adds each mailbox message of a model context that stands for no model mailbox
// message to the baseline.
func (r *replay) addBaseline() {
	for _, c := range modelContexts {
		for _, m := range r.w.mailbox(c) {
			if !r.isRecordedItem(m.seq) {
				r.baseline[m.seq] = true
			}
		}
	}
}

// isRecordedItem reports whether the mailbox message at seq stands for a model mailbox message the
// setup made: in the restore profile, O's copies of the two direct messages it handled.
func (r *replay) isRecordedItem(seq uint64) bool {
	for _, seqs := range r.mailboxSeqs {
		for _, s := range seqs {
			if s == seq {
				return true
			}
		}
	}
	return false
}

func (r *replay) must(what string, err error) {
	r.t.Helper()
	if err != nil {
		r.t.Fatalf("%s: %v", what, err)
	}
}

// acquire acquires model term's owner in every step, as an activation does.
func (r *replay) acquire(term int) error {
	if err := r.arm.contend(term); err != nil {
		return err
	}
	r.terms[r.arm.armTerm(term)] = term
	for _, step := range []func(int) error{r.arm.installCopyFence, r.arm.installMailboxFence} {
		if err := step(term); err != nil {
			return err
		}
	}
	return r.activateOwner(term)
}

// activateOwner takes term's acquisition's last step, its rebuild and its start, and records the
// owner key's revision its state batches are conditional on.
func (r *replay) activateOwner(term int) error {
	if err := r.arm.activate(term); err != nil {
		return err
	}
	for {
		done, err := r.arm.rebuildStep(term)
		if err != nil {
			return err
		}
		if done {
			break
		}
	}
	if err := r.arm.start(term); err != nil {
		return err
	}
	r.orev[term] = r.ownerRevision()
	return nil
}

// settleAll has term's owner decide every source ENVOY_NOTIFICATIONS holds and commits.
func (r *replay) settleAll(term int) error {
	for {
		last := r.w.streamLast(bus.Stream)
		if err := r.arm.copyThrough(term, last); err != nil {
			return err
		}
		if err := r.arm.commit(term); err != nil {
			return err
		}
		if r.w.streamLast(bus.Stream) == last {
			return nil
		}
	}
}

// ownerRevision is the owner key's revision now.
func (r *replay) ownerRevision() uint64 {
	_, rev, _ := r.w.stateKey("owner.0")
	return rev
}

// snapshotAt takes, in the restore profile, the snapshots a restore of the model's counts items,
// records and checkpoint takes.
func (r *replay) snapshotAt(items, records, checkpoint int) {
	if _, ok := r.mailboxSnaps[items]; !ok {
		r.mailboxSnaps[items] = r.w.snapshot(native.MailboxStream)
		r.mailboxSeqs[items] = r.armItems()
	}
	if _, ok := r.notificationSnaps[records]; !ok {
		r.notificationSnaps[records] = r.w.snapshot(bus.Stream)
	}
	if _, ok := r.stateSnaps[checkpoint]; !ok {
		r.stateSnaps[checkpoint] = r.w.snapshot(stateStream)
	}
}

// snapshotAfter takes a restore profile's snapshots after a step, until its restore.
func (r *replay) snapshotAfter(after modelState) {
	if !restoreProfile(r.profile) || len(r.links) > 0 || after.sid > 1 || after.fanout.rebuildTo > 0 {
		return
	}
	r.snapshotAt(len(after.items), len(after.stream), after.fanout.cpSeq)
}

// armItems are the arm's mailbox messages that stand for model mailbox messages, in stream order:
// every message of a model context's mailbox but the setup's baseline.
func (r *replay) armItems() []uint64 {
	var seqs []uint64
	for _, c := range modelContexts {
		for _, m := range r.w.mailbox(c) {
			if !r.baseline[m.seq] {
				seqs = append(seqs, m.seq)
			}
		}
	}
	for seq := range r.expired {
		seqs = append(seqs, seq)
	}
	sortUnique(&seqs)
	return seqs
}

// identity is ENVOY_NOTIFICATIONS' identity now.
func (r *replay) identity() string { return r.w.identity(bus.Stream) }

// addRecord records seq, of ENVOY_NOTIFICATIONS now, as the arm's record of the model's next
// record, and in the authority profile holds the record within its epoch's freshness window.
func (r *replay) addRecord(seq uint64) {
	r.records = append(r.records, position{r.identity(), seq})
	if r.profile != "authority" {
		return
	}
	at := r.w.storedAt(seq)
	if r.epoch.IsZero() {
		r.epoch = at
	}
	if at.Sub(r.epoch) > freshnessWindow-time.Second {
		r.t.Fatalf("model replay unavailable: the authority profile's epoch ran %s on the wall clock, past the %s freshness window that stands for it", at.Sub(r.epoch), freshnessWindow)
	}
}

// seqIn is model position p's record as a sequence of ENVOY_NOTIFICATIONS under identity: its own
// where it was stored under identity, or under an identity a chain of the replay's restores leads
// from to identity, each of which kept it; false where no restore kept it there.
func (r *replay) seqIn(p int, identity string) (uint64, bool) {
	if p < 1 || p > len(r.records) {
		return 0, false
	}
	rec := r.records[p-1]
	for id, steps := rec.identity, 0; steps <= len(r.links); steps++ {
		if id == identity {
			return rec.seq, true
		}
		next := ""
		for _, link := range r.links {
			if link.From == id && rec.seq <= link.RestoredThrough {
				next = link.To
			}
		}
		if next == "" {
			return 0, false
		}
		id = next
	}
	return 0, false
}

// modelAt is the newest model position whose record lies at or below seq of ENVOY_NOTIFICATIONS
// under identity, 0 for none.
func (r *replay) modelAt(identity string, seq uint64) int {
	at := 0
	for p := 1; p <= len(r.records); p++ {
		if s, ok := r.seqIn(p, identity); ok && s <= seq {
			at = p
		}
	}
	return at
}

// modelOf is the model position whose record is seq of ENVOY_NOTIFICATIONS under identity, 0 for
// none.
func (r *replay) modelOf(identity string, seq uint64) int {
	for p := 1; p <= len(r.records); p++ {
		if s, ok := r.seqIn(p, identity); ok && s == seq {
			return p
		}
	}
	return 0
}

// awaitAck waits briefly for the arm's durable's acknowledgement floor to reach seq: an
// acknowledgement is a publish the server takes after the commit step that sent it returned.
func (r *replay) awaitAck(seq uint64) uint64 {
	floor := r.w.ackFloor()
	deadline := time.Now().Add(2 * time.Second)
	for floor < seq && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
		floor = r.w.ackFloor()
	}
	return floor
}
