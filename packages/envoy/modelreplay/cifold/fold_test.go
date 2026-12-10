// Package cifold replays the traces of the model ci-fold (tests/models/ci-fold/ci_fold.qnt)
// against Envoy's CI evidence fold (internal/cistore) on a NATS server: each action of a trace is
// the listener's or Dispatch's call it stands for (tests/models/ci-fold/README.md, "Actions"), and
// after each one Go's state is compared with the model's.
package cifold

import (
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"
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

// replayOptions are the run's seed and bounds. The formal-models job's ci depth runs this test
// twice, plainly and with the Go fault planted, beside TLC within its five minutes, so the traces
// are few; the seed is one whose traces take every action of covered and an observation of run 1
// after the record took run 2 completed (trace_3's state 19), which the Go fault
// go-lower-id-replaces-completed needs.
var replayOptions = modelreplay.RunOptions{
	Main: "tests/models/ci-fold/ci_fold.qnt", Seed: "0x51a7", Traces: 12, Samples: 200, Steps: 20,
}

// covered is each action the replayed traces must take at least once, so the replay compares every
// call of the fold the model maps.
var covered = []string{
	"recreate", "observe", "expire", "startRead", "answerRead", "rerun", "listOnSecondPullRequest",
	"publishRevision", "crashBeforeRevisionMark", "publishSettlements", "crashBeforeSettlementMark",
}

func TestTheFoldAgreesWithTheCIFoldModel(t *testing.T) {
	opts := replayOptions
	t.Logf("Quint replay seed=%s, traces=%d, samples=%d, steps=%d", opts.Seed, opts.Traces, opts.Samples, opts.Steps)
	traces := modelreplay.Quint(t).Run(t, opts)
	if len(traces) != opts.Traces {
		t.Fatalf("read %d traces, want %d", len(traces), opts.Traces)
	}
	taken := map[string]int{}
	for _, trace := range traces {
		for _, state := range trace.States {
			taken[state.Action]++
		}
		t.Run(trace.Name, func(t *testing.T) {
			r := &replay{rig: newRig(t), seqs: map[int64]uint64{0: 0}, series: map[int64]string{}, versions: map[uint64]version{},
				boundaries: map[int64]uint64{}, generations: map[int64]map[int64]uint64{}}
			modelreplay.Replay(t, trace, r.step)
		})
	}
	actions := slices.Sorted(maps.Keys(taken))
	counts := make([]string, 0, len(actions))
	for _, action := range actions {
		counts = append(counts, fmt.Sprintf("%s=%d", action, taken[action]))
	}
	t.Logf("actions replayed across %d traces: %s", len(traces), strings.Join(counts, " "))
	for _, action := range covered {
		if taken[action] == 0 {
			t.Errorf("no trace took %s; choose a seed whose traces take every action of covered", action)
		}
	}
}

// replay is one trace's replay: the Go side, the model's state before the step, and how the
// model's numbers map to Go's.
type replay struct {
	*rig
	prev modelState
	// seqs maps each head sequence of the model to the record sequence of the change Go committed
	// for it, and series each series of the model to Go's; Go's numbers rise as the model's do.
	seqs   map[int64]uint64
	series map[int64]string
	// versions is each committed version of the record as Go held it, by its sequence: which runs
	// it held only from a pull request's record, and the name's run.
	versions map[uint64]version
	// boundaries is the boundary Dispatch read for each read the model began, by its read time.
	boundaries map[int64]uint64
	// generations maps each pull request's settlement generations in the model to the generations
	// Go published them under.
	generations map[int64]map[int64]uint64
	// pending is the revision loop's send waiting in the gate, nil for none.
	pending *pendingSend
}

// version is what the replay keeps of one version of Go's record: the ids of its held runs, which
// no revision carries (cievidence.CheckRun.Held), and the name's run, the highest id it holds.
type version struct {
	held  map[int64]bool
	named int64
}

func (r *replay) step(state modelreplay.State) error {
	next, err := decodeState(state)
	if err != nil {
		return err
	}
	switch state.Action {
	case "init":
	case "advance", "changeConclusion", "rerun", "listOnSecondPullRequest":
		// GitHub's side alone: later observations and read answers carry it.
	case "recreate", "observe":
		var o modelObservation
		if err := pick(state, "o", &o); err != nil {
			return err
		}
		err = r.observe(o)
	case "expire":
		err = r.expire()
	case "startRead":
		err = r.startRead(next)
	case "answerRead":
		var rd modelRead
		if err := pick(state, "rd", &rd); err != nil {
			return err
		}
		err = r.answerRead(rd)
	case "publishRevision":
		err = r.publishRevision(false)
	case "crashBeforeRevisionMark":
		err = r.publishRevision(true)
	case "publishSettlements":
		err = r.publishSettlements(next, false)
	case "crashBeforeSettlementMark":
		err = r.publishSettlements(next, true)
	default:
		return fmt.Errorf("unrecognized ci-fold action %q", state.Action)
	}
	if err != nil {
		return err
	}
	if err := r.awaitSend(next); err != nil {
		return err
	}
	if err := r.compare(next); err != nil {
		return err
	}
	r.prev = next
	return nil
}

// observe is the webhook path's fold of check run o (Store.Record), the bridge included where the
// store holds no record of the head. As the webhook maps a check run (contracts.GithubCIObservations),
// it is one observation for each pull request GitHub lists the head on, in pull request order, and
// each writes that pull request's record from the evidence record (writeHead).
//
// The model's settlement record changes only where a settlement is published, and its bridge seeds a
// new series with each pull request's settled entry (README, "What it covers"); Go's record of a pull
// request is written at every observation that names it, and its bridge seeds the newest entry that
// record holds, in whatever state. Where the two differ after an expiry the replay fails: that
// disagreement is the architect's to decide, and the replay does not drive around it.
func (r *replay) observe(o modelObservation) error {
	ctx, cancel := call()
	defer cancel()
	for _, p := range r.prev.GitHub.listed() {
		err := r.store.Record(ctx, observation(o.ID, o.Status, o.Conclusion, fmt.Sprint(p)))
		if errors.Is(err, cistore.ErrRevisionSlotsFull) {
			// The model commits no change while it owes two revisions, and Go owes what it owes.
			return fmt.Errorf("Go's fold makes a change of the observation %+v of pull request %d, which the model does not make: %w", o, p, err)
		}
		if err != nil {
			return fmt.Errorf("record the observation %+v of pull request %d: %w", o, p, err)
		}
	}
	return nil
}

// expire brings the record's seven-day expiry: the listener's clock moves past the series'
// deadline and the receipt is written by the first of the head's writers to see it. A send in
// flight is the loop's: the loop stops with it unpublished and starts again, and its send, which
// checks the deadline first, writes the receipt and finds nothing to send. With none in flight, the
// loop's expiry sweep, on the loop's clock moved past the deadline, writes it. The clocks move back
// once the receipt is written: the model expires a head once.
func (r *replay) expire() error {
	r.offset.Store(int64(expiryStep))
	defer r.offset.Store(0)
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

// startRead is Dispatch's read of the head before it reads GitHub: the record's sequence, the
// boundary of the read (Writer.EvidenceSeq, cireconcile's answerAsk). GitHub's state of each run
// then is the model's answer, which the read's answer carries.
func (r *replay) startRead(next modelState) error {
	ctx, cancel := call()
	defer cancel()
	boundary, err := r.writer.EvidenceSeq(ctx, replayHead)
	if err != nil {
		return fmt.Errorf("read the record's sequence: %w", err)
	}
	read := next.Reads.Pending[slices.IndexFunc(next.Reads.Pending, func(rd modelRead) bool { return rd.Time == next.Reads.Started })]
	want := uint64(0)
	if next.Record.Present {
		want = r.seqs[read.Boundary]
	}
	if boundary != want {
		return fmt.Errorf("Dispatch read the boundary %d, want %d (the model's %d, record present %t)", boundary, want, read.Boundary, next.Record.Present)
	}
	r.boundaries[read.Time] = boundary
	return nil
}

// answerRead is Dispatch's writer recording the answer of read rd (Writer.RecordAnswer), with its
// boundary and a read time ordered by rd.time, the bridge included where the store holds no record.
func (r *replay) answerRead(rd modelRead) error {
	boundary, ok := r.boundaries[rd.Time]
	if !ok {
		return fmt.Errorf("the model answered the read of time %d, which it never began", rd.Time)
	}
	var runs []contracts.CIObservation
	for _, id := range modelIDs {
		if s := rd.Answer[id]; s.Status != statusAbsent {
			runs = append(runs, observation(id, s.Status, s.Conclusion, ""))
		}
	}
	ctx, cancel := call()
	defer cancel()
	seq, complete, err := r.writer.RecordAnswer(ctx, cistore.ReadAnswerOf(replayHead, cievidence.ReadPoint{Boundary: boundary, ReadAt: readAt(rd.Time)}, runs, nil))
	if err != nil {
		return fmt.Errorf("record the answer of the read of time %d: %w", rd.Time, err)
	}
	h, err := r.head()
	if err != nil {
		return err
	}
	if seq != h.seq() || complete != h.source.Complete {
		return fmt.Errorf("RecordAnswer answered sequence %d, complete %t; the record holds %d, complete %t", seq, complete, h.seq(), h.source.Complete)
	}
	return nil
}

// publishRevision opens the gate for the send waiting in it, the first revision the model owes:
// the loop publishes it and marks the stream's acknowledgement, or, where crash is set, publishes
// it and stops before its mark, and starts again.
func (r *replay) publishRevision(crash bool) error {
	p := r.pending
	if p == nil {
		return fmt.Errorf("the model publishes a revision, but no send of Go's waits")
	}
	if want := r.prev.Sender.Owed[0]; p.revision.Seq != r.seqs[want.Seq] {
		return fmt.Errorf("Go sends the revision %d, the model publishes its revision %d (Go's %d)", p.revision.Seq, want.Seq, r.seqs[want.Seq])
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

// publishSettlements is one pass of the summary loop (publishSettlements), or one that crashes
// before its marks (crashBeforeSettlementMark). Before the pass, each pull request GitHub lists is
// named by the webhook path through an observation of the name's run that the record holds as it
// is, which changes nothing of the record and writes the pull request's record from it, where the
// record is ready to settle and no claim of the pull request stands: the summary loop settles each
// pull request from its record, which a write naming it derives from the evidence record
// (writeHead), and a read answer names none (Writer.RecordAnswer), so after one the record is
// derived again before the pass, as the model's pass settles each from the one record. A claim a
// crash left is published again as it stands. The pass runs until each pull request the model
// publishes is published and marked.
//
// The crash is how the model's action runs in Go, not a weaker check: the model's crashing pass
// leaves every settlement it published unmarked, but one Go summary loop publishes and marks one
// record at a time, so one process's crash leaves only the last it published unmarked. So each
// settlement the model's crashing pass publishes is published by a process of its own, a replica
// of the listener whose crash, after its one publish, closes its connection before the mark; each
// next process starts while the claim the one before it left is fresh (claimFresh, twice
// settleDebounce) and passes it over.
func (r *replay) publishSettlements(next modelState, crash bool) error {
	type expected struct {
		generation int64
		entry      modelEntry
	}
	expect := map[string]expected{}
	for _, p := range r.prev.GitHub.listed() {
		before, after := r.prev.Settlements[p], next.Settlements[p]
		switch {
		case !before.Marked:
			expect[fmt.Sprint(p)] = expected{before.Generation, before.Entry}
		case after.Generation > before.Generation:
			expect[fmt.Sprint(p)] = expected{after.Generation, after.Entry}
		}
	}
	before, err := r.head()
	if err != nil {
		return err
	}
	if rec := r.prev.Record; rec.Present && rec.Named != 0 && rec.Runs[rec.Named].Status == statusCompleted && !rec.Runs[rec.Named].Unresolved {
		named := rec.Runs[rec.Named]
		o := modelObservation{ID: rec.Named, Status: named.Status, Conclusion: named.Conclusion}
		if !r.prev.GitHub.sent(o) {
			return fmt.Errorf("the name's run %+v is no observation GitHub sent", o)
		}
		for _, p := range r.prev.GitHub.listed() {
			st, ok, err := r.pullRecord(p)
			if err != nil {
				return err
			}
			if ok && st.Claim != nil {
				continue
			}
			ctx, cancel := call()
			err = r.store.Record(ctx, observation(o.ID, o.Status, o.Conclusion, fmt.Sprint(p)))
			cancel()
			if err != nil {
				return fmt.Errorf("name pull request %d: %w", p, err)
			}
		}
		after, err := r.head()
		if err != nil {
			return err
		}
		if after.seq() != before.seq() {
			return fmt.Errorf("naming the pull requests by the record's own observation changed the record: sequence %d, then %d", before.seq(), after.seq())
		}
	}
	start := r.settlements.count()
	settled := func(number string) (bool, error) {
		var p int64
		fmt.Sscan(number, &p)
		st, ok, err := r.pullRecord(p)
		return ok && (st.Claim == nil) != crash, err
	}
	if !crash {
		if r.summary == nil {
			if r.summary, err = r.openSummary(); err != nil {
				return err
			}
		}
		err = r.runSummaryPass(r.summary, false, func() (bool, error) {
			published := map[string]bool{}
			for _, s := range r.settlements.since(start) {
				published[s.number] = true
			}
			for number := range expect {
				if ok, err := settled(number); !published[number] || !ok || err != nil {
					return false, err
				}
			}
			return true, nil
		})
	} else {
		// One process for each settlement the crashing pass publishes (the doc comment says why).
		if r.summary != nil {
			r.summary.end()
			r.summary = nil
		}
		for range expect {
			process, err := r.openSummary()
			if err != nil {
				return err
			}
			before := r.settlements.count()
			err = r.runSummaryPass(process, true, func() (bool, error) {
				published := r.settlements.since(before)
				if len(published) == 0 {
					return false, nil
				}
				return settled(published[0].number)
			})
			process.end()
			if err != nil {
				return err
			}
		}
	}
	if err != nil {
		return err
	}
	published := r.settlements.since(start)
	if len(published) != len(expect) {
		return fmt.Errorf("the summary loop published %v, the model %d settlements", published, len(expect))
	}
	for _, s := range published {
		want, ok := expect[s.number]
		if !ok {
			return fmt.Errorf("the summary loop published pull request %s's settlement, which the model does not", s.number)
		}
		var p int64
		fmt.Sscan(s.number, &p)
		mapped := r.generations[p]
		if mapped == nil {
			mapped = map[int64]uint64{}
			r.generations[p] = mapped
		}
		goGeneration, known := mapped[want.generation]
		switch {
		case !known:
			for model, published := range mapped {
				if model < want.generation && published >= s.generation {
					return fmt.Errorf("pull request %d's generation %d is published at %d, not above its generation %d's %d", p, want.generation, s.generation, model, published)
				}
			}
			mapped[want.generation] = s.generation
		case goGeneration != s.generation:
			return fmt.Errorf("pull request %d's generation %d, published again, is published at %d, first at %d", p, want.generation, s.generation, goGeneration)
		}
		if err := entryAgrees(s, want.entry); err != nil {
			return fmt.Errorf("pull request %d's settlement: %w", p, err)
		}
	}
	return nil
}

// entryAgrees reports where s, a settlement published, does not carry the name's entry the model
// published.
func entryAgrees(s publishedSettlement, want modelEntry) error {
	if len(s.checkRuns) != 1 || s.checkRuns[0].Name != checkName || int64(s.checkRuns[0].ID) != want.ID || s.checkRuns[0].Conclusion != want.Conclusion {
		return fmt.Errorf("Go published %+v, the model the entry %+v", s.checkRuns, want)
	}
	return nil
}

// awaitSend waits until the revision loop's send of the first revision the model owes waits in the
// gate, the send the loop begins once the version commits: the head's activation and the first send
// that freezes the revision's text come before the model's next action, so each change the model
// commits is a revision of its own (README, "What it leaves out": joining). Where the model owes
// none, no send may wait.
func (r *replay) awaitSend(next modelState) error {
	if r.pending == nil {
		select {
		case r.pending = <-r.gate.calls:
		default:
		}
	}
	if len(next.Sender.Owed) == 0 {
		if r.pending != nil {
			return fmt.Errorf("Go sends the revision %d, the model owes none", r.pending.revision.Seq)
		}
		return nil
	}
	if r.pending == nil {
		select {
		case r.pending = <-r.gate.calls:
		case <-time.After(stepWait):
			return fmt.Errorf("Go began no send of the revision the model owes first, %d", next.Sender.Owed[0].Seq)
		}
	}
	return nil
}

// compare reports the first difference between Go's state and next, the model's.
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
	return r.compareSettlements(next)
}

// compareSeq maps the model's head sequence to Go's: a change the model commits is one Go commits,
// at a higher sequence, and one it does not commit Go does not either.
func (r *replay) compareSeq(next modelState, h storedHead) error {
	last := r.seqs[r.prev.Seq]
	switch {
	case next.Seq == r.prev.Seq && h.seq() != last:
		return fmt.Errorf("Go committed the change %d, the model none (its sequence stays %d)", h.seq(), next.Seq)
	case next.Seq > r.prev.Seq && h.seq() <= last:
		return fmt.Errorf("the model committed its version %d, Go none (its sequence stays %d)", next.Seq, h.seq())
	case next.Seq > r.prev.Seq:
		r.seqs[next.Seq] = h.seq()
		v := version{held: map[int64]bool{}}
		for _, run := range h.source.Record.CheckRuns {
			if run.Held {
				v.held[run.ID] = true
			}
		}
		if newest, ok := cievidence.NewestRunOfName(h.source.Record.CheckRuns, checkName); ok {
			v.named = newest.ID
		}
		r.versions[h.seq()] = v
	}
	return nil
}

// compareRecord compares Go's record with the model's: its presence and series, each run's status,
// conclusion, unresolved mark, read and sequence, the name's run, whether it is complete and whether
// it asks a read. Held runs are the bridge's missing-field metadata the model leaves out (README,
// "What it leaves out"): Go's record is complete where the model's is and it holds none, and it may
// ask a read for one, or for a series it makes again after the expiry.
func (r *replay) compareRecord(want modelRecord, h storedHead) error {
	if want.Present != h.present() {
		return fmt.Errorf("the model's record is present=%t, Go's present=%t (found %t, kind %q)", want.Present, h.present(), h.found, h.source.Kind)
	}
	if !want.Present {
		return nil
	}
	series, known := r.series[want.Series]
	switch {
	case !known:
		for model, goSeries := range r.series {
			if goSeries == h.source.Series {
				return fmt.Errorf("the model's series %d is Go's series %s, which was the model's series %d", want.Series, goSeries, model)
			}
		}
		r.series[want.Series] = h.source.Series
	case series != h.source.Series:
		return fmt.Errorf("the model's series %d is Go's %s, now %s", want.Series, series, h.source.Series)
	}
	runs := map[int64]cievidence.CheckRun{}
	for _, run := range h.source.Record.CheckRuns {
		if !slices.Contains(modelIDs, run.ID) || run.Name != checkName {
			return fmt.Errorf("Go's record holds the run %d of %q, which the model has not", run.ID, run.Name)
		}
		runs[run.ID] = run
	}
	for _, id := range modelIDs {
		if err := r.runAgrees(want.Runs[id], runs[id]); err != nil {
			return fmt.Errorf("run %d: %w", id, err)
		}
	}
	named := int64(0)
	if newest, ok := cievidence.NewestRunOfName(h.source.Record.CheckRuns, checkName); ok {
		named = newest.ID
	}
	if named != want.Named {
		return fmt.Errorf("the name's run is %d in the model, %d in Go", want.Named, named)
	}
	answered := h.source.Read != nil && h.source.Unreadable == ""
	if answered != want.Complete || h.source.Complete != (want.Complete && !h.held()) {
		return fmt.Errorf("the model's record is complete=%t, Go's complete=%t (answered %t, holding a run %t)", want.Complete, h.source.Complete, answered, h.held())
	}
	asks := h.source.AskReason != ""
	switch {
	case want.ReadAsked && !asks:
		return fmt.Errorf("the model's record asks a read, Go's asks none")
	case !want.ReadAsked && asks && h.source.AskReason != askAfterExpiry && !h.held():
		return fmt.Errorf("Go's record asks a read (%q), the model's asks none", h.source.AskReason)
	}
	return nil
}

// askAfterExpiry is the read a series Go makes again after its head's expiry asks
// (internal/cistore/evidence_expiry.go, askAfterExpiry), whatever its first change.
//
// The replay allows this one reason where the model asks no read, as an interim, and it is reported
// as a disagreement for the architect to decide. The plan says both: D3 has the late input start "a
// new series: an observation as an incomplete series that asks for a whole read", and D5 says "the
// fold asks in two cases only: an evidence record made from an observation that is not a run's first
// (a late observation of an unknown head), and a run the bridge holds (D1)", which the model's
// recreate follows: a series made again from a run's first state with no settlement to bridge asks
// none. Go asks for every series it makes again after an expiry.
const askAfterExpiry = "a record made again after expiry"

// runAgrees compares one run of Go's record with the model's.
func (r *replay) runAgrees(want modelRun, got cievidence.CheckRun) error {
	if want.Status == statusAbsent || got.ID == 0 {
		if want.Status != statusAbsent || got.ID != 0 {
			return fmt.Errorf("the model holds %+v, Go %+v", want, got)
		}
		return nil
	}
	read := int64(0)
	if got.Read != nil {
		read = -1
		for _, t := range []int64{1, 2} {
			if got.Read.ReadAt.Equal(readAt(t)) {
				read = t
			}
		}
	}
	seq := uint64(0)
	if want.Seq != 0 {
		seq = r.seqs[want.Seq]
	}
	if string(got.Status) != statusWords[want.Status] || string(got.Conclusion) != want.Conclusion || got.Unresolved != want.Unresolved ||
		read != want.Read || got.Seq != seq {
		return fmt.Errorf("the model holds %+v (Go's sequence %d), Go holds status %s, conclusion %q, unresolved %t, read %d, sequence %d",
			want, seq, got.Status, got.Conclusion, got.Unresolved, read, got.Seq)
	}
	return nil
}

// compareRevisions compares the revisions Go owes with the model's, in the order the loop sends
// them: the same versions, each a revision of its own, of the same series, with the text the model
// froze, less the runs Go held at that version; and a revision the model published before a crash
// is the first one owed, published and not acknowledged.
func (r *replay) compareRevisions(next modelState, h storedHead) error {
	owed := h.owed()
	if len(owed) != len(next.Sender.Owed) {
		return fmt.Errorf("the model owes %d revisions, Go %d (%+v)", len(next.Sender.Owed), len(owed), owed)
	}
	for i, want := range next.Sender.Owed {
		got := owed[i]
		if got.Seq != r.seqs[want.Seq] || got.LowestSeq != got.Seq {
			return fmt.Errorf("the model owes its revision %d (Go's %d), Go the range %+v", want.Seq, r.seqs[want.Seq], got)
		}
		if r.series[want.Series] != h.source.Series {
			return fmt.Errorf("the model owes a revision of its series %d (Go's %s), Go of %s", want.Series, r.series[want.Series], h.source.Series)
		}
		runs, seq, err := h.revisionText(got)
		if err != nil {
			return err
		}
		if seq != got.Seq {
			return fmt.Errorf("Go's text of the revision %d is of the revision %d", got.Seq, seq)
		}
		if err := r.textAgrees(want.Text, runs, r.versions[got.Seq]); err != nil {
			return fmt.Errorf("the revision %d: %w", want.Seq, err)
		}
	}
	if unmarked := next.Sender.Unmarked; unmarked.Seq > 0 {
		seq := r.seqs[unmarked.Seq]
		published := slices.ContainsFunc(r.gate.publishedLog(), func(p publishedRevision) bool { return p.revision.Seq == seq })
		if !published || h.acked() >= seq {
			return fmt.Errorf("the model published its revision %d (Go's %d) before a crash; Go published it %t, acknowledged up to %d", unmarked.Seq, seq, published, h.acked())
		}
	}
	return nil
}

// textAgrees compares a revision's runs as Go stores its text with the text the model froze: each
// run the model's text holds is Go's, at its status, conclusion and unresolved mark, or one Go held
// at that version, which no revision carries; and the name's run of that version is the model's.
func (r *replay) textAgrees(want modelText, runs []cievidence.CheckRun, v version) error {
	got := map[int64]cievidence.CheckRun{}
	for _, run := range runs {
		got[run.ID] = run
	}
	for _, id := range modelIDs {
		m, run := want.Runs[id], got[id]
		switch {
		case m.Status == statusAbsent && run.ID == 0:
		case run.ID == 0 && v.held[id]:
		case m.Status == statusAbsent || run.ID == 0 || string(run.Status) != statusWords[m.Status] || string(run.Conclusion) != m.Conclusion || run.Unresolved != m.Unresolved:
			return fmt.Errorf("the model's text holds run %d as %+v, Go's %+v", id, m, run)
		}
	}
	if len(got) > len(modelIDs) {
		return fmt.Errorf("Go's text holds runs the model's has not: %+v", runs)
	}
	if v.named != want.Named {
		return fmt.Errorf("the model's text names run %d, Go's version run %d", want.Named, v.named)
	}
	return nil
}

// compareSettlements compares each pull request's settlement: the last one published on its topic,
// by its generation and the name's entry, and whether its publish is marked, which Go's record of the
// pull request says by the claim it still holds.
func (r *replay) compareSettlements(next modelState) error {
	for _, p := range modelPullRequests {
		want := next.Settlements[p]
		last, published := r.settlements.last(fmt.Sprint(p))
		if published != (want.Published.Generation > 0) {
			return fmt.Errorf("pull request %d: the model's last settlement is %+v, Go published one %t", p, want.Published, published)
		}
		if published {
			if gen := r.generations[p][want.Published.Generation]; gen != last.generation {
				return fmt.Errorf("pull request %d: the model's last settlement is its generation %d (Go's %d), Go's of generation %d", p, want.Published.Generation, gen, last.generation)
			}
			if err := entryAgrees(last, want.Published.Entry); err != nil {
				return fmt.Errorf("pull request %d: %w", p, err)
			}
		}
		st, ok, err := r.pullRecord(p)
		if err != nil {
			return err
		}
		if marked := !ok || st.Claim == nil; marked != want.Marked {
			return fmt.Errorf("pull request %d: the model's settlement is marked=%t, Go's record holds the claim %+v", p, want.Marked, st.Claim)
		}
	}
	return nil
}
