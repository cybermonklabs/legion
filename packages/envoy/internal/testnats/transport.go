//go:build unix

package testnats

import (
	"reflect"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// Transport is the nats.go connection a type of another package holds in its private fields, for a
// test of that type under a held lock, a stalled write or a lost connection.
type Transport struct {
	conn *natsgo.Conn
}

// TransportOf finds the one connection that the private fields of owner, a pointer to a struct,
// reach.
func TransportOf(t testing.TB, owner any) *Transport {
	t.Helper()
	conn := connWithin(reflect.ValueOf(owner))
	if conn == nil {
		t.Fatalf("testnats: the private fields of %T reach no nats.go connection", owner)
	}
	return &Transport{conn: conn}
}

func connWithin(owner reflect.Value) *natsgo.Conn {
	if owner.Kind() != reflect.Pointer || owner.IsNil() || owner.Elem().Kind() != reflect.Struct {
		return nil
	}
	if owner.Type() == reflect.TypeFor[*natsgo.Conn]() {
		return (*natsgo.Conn)(owner.UnsafePointer())
	}
	for i := range owner.Elem().NumField() {
		if conn := connWithin(owner.Elem().Field(i)); conn != nil {
			return conn
		}
	}
	return nil
}

// AwaitConnected waits until the connection is up.
func (c *Transport) AwaitConnected(t testing.TB) {
	t.Helper()
	testwait.Eventually(t, "the connection to be up", c.conn.IsConnected)
}

// FollowLosses reports each status the connection takes as it is lost, from now on.
func (c *Transport) FollowLosses(t testing.TB) <-chan natsgo.Status {
	t.Helper()
	reports := c.conn.StatusChanged(natsgo.RECONNECTING, natsgo.DISCONNECTED)
	testcleanup.Add(t, func() { c.conn.RemoveStatusListener(reports) })
	return reports
}

// RequireLockHeld fails the test unless a handshake or a write holds the connection's lock now.
func (c *Transport) RequireLockHeld(t testing.TB) {
	t.Helper()
	RequireLockHeld(t, c.conn)
}

// HoldReconnectUntilEnded cuts the connection and holds the handshake of its reconnect, and so its
// lock (HandshakeHold.HoldReconnectUntilEnded).
func (c *Transport) HoldReconnectUntilEnded(t testing.TB, hold *HandshakeHold) {
	t.Helper()
	hold.HoldReconnectUntilEnded(t, c.conn)
}

// TakeWriteLock takes the connection's lock as a write does (HandshakeHold.TakeWriteLock).
func (c *Transport) TakeWriteLock(hold *HandshakeHold) (release func(), err error) {
	return hold.TakeWriteLock(c.conn)
}

// HoldStalledWrite stalls a write of the connection that holds its lock
// (HandshakeHold.HoldStalledWrite).
func (c *Transport) HoldStalledWrite(t *testing.T, hold *HandshakeHold) (release func()) {
	t.Helper()
	return hold.HoldStalledWrite(t, c.conn)
}
