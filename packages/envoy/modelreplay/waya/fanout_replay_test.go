//go:build natslive

package waya

//ci:reads tests/models/way-a/way_a.qnt the traces of testdata/fanout_replay.qnt import it
//ci:reads tests/models/way-a/way_a_fault.qnt the traces of testdata/fanout_replay.qnt import it

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/fanout/slice"
	"github.com/sjawhar/envoy/internal/fanout/state"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/modelreplay"
)

// tracesOf draws histories of a module of a file in testdata. `turn`, by which a fixed history counts its steps, is no
// variable of the model.
func tracesOf[S any](t *testing.T, file, module string, traces, steps int) []TraceOf[S] {
	t.Helper()
	raw := modelreplay.Quint(t).Run(t, modelreplay.RunOptions{
		Main:   "packages/envoy/modelreplay/waya/testdata/" + file,
		Module: module, Seed: "0x6c15", Traces: traces, Samples: traces, Steps: steps,
	})
	require.Len(t, raw, traces)
	read := make([]TraceOf[S], traces)
	for i := range raw {
		for _, state := range raw[i].States {
			delete(state.Vars, "turn")
		}
		var err error
		read[i], err = DecodeAs[S](raw[i])
		require.NoError(t, err, raw[i].Name)
	}
	if traces == 1 {
		require.Len(t, read[0].Steps, steps, "a fixed history stops before its last step")
	}
	return read
}

// fanoutWorld is the stores, and each process that runs the slice by the name that the model gives it.
type fanoutWorld struct {
	*fanoutRig
	replicas map[string]*replica
	turned   map[string]turnedGaps
	// unheard ends, by session, the request of a copy whose answer is lost. The request goes on until the model looks for
	// the copy: once it ends, the slice finds the copy by itself, and each later row names it.
	unheard map[string]chan struct{}
}

// turnedGaps are the two gaps that one takeover owes a session, for a row that grew too old and for mail that ended,
// where the slice writes the second one first. The package comment says why both orders are right. first is the number
// of the earlier of the two in the mailboxes.
type turnedGaps struct {
	replica string
	first   int
}

func fanoutWorldAt(t *testing.T, start State, follow func(*fanoutRig, slice.State) slice.State) *fanoutWorld {
	t.Helper()
	w := &fanoutWorld{fanoutRig: newFanoutRig(t), replicas: map[string]*replica{}, turned: map[string]turnedGaps{}, unheard: map[string]chan struct{}{}}
	w.follow = follow
	for seq := start.Log.First; seq <= start.Log.Last; seq++ {
		require.NoError(t, w.publish(seq, start.Log.Entries[seq]))
	}
	log := w.stores.Log.ID()
	require.NoError(t, w.storePlace(native.FanoutPlace{
		LogID: log, LogSeq: uint64(start.Bucket.PlaceSeq), MailboxID: w.stores.Mailboxes.ID(), EmptyAt: time.Now().UnixNano(),
		Began: &native.FanoutBegan{LogID: log, LogSeq: uint64(start.Bucket.Began.Seq)},
	}))
	owner, err := w.takes(start.Bucket.Owner)
	require.NoError(t, err)
	w.replicas[start.Bucket.Owner] = owner
	return w
}

// rigArm writes what other programs write into the stores of fan-out, and takes from them what age or a loss takes. The
// step `allow` of a trace module gives the model its counts and changes no store.
type rigArm struct{ *fanoutWorld }

func (rigArm) Name() string { return "the rig" }

func (rigArm) Actions() []string {
	return []string{"allow", "publish", "follow", "rewrite", "tick", "ageLog", "rowBack"}
}

func (a rigArm) Carry(_ context.Context, step Step) error {
	log := step.After.Log
	switch step.Action {
	case "allow":
		return nil
	case "tick":
		if by := time.Duration(step.After.Env.Now-step.Before.Env.Now) * 5 * time.Second; by != 72*time.Hour {
			return fmt.Errorf("the rig lets 72 hours pass, and the model %s", by)
		}
		for name, running := range a.replicas {
			running.stop()
			delete(a.replicas, name)
		}
		return a.grows(73 * time.Hour)
	case "ageLog":
		return a.endBelow(log.First)
	case "rowBack":
		for session, row := range step.After.Bucket.Rows {
			if row != step.Before.Bucket.Rows[session] {
				if row != (Row{}) {
					return fmt.Errorf("the rig takes a row away, and the model sets that of %s back to %+v", session, row)
				}
				return a.loseRow(a.session(session))
			}
		}
		return errors.New("the model takes away no row")
	default:
		return a.publish(log.Last, log.Entries[log.Last])
	}
}

// loopArm lets the slice's writes land in the model's order and compares each with the model. A paused replica needs
// nothing more than that, since its gate keeps each of its writes until the model lets it go on. What followTail reads of
// the mailboxes shows in the place that comes after it. A replica that takes the slice connects and reads the stores'
// identities within slice.Take, so these two steps are done there, and no running replica takes them.
type loopArm struct{ *fanoutWorld }

func (loopArm) Name() string { return "the slice's loop" }

func (loopArm) Actions() []string {
	return []string{
		"reconnectAt", "readIds", "takeover", "pause", "resume", "followTail", "handle", "push", "storeApply", "resolve",
		"check", "missingRowGap", "writeRow", "writeM", "writePlace",
	}
}

func (a loopArm) Carry(ctx context.Context, step Step) error {
	switch step.Action {
	case "pause", "resume", "followTail":
		return nil
	case "push":
		w, sends := newIn(step.After.InFlight, step.Before.InFlight)
		if !sends {
			return errNoWrite
		}
		_, err := a.sent(ctx, w)
		return err
	case "storeApply":
		return a.stores(ctx, step)
	}
	name, err := Pick[string](step, "r")
	if err != nil {
		return err
	}
	starts := slices.Contains([]string{"reconnectAt", "readIds", "takeover"}, step.Action)
	if runs := a.replicas[name] != nil; runs == starts {
		return fmt.Errorf("the arm cannot carry this step out for %s, whose slice runs: %t", name, runs)
	}
	switch step.Action {
	case "reconnectAt", "readIds":
		return nil
	case "takeover":
		return a.takeover(name, step.After)
	case "writeM":
		_, err := a.place(ctx, name, 0, step)
		return err
	case "writePlace":
		return a.writePlace(ctx, name, step)
	}
	session, err := Pick[string](step, "s")
	if err != nil {
		return err
	}
	switch step.Action {
	case "writeRow":
		return a.writeRow(ctx, name, session, step)
	case "missingRowGap":
		return a.missingRowGap(ctx, name, session, step)
	case "resolve", "check":
		if unheard := a.unheard[session]; unheard != nil {
			close(unheard)
			delete(a.unheard, session)
		}
		if step.After.Replicas[name].Pending[session].State == "idle" {
			return a.found(ctx, name, session, step.After.Replicas[name].Rows[session])
		}
		return nil
	default:
		return a.handle(ctx, name, session, step)
	}
}

func (a loopArm) takeover(name string, after State) error {
	taken, err := a.takes(name)
	if err != nil {
		return err
	}
	a.replicas[name] = taken
	if got, want := taken.from.Place, after.Bucket; got.LogSeq != uint64(want.PlaceSeq) || got.MailboxSeq != uint64(want.MailboxPlace) {
		return fmt.Errorf("%s begins at log number %d and mailbox number %d, and in the model at %d and %d", name, got.LogSeq, got.MailboxSeq, want.PlaceSeq, want.MailboxPlace)
	}
	return nil
}

var errNoWrite = errors.New("the model has no write in this step")

// newIn gives the first write of a that b lacks.
func newIn(a, b Set[Write]) (Write, bool) {
	at := slices.IndexFunc(a, func(w Write) bool {
		return !slices.ContainsFunc(b, func(other Write) bool { return other.ID == w.ID && other.Stage == w.Stage })
	})
	if at < 0 {
		return Write{}, false
	}
	return a[at], true
}

// handle compares the write of a session's next log number with the model's. Where the model only passes the number, no
// copy of it may wait.
func (a loopArm) handle(ctx context.Context, name, session string, step Step) error {
	if w, sends := newIn(step.After.InFlight, step.Before.InFlight); sends {
		_, err := a.sent(ctx, w)
		return err
	}
	passed := uint64(step.Before.Replicas[name].Next[session])
	if held, _ := a.replicas[name].gate.find(func(w *heldWrite) bool {
		return w.kind == copyWrite && w.session == a.session(session) && w.copy.LogSeq == passed
	}); held != nil {
		return fmt.Errorf("the slice sends %s for %s, and the model passes that number", held, session)
	}
	return nil
}

// found waits for the row by which the slice shows that it has found a copy whose answer it did not get, or which
// another replica stored. Where an earlier row of the session still waits, that one comes first, and writeRow compares
// the later one.
func (a loopArm) found(ctx context.Context, name, session string, row Row) error {
	held, err := a.replicas[name].gate.next(ctx, rowWrite, a.session(session))
	if err == nil && held.row.Copy >= uint64(row.Number) && (held.row.Copy != uint64(row.Number) || held.row.LogSeq != uint64(row.LogSeq)) {
		err = fmt.Errorf("the slice finds copy %d of log number %d, and the model copy %d of %d", held.row.Copy, held.row.LogSeq, row.Number, row.LogSeq)
	}
	return err
}

// sent waits for the slice's own write where the model has w under way, and compares the two.
func (a loopArm) sent(ctx context.Context, w Write) (*heldWrite, error) {
	sender := a.replicas[w.Replica]
	if sender == nil {
		return nil, fmt.Errorf("the slice of %s does not run, and the model has its write %+v under way", w.Replica, w)
	}
	held, err := sender.gate.next(ctx, copyWrite, a.session(w.Session))
	if err != nil {
		return nil, err
	}
	item := w.Items[0]
	if item.GapLog != 0 && a.turned[w.Session] == (turnedGaps{w.Replica, w.Previous}) {
		item.GapLog, item.GapTo = 0, 1
	}
	if !sameEntry(held.copy, held.gap, item.LogSeq, item.GapLog, item.GapTo) || held.copy.MailboxBefore != uint64(w.Previous) || held.condition != uint64(w.Condition) {
		return nil, fmt.Errorf("the slice sends %s, and the model sends %+v", held, w)
	}
	return held, nil
}

// sameEntry compares a mailbox entry with the model's: a gap with a log number tells of mail that ended, one without of
// a lost row, and any other entry is the copy of a message.
func sameEntry(header native.CopyHeader, gap native.FanoutGap, log, gapLog, gapTo int) bool {
	switch {
	case gapTo == 0:
		return header.Kind == native.SessionMailCopyKindMessage && header.LogSeq == uint64(log)
	case gapLog == 0:
		return header.Kind == native.SessionLiveGap && gap.Reason == native.FanoutGapRowLost && gap.LastLostLogSeq == 0
	default:
		return header.Kind == native.SessionLiveGap && gap.Reason == native.FanoutGapStoodStill && gap.LastLostLogSeq == uint64(gapTo)
	}
}

func (a loopArm) stores(ctx context.Context, step Step) error {
	w, lands := newIn(step.Before.InFlight, step.After.InFlight)
	if !lands {
		return errNoWrite
	}
	held, err := a.sent(ctx, w)
	if err != nil {
		return err
	}
	if step.After.Env.Budget["lost"] < step.Before.Env.Budget["lost"] {
		held.unheard = make(chan struct{})
		a.unheard[w.Session] = held.unheard
	}
	return a.keeps(ctx, w.Replica, held, step)
}

func (a loopArm) missingRowGap(ctx context.Context, name, session string, step Step) error {
	held, err := a.replicas[name].gate.next(ctx, copyWrite, a.session(session))
	if err != nil {
		return err
	}
	if held.gap.Reason == native.FanoutGapStoodStill {
		a.turned[session] = turnedGaps{name, step.After.Mailbox.Last}
	}
	return a.keeps(ctx, name, held, step)
}

// looks is how often the slice looks at the log before a write of it lands. Two would do, but the first one that ends
// can have begun before the write came to the gate, and the slice reads the mailboxes beside its looks.
const looks = 4

// looksAgain gives the slice the time to send a place that counts the next write as stored: it sends one only after a
// look at the log. Each place that it sends until then lands, since a place at the gate keeps back the next one. A former
// owner of the slice looks no more.
func (a loopArm) looksAgain(ctx context.Context, name string, step Step) error {
	r := a.replicas[name]
	from := r.Counts().Looks
	return until(ctx, "its next looks at the log", func() (bool, error) {
		over := r.Counts().Looks >= from+looks || step.Before.Bucket.Owner != name
		held, _ := r.gate.find(func(w *heldWrite) bool { return w.kind == placeWrite })
		if held == nil {
			return over, nil
		}
		from = r.Counts().Looks
		return false, a.passes(ctx, r.gate, held, step.Before)
	})
}

// passes lets a place land that passes nothing but what is stored: each list by the row of its session, each message by
// the row of each session that it is for, and each number of the mailboxes by the row of its session. What the stored
// place has passed was judged as that place came.
func (a loopArm) passes(ctx context.Context, at *gate, sent *heldWrite, before State) error {
	stood, _, err := a.states.ReadPlace(ctx, replayedSlice)
	if err != nil {
		return err
	}
	for session := range before.Bucket.Rows {
		row, err := a.rowOf(ctx, session)
		if err != nil {
			return err
		}
		for seq := stood.LogSeq + 1; seq <= sent.place.LogSeq; seq++ {
			entry := before.Log.Entries[int(seq)]
			lists := entry.Kind == "list" && entry.Session == session && row.list < seq
			if lists || int(seq) >= before.Log.First && row.log < seq && slices.Contains(before.Ghost.Due[entry.UID], session) {
				return fmt.Errorf("the slice sends %s before the row of %s for log number %d is stored", sent, session, seq)
			}
		}
		for _, c := range before.Mailbox.Copies {
			if seq := uint64(c.Seq); c.Session == session && seq > max(stood.MailboxSeq, row.copy) && seq <= sent.place.MailboxSeq {
				return fmt.Errorf("the slice sends %s before the row of %s for copy %d is stored", sent, session, seq)
			}
		}
	}
	if held, _ := at.find(func(w *heldWrite) bool {
		gap := w.gap.LastLostLogSeq
		return w.kind == copyWrite && (sent.place.MailboxSeq > w.end || gap > stood.LogSeq && gap <= sent.place.LogSeq)
	}); held != nil {
		return fmt.Errorf("the slice sends %s before %s is stored", sent, held)
	}
	return at.land(ctx, sent, true)
}

// keeps lets a copy or a gap land and compares the mailboxes. No row and no place may count it as stored before.
func (a loopArm) keeps(ctx context.Context, name string, held *heldWrite, step Step) error {
	if err := a.looksAgain(ctx, name, step); err != nil {
		return err
	}
	at := a.replicas[name].gate
	if through := max(held.copy.LogSeq, held.gap.LastLostLogSeq); through > 0 {
		if early, _ := at.find(func(w *heldWrite) bool {
			return w.kind == rowWrite && w.session == held.session && w.row.LogSeq >= through
		}); early != nil {
			return fmt.Errorf("the slice sends %s before %s is stored", early, held)
		}
	}
	if err := at.land(ctx, held, step.After.Mailbox.Last > step.Before.Mailbox.Last); err != nil {
		return err
	}
	return a.holdsCopies(ctx, step.After.Mailbox)
}

func (w *fanoutWorld) holdsCopies(ctx context.Context, want Mailbox) error {
	end, err := w.mailboxEnd(ctx)
	if err != nil {
		return err
	}
	if end != uint64(want.Last) {
		return fmt.Errorf("the mailboxes end at %d, and the model's at %d", end, want.Last)
	}
	copies, _ := w.asTurned(want.Copies)
	for _, c := range copies {
		session, header, gap, err := w.entryAt(ctx, uint64(c.Seq))
		if err != nil {
			return err
		}
		if session != w.session(c.Session) || !sameEntry(header, gap, c.LogSeq, c.GapLog, c.GapTo) || header.MailboxBefore != uint64(c.Previous) {
			return fmt.Errorf("the mailboxes hold %+v %+v of %s at %d, and the model %+v", header, gap, session, c.Seq, c)
		}
	}
	return nil
}

// asTurned exchanges two turned gaps of the model, so that each is compared in full with what the slice wrote there. The
// first of them waits for the second, and half names a session that has only the first.
func (w *fanoutWorld) asTurned(copies Set[Copy]) (turned Set[Copy], half string) {
	turned = slices.Clone(copies)
	for session, gaps := range w.turned {
		first, second := -1, -1
		for i, c := range turned {
			switch {
			case c.Session != session || c.Seq < gaps.first:
			case c.Seq == gaps.first:
				first = i
			case second < 0 || c.Seq < turned[second].Seq:
				second = i
			}
		}
		if second < 0 {
			half = session
			turned = slices.Delete(turned, first, first+1)
			continue
		}
		a, b := &turned[first], &turned[second]
		a.LogSeq, a.GapLog, a.GapTo, b.LogSeq, b.GapLog, b.GapTo = b.LogSeq, b.GapLog, b.GapTo, a.LogSeq, a.GapLog, a.GapTo
	}
	return turned, half
}

func modelRow(log Log, row Row) rowNumbers {
	numbers := rowNumbers{copy: uint64(row.Number), log: uint64(row.LogSeq)}
	for seq, entry := range log.Entries {
		if entry.Kind == "list" && entry.UID == row.ListSeq {
			numbers.list = uint64(seq)
		}
	}
	return numbers
}

// keepsUp says that a row of the slice holds what the model's row does. The slice names a list as soon as it reads it,
// and the model only after each earlier message of the session, so a later list is right too.
func (n rowNumbers) keepsUp(want rowNumbers) bool {
	return n.copy == want.copy && n.log == want.log && n.list >= want.list
}

// gives says whether a session can have a row: its list is one of the session, and with its copy comes the highest log
// number that the session's mailbox tells of up to there.
func (w *fanoutWorld) gives(session string, row rowNumbers, state State) bool {
	stands, highest := row.copy == 0, 0
	copies, _ := w.asTurned(state.Mailbox.Copies)
	for _, c := range copies {
		if c.Session != session || uint64(c.Seq) > row.copy {
			continue
		}
		stands, highest = stands || uint64(c.Seq) == row.copy, max(highest, c.LogSeq)
		if c.GapLog != 0 {
			highest = max(highest, c.GapTo)
		}
	}
	list := state.Log.Entries[int(row.list)]
	return stands && row.log == uint64(highest) && list.Kind == "list" && list.Session == session
}

// writeRow lets the slice's rows land until the store, or for a former owner the refused write, has come to the model's.
func (a loopArm) writeRow(ctx context.Context, name, session string, step Step) error {
	at, keeps := a.replicas[name].gate, step.After.Bucket.RowRevisions[session] > step.Before.Bucket.RowRevisions[session]
	want := modelRow(step.After.Log, step.After.Bucket.Rows[session])
	if !keeps {
		want = modelRow(step.Before.Log, step.Before.Replicas[name].Rows[session])
	}
	for {
		got, err := a.rowOf(ctx, session)
		if err != nil {
			return err
		}
		if keeps && got.keepsUp(want) {
			return nil
		}
		held, err := at.next(ctx, rowWrite, a.session(session))
		if err != nil {
			return err
		}
		next := numbersOf(held.row)
		if next.copy > want.copy || next.log > want.log || !a.gives(session, next, step.Before) {
			return fmt.Errorf("the slice stores %s, and the model's row is %+v", held, want)
		}
		if err := a.looksAgain(ctx, name, step); err != nil {
			return err
		}
		if err := at.land(ctx, held, keeps); err != nil {
			return err
		}
		if !keeps && next.keepsUp(want) {
			return nil
		}
	}
}

func (w *fanoutWorld) rowOf(ctx context.Context, session string) (rowNumbers, error) {
	row, _, err := w.states.ReadRow(ctx, replayedSlice, w.session(session))
	if errors.Is(err, nats.ErrKeyNotFound) {
		return rowNumbers{}, nil
	}
	return numbersOf(row), err
}

// place waits for a place that reaches the log number and the mailbox number of the model, and lets each lower one land
// before it.
func (a loopArm) place(ctx context.Context, name string, log int, step Step) (*heldWrite, error) {
	at, mailbox := a.replicas[name].gate, step.After.Bucket.MailboxPlace
	for {
		held, err := at.next(ctx, placeWrite, "")
		if err != nil {
			return nil, err
		}
		if held.place.MailboxSeq > uint64(mailbox) || log > 0 && held.place.LogSeq > uint64(log) {
			return nil, fmt.Errorf("the slice stores %s, and the model is at log number %d and mailbox number %d", held, log, mailbox)
		}
		if held.place.MailboxSeq == uint64(mailbox) && held.place.LogSeq >= uint64(log) {
			return held, nil
		}
		if err := a.passes(ctx, at, held, step.Before); err != nil {
			return nil, err
		}
	}
}

func (a loopArm) writePlace(ctx context.Context, name string, step Step) error {
	want := step.After.Bucket
	held, err := a.place(ctx, name, want.PlaceSeq, step)
	if err != nil {
		return err
	}
	if err := a.replicas[name].gate.land(ctx, held, true); err != nil {
		return err
	}
	place, _, err := a.states.ReadPlace(ctx, replayedSlice)
	if err == nil && (place.LogSeq != uint64(want.PlaceSeq) || place.MailboxSeq != uint64(want.MailboxPlace)) {
		err = fmt.Errorf("the place holds log number %d and mailbox number %d, and the model's %d and %d", place.LogSeq, place.MailboxSeq, want.PlaceSeq, want.MailboxPlace)
	}
	return err
}

// nothingLeft wants the owner of a history that is complete to have sent nothing that the model lacks. The place passes a
// message only once each of its copies has an answer, so no copy can come after it.
func (w *fanoutWorld) nothingLeft(end State) error {
	bucket := end.Bucket
	if bucket.PlaceSeq != end.Log.Last || bucket.MailboxPlace != end.Mailbox.Last {
		return fmt.Errorf("the history ends at place %d of %d and mailbox place %d of %d", bucket.PlaceSeq, end.Log.Last, bucket.MailboxPlace, end.Mailbox.Last)
	}
	if left, _ := w.replicas[bucket.Owner].gate.find(func(*heldWrite) bool { return true }); left != nil {
		return fmt.Errorf("the slice sends %s, and the model has nothing left", left)
	}
	if _, half := w.asTurned(end.Mailbox.Copies); half != "" {
		return fmt.Errorf("%s has the gap for mail that ended, and the model only the one for its row", half)
	}
	for session, row := range bucket.Rows {
		if got, err := w.rowOf(w.ctx, session); err != nil || got != modelRow(end.Log, row) {
			return fmt.Errorf("the row of %s ends as %+v, and the model's as %+v (%v)", session, got, modelRow(end.Log, row), err)
		}
	}
	return w.holdsCopies(w.ctx, end.Mailbox)
}

// rowsAnswered tells the slice that a row is stored as soon as the slice sends it.
type rowsAnswered struct{ slice.State }

func (s rowsAnswered) WriteRow(ctx context.Context, slice int, session string, row native.FanoutRow, revision uint64) (state.Answer, error) {
	go func() { _, _ = s.State.WriteRow(context.WithoutCancel(ctx), slice, session, row, revision) }()
	return state.Answer{Outcome: state.Stored, Seq: revision + 1}, nil
}

// endPassed puts the last number of the mailboxes into each place. The slice hears of no answer, so it sends its place
// again after each look.
type endPassed struct {
	slice.State
	rig *fanoutRig
}

func (s endPassed) WritePlace(ctx context.Context, slice int, place native.FanoutPlace, owner state.Owner) (state.Answer, error) {
	end, err := s.rig.mailboxEnd(ctx)
	if err == nil {
		place.MailboxSeq = end
		_, err = s.State.WritePlace(ctx, slice, place, owner)
	}
	return state.Answer{}, err
}

func (w *fanoutWorld) replays(trace Trace) error {
	if err := Replay(w.ctx, trace, rigArm{w}, loopArm{w}); err != nil {
		return err
	}
	return w.nothingLeft(trace.Steps[len(trace.Steps)-1].After)
}

// TestTheSliceKeepsTheWayAModel carries each fixed history out, and random orders of one owner's loop. After each step
// that writes, the store must hold what the model holds.
func TestTheSliceKeepsTheWayAModel(t *testing.T) {
	t.Parallel()
	for _, history := range []struct {
		module        string
		traces, steps int
	}{
		{"wayAOneCopy", 1, 11}, {"wayALoopOrders", 4, 90}, {"wayALateCopy", 1, 28}, {"wayALostRow", 1, 23}, {"wayAEndedMail", 1, 28},
	} {
		t.Run(history.module, func(t *testing.T) {
			t.Parallel()
			for _, trace := range tracesOf[State](t, "fanout_replay.qnt", history.module, history.traces, history.steps) {
				t.Run(trace.Name, func(t *testing.T) {
					w := fanoutWorldAt(t, trace.Start, nil)
					require.NoError(t, w.replays(trace))
				})
			}
		})
	}
}

// TestThePlaceBeforeTheRowDisagreesWithTheModel replays the smallest history on code that follows one rule other than the
// model's: a number of the place passes what no row holds yet, and the place comes with the slice's next look.
func TestThePlaceBeforeTheRowDisagreesWithTheModel(t *testing.T) {
	t.Parallel()
	trace := tracesOf[State](t, "fanout_replay.qnt", "wayAOneCopy", 1, 11)[0]
	for _, fault := range []struct {
		name, step, place string
		follow            func(*fanoutRig, slice.State) slice.State
	}{
		{
			"the log number", "step 3 (writeRow)", "the slice sends a place with log number 1 and mailbox number 0 before the row of s1 for log number 1 is stored",
			func(_ *fanoutRig, s slice.State) slice.State { return rowsAnswered{s} },
		},
		{
			"the mailbox number", "step 9 (writeRow)", "the slice sends a place with log number 1 and mailbox number 1 before the row of s1 for copy 1 is stored",
			func(r *fanoutRig, s slice.State) slice.State { return endPassed{State: s, rig: r} },
		},
	} {
		t.Run(fault.name, func(t *testing.T) {
			t.Parallel()
			err := fanoutWorldAt(t, trace.Start, fault.follow).replays(trace)
			require.ErrorContains(t, err, fault.step)
			require.ErrorContains(t, err, fault.place)
		})
	}
}
