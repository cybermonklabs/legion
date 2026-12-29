//go:build natslive

package publish_test

import (
	"strings"
	"sync"
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/publish"
)

// The permission denial of a publish made before New, which the connection reads only once the
// first managed call on its subject has begun, stays out of that call: the call's initial fence
// waits for the server's PONG, which follows the denial, before it registers its own wait. The
// proxy freezes the server's replies from before that publish, and a blocked callback holds every
// later error callback back, so the denial is parsed only during the first call, and its callback
// runs only after the call published. The proxy holds that publish back, so the call ends with no
// acknowledgement on its own clock, and the denial reaches the connection's own handler once.
// Catches: a first call with no fence, which registers its wait before the denial is parsed, so
// the earlier publish's denial refuses the call outside the grant.
func TestTheInitialFenceKeepsAPreConstructorDenialOutOfTheFirstCall(t *testing.T) {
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
	dial := &pingDialer{pings: make(chan struct{}, 100)}
	conn := r.daemonAt(t, proxy.URL(), natsgo.SetCustomDialer(dial), natsgo.ErrorHandler(func(_ *natsgo.Conn, _ *natsgo.Subscription, err error) {
		if strings.Contains(err.Error(), sentinel) {
			close(blocked)
			<-released
		}
		heard <- struct{}{}
	}))
	require.NoError(t, conn.Publish(sentinel, nil))
	testwait.Receive(t, "the pre-constructor callback blocked", blocked)
	proxy.FreezeServerReplies()
	t.Cleanup(proxy.Restore)
	require.NoError(t, conn.Publish(subject, []byte("raw publish before New")))
	p, fake := publisher(t, conn)
	const managed = "first-managed-call"
	held := proxy.Withhold(subject, managed)
	for len(dial.pings) != 0 {
		<-dial.pings
	}
	row := newRow(t, subject, managed)
	answer := make(chan error, 1)
	go func() { _, err := row.stored(r.ctx, p); answer <- err }()
	select {
	case <-dial.pings:
	case <-held.Held():
	case <-testwait.Context(t).Done():
		t.Fatal("the first managed call neither fenced nor published")
	}
	proxy.Restore()
	testwait.Receive(t, "the first managed call published", held.Held())
	release()
	testwait.Receive(t, "the sentinel callback delivered once", heard)
	testwait.Receive(t, "the raw denial delivered once", heard)
	fake.Advance(publish.DefaultAcknowledgementWait)
	requireOutage(t, testwait.Receive(t, "the first managed call's own answer", answer), publish.ReasonNoAcknowledgement)
	require.Empty(t, heard)
	require.Zero(t, r.messages(t))
}
