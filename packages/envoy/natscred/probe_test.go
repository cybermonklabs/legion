package natscred_test

import (
	"net"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/natsconn"
	"github.com/cybermonklabs/legion/packages/envoy/natscred"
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
