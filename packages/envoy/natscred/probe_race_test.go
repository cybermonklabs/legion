//go:build race

package natscred_test

import (
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/natscred"
)

func TestServiceProbeRacesNoHandlerSet(t *testing.T) {
	rig := newRig(t, nil, (&presented{}).serviceToken)
	token := platformToken(daemonAccount, time.Now().Add(time.Hour))
	option := nats.UserInfoHandler(func() (string, string) { return natscred.ServiceUser, token })
	nc, err := nats.Connect(rig.url, option, nats.Name("daemon"), nats.Timeout(10*time.Second))
	require.NoError(t, err, "the service's token was refused:\n%s", rig.log.String())
	defer nc.Close()

	probed := make(chan error, 1)
	go func() { probed <- natscred.Probe(nc, natscred.ServiceUser, token) }()
	nc.SetClosedHandler(nil)
	nc.SetDisconnectErrHandler(nil)
	require.NoError(t, testwait.Receive(t, "the concurrent service probe", probed))
	require.True(t, nc.IsConnected())
}
