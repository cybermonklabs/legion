package testnats

import (
	"bufio"
	"io"
	"net"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/testport/testloopback"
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
// which nats.go fails at no cut. Cut does the same and also refuses every link the client dials
// until Restore, so no reconnect can come before the test lets the link back: a test then knows
// that what it reads before Restore came before any reconnect.
type UnansweredRelay struct {
	subject  string
	url      string
	listener net.Listener
	rewrite  func([]byte) ([]byte, bool) // Set before serve starts.
	mu       sync.Mutex
	pass     int
	drops    int
	sends    int
	to       string
	// links holds both ends of every link the relay has joined, under mu, for Drop.
	links []net.Conn
	// cut, under mu, has the relay close every link it accepts at once (Cut, Restore).
	cut bool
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
	// writes orders what the relay writes to the server: a held send is written from a goroutine
	// of its own once released, beside the lines relayed after it.
	writes sync.Mutex
}

// StartUnansweredRelayOn relays to the NATS server at target, a client URL such as URL returns, on
// loopback port and address of its own (testloopback.LoopbackIP) until the test ends, counting and
// dropping the client's sends on subject. Its own URL is that one with the host and port it
// listens on, credentials included, as StartProxy builds its own. It drops nothing until it is
// armed.
func StartUnansweredRelayOn(t testing.TB, target, subject string) *UnansweredRelay {
	t.Helper()
	return startUnansweredRelayOn(t, target, subject, nil)
}

// StartPublishRewriteRelayOn keeps the publisher's connection, subject, reply and headers.
// Only the data of publishes to subject is rewritten. Errors fail the test and close the link.
func StartPublishRewriteRelayOn(t testing.TB, target, subject string, rewrite func([]byte) ([]byte, error)) *UnansweredRelay {
	t.Helper()
	return startUnansweredRelayOn(t, target, subject, func(data []byte) ([]byte, bool) {
		out, err := rewrite(data)
		if err != nil {
			t.Errorf("rewrite NATS publish to %s: %v", subject, err)
			return nil, false
		}
		return out, true
	})
}

func startUnansweredRelayOn(t testing.TB, target, subject string, rewrite func([]byte) ([]byte, bool)) *UnansweredRelay {
	t.Helper()
	server, err := url.Parse(target)
	if err != nil || server.Host == "" {
		t.Fatalf("read the NATS URL %q the relay relays to: %v", target, err)
	}
	listener, err := testloopback.ListenLoopback()
	if err != nil {
		t.Fatalf("listen for the relay: %v", err)
	}
	relayed := *server
	relayed.Host = listener.Addr().String()
	relay := &UnansweredRelay{
		subject:  subject,
		url:      relayed.String(),
		listener: listener,
		rewrite:  rewrite,
	}
	t.Cleanup(func() { _ = listener.Close() })
	go relay.serve(server.Host)
	return relay
}

// URL is the relay's own URL, the one a client dials to go through it.
func (r *UnansweredRelay) URL() string { return r.url }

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

// write relays line and payload, which may be empty, to server, under writes.
func (r *UnansweredRelay) write(server net.Conn, line string, payload []byte) error {
	r.writes.Lock()
	defer r.writes.Unlock()
	if _, err := io.WriteString(server, line); err != nil {
		return err
	}
	_, err := server.Write(payload)
	return err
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
func (r *UnansweredRelay) Drop() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.dropLocked()
}

// Cut drops every link as Drop does and closes every link the relay accepts from then until
// Restore, as a network that refuses the dial does: each of the client's reconnects fails, so its
// connection stays down until the test lets it back.
func (r *UnansweredRelay) Cut() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.cut = true
	r.dropLocked()
}

// Restore ends a Cut: the relay joins the links it accepts to the server again.
func (r *UnansweredRelay) Restore() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.cut = false
}

// dropLocked closes both ends of every link the relay holds. The caller holds r.mu.
func (r *UnansweredRelay) dropLocked() {
	for _, link := range r.links {
		_ = link.Close()
	}
	r.links = nil
}

// serve joins each connection the relay accepts to the server until the listener closes, and
// closes one it accepts while it is cut (Cut). The cut is read with the link's join, under one
// hold of mu, so a Cut either closes the link with the others or finds it refused.
func (r *UnansweredRelay) serve(target string) {
	for {
		client, err := r.listener.Accept()
		if err != nil {
			return
		}
		server, err := net.Dial("tcp", target)
		if err != nil {
			_ = client.Close()
			continue
		}
		r.mu.Lock()
		if r.cut {
			r.mu.Unlock()
			_ = client.Close()
			_ = server.Close()
			continue
		}
		r.links = append(r.links, client, server)
		r.mu.Unlock()
		go r.filter(server, client)
		go r.toClient(client, server)
	}
}

// filter relays what the client sends to the server. It can drop, redirect, or rewrite selected
// publishes, or hold one until released. It passes every other message unchanged.
func (r *UnansweredRelay) filter(server, client net.Conn) {
	defer func() {
		_ = client.Close()
		_ = server.Close()
	}()
	reader := bufio.NewReader(client)
	for {
		line, err := reader.ReadString('\n')
		if err != nil {
			return
		}
		fields := strings.Fields(line)
		// `PUB <subject> [reply] <bytes>` and `HPUB <subject> [reply] <header bytes> <bytes>` are
		// each followed by that many bytes and a CRLF. A line with fewer than three fields is
		// neither, whatever its first word says.
		if len(fields) < 3 || (!strings.EqualFold(fields[0], "PUB") && !strings.EqualFold(fields[0], "HPUB")) {
			if err := r.write(server, line, nil); err != nil {
				return
			}
			if strings.EqualFold(strings.TrimSpace(line), "PING") {
				r.mu.Lock()
				r.pings++
				r.mu.Unlock()
			}
			continue
		}
		size, err := strconv.Atoi(fields[len(fields)-1])
		if err != nil {
			return
		}
		payload := make([]byte, size+2)
		if _, err := io.ReadFull(reader, payload); err != nil {
			return
		}
		dropped, to, release := r.send(fields[1])
		if dropped {
			continue
		}
		if r.rewrite != nil && fields[1] == r.subject {
			var headerSize int
			if strings.EqualFold(fields[0], "HPUB") {
				headerSize, err = strconv.Atoi(fields[len(fields)-2])
				if err != nil || headerSize < 0 || headerSize > size {
					return
				}
			}
			data, ok := r.rewrite(payload[headerSize:size])
			if !ok {
				return
			}
			payload = append(append(payload[:headerSize], data...), '\r', '\n')
			fields[len(fields)-1] = strconv.Itoa(headerSize + len(data))
			line = strings.Join(fields, " ") + "\r\n"
		}
		if to != "" {
			fields[1] = to
			line = strings.Join(fields, " ") + "\r\n"
		}
		if release != nil {
			go func() {
				<-release
				_ = r.write(server, line, payload)
			}()
			continue
		}
		if err := r.write(server, line, payload); err != nil {
			return
		}
	}
}

// toClient relays what the server sends to the client, a protocol message at a time, counting
// each PONG once it is in the client's socket (FlushedSinceDrop). A message the server delivers,
// `MSG <subject> <sid> [reply] <bytes>` or `HMSG <subject> <sid> [reply] <header bytes> <bytes>`,
// is passed on with the payload its header counts, so no payload is read as a PONG; every other
// line is passed on as it is.
func (r *UnansweredRelay) toClient(client, server net.Conn) {
	defer func() {
		_ = client.Close()
		_ = server.Close()
	}()
	reader := bufio.NewReader(server)
	for {
		line, err := reader.ReadString('\n')
		if err != nil {
			return
		}
		fields := strings.Fields(line)
		var payload []byte
		if len(fields) >= 4 && (strings.EqualFold(fields[0], "MSG") || strings.EqualFold(fields[0], "HMSG")) {
			size, err := strconv.Atoi(fields[len(fields)-1])
			if err != nil {
				return
			}
			payload = make([]byte, size+2)
			if _, err := io.ReadFull(reader, payload); err != nil {
				return
			}
		}
		if _, err := io.WriteString(client, line); err != nil {
			return
		}
		if payload != nil {
			if _, err := client.Write(payload); err != nil {
				return
			}
		}
		if strings.EqualFold(strings.TrimSpace(line), "PONG") {
			r.mu.Lock()
			r.pongs++
			r.mu.Unlock()
		}
	}
}
