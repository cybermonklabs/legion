//go:build unix

package fanouttest

import (
	"maps"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/nativeaccounts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

// CutMoves are the stores the containment cut moves out of the Notifications account, each into
// its account of nativeaccounts.AccountOf's layout; ENVOY_NOTIFICATIONS and envoy_context_records
// stay.
var CutMoves = []string{
	native.MailboxStream,
	"KV_" + topology.FanoutStateBucket,
	"KV_" + topology.FanoutLivenessBucket,
	"KV_" + native.PresenceBucket,
	"KV_" + native.PositionsBucket,
	"KV_" + native.TransfersBucket,
}

// BeforeTheCut is the layout before the containment cut: every store in the Notifications account.
func BeforeTheCut() nativeaccounts.Placement {
	p := nativeaccounts.Placement{}
	for _, stream := range CutMoves {
		p[stream] = nativeaccounts.NotificationsAccount
	}
	return p
}

// Move moves each of streams out of the store account ops' placement names for it into the one
// placement names, under a writer hold the caller keeps: JetStream's snapshot of the stream as the
// operator of the account that holds it, its delete there, and its restore as the operator of the
// account it moves to, which keep its configuration, its envoy_stream_id and recovery records
// among it, and its sequences. It reloads every member with the account layout of placement, so
// each crossing reaches the account that holds its stream now, and makes the reader durables of the
// partitions below partitions again on each bucket that holds them, which a snapshot takes none
// of. It returns the operators under placement, which name the member that restored each moved
// stream: MoveLeaders moves each one's leader off it once the caller has released its hold.
func (r *Rig) Move(t testing.TB, ops Operators, placement nativeaccounts.Placement, partitions uint32, streams ...string) Operators {
	t.Helper()
	moved := ops
	moved.placement = placement
	moved.restorers = map[string]string{}
	maps.Copy(moved.restorers, ops.restorers)
	for _, stream := range streams {
		from, into := ops.placement.Of(stream), placement.Of(stream)
		if from == into {
			t.Fatalf("%s is in %s already, which a move leaves it in", stream, into)
		}
		snap, err := testnats.SnapshotStream(testnats.Context(t), ops.AccountConn(from), stream)
		if err != nil {
			t.Fatalf("snapshot %s in %s: %v", stream, from, err)
		}
		if err := ops.AccountJetStream(from).DeleteStream(testnats.Context(t), stream); err != nil {
			t.Fatalf("delete %s from %s: %v", stream, from, err)
		}
		if err := testnats.RestoreStream(testnats.Context(t), ops.AccountConn(into), stream, snap); err != nil {
			t.Fatalf("restore %s into %s: %v", stream, into, err)
		}
		awaitCopies(t, moved, stream)
		s, err := moved.JetStream(stream).Stream(testnats.Context(t), stream)
		if err != nil {
			t.Fatalf("read %s in %s: %v", stream, into, err)
		}
		var restorer string
		if cluster := s.CachedInfo().Cluster; cluster != nil {
			restorer = cluster.Leader
		}
		moved.restorers[stream] = restorer
	}
	r.Users.placement = placement
	for i := range r.Servers {
		if err := r.ReloadMember(t, i, r.Users.authorization(t)); err != nil {
			t.Fatalf("reload member %s with the layout of the moved stores: %v", r.Name(i), err)
		}
	}
	for _, stream := range streams {
		provisionReadersOf(t, moved, stream, partitions)
	}
	return moved
}

// MoveLeaders moves the leader of each of streams, each a stream that a Move answering ops moved,
// off the member that restored it, onto a replica that did not restore it. A leader change keeps a
// stream's Created and its identity, which only the store's move changes, so it needs no writer
// hold.
func (r *Rig) MoveLeaders(t testing.TB, ops Operators, streams ...string) {
	t.Helper()
	names := []string{r.Name(0), r.Name(1), r.Name(2)}
	for _, stream := range streams {
		restorer, ok := ops.restorers[stream]
		if !ok {
			t.Fatalf("no Move answering these operators moved %s", stream)
		}
		other := names[slices.IndexFunc(names, func(name string) bool { return name != restorer })]
		testnats.MoveStreamLeaderOn(t, ops.Conn(stream), stream, other)
	}
}
