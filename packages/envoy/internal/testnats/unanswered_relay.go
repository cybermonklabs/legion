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

	"github.com/sjawhar/envoy/internal/testport"
)

type UnansweredRelay struct {
	subject                   string
	url                       string
	listener                  net.Listener
	rewrite                   func([]byte) ([]byte, bool)
	mu                        sync.Mutex
	pass                      int
	drops                     int
	sends                     int
	to                        string
	inboxes                   map[string]struct{}
	links                     []net.Conn
	cut                       bool
	pings, pongs, pingsAtDrop int
	release                   <-chan struct{}
	writes                    sync.Mutex
}

func StartUnansweredRelayOn(t testing.TB, target, subject string) *UnansweredRelay {
	t.Helper()
	return startUnansweredRelayOn(t, target, subject, nil)
}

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
	listener, err := testport.ListenLoopback()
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

func (r *UnansweredRelay) URL() string { return r.url }

func (r *UnansweredRelay) Subject() string { return r.subject }

func (r *UnansweredRelay) Arm(drops int) {
	r.PassThenDrop(0, drops)
}

// ArmOwnInbox is Arm for a request that waits on a reply inbox of its own, as each of bus.Client's
// requests does: from now it counts, and drops the next drops of, only the sends of the subject
// whose reply subject the client subscribed, by that very subject, since this call, and relays
// every other send of the subject uncounted. nats.go's own requests, a JetStream context's among
// them, wait on one wildcard subscription the connection shares and never subscribe their reply
// subject alone, so such a request the client makes in the background on the same subject (its
// periodic read of the stream's subjects shares the subject of a stream read) neither takes the
// drop nor counts as the call's send. A later call that counts from itself counts every send of
// the subject again.
func (r *UnansweredRelay) ArmOwnInbox(drops int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.armLocked(0, drops, "", map[string]struct{}{})
}

func (r *UnansweredRelay) PassThenDrop(pass, drops int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.armLocked(pass, drops, "", nil)
}

func (r *UnansweredRelay) Misdirect(pass, count int, target string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.armLocked(pass, count, target, nil)
}

func (r *UnansweredRelay) Sent() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.sends
}

func (r *UnansweredRelay) counts() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.inboxes != nil {
		return "requests of " + r.subject + " on a reply inbox of their own"
	}
	return "sends of " + r.subject
}

func (r *UnansweredRelay) HoldNext(release <-chan struct{}) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.armLocked(0, 0, "", nil)
	r.release = release
}

// armLocked counts the sends of the subject from now, lets the next pass of them through, then
// drops the drops after them, or, where to is not empty, sends them to that subject instead. A nil
// inboxes counts every send; an empty one counts only the sends whose reply inbox the client
// subscribes from now (subscribed).
func (r *UnansweredRelay) armLocked(pass, drops int, to string, inboxes map[string]struct{}) {
	r.pass = pass
	r.drops = drops
	r.sends = 0
	r.to = to
	r.inboxes = inboxes
}

func (r *UnansweredRelay) subscribed(subject string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.inboxes != nil {
		r.inboxes[subject] = struct{}{}
	}
}

func (r *UnansweredRelay) send(subject, reply string) (dropped bool, to string, release <-chan struct{}) {
	if subject != r.subject {
		return false, "", nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, own := r.inboxes[reply]; r.inboxes != nil && !own {
		return false, "", nil
	}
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

func (r *UnansweredRelay) write(server net.Conn, line string, payload []byte) error {
	r.writes.Lock()
	defer r.writes.Unlock()
	if _, err := io.WriteString(server, line); err != nil {
		return err
	}
	_, err := server.Write(payload)
	return err
}

func (r *UnansweredRelay) FlushedSinceDrop() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.pongs > r.pingsAtDrop
}

func (r *UnansweredRelay) Drop() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.dropLocked()
}

func (r *UnansweredRelay) Cut() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.cut = true
	r.dropLocked()
}

func (r *UnansweredRelay) Restore() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.cut = false
}

func (r *UnansweredRelay) dropLocked() {
	for _, link := range r.links {
		_ = link.Close()
	}
	r.links = nil
}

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
		if len(fields) < 3 || (!strings.EqualFold(fields[0], "PUB") && !strings.EqualFold(fields[0], "HPUB")) {
			if len(fields) >= 3 && strings.EqualFold(fields[0], "SUB") {
				r.subscribed(fields[1])
			}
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
		dropped, to, release := r.send(fields[1], replyOf(fields))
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

func replyOf(fields []string) string {
	if (strings.EqualFold(fields[0], "PUB") && len(fields) == 4) || (strings.EqualFold(fields[0], "HPUB") && len(fields) == 5) {
		return fields[2]
	}
	return ""
}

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
