//go:build unix

package testnats

import (
	"fmt"
	"testing"

	"github.com/sjawhar/envoy/internal/stallrelay"
)

// StallRelay is a stall relay (stallrelay.Relay) a test starts, closed when the test ends, whose
// waits and reads fail the test. It relays each TCP connection a client makes to a NATS server,
// and Stall and Freeze stop it reading what the clients of the connections it relays now send,
// so that what they write past the relay's small window stays in their own kernel send queues;
// Stall drops what the server sends them from then on, Freeze holds it until Move, which reads
// the stalled connections again. It forwards to the server only whole operations, so a stall that
// stops its reader part-way through a large PUB leaves a server this package runs between two
// operations, where a Reload of that server holds each of its clients (relay.hold): the Reload,
// and with it every other client of the server, never waits on the stalled connection.
type StallRelay struct {
	relay *stallrelay.Relay
}

// StartStallRelay relays to the NATS server at target, a client URL such as URL returns, on a
// loopback port of its own, until the test ends. URL is the same server through the relay.
func StartStallRelay(t testing.TB, target string) *StallRelay {
	t.Helper()
	relay, err := stallrelay.Start(target)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = relay.Close() })
	return &StallRelay{relay: relay}
}

// URL is the NATS URL of the relay: the target's, credentials included, with the relay's host and
// port.
func (r *StallRelay) URL() string { return r.relay.URL() }

// Accepted is how many connections the relay has accepted from its clients.
func (r *StallRelay) Accepted() int { return r.relay.Accepted() }

// Stall stops the relay reading what the clients of every connection it relays now send, and drops
// what the server sends them from now on.
func (r *StallRelay) Stall() { r.relay.Stall() }

// Freeze stops the relay reading what the clients of every connection it relays now send, and holds
// what the server sends them until Move, which then relays both again.
func (r *StallRelay) Freeze() { r.relay.Freeze() }

// AwaitParked waits until the reader of every stalled connection has stopped at its stall, and fails
// the test, naming the connection whose reader had not, at the end of a wait on a server's own fact
// (receive, testDeadline, read once for every connection). A reader waiting inside a read as the
// stall began reads what its client sends next, a few hundred bytes at most, forwards the
// operations those bytes end and keeps the rest (stallrelay.Relay.AwaitParked), and stops after
// it; a client that sends nothing keeps it there.
func (r *StallRelay) AwaitParked(t testing.TB) {
	t.Helper()
	end := boundOf(t)
	stalled := r.relay.Stalled()
	for i, c := range stalled {
		receive(t, end, fmt.Sprintf("the relay's reader of stalled connection %d of %d, from client %s, to stop at its stall, "+
			"which a reader inside a read as the stall began does only once its client sends again", i+1, len(stalled), c.Client), c.Parked)
	}
}

// ReadByRelay is what the relay read from stalled connections' clients after their stall began,
// and what their sockets' kernel receive queues hold now, which the relay has acknowledged and not
// read (stallrelay.Relay.ReadByRelay). A client's byte in neither is in its own kernel's send
// queue, or still in its process. A socket the read cannot reach fails the test.
func (r *StallRelay) ReadByRelay(t testing.TB) []byte {
	t.Helper()
	read, err := r.relay.ReadByRelay()
	if err != nil {
		t.Fatal(err)
	}
	return read
}

// Move reads the stalled connections' clients again: the part of an operation a stall left in the
// relay goes out once the relay has read the rest of it.
func (r *StallRelay) Move() { r.relay.Move() }

// AwaitEnded waits until every stalled connection has ended at both ends: its client's side has
// ended -- a normal close once the relay has read everything it sent, or a reset -- and the server has
// closed its side after reading everything the relay forwarded, which it handles before it closes. It
// fails the test, naming the connection that had not ended, at the end of a wait on a server's own
// fact (receive, testDeadline, read once for every connection).
func (r *StallRelay) AwaitEnded(t testing.TB) {
	t.Helper()
	stalled := r.relay.Stalled()
	if len(stalled) == 0 {
		t.Fatal("control: the stall relay stalled no connection")
	}
	end := boundOf(t)
	for i, c := range stalled {
		receive(t, end, fmt.Sprintf("stalled connection %d of %d, from client %s, to end at both ends once the relay moved: "+
			"its client's side ended and the server's side closed after it", i+1, len(stalled), c.Client), c.Ended)
	}
}
