package main

import (
	"bufio"
	"bytes"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testnats"
)

type senderTestConn struct {
	net.Conn
	write func([]byte) (int, error)
}

func (c senderTestConn) Write(b []byte) (int, error) { return c.write(b) }

func TestThePublisherCloseWaitsForAnAcknowledgedWrite(t *testing.T) {
	t.Parallel()
	_, uri := testnats.Start(t)
	observer := testnats.Connect(t, uri)
	js, err := observer.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := js.AddStream(&nats.StreamConfig{Name: "COMPLETION", Subjects: []string{"merge.writes.held"}, Storage: nats.MemoryStorage}); err != nil {
		t.Fatal(err)
	}
	answers := make(chan *nats.Msg, 8)
	if _, err := observer.ChanSubscribe("_INBOX.>", answers); err != nil {
		t.Fatal(err)
	}
	if err := observer.FlushTimeout(30 * time.Second); err != nil {
		t.Fatal(err)
	}
	held := &senderHeldDialer{hold: []byte("merge.writes.held"), started: make(chan struct{}), release: make(chan struct{}), afterWrite: true}
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(held.release) }) }
	publish, lastSent, closePublisher, err := jetStreamPublisher(uri, nats.SetCustomDialer(held))
	if err != nil {
		t.Fatal(err)
	}
	defer closePublisher()
	defer release()
	held.awaitReader(t)
	future, err := publish(&nats.Msg{Subject: "merge.writes.held", Data: []byte("held")})
	if err != nil {
		t.Fatal(err)
	}
	select {
	case answer := <-answers:
		var ack nats.PubAck
		if err := json.Unmarshal(answer.Data, &ack); err != nil || ack.Stream != "COMPLETION" || ack.Sequence != 1 {
			t.Fatalf("the stream answered %q, %v", answer.Data, err)
		}
	case err := <-future.Err():
		t.Fatal(err)
	case <-time.After(30 * time.Second):
		t.Fatal("the stream did not answer the held publication")
	}
	select {
	case <-held.started:
	case <-time.After(30 * time.Second):
		t.Fatal("the acknowledged publication never paused before Write returned")
	}
	if at := lastSent(); at != nil {
		t.Errorf("an acknowledged publication whose Write has not returned was timed at %v", at)
	}
	closing := make(chan struct{})
	closed := make(chan *time.Time, 1)
	go func() {
		close(closing)
		closePublisher()
		closed <- lastSent()
	}()
	<-closing
	released := time.Now()
	release()
	var at *time.Time
	select {
	case at = <-closed:
	case <-time.After(30 * time.Second):
		t.Fatal("publisher close did not finish after Write was released")
	}
	held.mu.Lock()
	transport := held.written
	held.mu.Unlock()
	if at == nil || at.Before(released) || at.Before(transport) || at.After(time.Now()) {
		t.Errorf("the joined publication was timed at %v, want its completed Write at or after %s (transport %s)",
			at, released.Format(time.RFC3339Nano), transport.Format(time.RFC3339Nano))
	}
	stored, err := js.GetMsg("COMPLETION", 1)
	if err != nil || string(stored.Data) != "held" {
		t.Fatalf("the acknowledged stream message is %+v, %v; want the held publication", stored, err)
	}
}

func TestTheTraceTimesEachCompletedPublicationWriteAlone(t *testing.T) {
	t.Parallel()
	trace := &publicationTrace{}
	conn := &publicationConn{Conn: senderTestConn{write: func(b []byte) (int, error) { return len(b), nil }}, trace: trace}
	write := func(text string) {
		t.Helper()
		if _, err := conn.Write([]byte(text)); err != nil {
			t.Fatal(err)
		}
	}
	write("CONNECT {}\r\nPING\r\nSUB _INBOX.x 1\r\nPU")
	write("B merge.a 3\r\na")
	write("bc\r")
	if got := trace.lastSent(); got != nil {
		t.Fatalf("control lines and an unfinished publication were timed at %v", got)
	}
	before := time.Now()
	write("\nHPUB merge.b reply 12 15\r\nNATS/1.0\r\n\r\nxyz\r\nPING\r\n")
	batched := trace.lastSent()
	if batched == nil || batched.Before(before) || batched.After(time.Now()) {
		t.Fatalf("a batch of a finished PUB and a whole HPUB was timed at %v, want a write completion at or after %s", batched, before.Format(time.RFC3339Nano))
	}
	write("PONG\r\n")
	if got := trace.lastSent(); got == nil || !got.Equal(*batched) {
		t.Errorf("a PONG moved the last publication from %v to %v", batched, got)
	}

	short := "PUB merge.c 1\r\nz\r\n"
	conn.Conn = senderTestConn{write: func([]byte) (int, error) { return len(short), io.ErrUnexpectedEOF }}
	partial := time.Now()
	if _, err := conn.Write([]byte(short + "PUB merge.d 4\r\nno")); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("the partial write answered %v, want %v", err, io.ErrUnexpectedEOF)
	}
	written := trace.lastSent()
	if written == nil || written.Before(partial) {
		t.Errorf("a partly written batch timed its complete first publication at %v, want at or after %s", written, partial.Format(time.RFC3339Nano))
	}
	conn.Conn = senderTestConn{write: func([]byte) (int, error) { return 0, io.ErrClosedPipe }}
	if _, err := conn.Write([]byte("PUB merge.e 1\r\nx\r\n")); !errors.Is(err, io.ErrClosedPipe) {
		t.Fatalf("the refused write answered %v, want %v", err, io.ErrClosedPipe)
	}
	if got := trace.lastSent(); got == nil || !got.Equal(*written) {
		t.Errorf("a refused publication moved the last publication from %v to %v", written, got)
	}
}

func TestTheTraceReadsMaskedWebSocketDataFramesAndSkipsControlFrames(t *testing.T) {
	t.Parallel()
	trace := &publicationTrace{}
	conn := &publicationConn{Conn: senderTestConn{write: func(b []byte) (int, error) { return len(b), nil }}, trace: trace, websocket: true}
	frame := func(op byte, payload string) []byte {
		mask := []byte{0x13, 0x42, 0x01, 0xff}
		out := []byte{0x80 | op, 0x80 | byte(len(payload)), mask[0], mask[1], mask[2], mask[3]}
		for i := range payload {
			out = append(out, payload[i]^mask[i%4])
		}
		return out
	}
	wire := []byte("GET /?x=1 HTTP/1.1\r\nHost: nats.example\r\nUpgrade: websocket\r\n\r\n")
	wire = append(wire, frame(2, "PUB merge.ws 3\r\na")...)
	wire = append(wire, frame(9, "PUB merge.ping 1\r\nx\r\n")...)
	wire = append(wire, frame(0, "bc\r\n")...)
	for _, b := range wire[:len(wire)-1] {
		if _, err := conn.Write([]byte{b}); err != nil {
			t.Fatal(err)
		}
	}
	if got := trace.lastSent(); got != nil {
		t.Fatalf("an unfinished data frame or a ping frame's payload was timed at %v", got)
	}
	before := time.Now()
	if _, err := conn.Write(wire[len(wire)-1:]); err != nil {
		t.Fatal(err)
	}
	if got := trace.lastSent(); got == nil || got.Before(before) {
		t.Errorf("the frame that finished the publication was timed at %v, want at or after %s", got, before.Format(time.RFC3339Nano))
	}
}

// senderHeldDialer's connection holds the write of a publication until release or the write's deadline.
// With afterWrite the server already has the publication, and started closes once the client's reader has a PING to answer, which needs the lock that the held write keeps.
type senderHeldDialer struct {
	hold       []byte
	started    chan struct{}
	once       sync.Once
	release    chan struct{}
	afterWrite bool
	reads      atomic.Int32
	mu         sync.Mutex
	written    time.Time
}

// awaitReader returns once the client's reader waits for the server's bytes. The reader takes the connection's lock once when it starts, so a write that is held before that keeps it from ever reading.
// Call it after the connect, whose own reads have returned by then.
func (d *senderHeldDialer) awaitReader(t *testing.T) {
	t.Helper()
	for end := time.Now().Add(30 * time.Second); d.reads.Load() == 0; time.Sleep(time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("the publisher's reader never read from its connection")
		}
	}
}

type senderHeldConn struct {
	senderTestConn
	dialer *senderHeldDialer
	limit  time.Duration
	ping   atomic.Bool
}

func (c *senderHeldConn) SetWriteDeadline(at time.Time) error {
	c.limit = 0
	if !at.IsZero() {
		c.limit = time.Until(at)
	}
	return c.senderTestConn.SetWriteDeadline(at)
}

// hold counts the write's deadline from started, so that a slow machine cannot end the write before the PING meets it.
func (c *senderHeldConn) hold() error {
	select {
	case <-c.dialer.release:
		return nil
	case <-c.dialer.started:
	}
	var expired <-chan time.Time
	if c.limit > 0 {
		expired = time.After(c.limit)
	}
	select {
	case <-c.dialer.release:
		return nil
	case <-expired:
		return os.ErrDeadlineExceeded
	}
}

// Read puts the PING in front of the server's answer to the held publication: the server sends its own two seconds into a connection, which meets the held write on a slow machine alone.
func (c *senderHeldConn) Read(b []byte) (int, error) {
	c.dialer.reads.Add(1)
	n, err := c.senderTestConn.Read(b)
	c.dialer.reads.Add(-1)
	if n > 0 && c.ping.CompareAndSwap(true, false) {
		n = copy(b, append([]byte("PING\r\n"), b[:n]...))
		c.dialer.once.Do(func() { close(c.dialer.started) })
	}
	return n, err
}

func (d *senderHeldDialer) Dial(network, address string) (net.Conn, error) {
	conn, err := net.Dial(network, address)
	if err != nil {
		return nil, err
	}
	held := &senderHeldConn{dialer: d}
	held.senderTestConn = senderTestConn{Conn: conn, write: func(b []byte) (int, error) {
		matches := bytes.Contains(b, d.hold)
		if matches && !d.afterWrite {
			d.once.Do(func() { close(d.started) })
			if err := held.hold(); err != nil {
				return 0, err
			}
		}
		held.ping.Store(matches && d.afterWrite)
		n, err := conn.Write(b)
		if err == nil && matches && d.afterWrite {
			err = held.hold()
		}
		if err == nil && n == len(b) && bytes.Contains(b, []byte("PUB ")) {
			d.mu.Lock()
			d.written = time.Now()
			d.mu.Unlock()
		}
		return n, err
	}}
	return held, nil
}

// The publisher's own connection stands between the client and the transport: were the write's deadline lost there, a server that takes nothing would keep the close for ever.
func TestThePublisherCloseEndsAtTheHeldWritesDeadline(t *testing.T) {
	t.Parallel()
	_, uri := testnats.Start(t)
	js, err := testnats.Connect(t, uri).JetStream()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := js.AddStream(&nats.StreamConfig{Name: "DEADLINE", Subjects: []string{"merge.writes.held"}, Storage: nats.MemoryStorage}); err != nil {
		t.Fatal(err)
	}
	held := &senderHeldDialer{hold: []byte("merge.writes.held"), started: make(chan struct{}), release: make(chan struct{}), afterWrite: true}
	publish, _, closePublisher, err := jetStreamPublisher(uri, nats.SetCustomDialer(held), nats.FlusherTimeout(2*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	defer closePublisher()
	defer close(held.release)
	held.awaitReader(t)
	if _, err := publish(&nats.Msg{Subject: "merge.writes.held", Data: []byte("held")}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-held.started:
	case <-time.After(30 * time.Second):
		t.Fatal("no PING met the held write")
	}
	closed := make(chan struct{})
	go func() {
		closePublisher()
		close(closed)
	}()
	select {
	case <-closed:
	case <-time.After(30 * time.Second):
		t.Fatal("the publisher's close waits 30 s for a write whose deadline is 2 s")
	}
}

func TestTheDriversLastSentIsTheLastAcceptedPublicationsWrite(t *testing.T) {
	t.Parallel()
	_, uri := testnats.Start(t)
	observer := testnats.Connect(t, uri)
	js, err := observer.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := js.AddStream(&nats.StreamConfig{Name: "MERGE_WRITES", Subjects: []string{"merge.writes.>"}, Storage: nats.MemoryStorage}); err != nil {
		t.Fatal(err)
	}
	held := &senderHeldDialer{hold: []byte("merge.writes.last"), started: make(chan struct{}), release: make(chan struct{})}
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(held.release) }) }
	connected := make(chan *nats.Conn, 1)
	publish, lastSent, closeNATS, err := jetStreamPublisher(uri, nats.SetCustomDialer(held), nats.ConnectHandler(func(nc *nats.Conn) { connected <- nc }))
	if err != nil {
		t.Fatal(err)
	}
	defer closeNATS()
	defer release()
	var publisher *nats.Conn
	select {
	case publisher = <-connected:
	case <-time.After(30 * time.Second):
		t.Fatal("the publisher connection callback did not finish")
	}
	send := func(name string) nats.PubAckFuture {
		t.Helper()
		future, err := publish(&nats.Msg{Subject: "merge.writes." + name, Data: []byte(name)})
		if err != nil {
			t.Fatal(err)
		}
		return future
	}
	await := func(future nats.PubAckFuture) {
		t.Helper()
		select {
		case <-future.Ok():
		case err := <-future.Err():
			t.Fatal(err)
		case <-time.After(30 * time.Second):
			t.Fatal("the stream did not answer the publication")
		}
		if _, err := publisher.Buffered(); err != nil {
			t.Fatal(err)
		}
	}
	await(send("first"))
	first := lastSent()
	await(send("second"))
	second := lastSent()
	if first == nil || second == nil || !second.After(*first) {
		t.Fatalf("the first publication was written at %v and the second at %v, want the second later", first, second)
	}
	last := send("last")
	select {
	case <-held.started:
	case <-time.After(30 * time.Second):
		t.Fatal("the last publication never reached the transport")
	}
	if got := lastSent(); got == nil || !got.Equal(*second) {
		t.Errorf("a publication held before its transport write moved last_sent from %v to %v", second, got)
	}
	released := time.Now()
	release()
	await(last)
	final := lastSent()
	held.mu.Lock()
	transport := held.written
	held.mu.Unlock()
	switch {
	case final == nil || !final.After(*second):
		t.Fatalf("the delayed publication's write is %v, want it after the second publication's %v", final, second)
	case final.Before(released):
		t.Errorf("the delayed publication was timed at %v, before its transport write was let through at %s", final, released.Format(time.RFC3339Nano))
	case final.Before(transport):
		t.Errorf("last_sent %v is before the transport's own last write %s", final, transport.Format(time.RFC3339Nano))
	}
	info, err := js.StreamInfo("MERGE_WRITES")
	if err != nil || info.State.Msgs != 3 {
		t.Fatalf("the stream holds %+v, %v; want the three publications", info, err)
	}
	stored, err := js.GetMsg("MERGE_WRITES", 3)
	if err != nil || string(stored.Data) != "last" {
		t.Fatalf("the stream's third message is %+v, %v; want the delayed one", stored, err)
	}
	closeNATS()
	if _, err := publish(&nats.Msg{Subject: "merge.writes.refused", Data: []byte("refused")}); err == nil {
		t.Fatal("a closed publisher took another publication")
	}
	if got := lastSent(); got == nil || !got.Equal(*final) {
		t.Errorf("a refused publication moved last_sent from %v to %v", final, got)
	}
}

func natsWebSocketProxy(upstream string) http.Handler {
	upgrader := websocket.Upgrader{}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		socket, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer func() { _ = socket.Close() }()
		server, err := net.Dial("tcp", upstream)
		if err != nil {
			return
		}
		defer func() { _ = server.Close() }()
		go func() {
			defer func() { _ = server.Close() }()
			for {
				_, reader, err := socket.NextReader()
				if err != nil {
					return
				}
				if _, err := io.Copy(server, reader); err != nil {
					return
				}
			}
		}()
		buf := make([]byte, 32<<10)
		for {
			n, err := server.Read(buf)
			if n > 0 {
				if err := socket.WriteMessage(websocket.BinaryMessage, buf[:n]); err != nil {
					return
				}
			}
			if err != nil {
				return
			}
		}
	})
}

func natsInfoOfferingTLS(line []byte) ([]byte, error) {
	rest, ok := bytes.CutPrefix(line, []byte("INFO "))
	if !ok {
		return nil, errors.New("the server's first line is no INFO")
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(bytes.TrimSpace(rest), &fields); err != nil {
		return nil, err
	}
	fields["tls_available"] = json.RawMessage("true")
	encoded, err := json.Marshal(fields)
	if err != nil {
		return nil, err
	}
	return append(append([]byte("INFO "), encoded...), '\r', '\n'), nil
}

func natsTLSProxy(t *testing.T, upstream string, config *tls.Config) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	go func() {
		for {
			client, err := listener.Accept()
			if err != nil {
				return
			}
			go func() {
				defer func() { _ = client.Close() }()
				server, err := net.Dial("tcp", upstream)
				if err != nil {
					return
				}
				defer func() { _ = server.Close() }()
				reader := bufio.NewReader(server)
				line, err := reader.ReadBytes('\n')
				if err != nil {
					return
				}
				offered, err := natsInfoOfferingTLS(line)
				if err != nil {
					return
				}
				if _, err := client.Write(offered); err != nil {
					return
				}
				secured := tls.Server(client, config)
				if err := secured.Handshake(); err != nil {
					return
				}
				go func() {
					_, _ = io.Copy(server, secured)
					_ = server.Close()
				}()
				_, _ = io.Copy(secured, reader)
			}()
		}
	}()
	return listener.Addr().String()
}

func TestThePublisherKeepsEveryServerURLSchemeAndItsCertificateCheck(t *testing.T) {
	t.Parallel()
	_, uri := testnats.Start(t)
	upstream := strings.TrimPrefix(uri, "nats://")
	observer := testnats.Connect(t, uri)
	js, err := observer.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := js.AddStream(&nats.StreamConfig{Name: "TRANSPORT", Subjects: []string{"transport.>"}, Storage: nats.MemoryStorage}); err != nil {
		t.Fatal(err)
	}
	plain := httptest.NewServer(natsWebSocketProxy(upstream))
	defer plain.Close()
	secured := httptest.NewTLSServer(natsWebSocketProxy(upstream))
	defer secured.Close()
	roots := x509.NewCertPool()
	roots.AddCert(secured.Certificate())
	trusted := func() []nats.Option {
		return []nats.Option{nats.Secure(&tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12})}
	}
	for _, scheme := range []struct {
		name     string
		endpoint string
		options  []nats.Option
	}{
		{"nats", uri, nil},
		{"tls", "tls://" + natsTLSProxy(t, upstream, secured.TLS.Clone()), trusted()},
		{"ws", "ws://" + plain.Listener.Addr().String(), nil},
		{"wss", "wss://" + secured.Listener.Addr().String(), trusted()},
	} {
		t.Run(scheme.name, func(t *testing.T) {
			publish, lastSent, closePublisher, err := jetStreamPublisher(scheme.endpoint, scheme.options...)
			if err != nil {
				t.Fatalf("connect to %s: %v", scheme.endpoint, err)
			}
			defer closePublisher()
			before := time.Now()
			future, err := publish(&nats.Msg{Subject: "transport." + scheme.name, Data: []byte(scheme.name)})
			if err != nil {
				t.Fatal(err)
			}
			var ack *nats.PubAck
			select {
			case ack = <-future.Ok():
			case err := <-future.Err():
				t.Fatalf("the stream refused the %s publication: %v", scheme.name, err)
			case <-time.After(30 * time.Second):
				t.Fatalf("the stream did not answer the %s publication", scheme.name)
			}
			closePublisher()
			at := lastSent()
			if ack.Stream != "TRANSPORT" || at == nil || at.Before(before) || at.After(time.Now()) {
				t.Errorf("%s: the stream answered %+v and the publication was written at %v, want it stored and written at or after %s",
					scheme.name, ack, at, before.Format(time.RFC3339Nano))
			}
			if scheme.options == nil {
				return
			}
			_, _, closeUntrusted, err := jetStreamPublisher(scheme.endpoint)
			if err == nil {
				closeUntrusted()
				t.Errorf("%s: the publisher connected with the certificate checked against no trusted root", scheme.name)
			}
		})
	}
}

func TestThePublisherRefusesMalformedServerPrefacesWithoutWritingPlaintext(t *testing.T) {
	t.Parallel()
	for _, preface := range []string{"PONG\r\n", "INFO invalid-json\r\n", "INFO null\r\n"} {
		t.Run(strings.TrimSpace(preface), func(t *testing.T) {
			for _, scheme := range []string{"nats", "tls"} {
				t.Run(scheme, func(t *testing.T) {
					listener, err := net.Listen("tcp", "127.0.0.1:0")
					if err != nil {
						t.Fatal(err)
					}
					defer func() { _ = listener.Close() }()
					written := make(chan int, 1)
					go func() {
						conn, err := listener.Accept()
						if err != nil {
							return
						}
						defer func() { _ = conn.Close() }()
						_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
						if _, err := io.WriteString(conn, preface); err != nil {
							written <- 0
							return
						}
						var b [512]byte
						n, _ := conn.Read(b[:])
						written <- n
					}()
					_, _, closePublisher, err := jetStreamPublisher(scheme+"://"+listener.Addr().String(), nats.Secure(&tls.Config{MinVersion: tls.VersionTLS12}))
					if err == nil {
						closePublisher()
						t.Fatal("the publisher connected after a malformed server preface")
					}
					select {
					case n := <-written:
						if n != 0 {
							t.Errorf("the publisher wrote %d bytes after malformed %q", n, preface)
						}
					case <-time.After(10 * time.Second):
						t.Fatal("the publisher did not close the malformed connection")
					}
				})
			}
		})
	}
}

func TestControlWithoutTheWaitForTheReader(t *testing.T) {
	t.Parallel()
	_, uri := testnats.Start(t)
	observer := testnats.Connect(t, uri)
	js, err := observer.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := js.AddStream(&nats.StreamConfig{Name: "COMPLETION", Subjects: []string{"merge.writes.held"}, Storage: nats.MemoryStorage}); err != nil {
		t.Fatal(err)
	}
	answers := make(chan *nats.Msg, 8)
	if _, err := observer.ChanSubscribe("_INBOX.>", answers); err != nil {
		t.Fatal(err)
	}
	if err := observer.FlushTimeout(30 * time.Second); err != nil {
		t.Fatal(err)
	}
	held := &senderHeldDialer{hold: []byte("merge.writes.held"), started: make(chan struct{}), release: make(chan struct{}), afterWrite: true}
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(held.release) }) }
	publish, lastSent, closePublisher, err := jetStreamPublisher(uri, nats.SetCustomDialer(held))
	if err != nil {
		t.Fatal(err)
	}
	defer closePublisher()
	defer release()
	future, err := publish(&nats.Msg{Subject: "merge.writes.held", Data: []byte("held")})
	if err != nil {
		t.Fatal(err)
	}
	select {
	case answer := <-answers:
		var ack nats.PubAck
		if err := json.Unmarshal(answer.Data, &ack); err != nil || ack.Stream != "COMPLETION" || ack.Sequence != 1 {
			t.Fatalf("the stream answered %q, %v", answer.Data, err)
		}
	case err := <-future.Err():
		t.Fatal(err)
	case <-time.After(30 * time.Second):
		t.Fatal("the stream did not answer the held publication")
	}
	select {
	case <-held.started:
	case <-time.After(30 * time.Second):
		t.Fatal("the acknowledged publication never paused before Write returned")
	}
	if at := lastSent(); at != nil {
		t.Errorf("an acknowledged publication whose Write has not returned was timed at %v", at)
	}
	closing := make(chan struct{})
	closed := make(chan *time.Time, 1)
	go func() {
		close(closing)
		closePublisher()
		closed <- lastSent()
	}()
	<-closing
	released := time.Now()
	release()
	var at *time.Time
	select {
	case at = <-closed:
	case <-time.After(30 * time.Second):
		t.Fatal("publisher close did not finish after Write was released")
	}
	held.mu.Lock()
	transport := held.written
	held.mu.Unlock()
	if at == nil || at.Before(released) || at.Before(transport) || at.After(time.Now()) {
		t.Errorf("the joined publication was timed at %v, want its completed Write at or after %s (transport %s)",
			at, released.Format(time.RFC3339Nano), transport.Format(time.RFC3339Nano))
	}
	stored, err := js.GetMsg("COMPLETION", 1)
	if err != nil || string(stored.Data) != "held" {
		t.Fatalf("the acknowledged stream message is %+v, %v; want the held publication", stored, err)
	}
}
