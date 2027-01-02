package testnats

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"net"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testport"
)

// ConsumerReadUnavailable is the answer of a consumer read (CONSUMER.INFO) that a server refused
// with error code 10008, JetStream temporarily unavailable.
const ConsumerReadUnavailable = `{"type":"io.nats.jetstream.api.v1.consumer_info_response","error":{"code":503,"err_code":10008,"description":"JetStream system temporarily unavailable"}}`

// RespondOn answers each request sent on subject with answer, over conn, from the time it
// returns. It is for tests of the line a 10008 answer writes: with ConsumerReadUnavailable as
// answer, a consumer read that a relay misdirects to subject (UnansweredRelay.Misdirect) is
// answered 10008 in place of the server's answer.
func RespondOn(t testing.TB, conn *natsgo.Conn, subject, answer string) {
	t.Helper()
	if _, err := conn.Subscribe(subject, func(msg *natsgo.Msg) { _ = msg.Respond([]byte(answer)) }); err != nil {
		t.Fatalf("answer %s: %v", subject, err)
	}
	if err := conn.Flush(); err != nil {
		t.Fatalf("flush the answerer of %s: %v", subject, err)
	}
}

// CountOn answers each request sent on subject, over conn, as a server does that still counts the
// messages that wait for a consumer: with the server's answer to the same request on read, in which
// each consumer carries "counting": true. A relay misdirects a consumer read or a list of consumers
// to subject (UnansweredRelay.Misdirect).
func CountOn(t testing.TB, conn *natsgo.Conn, subject, read string) {
	t.Helper()
	ctx := Context(t)
	if _, err := conn.Subscribe(subject, func(msg *natsgo.Msg) {
		answer, err := conn.RequestWithContext(ctx, read, msg.Data)
		if err != nil {
			t.Errorf("read the answer that %s gives: %v", subject, err)
			return
		}
		data, err := stillCounting(answer.Data)
		if err != nil {
			t.Errorf("mark the answer that %s gives: %v", subject, err)
			return
		}
		_ = msg.Respond(data)
	}); err != nil {
		t.Fatalf("answer %s: %v", subject, err)
	}
	if err := conn.Flush(); err != nil {
		t.Fatalf("flush the answerer of %s: %v", subject, err)
	}
}

func stillCounting(answer []byte) ([]byte, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(answer, &fields); err != nil {
		return nil, err
	}
	listed, isList := fields["consumers"]
	if !isList {
		fields["counting"] = json.RawMessage("true")
		return json.Marshal(fields)
	}
	var consumers []map[string]json.RawMessage
	if err := json.Unmarshal(listed, &consumers); err != nil {
		return nil, err
	}
	for _, consumer := range consumers {
		consumer["counting"] = json.RawMessage("true")
	}
	marked, err := json.Marshal(consumers)
	if err != nil {
		return nil, err
	}
	fields["consumers"] = marked
	return json.Marshal(fields)
}

type UnansweredRelay struct {
	subject                   string
	carries                   []byte
	url                       string
	listener                  net.Listener
	rewrite                   func([]byte) ([]byte, bool)
	mu                        sync.Mutex
	pass                      int
	drops                     int
	sends                     int
	to                        string
	links                     []net.Conn
	cut                       bool
	pings, pongs, pingsAtDrop int
	release                   <-chan struct{}
	caught                    chan<- string
	writes                    sync.Mutex
	shift                     func(time.Time) time.Time
	shiftsBuckets             bool
	answersAhead              time.Duration
	overcounts                bool
	overcounted               int
}

func StartUnansweredRelayOn(t testing.TB, target, subject string) *UnansweredRelay {
	t.Helper()
	return startUnansweredRelayOn(t, target, subject, nil, nil)
}

// StartUnansweredSubjectInfoRelayOn acts only on the STREAM.INFO requests on stream that ask for subject:
// a bucket's watch reads the same stream without a filter, at times that no test chooses.
func StartUnansweredSubjectInfoRelayOn(t testing.TB, target, stream, subject string) *UnansweredRelay {
	t.Helper()
	asked, err := json.Marshal(subject)
	if err != nil {
		t.Fatalf("encode the subject %s as a client does: %v", subject, err)
	}
	return startUnansweredRelayOn(t, target, "$JS.API.STREAM.INFO."+stream, append([]byte(`"subjects_filter":`), asked...), nil)
}

// StartPublishRewriteRelayOn relays to target and rewrites each message published to subject, or below
// it where subject ends in ">". Sent, Arm, Misdirect and HoldNext match subject as it is written, so
// they count and hold nothing for a subject that ends in ">".
func StartPublishRewriteRelayOn(t testing.TB, target, subject string, rewrite func([]byte) ([]byte, error)) *UnansweredRelay {
	t.Helper()
	return startUnansweredRelayOn(t, target, subject, nil, func(data []byte) ([]byte, bool) {
		out, err := rewrite(data)
		if err != nil {
			t.Errorf("rewrite NATS publish to %s: %v", subject, err)
			return nil, false
		}
		return out, true
	})
}

func startUnansweredRelayOn(t testing.TB, target, subject string, carries []byte, rewrite func([]byte) ([]byte, bool)) *UnansweredRelay {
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
		carries:  carries,
		url:      relayed.String(),
		listener: listener,
		rewrite:  rewrite,
	}
	t.Cleanup(func() { _ = listener.Close() })
	// A helper that looks into the server of a connection finds it by the address that the connection dialed.
	if behind := ServerAt(target); behind != nil {
		registerServer(relayed.Host, behind)
		t.Cleanup(func() { unregisterServer(relayed.Host) })
	}
	go relay.serve(server.Host)
	return relay
}

func (r *UnansweredRelay) URL() string { return r.url }

func (r *UnansweredRelay) Subject() string { return r.subject }

func (r *UnansweredRelay) Arm(drops int) {
	r.PassThenDrop(0, drops)
}

func (r *UnansweredRelay) PassThenDrop(pass, drops int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.pass = pass
	r.drops = drops
	r.sends = 0
	r.to = ""
}

// DropCarrying has the relay drop the next drops requests whose payload holds text. It counts, passes and holds only
// such requests from then on, like a relay of StartUnansweredSubjectInfoRelayOn.
func (r *UnansweredRelay) DropCarrying(text string, drops int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.carries = []byte(text)
	r.pass = 0
	r.drops = drops
	r.sends = 0
	r.to = ""
}

func (r *UnansweredRelay) Misdirect(pass, count int, target string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.pass = pass
	r.drops = count
	r.sends = 0
	r.to = target
}

func (r *UnansweredRelay) Sent() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.sends
}

// OvercountPending has the relay raise each pending count of a consumer that the server gives, in the answer to its
// create and in each delivery, for as long as over is set. nats.go ends a KV watch's first read by that count
// (jetstream/kv.go, WatchFiltered), so such a watch gets its entries and no end marker.
func (r *UnansweredRelay) OvercountPending(over bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.overcounts = over
}

func (r *UnansweredRelay) Overcounted() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.overcounted
}

func (r *UnansweredRelay) overcount(line string, payload []byte) (string, []byte) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.overcounts {
		return line, payload
	}
	const more = "1000"
	fields := strings.Fields(line)
	if tokens := strings.Split(fields[3], "."); len(tokens) >= 9 && strings.HasPrefix(fields[3], "$JS.ACK.") {
		pending := 8
		if len(tokens) > 9 {
			pending = 10
		}
		tokens[pending] = more + tokens[pending]
		fields[3] = strings.Join(tokens, ".")
		r.overcounted++
	}
	payload = bytes.ReplaceAll(payload, []byte(`"num_pending":`), []byte(`"num_pending":`+more))
	fields[len(fields)-1] = strconv.Itoa(len(payload) - len("\r\n"))
	return strings.Join(fields, " ") + "\r\n", payload
}

func (r *UnansweredRelay) HoldNext(release <-chan struct{}) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.holdNextLocked(release, nil)
}

// HoldNextCaught holds the next message as HoldNext does. Once the relay holds it, the channel gives the message's
// reply address, or "" for a message that asks for no reply, so a test can answer the request while the message waits.
func (r *UnansweredRelay) HoldNextCaught(release <-chan struct{}) <-chan string {
	caught := make(chan string, 1)
	r.mu.Lock()
	defer r.mu.Unlock()
	r.holdNextLocked(release, caught)
	return caught
}

func (r *UnansweredRelay) holdNextLocked(release <-chan struct{}, caught chan<- string) {
	r.pass = 0
	r.drops = 0
	r.sends = 0
	r.to = ""
	r.release = release
	r.caught = caught
}

func (r *UnansweredRelay) rewrites(subject string) bool {
	prefix, wild := strings.CutSuffix(r.subject, ">")
	return r.rewrite != nil && (subject == r.subject || wild && strings.HasPrefix(subject, prefix))
}

func (r *UnansweredRelay) send(subject string, payload []byte) (dropped bool, to string, release <-chan struct{}, caught chan<- string) {
	if subject != r.subject {
		return false, "", nil, nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if !bytes.Contains(payload, r.carries) {
		return false, "", nil, nil
	}
	r.sends++
	if r.pass > 0 {
		r.pass--
		return false, "", nil, nil
	}
	if r.drops > 0 {
		r.drops--
		if r.to != "" {
			return false, r.to, nil, nil
		}
		r.pingsAtDrop = r.pings
		return true, "", nil, nil
	}
	if r.release == nil {
		return false, "", nil, nil
	}
	release, r.release = r.release, nil
	caught, r.caught = r.caught, nil
	return false, "", release, caught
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
		dropped, to, release, caught := r.send(fields[1], payload)
		if dropped {
			continue
		}
		if r.rewrites(fields[1]) {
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
			if caught != nil {
				caught <- replyOf(fields)
			}
			continue
		}
		if err := r.write(server, line, payload); err != nil {
			return
		}
	}
}

// replyOf is the reply address of a PUB or HPUB line's fields, or "" where the message asks for no reply.
func replyOf(fields []string) string {
	sizes := 1
	if strings.EqualFold(fields[0], "HPUB") {
		sizes = 2
	}
	if len(fields) != 3+sizes {
		return ""
	}
	return fields[2]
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
			line, payload = r.overcount(r.shifted(line, payload))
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
