//go:build storeaudit

package instrument_test

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const answerWait = time.Minute

var (
	errDialRefused  = errors.New("the test refuses the dial")
	errWriteRefused = errors.New("the test refuses the write")
)

type publicationSelection struct {
	conn    *nats.Conn
	subject string
	caller  string
	status  nats.Status
	receipt *atomic.Pointer[net.Conn]
}

type publicationDialer struct {
	refuseDials, refuseWrites atomic.Bool

	mu         sync.Mutex
	sockets    []net.Conn
	selections []publicationSelection
}

type publicationSocket struct {
	net.Conn
	dialer *publicationDialer
}

func (s *publicationSocket) Write(data []byte) (int, error) {
	if s.dialer.refuseWrites.Load() {
		return 0, errWriteRefused
	}
	return s.Conn.Write(data)
}

func (d *publicationDialer) Dial(network, address string) (net.Conn, error) {
	if d.refuseDials.Load() {
		return nil, errDialRefused
	}
	conn, err := net.DialTimeout(network, address, answerWait)
	if err != nil {
		return nil, err
	}
	socket := &publicationSocket{Conn: conn, dialer: d}
	d.mu.Lock()
	defer d.mu.Unlock()
	d.sockets = append(d.sockets, socket)
	return socket, nil
}

func (d *publicationDialer) ObservePublications() func(*nats.Conn, string) *atomic.Pointer[net.Conn] {
	return func(conn *nats.Conn, subject string) *atomic.Pointer[net.Conn] {
		held := publicationSelection{conn: conn, subject: subject, caller: selectingEntry(), status: conn.Status(), receipt: new(atomic.Pointer[net.Conn])}
		d.mu.Lock()
		defer d.mu.Unlock()
		d.selections = append(d.selections, held)
		return held.receipt
	}
}

func selectingEntry() string {
	pcs := make([]uintptr, 32)
	frames := runtime.CallersFrames(pcs[:runtime.Callers(1, pcs)])
	for selected := false; ; {
		frame, more := frames.Next()
		if selected {
			return fmt.Sprintf("%s %s:%d", frame.Function[strings.LastIndexByte(frame.Function, '.')+1:], frame.File, frame.Line)
		}
		if !more {
			return ""
		}
		selected = strings.HasSuffix(frame.Function, ".storeauditSelect")
	}
}

func (d *publicationDialer) socket(i int) net.Conn {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.sockets[i]
}

func (d *publicationDialer) selected() []publicationSelection {
	d.mu.Lock()
	defer d.mu.Unlock()
	selections := d.selections
	d.selections = nil
	return selections
}

func (d *publicationDialer) requireSocket(t *testing.T, receipt *atomic.Pointer[net.Conn], i int) {
	t.Helper()
	socket := receipt.Load()
	if socket == nil {
		t.Fatal("a queued publication has an empty receipt")
	}
	if *socket != d.socket(i) {
		t.Fatalf("the receipt holds %T %v, want the dialer's socket %d", *socket, *socket, i)
	}
}

func observedConnection(t *testing.T, url string, options ...nats.Option) (*nats.Conn, *publicationDialer) {
	t.Helper()
	dialer := &publicationDialer{}
	conn, err := nats.Connect(url, append([]nats.Option{nats.SetCustomDialer(dialer), nats.Timeout(answerWait)}, options...)...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(conn.Close)
	return conn, dialer
}

func publishedReceipt(t *testing.T, conn *nats.Conn, dialer *publicationDialer) *atomic.Pointer[net.Conn] {
	t.Helper()
	if err := conn.Publish("published", nil); err != nil {
		t.Fatal(err)
	}
	selections := dialer.selected()
	if len(selections) != 1 {
		t.Fatalf("one publication made %d selections", len(selections))
	}
	return selections[0].receipt
}

type enteredContext struct {
	context.Context
	once  sync.Once
	enter func()
}

func (c *enteredContext) Err() error {
	c.once.Do(c.enter)
	return c.Context.Err()
}

func (c *enteredContext) Done() <-chan struct{} {
	c.once.Do(c.enter)
	return c.Context.Done()
}

type nativeEntry struct {
	name, position string
	usesContext    bool
	call           func(ctx context.Context, conn *nats.Conn, subject string) error
}

func message(subject string) *nats.Msg {
	return &nats.Msg{Subject: subject, Header: nats.Header{"Kept": {"yes"}}}
}

var nativeEntries = []nativeEntry{
	{"Publish", "nats.go:4715", false, func(_ context.Context, conn *nats.Conn, subject string) error {
		return conn.Publish(subject, nil)
	}},
	{"PublishMsg", "nats.go:4877", false, func(_ context.Context, conn *nats.Conn, subject string) error {
		return conn.PublishMsg(message(subject))
	}},
	{"PublishRequest", "nats.go:4903", false, func(_ context.Context, conn *nats.Conn, subject string) error {
		return conn.PublishRequest(subject, "unread", nil)
	}},
	{"RequestMsg", "nats.go:5141", false, func(_ context.Context, conn *nats.Conn, subject string) error {
		return answered(conn.RequestMsg(message(subject), answerWait))
	}},
	{"Request", "nats.go:5153", false, func(_ context.Context, conn *nats.Conn, subject string) error {
		return answered(conn.Request(subject, nil, answerWait))
	}},
	{"RequestMsgWithContext", "context.go:26", true, func(ctx context.Context, conn *nats.Conn, subject string) error {
		return answered(conn.RequestMsgWithContext(ctx, message(subject)))
	}},
	{"RequestWithContext", "context.go:37", true, func(ctx context.Context, conn *nats.Conn, subject string) error {
		return answered(conn.RequestWithContext(ctx, subject, nil))
	}},
}

func answered(reply *nats.Msg, err error) error {
	if err == nil && string(reply.Data) != "answer" {
		return fmt.Errorf("the reply is %q", reply.Data)
	}
	return err
}

func TestEachNativeEntryBindsItsPublicationToTheDialedSocket(t *testing.T) {
	_, url := testnats.Start(t)
	responder := testnats.Connect(t, url)
	if _, err := responder.Subscribe("entry.>", func(m *nats.Msg) {
		if m.Reply != "" {
			_ = m.Respond([]byte("answer"))
		}
	}); err != nil {
		t.Fatal(err)
	}
	if err := responder.FlushWithContext(testwait.Context(t)); err != nil {
		t.Fatal(err)
	}
	for _, style := range []struct {
		name    string
		options []nats.Option
	}{{"new", nil}, {"old", []nats.Option{nats.UseOldRequestStyle()}}} {
		conn, dialer := observedConnection(t, url, style.options...)
		for _, entry := range nativeEntries {
			t.Run(style.name+"/"+entry.name, func(t *testing.T) {
				subject := "entry." + style.name + "." + entry.name
				var selections []publicationSelection
				entered := false
				ctx := &enteredContext{Context: testwait.Context(t), enter: func() {
					entered = true
					selections = dialer.selected()
				}}
				if err := entry.call(ctx, conn, subject); err != nil {
					t.Fatal(err)
				}
				if entered != entry.usesContext {
					t.Fatalf("the entry used its context: %t, want %t", entered, entry.usesContext)
				}
				if later := dialer.selected(); !entered {
					selections = later
				} else if len(later) != 0 {
					t.Fatalf("the entry made %d selections after it used its context", len(later))
				}
				if len(selections) != 1 {
					t.Fatalf("the entry made %d selections", len(selections))
				}
				held := selections[0]
				if held.conn != conn || held.subject != subject || held.status != nats.CONNECTED {
					t.Errorf("the selection is %+v, want the entry's connection and %s", held, subject)
				}
				if want := entry.name + " /storeaudit.native/github.com/nats-io/nats.go/" + entry.position; held.caller != want {
					t.Errorf("the selection's caller is %q, want %q", held.caller, want)
				}
				dialer.requireSocket(t, held.receipt, 0)
			})
		}
	}
}

func TestAnUnsentRequestCannotTakeItsContextsPublication(t *testing.T) {
	_, url := testnats.Start(t)
	for _, options := range [][]nats.Option{nil, {nats.UseOldRequestStyle()}} {
		conn, dialer := observedConnection(t, url, options...)
		ctx, cancel := context.WithCancel(testwait.Context(t))
		t.Cleanup(cancel)
		entered := &enteredContext{Context: ctx, enter: func() {
			if err := conn.Publish("same", nil); err != nil {
				t.Errorf("publish inside the context: %v", err)
			}
			cancel()
		}}
		if _, err := conn.RequestWithContext(entered, "same", nil); !errors.Is(err, context.Canceled) {
			t.Fatalf("the canceled request returned %v", err)
		}
		selections := dialer.selected()
		if len(selections) != 2 {
			t.Fatalf("a request and its context's publication made %d selections", len(selections))
		}
		if selections[0].receipt.Load() != nil {
			t.Error("the unsent request has a receipt")
		}
		dialer.requireSocket(t, selections[1].receipt, 0)
	}
}

func TestARefusedPublicationLeavesItsReceiptEmpty(t *testing.T) {
	_, url := testnats.Start(t)
	conn, dialer := observedConnection(t, url)
	ended, cancel := context.WithCancel(testwait.Context(t))
	cancel()
	var absent context.Context
	malformed := &nats.Msg{Subject: "subject", Header: nats.Header{"two words": {"value"}}}
	for _, row := range []struct {
		name    string
		refusal error
		call    func() error
	}{
		{"a subject with a space", nats.ErrBadSubject, func() error { return conn.Publish("two words", nil) }},
		{"a reply with a space", nats.ErrBadSubject, func() error { return conn.PublishRequest("subject", "two words", nil) }},
		{"no context", nats.ErrInvalidContext, func() error { _, err := conn.RequestWithContext(absent, "subject", nil); return err }},
		{"an ended context", context.Canceled, func() error { _, err := conn.RequestWithContext(ended, "subject", nil); return err }},
		{"a malformed header published", nats.ErrBadHeaderMsg, func() error { return conn.PublishMsg(malformed) }},
		{"a malformed header requested", nats.ErrBadHeaderMsg, func() error { _, err := conn.RequestMsg(malformed, answerWait); return err }},
		{"a malformed header before an ended context", nats.ErrBadHeaderMsg, func() error { _, err := conn.RequestMsgWithContext(ended, malformed); return err }},
		{"a payload over the server's limit", nats.ErrMaxPayload, func() error { return conn.Publish("subject", make([]byte, conn.MaxPayload()+1)) }},
		{"a flush that fails inside the append", errWriteRefused, func() error {
			dialer.refuseWrites.Store(true)
			defer dialer.refuseWrites.Store(false)
			return conn.Publish("subject", make([]byte, 2*nats.DefaultWriteBufSize))
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			if err := row.call(); !errors.Is(err, row.refusal) {
				t.Fatalf("the entry returned %v, want %v", err, row.refusal)
			}
			selections := dialer.selected()
			if len(selections) != 1 || selections[0].receipt.Load() != nil {
				t.Fatalf("the refused entry's selections are %+v, want one with an empty receipt", selections)
			}
			dialer.requireSocket(t, publishedReceipt(t, conn, dialer), 0)
		})
	}
}

func TestANilReceiverOrMessageKeepsItsError(t *testing.T) {
	_, url := testnats.Start(t)
	conn, dialer := observedConnection(t, url)
	ctx := testwait.Context(t)
	for _, entry := range nativeEntries {
		if err := entry.call(ctx, nil, "subject"); !errors.Is(err, nats.ErrInvalidConnection) {
			t.Errorf("%s of a nil connection returned %v", entry.name, err)
		}
	}
	_, timed := conn.RequestMsg(nil, answerWait)
	_, bounded := conn.RequestMsgWithContext(ctx, nil)
	for name, err := range map[string]error{"PublishMsg": conn.PublishMsg(nil), "RequestMsg": timed, "RequestMsgWithContext": bounded} {
		if !errors.Is(err, nats.ErrInvalidMsg) {
			t.Errorf("%s of a nil message returned %v", name, err)
		}
	}
	if selections := dialer.selected(); len(selections) != 0 {
		t.Errorf("nil receivers and messages made the selections %+v", selections)
	}
}

func TestAPublicationThatNoEntryMakesSelectsNothing(t *testing.T) {
	_, url := testnats.Start(t)
	conn, dialer := observedConnection(t, url)
	js, err := conn.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := js.PublishAsync("asynchronous", nil); err != nil {
		t.Fatal(err)
	}
	if selections := dialer.selected(); len(selections) != 0 {
		t.Errorf("an asynchronous JetStream publication made the selections %+v", selections)
	}
}

func TestEachDialGivesPublicationsItsOwnSocket(t *testing.T) {
	_, url := testnats.Start(t)
	conn, dialer := observedConnection(t, url, nats.ReconnectWait(10*time.Millisecond), nats.ReconnectJitter(0, 0), nats.MaxReconnects(-1))
	first, again := publishedReceipt(t, conn, dialer), publishedReceipt(t, conn, dialer)
	dialer.requireSocket(t, first, 0)
	if first.Load() != again.Load() {
		t.Error("two publications on one dialed socket hold two identities")
	}

	dialer.refuseDials.Store(true)
	if err := dialer.socket(0).Close(); err != nil {
		t.Fatal(err)
	}
	testwait.Eventually(t, "the connection to lose its socket", conn.IsReconnecting)
	pending := publishedReceipt(t, conn, dialer)
	if pending.Load() != nil {
		t.Error("a publication buffered for a later socket has a receipt")
	}
	dialer.refuseDials.Store(false)
	testwait.Eventually(t, "the connection to dial again", conn.IsConnected)

	dialer.requireSocket(t, publishedReceipt(t, conn, dialer), 1)
	dialer.requireSocket(t, first, 0)
	if pending.Load() != nil {
		t.Error("the reconnect gave the buffered publication a receipt")
	}
}

func TestATLSPublicationHoldsTheSocketUnderTLS(t *testing.T) {
	issuer := httptest.NewTLSServer(http.NotFoundHandler())
	t.Cleanup(issuer.Close)
	server, err := natsserver.NewServer(&natsserver.Options{
		Host: "127.0.0.1", Port: natsserver.RANDOM_PORT, NoLog: true, NoSigs: true,
		TLSConfig: &tls.Config{Certificates: issuer.TLS.Certificates, MinVersion: tls.VersionTLS12}, TLSTimeout: answerWait.Seconds(),
	})
	if err != nil {
		t.Fatal(err)
	}
	server.Start()
	t.Cleanup(func() {
		server.Shutdown()
		server.WaitForShutdown()
	})
	if !server.ReadyForConnections(answerWait) {
		t.Fatal("the TLS server takes no connection")
	}
	roots := x509.NewCertPool()
	roots.AddCert(issuer.Certificate())
	conn, dialer := observedConnection(t, server.ClientURL(), nats.Secure(&tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}))
	if _, err := conn.TLSConnectionState(); err != nil {
		t.Fatalf("the connection has no TLS: %v", err)
	}
	dialer.requireSocket(t, publishedReceipt(t, conn, dialer), 0)
}
