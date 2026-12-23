//go:build natslive

package publish_test

import (
	"slices"
	"strings"
	"sync"
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestRow14TheInitialFenceKeepsAPreConstructorDenialOutOfTheFirstCall(t *testing.T) {
	t.Parallel()
	r := startRig(t)
	subject := contracts.LegionStateSubject(otherToken)
	r.createStream(t, nil, subject)
	proxy := testnats.StartProxy(t, r.cluster.Servers[0].URL())
	blocked, released := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(released) })
	t.Cleanup(release)
	const sentinel = "initial.frontier.block"
	heard := make(chan struct{}, 2)
	conn := r.daemonAt(t, proxy.URL(), natsgo.ErrorHandler(func(_ *natsgo.Conn, _ *natsgo.Subscription, err error) {
		if strings.Contains(err.Error(), sentinel) {
			close(blocked)
			<-released
		}
		heard <- struct{}{}
	}))
	require.NoError(t, conn.Publish(sentinel, nil))
	testwait.Receive(t, "the pre-constructor callback blocked", blocked)
	held := proxy.Withhold(subject, "")
	require.NoError(t, conn.Publish(subject, []byte("raw publish before New")))
	testwait.Receive(t, "the raw pre-constructor publish held", held.Held())
	p, _ := publisher(t, conn)
	held.Release()
	testwait.Until(t, "the pre-constructor denial parsed", func() (error, bool) {
		err := conn.LastError()
		return err, err != nil && strings.Contains(err.Error(), subject)
	})
	grant := daemonGrant()
	grant.Publish = append(slices.Clone(grant.Publish), subject)
	r.reloadGrant(t, grant)
	stream, err := r.admin.Stream(r.ctx, bus.Stream)
	require.NoError(t, err)
	ack := proxy.WithholdPublishAck(bus.Stream, stream.CachedInfo().State.LastSeq+1)
	row := newRow(t, subject, "first-managed-call")
	answer := make(chan error, 1)
	go func() { _, err := row.stored(r.ctx, p); answer <- err }()
	testwait.Receive(t, "the first managed call stored", ack.Held())
	release()
	testwait.Receive(t, "the sentinel callback delivered once", heard)
	testwait.Receive(t, "the raw denial delivered once", heard)
	ack.Release()
	require.NoError(t, testwait.Receive(t, "the first managed call's own acknowledgement", answer))
	require.Empty(t, heard)
	require.Equal(t, uint64(1), r.messages(t))
}
