//go:build natslive

package store_test

import (
	"errors"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// The head-record adapter gives each registered head that carries no lost the resolver's result
// for its registration, read at the streams' leaders, and gives none to any other head. A
// registration's commit met at its own record resolves to that record's pair by the third row; a
// follow of a confirmed registration to its birth pair by the second; a head whose registration
// names a commit the stream never held, with a witness and a birth pair of an identity no recorded
// restore reaches, to unknown by the fifth; a follow that keeps a null accepted revision under its
// own change to unavailable, an error wrapping store.ErrUnresolved; and a retirement and a loss
// mark to none.
func TestTheHeadAdapterGivesARegisteredHeadTheResolversResult(t *testing.T) {
	w := startWorld(t)
	conn, _ := w.rig.ConnectFanout(t, 0)
	client := &bus.Client{Conn: conn}
	heads := fanouttest.ContextHeads(t, w.ops)
	adapter := store.NewHeadRecords(store.LeaderBucket{Client: client}, 1)
	notifications, err := native.RegistrationStream(w.streamID(t, bus.Stream))
	if err != nil {
		t.Fatal(err)
	}
	const beta = "notifications.team.beta"
	resolve := func(t *testing.T, seq uint64) (*listenerwire.CatchupResolutionResult, error) {
		t.Helper()
		src := w.storedSource(t, seq)
		rec, err := adapter.Record(testnats.Context(t), src, nil)
		if err != nil || rec == nil {
			t.Fatalf("the adapter read the head at %d as %+v, %v; want a record", seq, rec, err)
		}
		err = adapter.Resolve(testnats.Context(t), client, time.Now, src, rec)
		return rec.Resolution, err
	}
	requirePair := func(t *testing.T, got *listenerwire.CatchupResolutionResult, row, seq uint64) {
		t.Helper()
		if got == nil || got.Outcome != listenerwire.CatchupResolutionPair || got.Row != row || got.Pair == nil ||
			*got.Pair != (native.ContextRetirementPair{Seq: seq, Stream: notifications}) {
			t.Fatalf("the resolution is %+v, want the pair at %d under ENVOY_NOTIFICATIONS' identity by row %d", got, seq, row)
		}
	}
	contextOf := func(project string) *fanouttest.HeadContext {
		return heads.Context(sid(0), native.ProjectScopePerson, false, project)
	}

	t.Run("a registration's commit at its own record", func(t *testing.T) {
		commit := contextOf("P01").CommitRegistration(backfillTopic)
		got, err := resolve(t, commit)
		if err != nil {
			t.Fatalf("resolve the commit at %d: %v", commit, err)
		}
		requirePair(t, got, 3, commit)
	})

	t.Run("a follow of a confirmed registration", func(t *testing.T) {
		c := contextOf("P02")
		cut := c.Register(backfillTopic)
		follow := c.Follow(beta)
		got, err := resolve(t, follow)
		if err != nil {
			t.Fatalf("resolve the follow at %d: %v", follow, err)
		}
		requirePair(t, got, 2, cut)
	})

	t.Run("a registration no recorded restore reaches", func(t *testing.T) {
		c := contextOf("P03")
		c.Register(backfillTopic)
		head := c.Head()
		never := uint64(1) << 40
		other, err := native.RegistrationStream("notifications-elsewhere")
		if err != nil {
			t.Fatal(err)
		}
		pair := native.ContextRetirementPair{Seq: 5, Stream: other}
		head.Registration.Identity.Revision = &never
		head.Registration.ContextRetirementPair = &pair
		head.Registration.Witness = &listenerwire.CatchupHeadWitness{Identity: head.Registration.Identity, ContextRetirementPair: pair}
		got, err := resolve(t, c.Write(head))
		if err != nil {
			t.Fatalf("resolve the head: %v", err)
		}
		if got == nil || got.Outcome != listenerwire.CatchupResolutionUnknown || got.Row != 5 {
			t.Fatalf("the resolution is %+v, want unknown by row 5", got)
		}
	})

	t.Run("a null accepted revision under a later change", func(t *testing.T) {
		c := contextOf("P04")
		c.CommitRegistration(backfillTopic)
		got, err := resolve(t, c.Follow(beta))
		if !errors.Is(err, store.ErrUnresolved) || got != nil {
			t.Fatalf("the follow resolved %+v, %v; want no resolution and an error wrapping %v", got, err, store.ErrUnresolved)
		}
	})

	t.Run("a retirement and a loss mark", func(t *testing.T) {
		retired := contextOf("P05")
		retired.Register(backfillTopic)
		marked := contextOf("P06")
		marked.Register(backfillTopic)
		lost := marked.Head()
		lost.Lost = listenerwire.CatchupLostKept
		for _, seq := range []uint64{retired.Retire(), marked.Write(lost)} {
			if got, err := resolve(t, seq); got != nil || err != nil {
				t.Fatalf("the head at %d resolved %+v, %v; want none", seq, got, err)
			}
		}
	})
}
