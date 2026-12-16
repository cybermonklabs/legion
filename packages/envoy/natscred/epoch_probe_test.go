package natscred_test

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natscred"
)

// epochProbeUser and epochProbeToken are the static user and password the rows' server admits
// (epochProbeServer), which a probe presents as the credential's user and a later token.
const (
	epochProbeUser  = "probe"
	epochProbeToken = "probe-token"
)

// epochProbeServer starts a NATS server with JetStream, shut down when the test ends, that admits
// two users: an nkey user, whom a bus client connects as with the seed it returns in its
// environment (testnats.SeedOnly), and the static user epochProbeUser with the password
// epochProbeToken. A probe presents no nkey, only the user and the token it is handed, so the
// server admits it with epochProbeToken and refuses it with any other.
func epochProbeServer(t *testing.T) (url, seed string) {
	t.Helper()
	seed, public := testnats.User(t)
	config := fmt.Sprintf("jetstream {}\nauthorization {\n  users = [ { nkey: %q }, { user: %q, password: %q } ]\n}\n", public, epochProbeUser, epochProbeToken)
	_, url = testnats.StartConfig(t, config, []string{"-js"}, false)
	return url, seed
}

// epochStaleClose returns a request on a connection to the server at url that has closed, which
// answers nats.go's close answer (nats.ErrConnectionClosed): the answer a JetStream context's request
// on a connection its client has since replaced gives.
func epochStaleClose(t *testing.T, url string) func() error {
	t.Helper()
	stale, err := nats.Connect(url, nats.UserInfo(epochProbeUser, epochProbeToken))
	if err != nil {
		t.Fatalf("connect the connection the request's answer comes from: %v", err)
	}
	stale.Close()
	return func() error {
		_, err := stale.Request("epoch.stale", nil, time.Second)
		return err
	}
}

// epochGatedRequest starts a request through bus.RequestOnConnectionWithoutWait on client, which,
// once it has begun, waits until the row opens its gate and then answers what answer answers, and
// returns once the request has begun, with the func that opens the gate and where the wrapper's
// answer comes.
func epochGatedRequest(t *testing.T, client *bus.Client, answer func() error) (open func(), answers <-chan error) {
	t.Helper()
	began, gate := make(chan struct{}), make(chan struct{})
	open = sync.OnceFunc(func() { close(gate) })
	t.Cleanup(open)
	answered := make(chan error, 1)
	ctx := testwait.Context(t)
	go func() {
		_, err := bus.RequestOnConnectionWithoutWait(ctx, client, func(context.Context) (struct{}, error) {
			close(began)
			<-gate
			return struct{}{}, answer()
		})
		answered <- err
	}()
	testwait.Receive(t, "the request to begin", began)
	return open, answered
}

// epochAwaitStatus waits until conn reports want (nats.Conn.Status, which waits for nats.go's
// connection lock, so a drop's close has been made by the time it reports RECONNECTING).
func epochAwaitStatus(t *testing.T, conn *nats.Conn, want nats.Status, what string) {
	t.Helper()
	testwait.Until(t, what, func() (nats.Status, bool) {
		status := conn.Status()
		return status, status == want
	})
}

// A service's credential probe against a bus client's connection moves no loss epoch of that
// connection, whether the server admits the probe or refuses it, so it ends neither a request the
// connection took while down nor a request in flight on it while up. The probe dials a throwaway
// connection where the client's connection connects, through the bus's dialer, and closes it: on
// admission at its Close, on a refusal at nats.go's cleanup of the failed first handshake (connect,
// nats.go v1.55.0:3024). Each close of a socket the bus's dialer hands out moves the epoch a
// request follows (internal/bus, severableDialer), so the probe dials through the dialer's probe
// view, whose sockets do not count (ForProbe) (design R13-12, extended by R2.5 to admitted and
// refused probes beside a primary request).
//
// Each sub-row connects a client of its own through a proxy, as an nkey user, and waits an hour
// between rounds of reconnect attempts (WithReconnectWait). The down sub-rows cut the link, wait for
// the connection to read the drop, and restore the link: nats.go then sleeps in its reconnect with
// no attempt and no report, while the server is reachable again for the probe. A request through
// bus.RequestOnConnectionWithoutWait begins, on the down connection (its watch the down-start
// watch, loaded after its read of the connection down) or on the connected one (the primary
// request), and waits on a gate. The probe runs to its end, admitted with the static user's token
// or refused with another, and only then does the gate open. The request then answers as a
// JetStream context's request on a replaced connection answers, nats.go's close answer, which the
// wrapper renames the loss only when its watch saw the watched connection lost: its epoch moved, its
// connection closed for good, or (up) its connection reconnected (closedUnder, which reads the epoch
// with no wait). So the answer reads the epoch at the moment the gate opened, after the probe's
// close, with no wait on the watch's own goroutine: it must be nats.go's close answer, not
// ErrRequestLostWithConnection. Each sub-row's positive control makes a second such request and
// drops the client's own established connection under it (for a down sub-row, after ForceReconnect
// reconnected it while the request waited), and requires the loss: the same reading sees an epoch
// that moves.
//
// It fails when the probe dials through the counting dialer itself (mutation RM9): the probe's own
// close moves the epoch both requests loaded, and they answer the loss.
func TestACredentialProbeMovesNoEpoch(t *testing.T) {
	t.Parallel()
	url, seed := epochProbeServer(t)
	stale := epochStaleClose(t, url)
	for _, row := range []struct {
		name     string
		down     bool
		token    string
		admitted bool
	}{
		{name: "a request made while down, beside an admitted probe", down: true, token: epochProbeToken, admitted: true},
		{name: "a request made while down, beside a refused probe", down: true, token: "not-the-token"},
		{name: "a primary request, beside an admitted probe", token: epochProbeToken, admitted: true},
		{name: "a primary request, beside a refused probe", token: "not-the-token"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			proxy := testnats.StartProxy(t, url)
			client, err := bus.Connect([]string{proxy.URL()}, bus.WithName(t.Name()), bus.WithEnvironment(testnats.SeedOnly(seed)), bus.WithReconnectWait(time.Hour))
			if err != nil {
				t.Fatalf("connect the bus client as the nkey user: %v", err)
			}
			t.Cleanup(client.Close)
			conn := client.Connection()
			status := nats.CONNECTED
			if row.down {
				proxy.Cut()
				epochAwaitStatus(t, conn, nats.RECONNECTING, "the connection to read the cut link")
				proxy.Restore()
				status = nats.RECONNECTING
			}

			open, answers := epochGatedRequest(t, client, stale)
			err = natscred.EpochProbe(conn, epochProbeUser, row.token)
			switch {
			case row.admitted && err != nil:
				t.Fatalf("the probe with the static user's token was refused: %v", err)
			case !row.admitted && !errors.Is(err, nats.ErrAuthorization):
				t.Fatalf("the probe with another token answered %v, want the server's %v", err, nats.ErrAuthorization)
			}
			if got := conn.Status(); got != status {
				t.Fatalf("the client's connection read %v once the probe returned, want %v as before it", got, status)
			}
			open()
			got := testwait.Receive(t, "the request's answer once its gate opened after the probe", answers)
			if errors.Is(got, bus.ErrRequestLostWithConnection) || !errors.Is(got, nats.ErrConnectionClosed) {
				t.Fatalf("the request that waited beside the probe answered %v, want nats.go's own %v: the probe's close moved the epoch of the client's connection, which only a close of that connection's own socket may move", got, nats.ErrConnectionClosed)
			}

			open, answers = epochGatedRequest(t, client, stale)
			if row.down {
				if err := conn.ForceReconnect(); err != nil {
					t.Fatalf("ForceReconnect on the reconnecting connection: %v", err)
				}
				epochAwaitStatus(t, conn, nats.CONNECTED, "the connection to reconnect at ForceReconnect, the request waiting")
			}
			proxy.Cut()
			epochAwaitStatus(t, conn, nats.RECONNECTING, "the connection to read the drop of its established socket")
			open()
			if got := testwait.Receive(t, "the control request's answer after its connection's drop", answers); !errors.Is(got, bus.ErrRequestLostWithConnection) {
				t.Fatalf("the control request, whose connection's established socket dropped under it, answered %v, want %v: the reading cannot see an epoch that moves", got, bus.ErrRequestLostWithConnection)
			}
			proxy.Restore()
		})
	}
}
