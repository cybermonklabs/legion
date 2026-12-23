//go:build race

// This file holds the probe's race test, which only the race build compiles: it passes in any
// other build whatever the probe reads, since only the race detector sees what it checks.

package natscred_test

import (
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natscred"
)

// A service's keeper probes while nats.go may be setting the connection's handlers, as
// internal/bus does on a replacement connection it discards (SetClosedHandler,
// SetDisconnectErrHandler, internal/bus/nats.go): the probe reads only the fields of the
// connection's options that say where and how it reaches the server, which no Set*Handler
// writes, so the race detector reports nothing. The control is a probe that copied the whole of
// nc.Opts, which the detector reports as a race with those writes.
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
