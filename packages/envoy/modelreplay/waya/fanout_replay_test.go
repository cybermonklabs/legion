//go:build natslive

package waya

//ci:reads tests/models/way-a/way_a.qnt fanoutTraces passes its importer to Quint to generate ITF traces
//ci:reads tests/models/way-a/way_a_fault.qnt fanoutTraces passes its importer to Quint to generate ITF traces

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/fanout/slice"
	"github.com/sjawhar/envoy/internal/fanout/state"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/modelreplay"
)

// fanoutTraces draws histories of a module of testdata/fanout_replay.qnt. `turn`, by which a fixed history counts its
// steps, is no variable of the model.
func fanoutTraces(t *testing.T, module string, traces, steps int) []Trace {
	t.Helper()
	raw := modelreplay.Quint(t).Run(t, modelreplay.RunOptions{
		Main:   "packages/envoy/modelreplay/waya/testdata/fanout_replay.qnt",
		Module: module, Seed: "0x6c15", Traces: traces, Samples: traces, Steps: steps,
	})
	require.Len(t, raw, traces)
	read := make([]Trace, traces)
	for i := range raw {
		for _, state := range raw[i].States {
			delete(state.Vars, "turn")
		}
		var err error
		read[i], err = Decode(raw[i])
		require.NoError(t, err, raw[i].Name)
	}
	return read
}

// fanoutWorld is the real slice beside the model's replica r1, and the stores that both write.
type fanoutWorld struct {
	*fanoutRig
	replicas map[string]*replica
}

func fanoutWorldAt(t *testing.T, start State, follow func(slice.State, *gate) slice.State) *fanoutWorld {
	t.Helper()
	w := &fanoutWorld{fanoutRig: newFanoutRig(t), replicas: map[string]*replica{}}
	w.follow = follow
	for seq := start.Log.First; seq <= start.Log.Last; seq++ {
		require.NoError(t, w.publish(seq, start.Log.Entries[seq]))
	}
	w.storePlace(start.Bucket.PlaceSeq)
	owner, err := w.takes(start.Bucket.Owner)
	require.NoError(t, err)
	w.replicas[start.Bucket.Owner] = owner
	return w
}

// rigArm writes what other programs write into the stores of fan-out.
type rigArm struct{ *fanoutWorld }

func (rigArm) Name() string      { return "the rig" }
func (rigArm) Actions() []string { return []string{"publish"} }

func (a rigArm) Carry(_ context.Context, step Step) error {
	last := step.After.Log.Last
	return a.publish(last, step.After.Log.Entries[last])
}

// loopArm lets the slice's writes land in the model's order and compares each with the model. A paused replica needs
// nothing more than that, since its gate keeps each of its writes until the model lets it go on. What followTail reads of
// the mailboxes shows in the place that comes after it.
type loopArm struct{ *fanoutWorld }

func (loopArm) Name() string { return "the slice's loop" }

func (loopArm) Actions() []string {
	return []string{
		"takeover", "pause", "resume", "followTail", "handle", "push", "storeApply", "resolve", "check", "resend",
		"writeRow", "writeM", "writePlace",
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
	switch step.Action {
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
	held, err := a.replicas[w.Replica].gate.next(ctx, copyWrite, a.session(w.Session))
	if err != nil {
		return nil, err
	}
	want := native.CopyHeader{LogSeq: uint64(w.Items[0].LogSeq), MailboxBefore: uint64(w.Previous)}
	if held.copy.LogSeq != want.LogSeq || held.copy.MailboxBefore != want.MailboxBefore || held.condition != uint64(w.Condition) {
		return nil, fmt.Errorf("the slice sends %s, and the model sends %+v", held, w)
	}
	return held, nil
}

func (a loopArm) stores(ctx context.Context, step Step) error {
	w := newIn(step.Before.InFlight, step.After.InFlight)[0]
	held, err := a.sent(ctx, w)
	if err != nil {
		return err
	}
	at := a.replicas[w.Replica].gate
	if early := at.covering(held.session, held.copy.LogSeq); early != nil && held.copy.LogSeq > 0 {
		return fmt.Errorf("the slice sends %s before %s is stored", early, held)
	}
	held.unheard = step.After.Env.Budget["lost"] < step.Before.Env.Budget["lost"]
	if err := at.land(ctx, held, step.After.Mailbox.Last > step.Before.Mailbox.Last); err != nil {
		return err
	}
	return a.holdsCopies(ctx, step.After.Mailbox)
}

func (a loopArm) holdsCopies(ctx context.Context, want Mailbox) error {
	info, err := a.raw.StreamInfo(native.MailboxStream, nats.Context(ctx))
	if err != nil {
		return err
	}
	if info.State.LastSeq != uint64(want.Last) {
		return fmt.Errorf("the mailboxes end at %d, and the model's at %d", info.State.LastSeq, want.Last)
	}
	for _, c := range want.Copies {
		raw, err := a.raw.GetMsg(native.MailboxStream, uint64(c.Seq), nats.Context(ctx))
		if err != nil {
			return err
		}
		header, err := native.ParseCopyHeader(raw.Header)
		if err != nil {
			return err
		}
		if a.sessionOf(raw.Subject) != a.session(c.Session) || header.LogSeq != uint64(c.LogSeq) || header.MailboxBefore != uint64(c.Previous) {
			return fmt.Errorf("the mailboxes hold %+v of %s at %d, and the model %+v", header, raw.Subject, c.Seq, c)
		}
	}
	return nil
}

// rowOf is the part of a real row that the model has.
type rowOf struct{ copy, log, list uint64 }

func modelRow(log Log, row Row) rowOf {
	read := rowOf{copy: uint64(row.Number), log: uint64(row.LogSeq)}
	for seq, entry := range log.Entries {
		if entry.Kind == "list" && entry.UID == row.ListSeq {
			read.list = uint64(seq)
		}
	}
	return read
}

func realRow(row native.FanoutRow) rowOf {
	read := rowOf{copy: row.Copy, log: row.LogSeq}
	if row.List != nil {
		read.list = row.List.LogSeq
	}
	return read
}

func (a loopArm) writeRow(ctx context.Context, name, session string, step Step) error {
	at, keeps := a.replicas[name].gate, step.After.Bucket.RowRevisions[session] > step.Before.Bucket.RowRevisions[session]
	stood, stands := modelRow(step.Before.Log, step.Before.Bucket.Rows[session]), modelRow(step.After.Log, step.After.Bucket.Rows[session])
	want := stands
	if !keeps {
		want = modelRow(step.Before.Log, step.Before.Replicas[name].Rows[session])
	}
	named := want.list
	if want.log > stood.log {
		named = max(named, want.log)
	}
	for got := (rowOf{}); got != want; {
		held, err := at.next(ctx, rowWrite, a.session(session))
		if err != nil {
			return err
		}
		if got = realRow(held.row); got.copy > want.copy || got.log > want.log || got.list > want.list {
			return fmt.Errorf("the slice stores %s, and the model's row is %+v", held, want)
		}
		if early := at.covering("", named); early != nil && want != stood {
			return fmt.Errorf("the slice sends %s before %s is stored", early, held)
		}
		if err := at.land(ctx, held, keeps); err != nil {
			return err
		}
	}
	row, _, err := a.states.ReadRow(ctx, replayedSlice, a.session(session))
	if err != nil {
		return err
	}
	if got := realRow(row); got != stands {
		return fmt.Errorf("the row of %s holds %+v, and the model's %+v", session, got, stands)
	}
	return nil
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

func TestTheSliceStoresOneCopyAsTheModel(t *testing.T) {
	began := time.Now()
	trace := fanoutTraces(t, "wayAOneCopy", 1, 12)[0]
	t.Logf("%d steps drawn in %s", len(trace.Steps), time.Since(began).Round(time.Millisecond))
	for _, step := range trace.Steps {
		t.Logf("%d %s", step.Index, step.Action)
	}
	began = time.Now()
	w := fanoutWorldAt(t, trace.Start, nil)
	t.Logf("stores and slice stand after %s", time.Since(began).Round(time.Millisecond))
	began = time.Now()
	require.NoError(t, Replay(w.ctx, trace, rigArm{w}, loopArm{w}))
	t.Logf("replayed in %s", time.Since(began).Round(time.Millisecond))
	require.Equal(t, 1, trace.Steps[len(trace.Steps)-1].After.Mailbox.Last)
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
			_, _ = s.State.WriteRow(ctx, slice, session, row, revision)
		}
	}()
	return state.Answer{Outcome: state.Stored, Seq: revision + 1}, nil
}

func TestThePlaceBeforeTheRowDisagreesWithTheModel(t *testing.T) {
	trace := fanoutTraces(t, "wayAOneCopy", 1, 12)[0]
	w := fanoutWorldAt(t, trace.Start, func(s slice.State, g *gate) slice.State { return placeFirst{State: s, gate: g} })
	err := Replay(w.ctx, trace, rigArm{w}, loopArm{w})
	require.ErrorContains(t, err, "(writeRow)")
	require.ErrorContains(t, err, "the slice sends a place with log number 1 and mailbox number 0 before a row with copy 0, log number 0")
}

func TestTheSliceStoresItsCopiesInEachOrderOfTheModel(t *testing.T) {
	began := time.Now()
	traces := fanoutTraces(t, "wayALoopOrders", 4, 40)
	t.Logf("drawn in %s", time.Since(began).Round(time.Millisecond))
	for _, trace := range traces {
		t.Run(trace.Name, func(t *testing.T) {
			var steps []string
			for _, step := range trace.Steps {
				steps = append(steps, step.Action)
			}
			t.Log(steps)
			w := fanoutWorldAt(t, trace.Start, nil)
			began := time.Now()
			require.NoError(t, Replay(w.ctx, trace, rigArm{w}, loopArm{w}))
			t.Logf("replayed in %s", time.Since(began).Round(time.Millisecond))
		})
	}
}

func TestACopyOfAFormerOwnerLandsLateAsInTheModel(t *testing.T) {
	trace := fanoutTraces(t, "wayALateCopy", 1, 28)[0]
	require.Len(t, trace.Steps, 28)
	w := fanoutWorldAt(t, trace.Start, nil)
	began := time.Now()
	require.NoError(t, Replay(w.ctx, trace, rigArm{w}, loopArm{w}))
	t.Logf("replayed in %s", time.Since(began).Round(time.Millisecond))
}
