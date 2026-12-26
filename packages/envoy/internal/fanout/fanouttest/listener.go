//go:build unix

package fanouttest

import (
	"os"
	"path/filepath"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/nativeaccounts"
	"github.com/sjawhar/envoy/internal/testnats"
)

// RigListener and RigDispatchListener are the listener entries of BROKER_NATS_SERVICES every rig's
// callout admits, each with a projected token of its own (Rig.ListenerTokenFile): a listener, and
// Dispatch's entry, whose user the listener beside envoy-dispatch connects as, with no session
// consumer's call. CLIENTS imports what their grants use of the stores
// (nativeaccounts.ListenerCrossings).
var (
	RigListener         = nativeaccounts.ListenerEntry{MachineID: "rig-listener"}
	RigDispatchListener = nativeaccounts.ListenerEntry{MachineID: "rig-dispatch", Dispatch: true}
)

// rigListeners are the listener entries of every rig's layout.
var rigListeners = []nativeaccounts.ListenerEntry{RigListener, RigDispatchListener}

// ListenerTokenFile is the path of a file holding entry's projected token, which a listener presents
// as ClientsUser's password at each CONNECT (natscred.ServiceTokenFileEnvVar): the rig's
// auth callout admits it into nativeaccounts.ClientsAccount under the entry's name, held to the
// entry's grant, as Cipher's callout admits the entry, until the token expires. The rig answers its
// callout from the first call on.
func (r *Rig) ListenerTokenFile(t testing.TB, entry nativeaccounts.ListenerEntry) string {
	t.Helper()
	r.clients.Do(func() { r.serveClientsCallout(t) })
	token, ok := r.listenerTokens[entry]
	if !ok {
		t.Fatalf("the rig holds no listener entry %+v", entry)
	}
	path := filepath.Join(t.TempDir(), "listener-token")
	if err := os.WriteFile(path, []byte(token), 0o600); err != nil {
		t.Fatalf("write %s's token: %v", entry.Name(), err)
	}
	return path
}

// ConnectListener is a connection to member's client URL as a listener of entry dials, user
// ClientsUser with the entry's token, named after the entry, with opts after its own,
// closed when the test ends.
func (r *Rig) ConnectListener(t testing.TB, member int, entry nativeaccounts.ListenerEntry, opts ...natsgo.Option) *natsgo.Conn {
	t.Helper()
	r.clients.Do(func() { r.serveClientsCallout(t) })
	conn, err := testnats.AwaitConnectSeed(t, r.Servers[member].URL(), "",
		append([]natsgo.Option{natsgo.UserInfo(ClientsUser, r.listenerTokens[entry]), natsgo.Name(entry.Name())}, opts...)...)
	if err != nil {
		t.Fatalf("connect to member %s as %s: %v", r.Name(member), entry.Name(), err)
	}
	t.Cleanup(conn.Close)
	return conn
}

// listenerOf is the listener entry whose token password is.
func (u Users) listenerOf(password string) (nativeaccounts.ListenerEntry, bool) {
	for entry, token := range u.listenerTokens {
		if token == password {
			return entry, true
		}
	}
	return nativeaccounts.ListenerEntry{}, false
}
