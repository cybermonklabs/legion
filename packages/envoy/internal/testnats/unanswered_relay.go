package testnats

import (
	"net"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/replyholdrelay"
	"github.com/sjawhar/envoy/internal/testport"
)

// UnansweredRelay is a TCP relay between a client and a real NATS server that counts the requests
// the client sends on one subject and drops the first drops of them: the request never reaches the
// server, so no answer is ever published and the caller's wait runs out with the deadline it held,
// as a JetStream member leaves a request unanswered while its leader changes. Everything else
// both sides send is relayed untouched, so the connection is a real one on a real server and every
// other request is answered as it always is. The sends a test's setup makes are counted apart from
// the sends of the call it is about (Arm). HoldNext holds one send instead of dropping it, and
// relays it once the test releases it: a request answered only after what the test does while it
// waits.
//
// Drop cuts every link the relay holds, as a pod's TCP connection dies under it: the client reads
// EOF and reconnects through the relay, which accepts the new link as it accepted the first. A
// request dropped and then cut is the order of one whose bytes reached the socket and died with it,
// which nats.go fails at no cut.
type UnansweredRelay struct {
	subject string
	relay   *replyholdrelay.ProtocolRelay
	mu      sync.Mutex
	pass    int
	drops   int
	sends   int
	to      string
	// pings counts the PINGs the client sent and the relay passed on, pongs the PONGs the server
	// answered and the relay handed the client, both under mu; pingsAtDrop is pings when the last
	// drop was made. The server answers PINGs in order, so on a link where every PING passed on got
	// its PONG, the PONG that takes pongs past pingsAtDrop answers the first PING sent after the
	// dropped request (FlushedSinceDrop). That PING is the flush behind the request only when the
	// client sends no periodic PING (nats.go's PingInterval) between the request and its flush;
	// otherwise it can be that keepalive, and the flush may still be pending. Both counts run across
	// every link and nothing resets them, so a PING a Drop cut off before its PONG came back leaves
	// pongs one behind on every later link: after a later drop, the PONG that takes pongs past
	// pingsAtDrop answers a later PING. The answer comes late then, never early.
	pings, pongs, pingsAtDrop int
	// release, when not nil, holds the next send of the subject until it is closed (HoldNext),
	// under mu.
	release <-chan struct{}
}

// StartUnansweredRelayOn relays to the NATS server at target, a client URL such as URL returns, on
// a loopback port and address of its own (testport.LoopbackIP) until the test ends, counting and
// dropping the client's sends on subject. Its own URL is that one with the host and port it
// listens on, credentials included, as StartProxy builds its own. It drops nothing until it is
// armed. It reads the client's and the server's frames on replyholdrelay's ProtocolRelay, as the
// reply hold relay does (StartReplyHoldRelay).
func StartUnansweredRelayOn(t testing.TB, target, subject string) *UnansweredRelay {
	t.Helper()
	relay := &UnansweredRelay{subject: subject}
	protocol, err := replyholdrelay.StartProtocol(t.Context(), net.JoinHostPort(testport.LoopbackIP().String(), "0"), target, relay.intercept, relay.passed)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = protocol.Close() })
	relay.relay = protocol
	return relay
}

// URL is the relay's own URL, the one a client dials to go through it.
func (r *UnansweredRelay) URL() string { return r.relay.URL() }

// Subject is the subject whose sends the relay counts and drops.
func (r *UnansweredRelay) Subject() string { return r.subject }

// Arm has the relay drop the next drops sends of its subject and counts the sends from now, so a
// test counts the sends of the call it is about to make and not the ones that set it up.
func (r *UnansweredRelay) Arm(drops int) {
	r.PassThenDrop(0, drops)
}

// PassThenDrop lets the next pass sends of the subject through and drops the drops after them,
// counting the sends from now: for a call whose earlier requests share the subject with the one a
// test means to drop.
func (r *UnansweredRelay) PassThenDrop(pass, drops int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.pass = pass
	r.drops = drops
	r.sends = 0
	r.to = ""
}

// Misdirect passes the next pass sends of the subject, then sends the next count to target
// without changing the reply subject or payload. It counts sends from now.
func (r *UnansweredRelay) Misdirect(pass, count int, target string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.pass = pass
	r.drops = count
	r.sends = 0
	r.to = target
}

// Sent is how many sends of its subject the client has made since the relay started, or since the
// last call that counts them from itself (Arm, PassThenDrop, HoldNext, Misdirect).
func (r *UnansweredRelay) Sent() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.sends
}

// HoldNext has the relay hold the next send of its subject, relaying every line after it, and
// write the held send to the server once release is closed, counting the sends from now: a request
// that is answered, but only once the test has done what it does while the request waits.
func (r *UnansweredRelay) HoldNext(release <-chan struct{}) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.pass = 0
	r.drops = 0
	r.sends = 0
	r.to = ""
	r.release = release
}

// send records a send of the armed subject and decides whether to drop, redirect or hold it.
// A send of another subject passes through unchanged and is not counted.
func (r *UnansweredRelay) send(subject string) (dropped bool, to string, release <-chan struct{}) {
	if subject != r.subject {
		return false, "", nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.sends++
	if r.pass > 0 {
		r.pass--
		return false, "", nil
	}
	if r.drops > 0 {
		r.drops--
		if r.to != "" {
			return false, r.to, nil
		}
		r.pingsAtDrop = r.pings
		return true, "", nil
	}
	release, r.release = r.release, nil
	return false, "", release
}

// FlushedSinceDrop reports whether pongs has passed pingsAtDrop: whether the server has answered,
// and the relay handed the client, the first PING the client sent after the request the relay
// last dropped, on a link where every PING passed on got its PONG. When the client sent no
// periodic PING (nats.go's PingInterval) between that request and its flush, that PING is the
// flush's, and the flush then has its answer in the client's socket, ahead of anything the relay
// does after; a keepalive in between makes it true while the flush may still be pending. After a
// Drop that cut a PING off before its PONG, it answers true only at a later PING, never sooner;
// before any drop, pingsAtDrop is 0 and it answers true at the first PONG.
func (r *UnansweredRelay) FlushedSinceDrop() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.pongs > r.pingsAtDrop
}

// Drop closes both ends of every link the relay has joined so far: a real cut of the client's
// connection, which nats.go reads as EOF, rather than its own ForceReconnect, which also fails
// every request its response subscription is waiting on (a KV read among them) and so would hide
// the request a cut leaves waiting.
func (r *UnansweredRelay) Drop() { r.relay.Drop() }

// intercept leaves dropped publishes out, sends a misdirected one to its target subject, and
// relays a held publish after its release.
func (r *UnansweredRelay) intercept(link *replyholdrelay.Link, toServer bool, frame replyholdrelay.Frame) bool {
	if !toServer || len(frame.Payload) == 0 {
		return true
	}
	dropped, to, release := r.send(frame.Fields[1])
	if dropped {
		return false
	}
	if to != "" {
		frame.Fields[1] = to
		frame.Line = strings.Join(frame.Fields, " ") + "\r\n"
		if err := link.Write(true, frame); err != nil {
			link.Close()
		}
		return false
	}
	if release != nil {
		r.relay.Go(func() {
			select {
			case <-release:
				_ = link.Write(true, frame)
			case <-link.Done():
			}
		})
		return false
	}
	return true
}

// passed counts complete PING and PONG frames, never those words inside a payload.
func (r *UnansweredRelay) passed(toServer bool, frame replyholdrelay.Frame) {
	command := strings.TrimSpace(frame.Line)
	r.mu.Lock()
	defer r.mu.Unlock()
	if toServer && strings.EqualFold(command, "PING") {
		r.pings++
	}
	if !toServer && strings.EqualFold(command, "PONG") {
		r.pongs++
	}
}
