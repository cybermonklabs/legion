package natscred_test

import (
	"net"
	"slices"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsconn"
	"github.com/sjawhar/envoy/natscred"
)

func TestServiceProbeLeavesTheConnectionItAsksFor(t *testing.T) {
	t.Parallel()
	rig := newRig(t, nil, (&presented{}).serviceToken)
	token := platformToken(daemonAccount, time.Now().Add(time.Hour))
	nc, err := nats.Connect(rig.url, nats.UserInfo(natscred.ServiceUser, token), nats.Name("daemon"), nats.Timeout(10*time.Second),
		nats.SetCustomDialer(natsconn.NewClientDialer((&net.Dialer{}).DialContext)), nats.ReconnectWait(time.Millisecond))
	require.NoError(t, err, "the service's token was refused:\n%s", rig.log.String())
	defer nc.Close()

	require.NoError(t, natscred.Probe(nc, natscred.ServiceUser, token))
	require.NoError(t, nc.FlushWithContext(testwait.Context(t)), "the flush of the connection in use")
	require.Zero(t, nc.Stats().Reconnects, "the reconnects of the connection in use")
}

func TestAServiceProbesNameBeginsAndEndsAsItsConnectionsDoes(t *testing.T) {
	t.Parallel()
	rig := newRig(t, nil, (&presented{}).serviceToken)
	token := platformToken(daemonAccount, time.Now().Add(time.Hour))
	const program, rest = "envoy-listener", " pod-a legion@0123456789abcdef0123456789abcdef01234567" + bus.PrivacyRequiredSuffix
	nc, err := nats.Connect(rig.url, nats.UserInfo(natscred.ServiceUser, token), nats.Name(program+rest), nats.Timeout(10*time.Second))
	require.NoError(t, err, "the service's token was refused:\n%s", rig.log.String())
	defer nc.Close()

	require.NoError(t, natscred.Probe(nc, natscred.ServiceUser, token))
	testwait.Until(t, "the hub's record of the probe under a name that begins and ends as its connection's does", func() ([]string, bool) {
		closed := closedNames(t, rig.server)
		return closed, slices.Contains(closed, program+" probe"+rest)
	})
}
