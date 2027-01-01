//go:build natslive

package waya

//ci:reads tests/models/way-a/way_a.qnt fanoutTraces passes its importer to Quint to generate ITF traces
//ci:reads tests/models/way-a/way_a_fault.qnt fanoutTraces passes its importer to Quint to generate ITF traces

import (
	"context"
	"fmt"
	"maps"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/fanout/slice"
	"github.com/sjawhar/envoy/internal/fanout/state"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/modelreplay"
)

func fanoutTraces(t *testing.T, module string, traces, steps int) []Trace {
	t.Helper()
	raw := modelreplay.Quint(t).Run(t, modelreplay.RunOptions{
		Main:   "packages/envoy/modelreplay/waya/testdata/fanout_replay.qnt",
		Module: module, Seed: "0x6c15", Traces: traces, Samples: traces, Steps: steps,
	})
	require.Len(t, raw, traces)
	read := make([]Trace, traces)
	for i := range raw {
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

// loopArm lets the slice's writes land in the model's order and compares each with the model.
type loopArm struct{ *fanoutWorld }

func (loopArm) Name() string { return "the slice's loop" }

func (loopArm) Actions() []string {
	return []string{"handle", "push", "storeApply", "resolve", "writeRow", "writeM", "writePlace"}
}

func (a loopArm) Carry(ctx context.Context, step Step) error {
	switch step.Action {
	case "handle":
		return a.handle(ctx, step)
	case "push":
		_, err := a.sent(ctx, newIn(step.After.InFlight, step.Before.InFlight)[0])
		return err
	case "storeApply":
		return a.stores(ctx, step)
	case "resolve":
		return a.resolve(ctx, step)
	case "writeRow":
		return a.writeRow(ctx, step)
	case "writeM":
		_, err := a.place(ctx, step, step.After.Bucket.MailboxPlace, 0)
		return err
	default:
		return a.writePlace(ctx, step)
	}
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

func (a loopArm) handle(ctx context.Context, step Step) error {
	sent := newIn(step.After.InFlight, step.Before.InFlight)
	for _, w := range sent {
		if _, err := a.sent(ctx, w); err != nil {
			return err
		}
	}
	for name, after := range step.After.Replicas {
		for session, next := range after.Next {
			passed := next - 1
			if before := step.Before.Replicas[name]; next == before.Next[session] || a.replicas[name] == nil {
				continue
			}
			held, _ := a.replicas[name].gate.find(func(w *heldWrite) bool {
				return w.kind == copyWrite && w.session == a.session(session) && w.copy.LogSeq == uint64(passed)
			})
			if held != nil {
				return fmt.Errorf("the slice sends %s to %s, and the model passes that number", held, session)
			}
		}
	}
	return nil
}

// resolve waits for what the slice sends after a lost answer: the row that names the copy which it found.
func (a loopArm) resolve(ctx context.Context, step Step) error {
	for name, after := range step.After.Replicas {
		for session, pending := range after.Pending {
			if pending.State != "idle" || step.Before.Replicas[name].Pending[session].State == "idle" {
				continue
			}
			found := uint64(after.Rows[session].Number)
			if _, err := a.replicas[name].gate.await(ctx, func(w *heldWrite) bool {
				return w.kind == rowWrite && w.session == a.session(session) && w.row.Copy >= found
			}); err != nil {
				return fmt.Errorf("the slice sends no row with copy %d for %s: %w", found, session, err)
			}
		}
	}
	return nil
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
	if err := at.land(ctx, held); err != nil {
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

func (a loopArm) modelRow(state State, session string) rowOf {
	row := state.Bucket.Rows[session]
	want := rowOf{copy: uint64(row.Number), log: uint64(row.LogSeq)}
	for seq := range maps.Keys(state.Log.Entries) {
		if entry := state.Log.Entries[seq]; entry.Kind == "list" && entry.UID == row.ListSeq {
			want.list = uint64(seq)
		}
	}
	return want
}

func realRow(row native.FanoutRow) rowOf {
	read := rowOf{copy: row.Copy, log: row.LogSeq}
	if row.List != nil {
		read.list = row.List.LogSeq
	}
	return read
}

func (a loopArm) writeRow(ctx context.Context, step Step) error {
	for session, revision := range step.After.Bucket.RowRevisions {
		if revision == step.Before.Bucket.RowRevisions[session] {
			continue
		}
		at := a.replicas[step.After.Bucket.Owner].gate
		stood, want := a.modelRow(step.Before, session), a.modelRow(step.After, session)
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
			if err := at.land(ctx, held); err != nil {
				return err
			}
		}
		row, _, err := a.states.ReadRow(ctx, replayedSlice, a.session(session))
		if err != nil {
			return err
		}
		if got := realRow(row); got != want {
			return fmt.Errorf("the row of %s holds %+v, and the model's %+v", session, got, want)
		}
	}
	return nil
}

// place waits for a place that reaches both numbers, and lets each lower one land before it.
func (a loopArm) place(ctx context.Context, step Step, mailbox, log int) (*heldWrite, error) {
	at := a.replicas[step.After.Bucket.Owner].gate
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
		if err := at.land(ctx, held); err != nil {
			return nil, err
		}
	}
}

func (a loopArm) writePlace(ctx context.Context, step Step) error {
	bucket := step.After.Bucket
	held, err := a.place(ctx, step, bucket.MailboxPlace, bucket.PlaceSeq)
	if err != nil {
		return err
	}
	if err := a.replicas[bucket.Owner].gate.land(ctx, held); err != nil {
		return err
	}
	place, _, err := a.states.ReadPlace(ctx, replayedSlice)
	if err == nil && (place.LogSeq != uint64(bucket.PlaceSeq) || place.MailboxSeq != uint64(bucket.MailboxPlace)) {
		err = fmt.Errorf("the place holds log number %d and mailbox number %d, and the model's %d and %d", place.LogSeq, place.MailboxSeq, bucket.PlaceSeq, bucket.MailboxPlace)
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
		_, err := s.gate.await(ctx, func(w *heldWrite) bool { return w.kind == placeWrite && w.place.LogSeq >= row.List.LogSeq })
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
