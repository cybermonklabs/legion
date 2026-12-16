package natscred_test

import (
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natscred"
)

// transportProbeKind is the bus connection kind this package's transport row inspects, by the
// name its failure gives it: the throwaway connection a service's keeper dials to try a later
// token (natscred's probe). internal/bus's TestEveryBusConnectionKindConnectsOverPlainTCP inspects
// the other five.
const transportProbeKind = "the credential probe (natscred.Service's keeper)"

// transportProbeClient is the name of the bus client whose keeper's probe the row reads; the probe
// is named after it, with " probe" (probe).
const transportProbeClient = "transport-probe-row"

// TestTheCredentialProbeConnectsOverPlainTCP: the probe a service's keeper dials beside a bus
// client's connection, before it moves the connection to a later token, connects over plain TCP to
// a plain nats:// hub, read where nats.go keeps the transport it uses (testnats.TransportNotTLS:
// TLSConnectionState answers exactly nats.ErrConnectionNotTLS). The probe copies the client's
// servers, TLS options and dialer (probe), so it reaches the hub as the client does; the bus's
// dialer wrapper sits below TLS and cannot see which transport the probe took, so the row reads
// the probe's own connection, which the test seam hands over right after the probe connects and
// before it closes it (TransportObserveProbe). The connection read must be the probe's, named
// after the client with " probe" and not the client's own, and connected when read: one read after
// the probe closed it answers ErrDisconnected, no verdict, and fails the row. The row names its
// listed kind when no probe was created, connected and read to the plain verdict.
//
// The keeper probes once its connection's token is within natscred.ServiceRenewBefore of lapsing
// and its file holds a later one: the first token lapses ServiceRenewBefore and two seconds after
// the connect, and the later one is written once the client is up, as
// TestServiceKeeperReconnectsBeforeExpiry does. It passes on the loss epoch, the one commit with
// the seam, as on any bus that dials plain TCP; it fails on a probe that dials TLS, and on a seam
// that runs after the probe's close (a read that answers ErrDisconnected). The check's TLS controls
// are internal/bus's TestTheTransportCheckSeesTLSOnEachControl.
func TestTheCredentialProbeConnectsOverPlainTCP(t *testing.T) {
	// Not parallel: it sets natscred's probeConnected seam, which every probe of the process runs.
	seen := &presented{}
	rig := newRig(t, nil, seen.serviceToken)
	file := filepath.Join(t.TempDir(), "token")
	first := platformToken(daemonAccount, time.Now().Add(natscred.ServiceRenewBefore+2*time.Second))
	require.NoError(t, os.WriteFile(file, []byte(first+"\n"), 0o600))

	type reading struct {
		conn      *nats.Conn
		name      string
		connected bool
		verdict   error
	}
	probed := make(chan reading, 1)
	natscred.TransportObserveProbe(t, func(conn *nats.Conn) {
		name := conn.Opts.Name
		if !strings.HasPrefix(name, transportProbeClient) || !strings.HasSuffix(name, " probe") {
			return
		}
		read := reading{conn: conn, name: name, connected: conn.IsConnected(), verdict: testnats.TransportNotTLS(conn)}
		select {
		case probed <- read:
		default:
		}
	})

	inspected := false
	defer func() {
		if !inspected {
			t.Errorf("1 of the 1 listed connection kinds was not created, connected and read as plain TCP: %s", transportProbeKind)
		}
	}()
	environment := map[string]string{bus.ServiceTokenFileEnvVar: file}
	client, err := bus.Connect([]string{rig.url}, bus.WithName(transportProbeClient), bus.WithLogger(slog.New(slog.DiscardHandler)),
		bus.WithEnvironment(func(name string) (string, bool) {
			value, set := environment[name]
			return value, set
		}))
	require.NoError(t, err, "the service's token was refused:\n%s", rig.log.String())
	defer client.Close()

	later := platformToken(daemonAccount, time.Now().Add(50*time.Minute))
	require.NoError(t, os.WriteFile(file, []byte(later+"\n"), 0o600))
	got := testwait.Receive(t, "the credential probe's connection, handed over before the probe closes it", probed)
	switch {
	case got.conn == client.Connection():
		t.Errorf("%s: the seam handed over the client's own connection, not the probe's", transportProbeKind)
	case !got.connected:
		t.Errorf("%s: %s was not connected when read, so its transport has no verdict", transportProbeKind, got.name)
	case got.verdict != nil:
		t.Errorf("%s: %s: %v", transportProbeKind, got.name, got.verdict)
	default:
		inspected = true
	}
}
