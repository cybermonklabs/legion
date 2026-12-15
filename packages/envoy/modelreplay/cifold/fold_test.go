// Package cifold replays the traces of the concrete model ci-fold (tests/models/ci-fold/ci_fold.qnt,
// module ci_fold, NORMALIZE = false) against Envoy's CI evidence fold (internal/cistore) on a real
// NATS server: 22 deterministic scripted schedules parsed from the model itself, and 12 sampled
// traces covering all 20 leaves. Each step dispatches on the model's mbtStep.leaf carrier and
// checks Go's evidence record, revisions, per-PR projections with their stored concluded runs,
// settlements, snapshots and dedupe identities against independent predictions from the model.
package cifold

import (
	"errors"
	"fmt"
	"maps"
	"math/big"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/modelreplay"
)

// TestMain removes the NATS server the package's tests share (testnats.Main).
func TestMain(m *testing.M) { os.Exit(testnats.Main(m)) }

// replayOptions are the sampled replay's concrete domain and seed: 12 traces, 200 samples, 20 steps
// on ci_fold (NORMALIZE = false). Seed 0x51ae covers all 20 leaf values (init and all 19 protocol
// leaves) and observes run 1 while the record holds run 2 completed (exercising
// go-lower-id-replaces-completed).
var replayOptions = modelreplay.RunOptions{
	Main:    modelMain,
	Module:  "ci_fold",
	Seed:    "0x51ae",
	Traces:  12,
	Samples: 200,
	Steps:   20,
}

func TestTheFoldAgreesWithTheCIFoldModel(t *testing.T) {
	root := checkoutRoot(t)
	chains := parseChains(t, root)
	driverRaw := scheduleTraces(t, root, chains)

	schedules := make([]decodedTrace, 0, len(chains))
	for i := range chains {
		chain := &chains[i]
		decoded, err := decodeAndValidate(driverRaw[chain.name], driverName(chain.name), chain)
		if err != nil {
			t.Fatalf("schedule %s: %v", chain.name, err)
		}
		schedules = append(schedules, decoded)
	}
	for _, decoded := range schedules {
		t.Run("schedule/"+decoded.name, func(t *testing.T) {
			replayTrace(t, decoded)
		})
	}

	opts := replayOptions
	t.Logf("Quint sampled replay module=%s seed=%s traces=%d samples=%d steps=%d", opts.Module, opts.Seed, opts.Traces, opts.Samples, opts.Steps)
	rawSampled := modelreplay.Quint(t).Run(t, opts)
	if len(rawSampled) != opts.Traces {
		t.Fatalf("read %d sampled traces, want %d", len(rawSampled), opts.Traces)
	}
	sampled := make([]decodedTrace, 0, len(rawSampled))
	for _, trace := range rawSampled {
		decoded, err := decodeAndValidate(trace, opts.Module, nil)
		if err != nil {
			t.Fatalf("sampled %s: %v", trace.Name, err)
		}
		sampled = append(sampled, decoded)
	}

	t.Run("negative controls", func(t *testing.T) {
		checkNegativeControls(t, append(slices.Clone(schedules), sampled...))
	})

	taken := map[string]int{}
	lowIDAfterCompleted := 0
	for _, decoded := range sampled {
		for i, s := range decoded.states {
			taken[s.MBTStep.Leaf]++
			if i > 0 && s.MBTStep.Leaf == "observe" {
				pre := decoded.states[i-1]
				if pre.Record.Present && s.MBTStep.Observation.ID == 1 && pre.Record.Runs[2].Status == statusCompleted {
					lowIDAfterCompleted++
				}
			}
		}
		t.Run("sampled/"+decoded.name, func(t *testing.T) {
			replayTrace(t, decoded)
		})
	}

	names := slices.Sorted(maps.Keys(taken))
	counts := make([]string, 0, len(names))
	for _, name := range names {
		counts = append(counts, fmt.Sprintf("%s=%d", name, taken[name]))
	}
	t.Logf("leaves replayed across %d sampled traces: %s (low_id_after_r2=%d)", len(sampled), strings.Join(counts, " "), lowIDAfterCompleted)
	for _, leaf := range leaves {
		if taken[leaf] == 0 {
			t.Errorf("no sampled trace took %s; seed %s must cover all %d leaves", leaf, opts.Seed, len(leaves))
		}
	}
	if lowIDAfterCompleted == 0 {
		t.Errorf("no sampled trace observed run 1 while run 2 was completed; seed %s must cover lower-id replacement", opts.Seed)
	}
}

// decodeAndValidate decodes every state of trace and checks every step against its pre-state,
// picks, guard, frame and (for a schedule driver) its parsed chain before any Go replay runs.
func decodeAndValidate(trace modelreplay.Trace, module string, schedule *chainSchedule) (decodedTrace, error) {
	d, err := decodeTrace(trace, module, schedule)
	if err != nil {
		return d, err
	}
	if len(d.states) == 0 {
		return d, errors.New("trace has no states")
	}
	sampled := schedule == nil
	if err := checkInit(d.states[0], d.picks[0], sampled); err != nil {
		return d, fmt.Errorf("state 0: %w", err)
	}
	if schedule != nil {
		if err := checkScheduleStep(d, 0); err != nil {
			return d, fmt.Errorf("state 0: %w", err)
		}
	}
	for i := 1; i < len(d.states); i++ {
		if err := checkStep(d.states[i-1], d.states[i], d.picks[i], sampled); err != nil {
			return d, fmt.Errorf("state %d (%s): %w", i, d.states[i].MBTStep.Leaf, err)
		}
		if schedule != nil {
			if err := checkScheduleStep(d, i); err != nil {
				return d, fmt.Errorf("state %d (%s): %w", i, d.states[i].MBTStep.Leaf, err)
			}
		}
	}
	return d, nil
}

// replayTrace replays a decoded, validated trace through modelreplay.Replay against a fresh Go rig.
func replayTrace(t *testing.T, d decodedTrace) {
	t.Helper()
	r := &replay{
		rig:             newRig(t),
		trace:           d,
		seqs:            map[int64]uint64{0: 0},
		series:          map[int64]string{},
		boundaries:      map[int64]uint64{},
		modelBoundaries: map[int64]int64{},
		equalReads:      map[int64]int64{},
		emittedCount:    map[int64]uint64{},
		dedupeSnapshot:  map[string]string{},
		lastDedupeByPR:  map[int64]string{},
		lastGenByPR:     map[int64]uint64{},
		legacyPublished: map[int64]*legacyPublication{},
	}
	modelreplay.Replay(t, d.raw, r.step)
}

// replay is one trace's Go-side replay: the rig, the decoded trace, the model's pre-state, and the
// bijections between model identifiers (sequences, series, read boundaries) and Go's runtime
// identifiers. Generations are never mapped from Go output: they are predicted independently by
// goGeneration(modelGeneration).
type replay struct {
	*rig
	trace decodedTrace
	prev  modelState
	// seqs maps each model head sequence to Go's record sequence, strictly rising.
	seqs map[int64]uint64
	// series maps each model series number to Go's series id, bijectively.
	series map[int64]string
	// boundaries maps each started read's time to the boundary Dispatch read from Go, and
	// modelBoundaries to the model's boundary of that read.
	boundaries      map[int64]uint64
	modelBoundaries map[int64]int64
	// equalReads is the time of the read whose answer Go must keep as each run's equal read
	// (trackEqualReads), predicted from the model alone.
	equalReads map[int64]int64
	// emittedCount predicts each pull request's EmittedCount from marked settlements and legacy
	// observations, independent of Go output.
	emittedCount map[int64]uint64
	// dedupeSnapshot records the snapshot published under each dedupe key, so retries preserve it
	// and changed snapshots at new generations never alias an earlier key.
	dedupeSnapshot map[string]string
	lastDedupeByPR map[int64]string
	lastGenByPR    map[int64]uint64
	// legacyPublished is the last settlement main's channel published per pull request.
	legacyPublished map[int64]*legacyPublication
	// pending is the revision loop's send waiting in the gate, nil for none.
	pending *pendingSend
}

// prSnapshot records a pull request's durable claim and generation just before a step, so an
// unexplained generation bump (such as ReclaimSettlement or ReleaseClaim) is reported by name.
type prSnapshot struct {
	found      bool
	generation uint64
	claimed    bool
	claimGen   uint64
}

func (r *replay) step(state modelreplay.State) error {
	next := r.trace.states[state.Index]
	call := next.MBTStep
	emittedBefore := r.settlements.count()
	prBefore, err := r.snapshotPRs()
	if err != nil {
		return err
	}
	switch call.Leaf {
	case "init":
	case "advance", "changeConclusion", "rerun", "secondApp", "listOnSecondPullRequest":
		// GitHub's side alone: later observations and read answers carry it.
	case "recreate", "observe":
		err = r.observe(call.Observation)
	case "expire":
		err = r.expire()
	case "startRead":
		err = r.startRead(next)
	case "answerRead":
		err = r.answerRead(call.Read, "")
	case "answerPartialRead":
		err = r.answerRead(call.Read, "other lists unreadable in partial replay read")
	case "answerUnreadable":
		err = r.answerUnreadable(call.Read)
	case "legacyWrite":
		err = r.legacyWrite(call.P, call.Observation)
	case "legacyObserve":
		err = r.legacyObserve(call.P)
	case "legacyCarryMasked":
		err = r.legacyCarryMasked(call.P)
	case "publishRevision":
		err = r.publishRevision(false)
	case "crashBeforeRevisionMark":
		err = r.publishRevision(true)
	case "publishSettlements":
		err = r.publishSettlements(false)
	case "crashBeforeSettlementMark":
		err = r.publishSettlements(true)
	default:
		return fmt.Errorf("unrecognized ci-fold leaf %q", call.Leaf)
	}
	if err != nil {
		return err
	}
	if err := r.awaitSend(next); err != nil {
		return err
	}
	if err := r.compareEmissions(next, emittedBefore, prBefore); err != nil {
		return err
	}
	r.trackEqualReads(next)
	if err := r.compare(next); err != nil {
		return err
	}
	r.prev = next
	return nil
}

func (r *replay) snapshotPRs() (map[int64]prSnapshot, error) {
	out := make(map[int64]prSnapshot, len(modelPullRequests))
	for _, p := range modelPullRequests {
		st, ok, err := r.pullRecord(p)
		if err != nil {
			return nil, err
		}
		snap := prSnapshot{found: ok, generation: st.Generation}
		if ok && st.Claim != nil {
			snap.claimed = true
			snap.claimGen = st.Claim.Generation
		}
		out[p] = snap
	}
	return out, nil
}

// observe folds check run o into Go through Store.Record for each pull request GitHub lists the
// head on, in pull request order, preserving every real PR identity (contracts.GithubCIObservations).
func (r *replay) observe(o modelObservation) error {
	ctx, cancel := call()
	defer cancel()
	for _, p := range sortedInts(r.prev.GitHub.PullRequests) {
		err := r.store.Record(ctx, observationOf(o.ID, modelRunState{Status: o.Status, Conclusion: o.Conclusion}, strconv.FormatInt(p, 10), r.prev.GitHub.Shared))
		if errors.Is(err, cistore.ErrRevisionSlotsFull) {
			return fmt.Errorf("Go's fold commits a change for %+v of pull request %d while two revisions are owed, which the model does not: %w", o, p, err)
		}
		if err != nil {
			return fmt.Errorf("record %+v of pull request %d: %w", o, p, err)
		}
	}
	return nil
}

// expire brings the record's seven-day logical expiry by moving the listener's moment past the
// series' deadline for this step alone: a send waiting in the gate stops and the restarted loop
// writes the receipt on its next send; with none waiting, the loop's expiry sweep writes it.
func (r *replay) expire() error {
	r.virtual.jump.Store(int64(expiryStep))
	defer r.virtual.jump.Store(0)
	if p := r.pending; p != nil {
		r.pending = nil
		p.decide <- sendDrop
		<-p.done
		r.stopLoop()
		if err := r.startLoop(); err != nil {
			return err
		}
	} else {
		fake := r.loop.clock
		fake.StepWall(expiryStep)
		defer fake.StepWall(-expiryStep)
		fake.Advance(sweepEvery)
	}
	return within("write the expired series' receipt", func() (bool, error) {
		h, err := r.head()
		return h.found && !h.present(), err
	})
}

// startRead reads the head's current evidence sequence as Dispatch does before reading GitHub
// (Writer.EvidenceSeq), recording it by the model's read time.
func (r *replay) startRead(next modelState) error {
	ctx, cancel := call()
	defer cancel()
	boundary, err := r.writer.EvidenceSeq(ctx, replayHead)
	if err != nil {
		return fmt.Errorf("read the record's sequence: %w", err)
	}
	i := slices.IndexFunc(next.Reads.Pending, func(rd modelRead) bool { return rd.Time == next.Reads.Started })
	if i < 0 {
		return fmt.Errorf("startRead left no pending read of time %d", next.Reads.Started)
	}
	rd := next.Reads.Pending[i]
	want := uint64(0)
	if next.Record.Present {
		want = r.seqs[rd.Boundary]
	}
	if boundary != want {
		return fmt.Errorf("Dispatch read boundary %d, want %d (model boundary %d, record present %t)", boundary, want, rd.Boundary, next.Record.Present)
	}
	r.boundaries[rd.Time] = boundary
	r.modelBoundaries[rd.Time] = rd.Boundary
	return nil
}

// answerRead records a whole read answer (partialCause == "") through Writer.RecordAnswer, or a
// partial answer (partialCause != "") through Writer.RecordPartialAnswer.
func (r *replay) answerRead(rd modelRead, partialCause string) error {
	boundary, ok := r.boundaries[rd.Time]
	if !ok {
		return fmt.Errorf("answered read of time %d, which never began", rd.Time)
	}
	var runs []contracts.CIObservation
	for _, id := range modelIDs {
		if s := rd.Answer[id]; s.Status != statusAbsent {
			runs = append(runs, observationOf(id, s, "", r.prev.GitHub.Shared))
		}
	}
	answer := cistore.ReadAnswerOf(replayHead, cievidence.ReadPoint{Boundary: boundary, ReadAt: readAt(rd.Time)}, runs, nil)
	ctx, cancel := call()
	defer cancel()
	if partialCause != "" {
		seq, err := r.writer.RecordPartialAnswer(ctx, answer, partialCause)
		if err != nil {
			return fmt.Errorf("record partial answer of read %d: %w", rd.Time, err)
		}
		h, err := r.head()
		if err != nil {
			return err
		}
		if seq != h.seq() || h.source.Complete {
			return fmt.Errorf("RecordPartialAnswer returned seq %d (head %d, complete %t)", seq, h.seq(), h.source.Complete)
		}
		return nil
	}
	seq, complete, err := r.writer.RecordAnswer(ctx, answer)
	if err != nil {
		return fmt.Errorf("record whole answer of read %d: %w", rd.Time, err)
	}
	h, err := r.head()
	if err != nil {
		return err
	}
	if seq != h.seq() || complete != h.source.Complete {
		return fmt.Errorf("RecordAnswer returned seq %d complete %t; head holds %d complete %t", seq, complete, h.seq(), h.source.Complete)
	}
	return nil
}

// answerUnreadable records an unreadable read answer through Writer.RecordUnreadable.
func (r *replay) answerUnreadable(rd modelRead) error {
	boundary, ok := r.boundaries[rd.Time]
	if !ok {
		return fmt.Errorf("answered unreadable read of time %d, which never began", rd.Time)
	}
	ctx, cancel := call()
	defer cancel()
	seq, err := r.writer.RecordUnreadable(ctx, replayHead, boundary, "github read unreadable in replay")
	if err != nil {
		return fmt.Errorf("record unreadable answer of read %d: %w", rd.Time, err)
	}
	h, err := r.head()
	if err != nil {
		return err
	}
	if seq != h.seq() || h.source.Complete {
		return fmt.Errorf("RecordUnreadable returned seq %d (head %d, complete %t)", seq, h.seq(), h.source.Complete)
	}
	return nil
}

// publishRevision lets the waiting send in the gate publish and either mark its acknowledgement or
// crash before its mark and start a fresh revision loop.
func (r *replay) publishRevision(crash bool) error {
	p := r.pending
	if p == nil {
		return errors.New("the model publishes a revision, but no Go send waits in the gate")
	}
	want := r.prev.Sender.Owed[0]
	if p.revision.Seq != r.seqs[want.Seq] {
		return fmt.Errorf("Go sends revision %d, model publishes its revision %d (Go %d)", p.revision.Seq, want.Seq, r.seqs[want.Seq])
	}
	r.pending = nil
	if !crash {
		p.decide <- sendPublish
		<-p.done
		return within("mark the revision's acknowledgement", func() (bool, error) {
			h, err := r.head()
			return h.acked() >= p.revision.Seq, err
		})
	}
	p.decide <- sendCrash
	<-p.done
	r.stopLoop()
	return r.startLoop()
}

// publishSettlements runs one summary pass over PR 1 then PR 2, with the virtual clock advanced
// past debounce and claimWindow once before the pass so every record is quiet. A current-generation
// claim is renewed; an older-generation claim is reclaimed without an emission or a new claim.
//
// When crash is true, Replica 1 crashes after its first publication (closing its connection before
// MarkSettled). If Replica 1 published PR 1, Replica 2 runs at the exact same virtual moment (so
// PR 1's fresh claim is skipped) to visit PR 2 once. If Replica 1 published nothing or published
// PR 2, both PR 1 and PR 2 have already been visited once. No synthetic Store.Record is inserted.
func (r *replay) publishSettlements(crash bool) error {
	r.virtual.advance(beforePass)
	if !crash {
		_, err := r.runPass(false)
		return err
	}
	before := r.settlements.count()
	n, err := r.runPass(true)
	if err != nil {
		return err
	}
	if n == 0 {
		return nil
	}
	published := r.settlements.since(before)
	if len(published) != 1 {
		return fmt.Errorf("crashing replica 1 published %d settlements, want 1", len(published))
	}
	if published[0].number == "1" {
		// Replica 1 crashed after publishing PR 1, before visiting PR 2; Replica 2 runs at the same
		// virtual time so PR 1's claim stays fresh and Replica 2 visits PR 2 once.
		_, err = r.runPass(true)
		return err
	}
	return nil
}

// awaitSend waits until the revision loop's send of the first owed revision waits in the gate, so
// each committed change freezes as its own revision rather than joining the next. Where the model
// owes none, no send may wait.
func (r *replay) awaitSend(next modelState) error {
	if r.pending == nil {
		select {
		case r.pending = <-r.gate.calls:
		default:
		}
	}
	if len(next.Sender.Owed) == 0 {
		if r.pending != nil {
			return fmt.Errorf("Go sends revision %d, model owes none", r.pending.revision.Seq)
		}
		return nil
	}
	if r.pending == nil {
		select {
		case r.pending = <-r.gate.calls:
		case <-time.After(stepWait):
			return fmt.Errorf("Go began no send of the first revision the model owes (%d)", next.Sender.Owed[0].Seq)
		}
	}
	return nil
}

// compareEmissions checks the exact settlement envelopes published during this step against
// next.SettlementEmissions (count, PR visit order, generation, snapshot, dedupe identity, full
// payload and envelope), allowing only the model's exact reclaim-only effects and no ReleaseClaim.
func (r *replay) compareEmissions(next modelState, emittedBefore int, prBefore map[int64]prSnapshot) error {
	published := r.settlements.since(emittedBefore)
	want := next.SettlementEmissions
	if len(published) != len(want) {
		return fmt.Errorf("step %s published %d settlements (%+v), model settlementEmissions has %d (%+v)",
			next.MBTStep.Leaf, len(published), published, len(want), want)
	}
	marked := next.MBTStep.Leaf == "publishSettlements"
	for i, e := range want {
		got := published[i]
		if got.number != strconv.FormatInt(e.Pull, 10) {
			return fmt.Errorf("emission %d was for pull request %s, model emitted pull request %d", i, got.number, e.Pull)
		}
		proj := next.Projections[e.Pull]
		superseded := r.emittedCount[e.Pull] > 0
		if err := settlementAgrees(got, e.Pull, proj, e.Published, superseded); err != nil {
			return fmt.Errorf("emission %d (%s): %w", i, next.MBTStep.Leaf, err)
		}
		key := got.envelope.DedupeKey
		if prevSnap, seen := r.dedupeSnapshot[key]; seen {
			if prevSnap != got.summary.Snapshot {
				return fmt.Errorf("pull request %d dedupe key %q aliased two snapshots: %s and %s", e.Pull, key, prevSnap, got.summary.Snapshot)
			}
		} else {
			r.dedupeSnapshot[key] = got.summary.Snapshot
		}
		if prevKey, hadPrev := r.lastDedupeByPR[e.Pull]; hadPrev {
			if prevGen := r.lastGenByPR[e.Pull]; got.summary.Generation != prevGen && key == prevKey {
				return fmt.Errorf("pull request %d changed generation %d -> %d but aliased dedupe key %q", e.Pull, prevGen, got.summary.Generation, key)
			}
		}
		r.lastDedupeByPR[e.Pull] = key
		r.lastGenByPR[e.Pull] = got.summary.Generation
		if marked {
			r.emittedCount[e.Pull]++
		}
	}
	if next.MBTStep.Leaf == "publishSettlements" || next.MBTStep.Leaf == "crashBeforeSettlementMark" {
		for _, p := range modelPullRequests {
			before := prBefore[p]
			if !before.found {
				continue
			}
			after, ok, err := r.pullRecord(p)
			if err != nil {
				return err
			}
			if !ok {
				return fmt.Errorf("pull request %d disappeared during %s", p, next.MBTStep.Leaf)
			}
			s := next.Settlements[p]
			wantGen := goGeneration(s.Generation)
			pre := r.prev.Settlements[p]
			reclaim := pre.Claim.Present && pre.Claim.Gen < pre.Generation &&
				settles(r.prev.Projections[p]) && !settled(pre, r.prev.LegacySettlements[p])
			emitted := slices.ContainsFunc(want, func(e modelEmission) bool { return e.Pull == p })
			if after.Generation != wantGen || reclaim && (after.Claim != nil || emitted || !before.claimed) {
				return fmt.Errorf("pull request %d reached unexpected ReclaimSettlement or ReleaseClaim during %s: claim gen %d on record gen %d became gen %d claim %+v (model reclaim=%t, expected gen %d)",
					p, next.MBTStep.Leaf, before.claimGen, before.generation, after.Generation, after.Claim, reclaim, wantGen)
			}
			if before.claimed && after.Claim == nil && !emitted && !reclaim {
				return fmt.Errorf("pull request %d reached ReleaseClaim or an unexpected reclaim during %s", p, next.MBTStep.Leaf)
			}
			if err := claimAgrees(p, after, s, next.Projections[p]); err != nil {
				return err
			}
		}
	}
	return nil
}

// claimAgrees checks exact presence and the fixed generation offset. I1 supplies a current
// claim's independent snapshot oracle; the model deliberately stores no historical claim snapshot.
func claimAgrees(p int64, st cistore.State, s modelSettlement, o modelProjection) error {
	if (st.Claim != nil) != s.Claim.Present {
		return fmt.Errorf("pull request %d Go claim=%+v, model claim=%+v", p, st.Claim, s.Claim)
	}
	if !s.Claim.Present {
		return nil
	}
	wantGen := goGeneration(s.Claim.Gen)
	if st.Claim.Generation != wantGen || st.Claim.Verify || st.Claim.ID != "" {
		return fmt.Errorf("pull request %d Go claim=%+v, want generation %d verify=false id empty", p, st.Claim, wantGen)
	}
	if s.Claim.Gen == s.Generation {
		wantHash := frozenSnapshot(o)
		if st.Claim.Hash != wantHash {
			return fmt.Errorf("pull request %d current claim hash=%s, frozen oracle predicts %s", p, st.Claim.Hash, wantHash)
		}
	}
	return nil
}

// compare reports the first difference between Go's durable state and next.
func (r *replay) compare(next modelState) error {
	h, err := r.head()
	if err != nil {
		return err
	}
	if err := r.compareSeq(next, h); err != nil {
		return err
	}
	if err := r.compareRecord(next.Record, h); err != nil {
		return err
	}
	if err := r.compareRevisions(next, h); err != nil {
		return err
	}
	return r.compareProjectionsAndSettlements(next)
}

// compareSeq maps each committed model sequence to Go's sequence, strictly rising, and verifies no
// unmodelled commit occurred.
func (r *replay) compareSeq(next modelState, h storedHead) error {
	last := r.seqs[r.prev.Seq]
	delta := next.Seq - r.prev.Seq
	switch {
	case delta == 0:
		if h.seq() != last {
			return fmt.Errorf("Go committed sequence %d, model committed none (stays %d)", h.seq(), next.Seq)
		}
	case delta == 1:
		if h.seq() <= last {
			return fmt.Errorf("model committed version %d, Go committed none (stays %d)", next.Seq, h.seq())
		}
		r.seqs[next.Seq] = h.seq()
	case delta == 2:
		owed := h.owed()
		if len(owed) < 2 || owed[0].Seq <= last || owed[1].Seq <= owed[0].Seq || owed[1].Seq != h.seq() {
			return fmt.Errorf("model committed versions %d and %d in one summary pass, Go owed %+v (last %d, head %d)",
				r.prev.Seq+1, next.Seq, owed, last, h.seq())
		}
		r.seqs[r.prev.Seq+1] = owed[0].Seq
		r.seqs[next.Seq] = owed[1].Seq
	default:
		return fmt.Errorf("unexpected sequence jump %d -> %d", r.prev.Seq, next.Seq)
	}
	return nil
}

// compareRecord compares Go's stored evidence series with next.Record: presence, series bijection,
// S1, the pull requests the series bridged or wrote, its carried conflicts, every run's working
// source state, read and boundary, provenance, hold, last full row, guard and covered flags, named
// run, completeness and read ask (with no interim exception).
func (r *replay) compareRecord(want modelRecord, h storedHead) error {
	if want.Present != h.present() {
		return fmt.Errorf("model record present=%t, Go present=%t (found %t, kind %q)", want.Present, h.present(), h.found, h.source.Kind)
	}
	if !want.Present {
		return nil
	}
	series, known := r.series[want.Series]
	switch {
	case !known:
		for model, goSeries := range r.series {
			if goSeries == h.source.Series {
				return fmt.Errorf("model series %d mapped to Go series %s, already used for model series %d", want.Series, goSeries, model)
			}
		}
		r.series[want.Series] = h.source.Series
	case series != h.source.Series:
		return fmt.Errorf("model series %d was Go series %s, now %s", want.Series, series, h.source.Series)
	}
	if wantFirst, mapped := r.seqs[want.First]; !mapped || h.source.FirstSeq != wantFirst {
		return fmt.Errorf("the series' S1 is %d in model (Go %d, mapped %t), Go first_seq %d", want.First, wantFirst, mapped, h.source.FirstSeq)
	}
	pulls := map[int64]bool{}
	for _, number := range slices.Concat(h.source.BridgedPulls, h.written) {
		p, err := strconv.ParseInt(number, 10, 64)
		if err != nil {
			return fmt.Errorf("Go's series knows the pull request %q, which is no number of the rig", number)
		}
		pulls[p] = true
	}
	if got := slices.Sorted(maps.Keys(pulls)); !slices.Equal(got, sortedInts(want.Bridged)) {
		return fmt.Errorf("the series bridged or wrote pull requests %v in model, Go bridged_pulls %v and written %v",
			want.Bridged, h.source.BridgedPulls, h.written)
	}
	gotConflicts := make([]modelConcluded, 0, len(h.source.CarriedConflicts))
	for _, c := range h.source.CarriedConflicts {
		gotConflicts = append(gotConflicts, modelConcluded(c))
	}
	if wantConflicts := (modelState{Record: want}).normal().Record.CarriedConflicts; !same(gotConflicts, wantConflicts) {
		return fmt.Errorf("the series kept carried conflicts %+v in model, Go carried_conflicts %+v", wantConflicts, h.source.CarriedConflicts)
	}
	for _, run := range h.source.Record.CheckRuns {
		if !slices.Contains(modelIDs, run.ID) || run.Name != checkName {
			return fmt.Errorf("Go record holds unexpected run %d of %q", run.ID, run.Name)
		}
	}
	for _, id := range modelIDs {
		if err := r.runAgrees(id, want.Runs[id], h); err != nil {
			return fmt.Errorf("run %d: %w", id, err)
		}
	}
	named := int64(0)
	if newest, ok := cievidence.NewestRunOfName(h.source.Record.CheckRuns, checkName); ok {
		named = newest.ID
	}
	if named != want.Named {
		return fmt.Errorf("named run is %d in model, %d in Go", want.Named, named)
	}
	if h.source.Complete != want.Complete {
		return fmt.Errorf("record complete is %t in model, %t in Go (read=%v, unreadable=%q)", want.Complete, h.source.Complete, h.source.Read, h.source.Unreadable)
	}
	if asks := h.source.AskReason != ""; asks != want.ReadAsked {
		return fmt.Errorf("record readAsked is %t in model, Go ask_reason=%q", want.ReadAsked, h.source.AskReason)
	}
	return nil
}

// runAgrees compares one run of Go's stored evidence series with the model's Run.
func (r *replay) runAgrees(id int64, want modelRun, h storedHead) error {
	got := h.run(id)
	if want.Status == statusAbsent || got == nil {
		if want.Status != statusAbsent || got != nil {
			return fmt.Errorf("model holds %+v, Go holds %+v", want, got)
		}
		if _, hasBound := h.source.LowerBounds[id]; hasBound {
			return fmt.Errorf("absent run has Go lower_bound %d", h.source.LowerBounds[id])
		}
		if _, hasFull := h.source.LastFull[id]; hasFull {
			return fmt.Errorf("absent run has Go last_full %+v", h.source.LastFull[id])
		}
		if _, hasGuard := h.source.Guards[id]; hasGuard {
			return fmt.Errorf("absent run has Go guard %+v", h.source.Guards[id])
		}
		if _, hasEqual := h.source.EqualReads[id]; hasEqual {
			return fmt.Errorf("absent run has Go equal_reads %+v", h.source.EqualReads[id])
		}
		return nil
	}
	if string(got.Status) != statusWords[want.Status] || string(got.Conclusion) != want.Conclusion || got.Unresolved != want.Unresolved || got.Held != want.Held {
		return fmt.Errorf("model holds status=%s conclusion=%q unresolved=%t held=%t; Go holds status=%s conclusion=%q unresolved=%t held=%t",
			statusWords[want.Status], want.Conclusion, want.Unresolved, want.Held, got.Status, got.Conclusion, got.Unresolved, got.Held)
	}
	wantSeq := uint64(0)
	if want.Seq != 0 {
		wantSeq = r.seqs[want.Seq]
	}
	if got.Seq != wantSeq {
		return fmt.Errorf("model seq=%d (Go %d), Go seq=%d", want.Seq, wantSeq, got.Seq)
	}
	if want.Read == 0 {
		if got.Read != nil {
			return fmt.Errorf("model read=0, Go read=%+v", got.Read)
		}
	} else {
		wantAt := readAt(want.Read)
		wantBoundary, began := r.boundaries[want.Read]
		if !began || want.Boundary != r.modelBoundaries[want.Read] {
			return fmt.Errorf("model read=%d keeps the boundary %d; that read began %t, at the model's boundary %d", want.Read, want.Boundary, began, r.modelBoundaries[want.Read])
		}
		if got.Read != nil {
			if !got.Read.ReadAt.Equal(wantAt) || got.Read.Boundary != wantBoundary {
				return fmt.Errorf("model read=%d (%s, boundary %d), Go read=%+v", want.Read, wantAt, wantBoundary, got.Read)
			}
		} else if t, predicted := r.equalReads[id]; !predicted || t < want.Read {
			// An equal answer that confirmed a held run is Go's equal read of it, which a later
			// equal answer replaces while the model keeps the confirming read (trackEqualReads).
			return fmt.Errorf("model read=%d (%s), Go read=nil and the replay predicts no equal read from it or later (read %d, predicted %t)", want.Read, wantAt, t, predicted)
		}
	}
	if err := r.equalReadAgrees(id, h.source.EqualReads); err != nil {
		return err
	}
	wantBound := uint64(0)
	if want.Provenance != 0 {
		wantBound = r.seqs[want.Provenance]
	}
	if gotBound := h.source.LowerBounds[id]; gotBound != wantBound {
		return fmt.Errorf("model provenance=%d (Go %d), Go lower_bound=%d", want.Provenance, wantBound, gotBound)
	}
	full, hasFull := h.source.LastFull[id]
	switch {
	case !want.Held:
		if hasFull {
			return fmt.Errorf("unheld run still carries Go last_full %+v", full)
		}
		if want.Full != runText(want) {
			return fmt.Errorf("model unheld run full %+v disagrees with working state %+v", want.Full, want)
		}
	case want.Full.Status == statusAbsent:
		if hasFull {
			return fmt.Errorf("held run with absent full row carries Go last_full %+v", full)
		}
	default:
		if !hasFull {
			return fmt.Errorf("held run with full row %+v lacks Go last_full", want.Full)
		}
		if string(full.Status) != statusWords[want.Full.Status] || string(full.Conclusion) != want.Full.Conclusion || full.Unresolved != want.Full.Unresolved {
			return fmt.Errorf("model full row %+v, Go last_full %+v", want.Full, full)
		}
	}
	guard, hasGuard := h.source.Guards[id]
	switch {
	case want.Guard == 0 && !want.Covered:
		if hasGuard {
			return fmt.Errorf("model has no guard or coverage, Go guard=%+v", guard)
		}
	case want.Guard > 0:
		if !hasGuard || guard.Covered != 0 || guard.Seq != r.seqs[want.Guard] {
			return fmt.Errorf("model live guard=%d (Go %d), Go guard=%+v (present=%t)", want.Guard, r.seqs[want.Guard], guard, hasGuard)
		}
	default: // want.Guard == 0 && want.Covered
		if !hasGuard || guard.Covered == 0 || guard.Seq == 0 {
			return fmt.Errorf("model covered guard, Go guard=%+v (present=%t)", guard, hasGuard)
		}
	}
	return nil
}

// trackEqualReads predicts from the model alone the equal read Go keeps of each run after next's
// step (cistore's takeRun): the newest read answer equal to a completed run's state, which a newer
// state of the run or the series' end drops and the run's turning unresolved keeps. The model keeps
// no equal read, so an answer is ordered against the runs as its step's bridge leaves them.
func (r *replay) trackEqualReads(next modelState) {
	pre, post := r.prev.Record, next.Record
	if !pre.Present || !post.Present || pre.Series != post.Series {
		clear(r.equalReads)
	}
	before := pre.Runs
	if !pre.Present {
		before = map[int64]modelRun{}
		for _, id := range modelIDs {
			before[id] = notHeld()
		}
	}
	switch next.MBTStep.Leaf {
	case "answerRead", "answerPartialRead":
		rd := next.MBTStep.Read
		base := bridgedRuns(pre, r.prev.Projections, r.prev.Seq+1)
		for _, id := range modelIDs {
			if tookNewer(before[id], base[id]) {
				delete(r.equalReads, id)
			}
			answer := modelIncoming{Status: rd.Answer[id].Status, Conclusion: rd.Answer[id].Conclusion, Read: rd.Time, Boundary: rd.Boundary}
			if answer.Status == statusAbsent {
				continue
			}
			switch compareRun(base[id], answer) {
			case orderNewer:
				delete(r.equalReads, id)
			case orderEqual:
				if answer.Status == statusCompleted && base[id].Provenance == 0 {
					r.equalReads[id] = rd.Time
				}
			}
		}
	default:
		for _, id := range modelIDs {
			if tookNewer(before[id], post.Runs[id]) {
				delete(r.equalReads, id)
			}
		}
	}
}

// tookNewer reports whether a run went from before to after by a newer state, which drops Go's
// equal read of it, rather than only by turning unresolved, which keeps it.
func tookNewer(before, after modelRun) bool {
	return after.Status != before.Status || before.Provenance > 0 && after.Provenance == 0 ||
		before.Unresolved && !after.Unresolved || !after.Unresolved && after.Conclusion != before.Conclusion
}

// equalReadAgrees checks Go's equal read of run id, which cistore's proven counts before the run's
// own read, against the one the replay predicts (trackEqualReads): kept exactly where predicted,
// from that read, at the boundary Dispatch read for it.
func (r *replay) equalReadAgrees(id int64, equal map[int64]cievidence.ReadPoint) error {
	eq, kept := equal[id]
	t, predicted := r.equalReads[id]
	switch {
	case !kept && !predicted:
		return nil
	case !kept:
		return fmt.Errorf("Go keeps no equal read of the run; the replay predicts read %d (%s, boundary %d)", t, readAt(t), r.boundaries[t])
	case !predicted:
		return fmt.Errorf("Go equal_reads[%d]=%+v, the replay predicts none", id, eq)
	case !eq.ReadAt.Equal(readAt(t)) || eq.Boundary != r.boundaries[t]:
		return fmt.Errorf("Go equal_reads[%d]=%+v, the replay predicts read %d (%s, boundary %d)", id, eq, t, readAt(t), r.boundaries[t])
	}
	return nil
}

// TestAnEqualReadAgreesWithTheReadItNames holds Go's equal read of a run to the one the replay
// predicts, also beside the run's own read: cistore's proven counts it before the run's read, so a
// wrong, missing or older equal read alone changes which guard Go seeds.
func TestAnEqualReadAgreesWithTheReadItNames(t *testing.T) {
	r := &replay{
		seqs:            map[int64]uint64{0: 0, 1: 101, 2: 102, 3: 103},
		boundaries:      map[int64]uint64{1: 101, 2: 102, 3: 103, 5: 105, 6: 106},
		modelBoundaries: map[int64]int64{1: 1, 2: 2, 3: 3, 5: 5, 6: 6},
	}
	resolved := modelRun{
		Status: statusCompleted, Conclusion: conclusionSuccess, Read: 1, Boundary: 1, Seq: 1,
		Full: modelRunText{Status: statusCompleted, Conclusion: conclusionSuccess},
	}
	byEqualRead := resolved
	byEqualRead.Read, byEqualRead.Boundary = 2, 2
	byLaterEqualRead := resolved
	byLaterEqualRead.Read, byLaterEqualRead.Boundary = 6, 6
	unresolved := modelRun{
		Status: statusCompleted, Conclusion: conclusionNone, Unresolved: true, Seq: 1,
		Full: modelRunText{Status: statusCompleted, Conclusion: conclusionNone, Unresolved: true},
	}
	readOne := &cievidence.ReadPoint{ReadAt: readAt(1), Boundary: 101}
	for _, tc := range []struct {
		name      string
		want      modelRun
		read      *cievidence.ReadPoint
		predicted int64
		equal     map[int64]cievidence.ReadPoint
		fails     string
	}{
		{name: "the run's read and a later equal read", want: resolved, read: readOne, predicted: 2,
			equal: map[int64]cievidence.ReadPoint{1: {ReadAt: readAt(2), Boundary: 102}}},
		{name: "an equal read alone carries the model's read", want: byEqualRead, predicted: 2,
			equal: map[int64]cievidence.ReadPoint{1: {ReadAt: readAt(2), Boundary: 102}}},
		{name: "a later equal read replaces the model's confirming read", want: byEqualRead, predicted: 6,
			equal: map[int64]cievidence.ReadPoint{1: {ReadAt: readAt(6), Boundary: 106}}},
		{name: "an equal read older than the model's confirming read", want: byLaterEqualRead, predicted: 2,
			equal: map[int64]cievidence.ReadPoint{1: {ReadAt: readAt(2), Boundary: 102}}, fails: "from it or later"},
		{name: "the run's read at boundary 999", want: resolved, read: &cievidence.ReadPoint{ReadAt: readAt(1), Boundary: 999},
			fails: "Go read=&"},
		{name: "an equal read at boundary 999 beside the run's intact read", want: resolved, read: readOne, predicted: 2,
			equal: map[int64]cievidence.ReadPoint{1: {ReadAt: readAt(2), Boundary: 999}}, fails: "predicts read 2"},
		{name: "an equal read of a read the model never began", want: resolved, read: readOne, predicted: 2,
			equal: map[int64]cievidence.ReadPoint{1: {ReadAt: readAt(4), Boundary: 104}}, fails: "predicts read 2"},
		{name: "an equal read of a read that answered another conclusion", want: resolved, read: readOne, predicted: 2,
			equal: map[int64]cievidence.ReadPoint{1: {ReadAt: readAt(3), Boundary: 103}}, fails: "predicts read 2"},
		{name: "an equal read the replay predicts none of", want: resolved, read: readOne,
			equal: map[int64]cievidence.ReadPoint{1: {ReadAt: readAt(2), Boundary: 102}}, fails: "predicts none"},
		{name: "an equal read of a run neither holds", want: resolved, read: readOne,
			equal: map[int64]cievidence.ReadPoint{2: {ReadAt: readAt(2), Boundary: 102}}, fails: "absent run has Go equal_reads"},
		{name: "an equal read of a run unresolved since", want: unresolved, predicted: 2,
			equal: map[int64]cievidence.ReadPoint{1: {ReadAt: readAt(2), Boundary: 102}}},
		{name: "an equal read of an unresolved run that answered it in progress", want: unresolved, predicted: 2,
			equal: map[int64]cievidence.ReadPoint{1: {ReadAt: readAt(5), Boundary: 105}}, fails: "predicts read 2"},
		{name: "the latest equal read beside the run's read", want: resolved, read: readOne, predicted: 6,
			equal: map[int64]cievidence.ReadPoint{1: {ReadAt: readAt(6), Boundary: 106}}},
		{name: "the latest equal read deleted beside the run's read", want: resolved, read: readOne, predicted: 6,
			fails: "keeps no equal read"},
		{name: "the latest equal read rolled back to an earlier genuine one", want: resolved, read: readOne, predicted: 6,
			equal: map[int64]cievidence.ReadPoint{1: {ReadAt: readAt(2), Boundary: 102}}, fails: "predicts read 6"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r.equalReads = map[int64]int64{}
			if tc.predicted > 0 {
				r.equalReads[1] = tc.predicted
			}
			run := cievidence.CheckRun{ID: 1, Name: checkName, Status: cievidence.RunCompleted, Conclusion: cievidence.Conclusion(tc.want.Conclusion),
				Unresolved: tc.want.Unresolved, Seq: 101, Read: tc.read}
			h := storedHead{found: true, source: storedSource{
				Kind:       sourceKind,
				Record:     cievidence.Record{CheckRuns: []cievidence.CheckRun{run}},
				EqualReads: tc.equal,
			}}
			var errs []error
			for id, want := range map[int64]modelRun{1: tc.want, 2: {Status: statusAbsent}} {
				if err := r.runAgrees(id, want, h); err != nil {
					errs = append(errs, fmt.Errorf("run %d: %w", id, err))
				}
			}
			err := errors.Join(errs...)
			switch {
			case tc.fails == "" && err != nil:
				t.Fatalf("a state Go and the model agree on was refused: %v", err)
			case tc.fails != "" && err == nil:
				t.Fatal("the comparison accepted it")
			case tc.fails != "" && !strings.Contains(err.Error(), tc.fails):
				t.Fatalf("refused for another reason than %q: %v", tc.fails, err)
			}
		})
	}
}

// TestTheReplayPredictsTheEqualReadGoKeeps steps trackEqualReads through each of its rules alone: a
// later equal answer replacing an earlier one, a run turning unresolved, a covering read settling it,
// the series' end, and an answer equal to a run that the answer's own step bridges.
func TestTheReplayPredictsTheEqualReadGoKeeps(t *testing.T) {
	success := modelRunState{Status: statusCompleted, Conclusion: conclusionSuccess}
	failure := modelRunState{Status: statusCompleted, Conclusion: conclusionFailure}
	resolved := modelRun{Status: statusCompleted, Conclusion: conclusionSuccess, Read: 1, Boundary: 1, Seq: 1,
		Full: modelRunText{Status: statusCompleted, Conclusion: conclusionSuccess}}
	unresolved := modelRun{Status: statusCompleted, Conclusion: conclusionNone, Unresolved: true, Seq: 4,
		Full: modelRunText{Status: statusCompleted, Conclusion: conclusionNone, Unresolved: true}}
	settled := modelRun{Status: statusCompleted, Conclusion: conclusionFailure, Read: 4, Boundary: 4, Seq: 5,
		Full: modelRunText{Status: statusCompleted, Conclusion: conclusionFailure}}
	bridged := modelRun{Status: statusCompleted, Conclusion: conclusionSuccess, Read: 6, Boundary: 6, Seq: 7,
		Full: modelRunText{Status: statusCompleted, Conclusion: conclusionSuccess}}
	none := map[int64]modelProjection{1: noProjection(), 2: noProjection()}
	legacy := map[int64]modelProjection{
		1: {ID: 1, Status: statusCompleted, Conclusion: conclusionSuccess, TimeClass: timeCompleted, Legacy: true, Other: noProjected},
		2: noProjection(),
	}
	state := func(seq, series int64, run modelRun, ps map[int64]modelProjection, leaf string, rd modelRead) modelState {
		record := modelRecord{Present: series > 0, Series: series, Runs: map[int64]modelRun{1: run, 2: notHeld()}}
		return modelState{Seq: seq, Record: record, Projections: ps, MBTStep: modelCall{Leaf: leaf, Read: rd}}
	}
	answer := func(time, boundary int64, s modelRunState) modelRead {
		return modelRead{Time: time, Boundary: boundary, Answer: map[int64]modelRunState{1: s, 2: notCreated}}
	}
	r := &replay{equalReads: map[int64]int64{}, prev: state(1, 1, resolved, none, "init", modelRead{})}
	for _, step := range []struct {
		name string
		next modelState
		want map[int64]int64
	}{
		{"an answer equal to the run", state(2, 1, resolved, none, "answerRead", answer(2, 1, success)), map[int64]int64{1: 2}},
		{"a later equal answer", state(3, 1, resolved, none, "answerPartialRead", answer(3, 2, success)), map[int64]int64{1: 3}},
		{"a differing completion", state(4, 1, unresolved, none, "observe", modelRead{}), map[int64]int64{1: 3}},
		{"a covering read", state(5, 1, settled, none, "answerRead", answer(4, 4, failure)), map[int64]int64{}},
		{"an answer equal to the settled run", state(6, 1, settled, none, "answerRead", answer(5, 5, failure)), map[int64]int64{1: 5}},
		{"the series' end", state(6, 0, notHeld(), legacy, "expire", modelRead{}), map[int64]int64{}},
		{"an answer equal to a run its step bridges", state(7, 2, bridged, legacy, "answerRead", answer(6, 6, success)), map[int64]int64{1: 6}},
	} {
		r.trackEqualReads(step.next)
		if !maps.Equal(r.equalReads, step.want) {
			t.Fatalf("after %s the replay predicts the equal reads %v, want %v", step.name, r.equalReads, step.want)
		}
		r.prev = step.next
	}
}

// compareRevisions compares owed, unmarked and last published revisions against the model's exact
// frozen texts (never dropping carried full rows).
func (r *replay) compareRevisions(next modelState, h storedHead) error {
	owed := h.owed()
	if len(owed) != len(next.Sender.Owed) {
		return fmt.Errorf("model owes %d revisions, Go owes %d (%+v)", len(next.Sender.Owed), len(owed), owed)
	}
	for i, want := range next.Sender.Owed {
		got := owed[i]
		if got.Seq != r.seqs[want.Seq] || got.LowestSeq != got.Seq {
			return fmt.Errorf("model owes revision %d (Go %d), Go owes range %+v", want.Seq, r.seqs[want.Seq], got)
		}
		if r.series[want.Series] != h.source.Series {
			return fmt.Errorf("model owes revision of series %d (Go %s), Go series is %s", want.Series, r.series[want.Series], h.source.Series)
		}
		runs, seq, err := h.revisionText(got)
		if err != nil {
			return err
		}
		if seq != got.Seq {
			return fmt.Errorf("Go stored text for revision %d carries seq %d", got.Seq, seq)
		}
		if err := textAgrees(want.Text, runs); err != nil {
			return fmt.Errorf("owed revision %d: %w", want.Seq, err)
		}
	}
	log := r.gate.publishedLog()
	if unmarked := next.Sender.Unmarked; unmarked.Seq > 0 {
		seq := r.seqs[unmarked.Seq]
		idx := slices.IndexFunc(log, func(p publishedRevision) bool { return p.revision.Seq == seq })
		if idx < 0 || h.acked() >= seq {
			return fmt.Errorf("model has unmarked revision %d (Go %d); Go published=%t acked=%d", unmarked.Seq, seq, idx >= 0, h.acked())
		}
		if err := textAgrees(unmarked.Text, log[idx].revision.Record.CheckRuns); err != nil {
			return fmt.Errorf("unmarked revision %d: %w", unmarked.Seq, err)
		}
	}
	if pub := next.Sender.Published; pub.Seq > 0 {
		if len(log) == 0 {
			return fmt.Errorf("model last published revision %d, Go published none", pub.Seq)
		}
		last := log[len(log)-1].revision
		if last.Seq != r.seqs[pub.Seq] {
			return fmt.Errorf("model last published revision %d (Go %d), Go last published %d", pub.Seq, r.seqs[pub.Seq], last.Seq)
		}
		if err := textAgrees(pub.Text, last.Record.CheckRuns); err != nil {
			return fmt.Errorf("last published revision %d: %w", pub.Seq, err)
		}
	}
	return nil
}

// textAgrees compares a revision's exact runs against want, with no omission for held runs: a held
// run with a last full row appears in both, and an unknown held run is ABSENT in both.
func textAgrees(want modelText, runs []cievidence.CheckRun) error {
	got := map[int64]cievidence.CheckRun{}
	for _, run := range runs {
		if !slices.Contains(modelIDs, run.ID) || run.Name != checkName {
			return fmt.Errorf("revision text holds unexpected run %+v", run)
		}
		got[run.ID] = run
	}
	for _, id := range modelIDs {
		m, present := want.Runs[id], got[id].ID != 0
		if m.Status == statusAbsent {
			if present {
				return fmt.Errorf("model text omits run %d, Go revision carries %+v", id, got[id])
			}
			continue
		}
		if !present {
			return fmt.Errorf("model text carries run %d as %+v, Go revision omits it", id, m)
		}
		run := got[id]
		if string(run.Status) != statusWords[m.Status] || string(run.Conclusion) != m.Conclusion || run.Unresolved != m.Unresolved {
			return fmt.Errorf("model text run %d is %+v, Go revision run is %+v", id, m, run)
		}
	}
	named := int64(0)
	if newest, ok := cievidence.NewestRunOfName(runs, checkName); ok {
		named = newest.ID
	}
	if named != want.Named {
		return fmt.Errorf("model text names run %d, Go revision names %d", want.Named, named)
	}
	return nil
}

// compareProjectionsAndSettlements compares every pull request's persisted projection, schema/ext
// shape, frozen snapshot hash, independently predicted generation, claim/mark state, last
// published settlement and legacy channel publication.
func (r *replay) compareProjectionsAndSettlements(next modelState) error {
	for _, p := range modelPullRequests {
		proj := next.Projections[p]
		settle := next.Settlements[p]
		leg := next.LegacySettlements[p]
		st, ok, err := r.pullRecord(p)
		if err != nil {
			return err
		}
		if proj.ID == 0 {
			if ok {
				return fmt.Errorf("pull request %d has no model projection, Go holds record %+v", p, st)
			}
			if settle.Generation != 0 || settle.Published.Generation != 0 || leg.Generation != 0 {
				return fmt.Errorf("pull request %d has no projection but settlement %+v / legacy %+v", p, settle, leg)
			}
			if last, published := r.settlements.last(strconv.FormatInt(p, 10)); published {
				return fmt.Errorf("pull request %d has no projection but published %+v", p, last)
			}
			continue
		}
		if !ok {
			return fmt.Errorf("pull request %d has model projection %+v, Go holds no record", p, proj)
		}
		check, hasCheck := st.Checks[checkName]
		if len(st.Checks) != 1 || !hasCheck {
			return fmt.Errorf("pull request %d Go checks %+v, want %q alone", p, st.Checks, checkName)
		}
		if int64(check.CheckRunID) != proj.ID || check.Status != statusWords[proj.Status] || check.Conclusion != proj.Conclusion {
			return fmt.Errorf("pull request %d primary check is %+v, model projection is %+v", p, check, proj)
		}
		var wantObservedAt string
		switch proj.TimeClass {
		case timeAbsent:
		case timeStarted:
			wantObservedAt = startedAt(proj.ID).Format(time.RFC3339)
		case timeCompleted:
			wantObservedAt = completedAt(proj.ID).Format(time.RFC3339)
		default:
			return fmt.Errorf("pull request %d has unknown model timeClass %d", p, proj.TimeClass)
		}
		if check.ObservedAt != wantObservedAt {
			return fmt.Errorf("pull request %d primary observed_at=%q, model id=%d timeClass=%d predicts %q",
				p, check.ObservedAt, proj.ID, proj.TimeClass, wantObservedAt)
		}
		if err := concludedAgrees(check.Concluded, proj.Concluded); err != nil {
			return fmt.Errorf("pull request %d: %w", p, err)
		}
		if proj.Legacy {
			if st.Ext != nil || st.Schema != mainSchema {
				return fmt.Errorf("pull request %d legacy projection has schema %d ext %+v, want schema 1 and nil ext", p, st.Schema, st.Ext)
			}
		} else {
			if st.Ext == nil || st.Schema != 2 {
				return fmt.Errorf("pull request %d derived projection has schema %d ext %+v, want schema 2 and non-nil ext", p, st.Schema, st.Ext)
			}
			var wantUnresolved []int64
			if proj.Guarded {
				wantUnresolved = append(wantUnresolved, proj.ID)
			}
			if proj.Other.ID > 0 && proj.Other.Guarded {
				wantUnresolved = append(wantUnresolved, proj.Other.ID)
			}
			slices.Sort(wantUnresolved)
			gotUnresolved := make([]int64, len(st.Ext.UnresolvedRuns))
			for i, id := range st.Ext.UnresolvedRuns {
				gotUnresolved[i] = int64(id)
			}
			if !slices.Equal(gotUnresolved, wantUnresolved) {
				return fmt.Errorf("pull request %d ext.unresolved_runs=%v, want %v", p, gotUnresolved, wantUnresolved)
			}
			if proj.Other.ID == 0 {
				if len(st.Ext.OtherRuns) != 0 {
					return fmt.Errorf("pull request %d ext.other_runs=%+v, want none", p, st.Ext.OtherRuns)
				}
			} else {
				if len(st.Ext.OtherRuns) != 1 {
					return fmt.Errorf("pull request %d ext.other_runs=%+v, want 1 entry for %+v", p, st.Ext.OtherRuns, proj.Other)
				}
				other := st.Ext.OtherRuns[0]
				if other.Name != checkName || int64(other.CheckRunID) != proj.Other.ID || other.Status != statusWords[proj.Other.Status] || other.Conclusion != proj.Other.Conclusion {
					return fmt.Errorf("pull request %d ext.other_runs[0]=%+v, want %+v", p, other, proj.Other)
				}
			}
		}
		wantHash := frozenSnapshot(proj)
		if gotHash := st.Hash(); gotHash != wantHash {
			return fmt.Errorf("pull request %d record snapshot %s, frozen oracle predicts %s (projection %+v)", p, gotHash, wantHash, proj)
		}
		wantGen := goGeneration(settle.Generation)
		if st.Generation != wantGen {
			return fmt.Errorf("pull request %d Go generation=%d, model=%d predicts %d", p, st.Generation, settle.Generation, wantGen)
		}
		if err := claimAgrees(p, st, settle, proj); err != nil {
			return err
		}
		if st.SettledEmitted != settled(settle, leg) {
			return fmt.Errorf("pull request %d Go settled_emitted=%t, model settled=%t", p, st.SettledEmitted, settled(settle, leg))
		}
		if st.EmittedCount != r.emittedCount[p] {
			return fmt.Errorf("pull request %d Go emitted_count=%d, expected %d", p, st.EmittedCount, r.emittedCount[p])
		}
		last, published := r.settlements.last(strconv.FormatInt(p, 10))
		if published != (settle.Published.Generation > 0) {
			return fmt.Errorf("pull request %d model published=%+v, Go published=%t", p, settle.Published, published)
		}
		if published {
			wantPubGen := goGeneration(settle.Published.Generation)
			if last.summary.Generation != wantPubGen {
				return fmt.Errorf("pull request %d last published Go generation=%d, model=%d predicts %d", p, last.summary.Generation, settle.Published.Generation, wantPubGen)
			}
			if last.envelope.DedupeKey != dedupeKey(p, wantPubGen) {
				return fmt.Errorf("pull request %d last published dedupe key=%q, want %q", p, last.envelope.DedupeKey, dedupeKey(p, wantPubGen))
			}
			if len(last.summary.CheckRuns) != 1 || last.summary.CheckRuns[0].Name != checkName || int64(last.summary.CheckRuns[0].ID) != settle.Published.Entry.ID {
				return fmt.Errorf("pull request %d last published check_runs=%+v, model entry=%+v", p, last.summary.CheckRuns, settle.Published.Entry)
			}
			wantFailed := settle.Published.Entry.Conclusion == conclusionFailure
			if (last.summary.Failed.Count == 1) != wantFailed || (last.summary.Passed.Count == 1) == wantFailed {
				return fmt.Errorf("pull request %d last published groups failed=%+v passed=%+v, model entry=%+v", p, last.summary.Failed, last.summary.Passed, settle.Published.Entry)
			}
		}
		gotLeg := r.legacyPublished[p]
		if leg.Generation == 0 {
			if gotLeg != nil {
				return fmt.Errorf("pull request %d model legacy settlement empty, Go recorded %+v", p, gotLeg)
			}
		} else {
			wantLegGen := goGeneration(leg.Generation)
			if gotLeg == nil || gotLeg.generation != wantLegGen || gotLeg.id != leg.Entry.ID || gotLeg.conclusion != leg.Entry.Conclusion {
				return fmt.Errorf("pull request %d legacy settlement=%+v, want gen %d id %d conclusion %q", p, gotLeg, wantLegGen, leg.Entry.ID, leg.Entry.Conclusion)
			}
		}
	}
	return nil
}

// concludedAgrees reports where got, the concluded run a pull request's primary check keeps in Go,
// is not the one the model's projection stores: none, or that run's id and conclusion with the
// link and completion time the rig gives the run.
func concludedAgrees(got cistore.ConcludedRun, want modelConcluded) error {
	if want.ID == 0 {
		if got != (cistore.ConcludedRun{}) {
			return fmt.Errorf("Go keeps the concluded run %+v, the model's projection stores none", got)
		}
		return nil
	}
	if int64(got.CheckRunID) != want.ID || got.Conclusion != want.Conclusion || got.URL != runURL(want.ID) ||
		got.ObservedAt != completedAt(want.ID).Format(time.RFC3339) {
		return fmt.Errorf("Go keeps the concluded run %+v, the model's projection stores %+v", got, want)
	}
	return nil
}

// checkNegativeControls mutates leaf tags and explicit arguments (including Read.boundary) in
// captured transitions across every writer family (GitHub source, observation/read commit, legacy
// projection, revision send and settlement traversal) and requires checkTransition to reject every
// inconsistent transition.
func checkNegativeControls(t *testing.T, traces []decodedTrace) {
	t.Helper()
	type stepPair struct{ pre, post modelState }
	find := func(pred func(pre, post modelState) bool) (stepPair, bool) {
		for _, d := range traces {
			for i := 1; i < len(d.states); i++ {
				if pred(d.states[i-1], d.states[i]) {
					return stepPair{d.states[i-1], d.states[i]}, true
				}
			}
		}
		return stepPair{}, false
	}
	mustReject := func(name string, pre, post modelState) {
		t.Helper()
		if err := checkTransition(pre, post); err == nil {
			t.Errorf("negative control %s: checkTransition accepted mutated step %+v", name, post.MBTStep)
		}
	}

	// 1. GitHub source family: wrong leaf and wrong id on advance.
	adv, ok := find(func(_, post modelState) bool { return post.MBTStep.Leaf == "advance" })
	if !ok {
		t.Fatal("negative controls: no captured advance step")
	}
	mut := adv.post
	mut.MBTStep.Leaf = "changeConclusion"
	mustReject("github/wrong-leaf", adv.pre, mut)
	mut = adv.post
	mut.MBTStep.ID = 3 - adv.post.MBTStep.ID
	mustReject("github/wrong-id", adv.pre, mut)

	// 2. Source/read family: wrong observation and wrong leaf on observe; wrong Read.boundary and
	// wrong leaf on answerRead.
	obs, ok := find(func(pre, post modelState) bool {
		return post.MBTStep.Leaf == "observe" && post.Seq == pre.Seq+1
	})
	if !ok {
		t.Fatal("negative controls: no captured committing observe step")
	}
	mut = obs.post
	mut.MBTStep.Observation = modelObservation{ID: 99, Status: statusCompleted, Conclusion: conclusionSuccess}
	mustReject("source/observe-wrong-observation", obs.pre, mut)
	mut = obs.post
	mut.MBTStep.Leaf = "recreate"
	mustReject("source/observe-wrong-leaf", obs.pre, mut)

	ans, ok := find(func(_, post modelState) bool {
		return post.MBTStep.Leaf == "answerRead" && post.Record.Complete
	})
	if !ok {
		t.Fatal("negative controls: no captured completing answerRead step")
	}
	mut = ans.post
	mut.MBTStep.Read.Boundary++
	mustReject("read/wrong-boundary", ans.pre, mut)
	mut = ans.post
	mut.MBTStep.Leaf = "answerUnreadable"
	mustReject("read/wrong-leaf", ans.pre, mut)

	// 3. Legacy projection family: wrong PR and wrong leaf on legacyWrite.
	lw, ok := find(func(_, post modelState) bool { return post.MBTStep.Leaf == "legacyWrite" })
	if !ok {
		t.Fatal("negative controls: no captured legacyWrite step")
	}
	mut = lw.post
	mut.MBTStep.P = 3 - lw.post.MBTStep.P
	mustReject("legacy/wrong-pr", lw.pre, mut)
	mut = lw.post
	mut.MBTStep = idleCall("legacyCarryMasked")
	mut.MBTStep.P = lw.post.MBTStep.P
	mustReject("legacy/wrong-leaf", lw.pre, mut)

	// Primary time conformance: reject a wrong derived class, an unconditional class-only
	// generation increment, and a same-id legacy write admitted by status alone.
	mut = obs.post
	mut.Projections = maps.Clone(obs.post.Projections)
	projectedPull := obs.pre.GitHub.PullRequests[0]
	wrongProjection := mut.Projections[projectedPull]
	wrongProjection.TimeClass = (wrongProjection.TimeClass + 1) % 3
	mut.Projections[projectedPull] = wrongProjection
	mustReject("time/wrong-derived-class", obs.pre, mut)

	// A named run that a webhook leaves unresolved projects no time, not the completion its status
	// alone would give.
	unresolved, ok := find(func(pre, post modelState) bool {
		return post.MBTStep.Leaf == "observe" && post.Seq == pre.Seq+1 && post.Record.Named > 0 &&
			post.Record.Runs[post.Record.Named].Unresolved && len(pre.GitHub.PullRequests) > 0
	})
	if !ok {
		t.Fatal("negative controls: no captured observation that leaves the named run unresolved")
	}
	mut = unresolved.post
	mut.Projections = maps.Clone(unresolved.post.Projections)
	unresolvedPull := unresolved.pre.GitHub.PullRequests[0]
	completedClass := mut.Projections[unresolvedPull]
	completedClass.TimeClass = timeCompleted
	mut.Projections[unresolvedPull] = completedClass
	mustReject("time/unresolved-named-run-keeps-its-completion", unresolved.pre, mut)

	// A queued source masked in progress has no time. Supplying its natural start is an
	// admitted class-only legacy write, but an unclaimed, unsettled record must keep C.
	classPre := lw.pre
	classPre.Projections = maps.Clone(lw.pre.Projections)
	classPre.Settlements = maps.Clone(lw.pre.Settlements)
	classPre.LegacySettlements = maps.Clone(lw.pre.LegacySettlements)
	classPre.GitHub.Inflight = append(slices.Clone(lw.pre.GitHub.Inflight),
		modelObservation{ID: 1, Status: statusInProgress})
	classPre.Projections[lw.post.MBTStep.P] = modelProjection{
		ID: 1, Status: statusInProgress, TimeClass: timeAbsent, Guarded: true, Other: noProjected,
	}
	classPre.Settlements[lw.post.MBTStep.P] = modelSettlement{Generation: 1, PassSafe: true}
	classPre.LegacySettlements[lw.post.MBTStep.P] = noPublished
	classPost := classPre
	classPost.MBTStep = idleCall("legacyWrite")
	classPost.MBTStep.P = lw.post.MBTStep.P
	classPost.MBTStep.Observation = modelObservation{ID: 1, Status: statusInProgress}
	classPost.SettlementEmissions = nil
	classPost.Projections = maps.Clone(classPre.Projections)
	classPost.Projections[classPost.MBTStep.P] = modelProjection{
		ID: 1, Status: statusInProgress, TimeClass: timeStarted, Legacy: true, Other: noProjected,
	}
	if err := checkTransition(classPre, classPost); err != nil {
		t.Fatalf("control time/class-only-write rejected valid transition: %v", err)
	}
	mut = classPost
	mut.Settlements = maps.Clone(classPost.Settlements)
	wrongClassSettlement := mut.Settlements[classPost.MBTStep.P]
	wrongClassSettlement.Generation++
	mut.Settlements[classPost.MBTStep.P] = wrongClassSettlement
	mustReject("time/unconditional-class-bump", classPre, mut)

	// A time-blind status-rank check admits this same class-only write. A stored completion
	// must instead refuse the same-id in-progress observation carrying its earlier start.
	blindPre := classPre
	blindPre.Projections = maps.Clone(classPre.Projections)
	timed := blindPre.Projections[classPost.MBTStep.P]
	timed.TimeClass = timeCompleted
	blindPre.Projections[classPost.MBTStep.P] = timed
	mustReject("time/time-blind-legacy-admission", blindPre, classPost)

	// A write of this build that moves only the stored concluded run re-arms its record once: the
	// same write with the generation left as it was is rejected.
	concludedOnly := func(pre, post modelState, p int64) bool {
		b, a := pre.Projections[p], post.Projections[p]
		return !a.Legacy && checkOf(b) == checkOf(a) && otherCheckOf(b) == otherCheckOf(a) && b.Concluded != a.Concluded
	}
	moved, ok := find(func(pre, post modelState) bool {
		return slices.ContainsFunc(modelPullRequests, func(p int64) bool { return concludedOnly(pre, post, p) })
	})
	if !ok {
		t.Fatal("negative controls: no captured write that moves only a stored concluded run")
	}
	mut = moved.post
	mut.Settlements = maps.Clone(moved.post.Settlements)
	for _, p := range modelPullRequests {
		if concludedOnly(moved.pre, moved.post, p) {
			unmoved := mut.Settlements[p]
			unmoved.Generation = moved.pre.Settlements[p].Generation
			mut.Settlements[p] = unmoved
		}
	}
	mustReject("concluded/no-rearm", moved.pre, mut)

	// 4. Revision send family: wrong leaf and stray argument on publishRevision.
	rev, ok := find(func(_, post modelState) bool { return post.MBTStep.Leaf == "publishRevision" })
	if !ok {
		t.Fatal("negative controls: no captured publishRevision step")
	}
	mut = rev.post
	mut.MBTStep.Leaf = "crashBeforeRevisionMark"
	mustReject("revision/wrong-leaf", rev.pre, mut)
	mut = rev.post
	mut.MBTStep.ID = 1
	mustReject("revision/stray-argument", rev.pre, mut)

	// 5. Settlement writer family: wrong leaf and stray argument on publishSettlements with emission.
	set, ok := find(func(_, post modelState) bool {
		return post.MBTStep.Leaf == "publishSettlements" && len(post.SettlementEmissions) > 0
	})
	if !ok {
		t.Fatal("negative controls: no captured emitting publishSettlements step")
	}
	mut = set.post
	mut.MBTStep.Leaf = "crashBeforeSettlementMark"
	mustReject("settlement/wrong-leaf", set.pre, mut)
	mut = set.post
	mut.MBTStep.P = 1
	mustReject("settlement/stray-argument", set.pre, mut)

	// Restoration-only pass records zero emissions, and a crash with unchanged raw protocol state
	// is rejected even when diagnostics (settlementEmissions / mbtStep) differ.
	restore, ok := find(func(pre, post modelState) bool {
		return post.MBTStep.Leaf == "publishSettlements" && len(post.SettlementEmissions) == 0 &&
			post.Settlements[1].Generation > pre.Settlements[1].Generation
	})
	if !ok {
		t.Fatal("negative controls: no captured restoration-only publishSettlements step")
	}
	mut = restore.post
	mut.SettlementEmissions = []modelEmission{{Pull: 1, Published: modelPublished{Generation: restore.post.Settlements[1].Generation, Entry: modelEntry{ID: 1, Conclusion: conclusionSuccess}}}}
	mustReject("settlement/restoration-spurious-emission", restore.pre, mut)

	// An unmarked resend emits identically even though persisted published fields do not change.
	resendPre := set.post
	resendPre.Settlements = maps.Clone(set.post.Settlements)
	e0 := set.post.SettlementEmissions[0]
	s0 := resendPre.Settlements[e0.Pull]
	s0.Claim = modelClaim{Present: true, Gen: s0.Generation}
	resendPre.Settlements[e0.Pull] = s0
	resendPost := set.post
	resendPost.MBTStep = idleCall("publishSettlements")
	resendPost.SettlementEmissions = []modelEmission{e0}
	if err := checkTransition(resendPre, resendPost); err != nil {
		t.Errorf("control settlement/identical-unmarked-resend rejected valid resend: %v", err)
	}

	// On that same unmarked state, crashBeforeSettlementMark with unchanged raw protocol fields
	// must be rejected even when settlementEmissions is nonempty and mbtStep differs.
	rawUnchanged := resendPre
	rawUnchanged.MBTStep = idleCall("crashBeforeSettlementMark")
	rawUnchanged.Events.Crashes = resendPre.Events.Crashes + 1
	rawUnchanged.SettlementEmissions = []modelEmission{e0}
	mustReject("settlement/crash-on-unchanged-raw-pass", resendPre, rawUnchanged)

	// Re-arms retain the old claim. Its next eligible native pass reclaims exactly once and
	// emits nothing; the same effect on a current-generation claim is an unexpected reclaim.
	reclaimPre := resendPre
	reclaimPre.Settlements = maps.Clone(resendPre.Settlements)
	stale := s0
	stale.Generation++
	reclaimPre.Settlements[e0.Pull] = stale
	reclaimPost := reclaimPre
	reclaimPost.MBTStep = idleCall("publishSettlements")
	reclaimPost.SettlementEmissions = nil
	reclaimPost.Settlements = maps.Clone(reclaimPre.Settlements)
	reclaimed := stale
	reclaimed.Generation++
	reclaimed.Claim = modelClaim{}
	reclaimPost.Settlements[e0.Pull] = reclaimed
	if err := checkTransition(reclaimPre, reclaimPost); err != nil {
		t.Errorf("control settlement/reclaim-only rejected valid reclaim: %v", err)
	}
	mustReject("settlement/unexpected-current-claim-reclaim", resendPre, reclaimPost)
	mut = reclaimPost
	mut.Settlements = maps.Clone(reclaimPost.Settlements)
	wrong := reclaimed
	wrong.Generation--
	mut.Settlements[e0.Pull] = wrong
	mustReject("settlement/reclaim-wrong-generation", reclaimPre, mut)
	wrong = reclaimed
	wrong.Claim = stale.Claim
	mut.Settlements[e0.Pull] = wrong
	mustReject("settlement/reclaim-retained-claim", reclaimPre, mut)
	mut = set.post
	mut.Settlements = maps.Clone(set.post.Settlements)
	wrong = mut.Settlements[e0.Pull]
	wrong.Claim = modelClaim{Present: true, Gen: wrong.Generation}
	mut.Settlements[e0.Pull] = wrong
	mustReject("settlement/marked-claim-present", set.pre, mut)

	// The frozen old loop also reclaims a claimed record without publishing to its channel.
	legacyPost := resendPre
	legacyPost.MBTStep = idleCall("legacyObserve")
	legacyPost.MBTStep.P = e0.Pull
	legacyPost.SettlementEmissions = nil
	legacyPost.Projections = maps.Clone(resendPre.Projections)
	legacyProjection := legacyPost.Projections[e0.Pull]
	legacyProjection.Guarded, legacyProjection.Legacy, legacyProjection.Other, legacyProjection.Concluded = false, true, noProjected, modelConcluded{}
	legacyPost.Projections[e0.Pull] = legacyProjection
	legacyPost.Settlements = maps.Clone(resendPre.Settlements)
	legacyReclaim := s0
	legacyReclaim.Generation++
	legacyReclaim.Claim = modelClaim{}
	legacyPost.Settlements[e0.Pull] = legacyReclaim
	if err := checkTransition(resendPre, legacyPost); err != nil {
		t.Errorf("control legacy/reclaim-only rejected valid reclaim: %v", err)
	}
	mut = legacyPost
	mut.LegacySettlements = maps.Clone(legacyPost.LegacySettlements)
	mut.LegacySettlements[e0.Pull] = e0.Published
	mustReject("legacy/reclaim-spurious-publication", resendPre, mut)

	// 6. Decoder negative controls: reject stray `action` field on MBTStep, unknown variable and a
	// second core instance.
	neutralRun := modelreplay.Record{"status": big.NewInt(statusAbsent), "conclusion": conclusionNone}
	goodCall := modelreplay.Record{
		"leaf":        "advance",
		"id":          big.NewInt(1),
		"p":           big.NewInt(0),
		"observation": modelreplay.Record{"id": big.NewInt(0), "status": big.NewInt(statusAbsent), "conclusion": conclusionNone},
		"read": modelreplay.Record{
			"time":     big.NewInt(0),
			"boundary": big.NewInt(0),
			"answer":   modelreplay.Map{{Key: big.NewInt(1), Value: neutralRun}, {Key: big.NewInt(2), Value: neutralRun}},
		},
	}
	var decoded modelCall
	if err := strictDecode(goodCall, &decoded); err != nil {
		t.Fatalf("decoder negative control baseline failed: %v", err)
	}
	goodClaim := modelreplay.Record{"present": true, "gen": big.NewInt(1)}
	var decodedClaim modelClaim
	if err := strictDecode(goodClaim, &decodedClaim); err != nil {
		t.Fatalf("claim decoder negative control baseline failed: %v", err)
	}
	badClaim := maps.Clone(goodClaim)
	badClaim["marked"] = true
	if err := strictDecode(badClaim, &decodedClaim); err == nil {
		t.Error("claim decoder negative control: strictDecode accepted the retired stored marked field")
	}
	goodProjection := modelreplay.Record{
		"id": big.NewInt(0), "status": big.NewInt(statusAbsent), "conclusion": conclusionNone,
		"timeClass": big.NewInt(timeAbsent), "guarded": false, "legacy": false,
		"other": modelreplay.Record{
			"id": big.NewInt(0), "status": big.NewInt(statusAbsent), "conclusion": conclusionNone, "guarded": false,
		},
		"concluded": modelreplay.Record{"id": big.NewInt(0), "conclusion": conclusionNone},
	}
	var decodedProjection modelProjection
	if err := strictDecode(goodProjection, &decodedProjection); err != nil {
		t.Fatalf("projection decoder negative control baseline failed: %v", err)
	}
	for _, mutation := range []string{"no timeClass", "no concluded", "stray time_class"} {
		badProjection := maps.Clone(goodProjection)
		switch mutation {
		case "no timeClass":
			delete(badProjection, "timeClass")
		case "no concluded":
			delete(badProjection, "concluded")
		default:
			badProjection["time_class"] = big.NewInt(timeAbsent)
		}
		if err := strictDecode(badProjection, &decodedProjection); err == nil {
			t.Errorf("projection decoder accepted a projection with %s: %+v", mutation, badProjection)
		}
	}
	for _, unknown := range []int64{timeAbsent - 1, timeCompleted + 1} {
		badDomain := lw.pre
		badDomain.Projections = maps.Clone(lw.pre.Projections)
		badProjection := badDomain.Projections[lw.post.MBTStep.P]
		badProjection.TimeClass = unknown
		badDomain.Projections[lw.post.MBTStep.P] = badProjection
		if err := checkDomains(badDomain); err == nil {
			t.Errorf("projection domain accepted unknown timeClass %d", unknown)
		}
	}
	// A primary that concludes keeps no concluded run, the build before's record keeps none, and a
	// concluded run is a lower run of the name that completed.
	masked := modelProjection{ID: 2, Status: statusInProgress, TimeClass: timeAbsent, Guarded: true, Other: noProjected,
		Concluded: modelConcluded{ID: 1, Conclusion: conclusionSuccess}}
	withProjection := func(o modelProjection) modelState {
		s := obs.post
		s.Projections = maps.Clone(obs.post.Projections)
		s.Projections[projectedPull] = o
		return s
	}
	if err := checkDomains(withProjection(masked)); err != nil {
		t.Fatalf("concluded domain control rejected a masked primary keeping a lower success: %v", err)
	}
	for _, mutation := range []string{"under a concluding primary", "in a legacy record", "not below the primary", "with no conclusion"} {
		bad := masked
		switch mutation {
		case "under a concluding primary":
			bad.Status, bad.Conclusion, bad.TimeClass, bad.Guarded = statusCompleted, conclusionSuccess, timeCompleted, false
		case "in a legacy record":
			bad.Guarded, bad.Legacy = false, true
		case "not below the primary":
			bad.Concluded.ID = 2
		default:
			bad.Concluded.Conclusion = conclusionNone
		}
		if err := checkDomains(withProjection(bad)); err == nil {
			t.Errorf("projection domain accepted a concluded run %s: %+v", mutation, bad)
		}
	}
	// S1, the bridged pull requests and the carried conflicts belong to a record, S1 is no later than
	// the head's sequence, and a read boundary stands beside a read.
	expired, ok := find(func(_, post modelState) bool { return !post.Record.Present && post.Seq > 0 })
	if !ok {
		t.Fatal("negative controls: no captured state with an expired record")
	}
	withRecord := func(s modelState, edit func(*modelRecord)) modelState {
		s.Record.Runs = maps.Clone(s.Record.Runs)
		s.Record.Bridged = slices.Clone(s.Record.Bridged)
		s.Record.CarriedConflicts = slices.Clone(s.Record.CarriedConflicts)
		edit(&s.Record)
		return s
	}
	for _, base := range []modelState{expired.post, obs.post} {
		if err := checkDomains(base); err != nil {
			t.Fatalf("record domain control rejected a captured state: %v", err)
		}
	}
	for name, bad := range map[string]modelState{
		"S1 without a record":            withRecord(expired.post, func(r *modelRecord) { r.First = 1 }),
		"S1 past the head's sequence":    withRecord(obs.post, func(r *modelRecord) { r.First = obs.post.Seq + 1 }),
		"bridged without a record":       withRecord(expired.post, func(r *modelRecord) { r.Bridged = []int64{1} }),
		"bridged outside PULL_REQUESTS":  withRecord(obs.post, func(r *modelRecord) { r.Bridged = append(r.Bridged, 3) }),
		"a carried conflict of no run":   withRecord(obs.post, func(r *modelRecord) { r.CarriedConflicts = []modelConcluded{{ID: 3, Conclusion: conclusionSuccess}} }),
		"a carried conflict unconcluded": withRecord(obs.post, func(r *modelRecord) { r.CarriedConflicts = []modelConcluded{{ID: 1}} }),
		"a boundary with no read": withRecord(obs.post, func(r *modelRecord) {
			run := r.Runs[1]
			run.Read, run.Boundary = 0, 1
			r.Runs[1] = run
		}),
	} {
		if err := checkDomains(bad); err == nil {
			t.Errorf("record domain accepted %s: %+v", name, bad.Record)
		}
	}
	badCall := maps.Clone(goodCall)
	badCall["action"] = "advance"
	if err := strictDecode(badCall, &decoded); err == nil {
		t.Error("decoder negative control: strictDecode accepted stray `action` key on mbtStep")
	}
	sampledVars := make([]string, 0, len(stateVariables))
	for _, name := range stateVariables {
		sampledVars = append(sampledVars, "ci_fold::core::"+name)
	}
	if _, err := corePrefix(append(slices.Clone(sampledVars), "ci_fold::core::extra"), "ci_fold", false); err == nil {
		t.Error("decoder negative control: corePrefix accepted unexpected extra variable")
	}
	if _, err := corePrefix(append(slices.Clone(sampledVars), "other::core::seq"), "ci_fold", false); err == nil {
		t.Error("decoder negative control: corePrefix accepted a second core instance")
	}
}
