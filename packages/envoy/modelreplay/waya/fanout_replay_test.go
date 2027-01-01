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
}

// turnedGaps are the two gaps that one takeover owes a session, for a row that grew too old and for mail that ended,
// where the slice writes the second one first. The package comment says why both orders are right. first is the number
// of the earlier of the two in the mailboxes.
type turnedGaps struct {
	replica string
	first   int
}

func fanoutWorldAt(t *testing.T, start State, follow func(slice.State, *gate) slice.State) *fanoutWorld {
	t.Helper()
	w := &fanoutWorld{fanoutRig: newFanoutRig(t), replicas: map[string]*replica{}, turned: map[string]turnedGaps{}}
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
		_, err := a.sent(ctx, newIn(step.After.InFlight, step.Before.InFlight)[0])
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
		_, err := a.place(ctx, name, step.After.Bucket.MailboxPlace, 0)
		return err
	case "writePlace":
		return a.writePlace(ctx, name, step.After.Bucket)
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

// newIn gives the writes of a that b lacks.
func newIn(a, b Set[Write]) []Write {
	var added []Write
	for _, w := range a {
		found := false
		for _, other := range b {
			found = found || other.ID == w.ID && other.Stage == w.Stage
		}
		if !found {
			added = append(added, w)
		}
	}
	return added
}

// handle compares the write of a session's next log number with the model's. Where the model only passes the number, no
// copy of it may wait.
func (a loopArm) handle(ctx context.Context, name, session string, step Step) error {
	for _, w := range newIn(step.After.InFlight, step.Before.InFlight) {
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
	w := newIn(step.Before.InFlight, step.After.InFlight)[0]
	held, err := a.sent(ctx, w)
	if err != nil {
		return err
	}
	held.unheard = step.After.Env.Budget["lost"] < step.Before.Env.Budget["lost"]
	return a.keeps(ctx, a.replicas[w.Replica].gate, held, step)
}

func (a loopArm) missingRowGap(ctx context.Context, name, session string, step Step) error {
	at := a.replicas[name].gate
	held, err := at.next(ctx, copyWrite, a.session(session))
	if err != nil {
		return err
	}
	if held.gap.Reason == native.FanoutGapStoodStill {
		a.turned[session] = turnedGaps{name, step.After.Mailbox.Last}
	}
	return a.keeps(ctx, at, held, step)
}

// keeps lets a copy or a gap land and compares the mailboxes. No row and no place may count it as stored before.
func (a loopArm) keeps(ctx context.Context, at *gate, held *heldWrite, step Step) error {
	if through := max(held.copy.LogSeq, held.gap.LastLostLogSeq); through > 0 {
		if early := at.covering(held.session, through); early != nil {
			return fmt.Errorf("the slice sends %s before %s is stored", early, held)
		}
	}
	if err := at.land(ctx, held, step.After.Mailbox.Last > step.Before.Mailbox.Last); err != nil {
		return err
	}
	return a.holdsCopies(ctx, step.After.Mailbox)
}

func (w *fanoutWorld) holdsCopies(ctx context.Context, want Mailbox) error {
	info, err := w.raw.StreamInfo(native.MailboxStream, nats.Context(ctx))
	if err != nil {
		return err
	}
	if info.State.LastSeq != uint64(want.Last) {
		return fmt.Errorf("the mailboxes end at %d, and the model's at %d", info.State.LastSeq, want.Last)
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
// and the model only after each earlier message of the session, so a later list that stands in the log is right too.
func (n rowNumbers) keepsUp(want rowNumbers, log Log, session string) bool {
	if n.copy != want.copy || n.log != want.log || n.list < want.list {
		return false
	}
	entry := log.Entries[int(n.list)]
	return n.list == want.list || entry.Kind == "list" && entry.Session == session
}

// writeRow lets the slice's rows land until the store, or for a former owner the refused write, has come to the model's.
func (a loopArm) writeRow(ctx context.Context, name, session string, step Step) error {
	at, keeps := a.replicas[name].gate, step.After.Bucket.RowRevisions[session] > step.Before.Bucket.RowRevisions[session]
	stood := modelRow(step.Before.Log, step.Before.Bucket.Rows[session])
	want := modelRow(step.After.Log, step.After.Bucket.Rows[session])
	if !keeps {
		want = modelRow(step.Before.Log, step.Before.Replicas[name].Rows[session])
	}
	named := want.list
	if want.log > stood.log {
		named = max(named, want.log)
	}
	for {
		got, err := a.rowOf(ctx, session)
		if err != nil {
			return err
		}
		if keeps && got.keepsUp(want, step.After.Log, session) {
			return nil
		}
		held, err := at.next(ctx, rowWrite, a.session(session))
		if err != nil {
			return err
		}
		next := numbersOf(held.row)
		if next.copy > want.copy || next.log > want.log || next.list > want.list && !next.keepsUp(rowNumbers{next.copy, next.log, want.list}, step.After.Log, session) {
			return fmt.Errorf("the slice stores %s, and the model's row is %+v", held, want)
		}
		if early := at.covering("", named); early != nil && want != stood {
			return fmt.Errorf("the slice sends %s before %s is stored", early, held)
		}
		if err := at.land(ctx, held, keeps); err != nil {
			return err
		}
		if !keeps && next.keepsUp(want, step.After.Log, session) {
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

// place waits for a place that reaches both numbers, and lets each lower one land before it.
func (a loopArm) place(ctx context.Context, name string, mailbox, log int) (*heldWrite, error) {
	at := a.replicas[name].gate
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
		if err := at.land(ctx, held, true); err != nil {
			return nil, err
		}
	}
}

func (a loopArm) writePlace(ctx context.Context, name string, want Bucket) error {
	held, err := a.place(ctx, name, want.MailboxPlace, want.PlaceSeq)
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

// placeFirst answers that a row is stored before it is, and stores it only once the slice has sent the place that covers
// it.
type placeFirst struct {
	slice.State
	gate *gate
}

func (s placeFirst) WriteRow(ctx context.Context, slice int, session string, row native.FanoutRow, revision uint64) (state.Answer, error) {
	go func() {
		_, err := s.gate.await(context.WithoutCancel(ctx), func(w *heldWrite) bool { return w.kind == placeWrite && w.place.LogSeq >= row.List.LogSeq })
		if err == nil {
			_, _ = s.State.WriteRow(context.WithoutCancel(ctx), slice, session, row, revision)
		}
	}()
	return state.Answer{Outcome: state.Stored, Seq: revision + 1}, nil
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
// model's: it stores the place before the row.
func TestThePlaceBeforeTheRowDisagreesWithTheModel(t *testing.T) {
	t.Parallel()
	trace := tracesOf[State](t, "fanout_replay.qnt", "wayAOneCopy", 1, 11)[0]
	w := fanoutWorldAt(t, trace.Start, func(s slice.State, g *gate) slice.State { return placeFirst{State: s, gate: g} })
	err := w.replays(trace)
	require.ErrorContains(t, err, "step 3 (writeRow)")
	require.ErrorContains(t, err, "the slice sends a place with log number 1 and mailbox number 0 before a row with copy 0, log number 0")
}
