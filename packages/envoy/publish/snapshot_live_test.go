//go:build natslive

package publish_test

import (
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/publish"
)

func TestAnotherSubjectsSnapshotKeepsTheOriginalWaitPointer(t *testing.T) {
	t.Parallel()
	r := startRig(t)
	allowed := contracts.LegionStateSubject(token)
	denied := contracts.LegionStateSubject(otherToken)
	r.createStream(t, nil, allowed, denied)
	proxy := testnats.StartProxy(t, r.cluster.Servers[0].URL())
	conn := r.daemonAt(t, proxy.URL(), natsgo.ErrorHandler(func(*natsgo.Conn, *natsgo.Subscription, error) {}))
	p, _ := publisher(t, conn)
	held := proxy.Withhold(denied, "")
	one := newRow(t, denied, "original-snapshot")
	first := make(chan error, 1)
	go func() { _, err := one.stored(r.ctx, p); first <- err }()
	testwait.Receive(t, "the original publication held before its permission check", held.Held())
	stream, err := r.admin.Stream(r.ctx, bus.Stream)
	require.NoError(t, err)
	ack := proxy.WithholdPublishAck(bus.Stream, stream.CachedInfo().State.LastSeq+1)
	two := newRow(t, allowed, "other-subject-snapshot")
	second := make(chan error, 1)
	go func() { _, err := two.stored(r.ctx, p); second <- err }()
	testwait.Receive(t, "another subject stored while the first is waiting", ack.Held())
	held.Release()
	requireRefused(t, testwait.Receive(t, "the original wait through the other subject's snapshot", first), publish.ReasonOutsideGrant)
	ack.Release()
	require.NoError(t, testwait.Receive(t, "the other subject's acknowledgement", second))
}
