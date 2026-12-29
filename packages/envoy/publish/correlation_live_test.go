//go:build natslive

package publish_test

import (
	"bytes"
	"context"
	"fmt"
	"net"
	"slices"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
	"github.com/cybermonklabs/legion/packages/envoy/natsgrant"
	"github.com/cybermonklabs/legion/packages/envoy/publish"
)

func (r *rig) reloadGrant(t *testing.T, grant natsgrant.Permissions) {
	t.Helper()
	everything := natsgrant.Permissions{Publish: []string{">"}, Subscribe: []string{">"}}
	config := fmt.Sprintf("authorization {\n  users = [\n    %s\n    %s\n  ]\n}\nno_auth_user: %q\n",
		userEntry(r.adminKey, everything), userEntry(r.daemonKey, grant), r.adminKey)
	require.NoError(t, r.cluster.ReloadMember(t, 0, config))
}

func TestALostAcceptedAcknowledgementDoesNotHideADenialAfterGrantRevocation(t *testing.T) {
	t.Parallel()
	r := startRig(t)
	subject := contracts.LegionStateSubject(token)
	r.createStream(t, nil, subject)
	proxy := testnats.StartProxy(t, r.cluster.Servers[0].URL())
	denials := make(chan error, 1)
	conn := r.daemonAt(t, proxy.URL(), natsgo.ErrorHandler(func(_ *natsgo.Conn, _ *natsgo.Subscription, err error) { denials <- err }))
	p, fake := publisher(t, conn)
	stream, err := r.admin.Stream(r.ctx, bus.Stream)
	require.NoError(t, err)
	ack := proxy.WithholdPublishAck(bus.Stream, stream.CachedInfo().State.LastSeq+1)
	first := newRow(t, subject, "accepted-before-revocation")
	firstResult := make(chan error, 1)
	go func() { _, err := first.stored(r.ctx, p); firstResult <- err }()
	testwait.Receive(t, "the accepted publish's acknowledgement held", ack.Held())
	fake.Advance(publish.DefaultAcknowledgementWait)
	requireOutage(t, testwait.Receive(t, "the accepted publish with no acknowledgement", firstResult), publish.ReasonNoAcknowledgement)
	grant := daemonGrant()
	grant.Publish = slices.DeleteFunc(slices.Clone(grant.Publish), func(s string) bool { return s == subject })
	r.reloadGrant(t, grant)
	second := newRow(t, subject, "denied-after-revocation")
	result := make(chan error, 1)
	go func() { _, err := second.stored(r.ctx, p); result <- err }()
	testwait.Receive(t, "the denial after revocation", denials)
	fake.Advance(publish.DefaultAcknowledgementWait)
	requireRefused(t, testwait.Receive(t, "the refused successor", result), publish.ReasonOutsideGrant)
	require.Equal(t, uint64(1), r.messages(t))
}

type pingDialer struct {
	net.Dialer
	pings chan struct{}
}

func (d *pingDialer) Dial(network, address string) (net.Conn, error) {
	conn, err := d.Dialer.Dial(network, address)
	if err != nil {
		return nil, err
	}
	return &pingConn{Conn: conn, pings: d.pings}, nil
}

type pingConn struct {
	net.Conn
	pings chan struct{}
}

func (c *pingConn) Write(b []byte) (int, error) {
	n, err := c.Conn.Write(b)
	if bytes.Contains(b[:n], []byte("PING\r\n")) {
		c.pings <- struct{}{}
	}
	return n, err
}

func TestACanceledFencePublishesNothingAndTheRetryStillRecognizesADenial(t *testing.T) {
	t.Parallel()
	r := startRig(t)
	subject := contracts.LegionStateSubject(token)
	r.createStream(t, nil, subject)
	proxy := testnats.StartProxy(t, r.cluster.Servers[0].URL())
	denials := make(chan error, 1)
	dial := &pingDialer{pings: make(chan struct{}, 100)}
	conn := r.daemonAt(t, proxy.URL(), natsgo.SetCustomDialer(dial), natsgo.ErrorHandler(func(_ *natsgo.Conn, _ *natsgo.Subscription, err error) { denials <- err }))
	p, fake := publisher(t, conn)
	stream, err := r.admin.Stream(r.ctx, bus.Stream)
	require.NoError(t, err)
	ack := proxy.WithholdPublishAck(bus.Stream, stream.CachedInfo().State.LastSeq+1)
	first := newRow(t, subject, "before-canceled-fence")
	result := make(chan error, 1)
	go func() { _, err := first.stored(r.ctx, p); result <- err }()
	testwait.Receive(t, "the first stored acknowledgement", ack.Held())
	fake.Advance(publish.DefaultAcknowledgementWait)
	requireOutage(t, testwait.Receive(t, "the expired first call", result), publish.ReasonNoAcknowledgement)
	sent := conn.Stats().OutMsgs
	for len(dial.pings) != 0 {
		<-dial.pings
	}
	proxy.FreezeServerReplies()
	t.Cleanup(proxy.Restore)
	ctx, cancel := context.WithCancel(r.ctx)
	second := newRow(t, subject, "after-canceled-fence")
	go func() { _, err := second.stored(ctx, p); result <- err }()
	testwait.Receive(t, "the successor's PING fence written", dial.pings)
	cancel()
	requireOutage(t, testwait.Receive(t, "the canceled fence", result), publish.ReasonNoAcknowledgement)
	proxy.Restore()
	grant := daemonGrant()
	grant.Publish = slices.DeleteFunc(slices.Clone(grant.Publish), func(s string) bool { return s == subject })
	r.reloadGrant(t, grant)
	heldRetry := proxy.Withhold(subject, "")
	go func() { _, err := second.stored(r.ctx, p); result <- err }()
	testwait.Receive(t, "the retry's PING fence written", dial.pings)
	testwait.Receive(t, "the retry published only after its fence", heldRetry.Held())
	require.Equal(t, sent+1, conn.Stats().OutMsgs, "the publishes of the canceled call and its retry, of which the retry alone publishes")
	heldRetry.Release()
	testwait.Receive(t, "the retry's real denial", denials)
	fake.Advance(publish.DefaultAcknowledgementWait)
	requireRefused(t, testwait.Receive(t, "the denied retry", result), publish.ReasonOutsideGrant)
	require.Equal(t, uint64(1), r.messages(t))
}

// Two Publishers on one connection share each subject's turns and the connection's error handler,
// and keep their own clocks. The first's publish is stored with its acknowledgement held back; the
// grant then loses the subject, and the second's call on it waits for the first's call to end on
// the first's clock. The second's publish goes out after that, and the proxy holds it back while
// the first publishes on another subject. Released, it is denied, and the second's call is refused
// outside the grant. Catches: Publishers that each keep a coordinator of their own, whose error
// handlers replace each other on the connection, so that the first's later call takes the
// connection's handler and the second's denial reaches no call: the second then ends with no
// acknowledgement on its own clock.
func TestPublishersShareSubjectTurnsButKeepTheirOwnClocks(t *testing.T) {
	t.Parallel()
	r := startRig(t)
	subject := contracts.LegionStateSubject(token)
	other, err := native.AgentInputSubject(token, session, native.AgentInputInstruction)
	require.NoError(t, err)
	r.createStream(t, nil, subject, other)
	proxy := testnats.StartProxy(t, r.cluster.Servers[0].URL())
	denials := make(chan error, 1)
	conn := r.daemonAt(t, proxy.URL(), natsgo.ErrorHandler(func(_ *natsgo.Conn, _ *natsgo.Subscription, err error) { denials <- err }))
	p1, clock1 := publisher(t, conn)
	clock2 := clocktest.New(start)
	p2, err := publish.New(conn, publish.Options{Clock: clock2, AcknowledgementWait: 9 * time.Second})
	require.NoError(t, err)
	stream, err := r.admin.Stream(r.ctx, bus.Stream)
	require.NoError(t, err)
	ack := proxy.WithholdPublishAck(bus.Stream, stream.CachedInfo().State.LastSeq+1)
	first := newRow(t, subject, "first-publisher")
	second := newRow(t, subject, "second-publisher")
	one, two := make(chan error, 1), make(chan error, 1)
	go func() { _, err := first.stored(r.ctx, p1); one <- err }()
	testwait.Receive(t, "the first publisher's stored acknowledgement", ack.Held())
	grant := daemonGrant()
	grant.Publish = slices.DeleteFunc(slices.Clone(grant.Publish), func(s string) bool { return s == subject })
	r.reloadGrant(t, grant)
	held := proxy.Withhold(subject, "")
	go func() { _, err := second.stored(r.ctx, p2); two <- err }()
	clock2.AwaitArmed(t, "the second publisher's own deadline", 1)
	clock1.Advance(publish.DefaultAcknowledgementWait)
	requireOutage(t, testwait.Receive(t, "the first publisher's expiration", one), publish.ReasonNoAcknowledgement)
	testwait.Receive(t, "the second publisher's publish", held.Held())
	_, err = newRow(t, other, "first-publisher-other-subject").stored(r.ctx, p1)
	require.NoError(t, err)
	held.Release()
	testwait.Receive(t, "the second publisher's denial", denials)
	clock2.Advance(9 * time.Second)
	requireRefused(t, testwait.Receive(t, "the second publisher's answer", two), publish.ReasonOutsideGrant)
	require.Equal(t, uint64(2), r.messages(t))
}
