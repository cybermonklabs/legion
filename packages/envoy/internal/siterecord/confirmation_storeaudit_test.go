//go:build storeaudit

package siterecord

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

type socketDialer struct {
	mu     sync.Mutex
	newest net.Conn
	paused chan struct{}
}

func (*socketDialer) ObservePublications() func(*nats.Conn, string) *atomic.Pointer[net.Conn] {
	return ObservePublications()
}

func (d *socketDialer) Dial(network, address string) (net.Conn, error) {
	conn, err := net.DialTimeout(network, address, time.Second)
	if err != nil {
		return nil, err
	}
	held := &pausableConn{Conn: conn, dialer: d}
	d.mu.Lock()
	d.newest = held
	d.mu.Unlock()
	return held, nil
}

func (d *socketDialer) source() Source {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.newest == nil {
		return Source{}
	}
	return Source{Socket: d.newest, LocalAddr: d.newest.LocalAddr().String(), RemoteAddr: d.newest.RemoteAddr().String()}
}

func (d *socketDialer) kick() {
	d.mu.Lock()
	defer d.mu.Unlock()
	_ = d.newest.Close()
}

func (d *socketDialer) pauseReads() {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.paused = make(chan struct{})
}

func (d *socketDialer) resumeReads() {
	d.mu.Lock()
	defer d.mu.Unlock()
	close(d.paused)
	d.paused = nil
}

type pausableConn struct {
	net.Conn
	dialer *socketDialer
}

func (c *pausableConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	c.dialer.mu.Lock()
	paused := c.dialer.paused
	c.dialer.mu.Unlock()
	if paused != nil {
		<-paused
	}
	return n, err
}

func recorderFile(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "sites.jsonl")
	t.Setenv(sitesVariable, path)
	return path
}

func recorderLines(t *testing.T, path string) []record {
	t.Helper()
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	var records []record
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		var r record
		if err := json.Unmarshal([]byte(line), &r); err != nil {
			t.Fatal(err)
		}
		records = append(records, r)
	}
	return records
}

func resolved(t *testing.T, path string) ([]record, map[uint64]string) {
	t.Helper()
	var candidates []record
	ends := map[uint64]string{}
	seen := map[uint64]bool{}
	for _, r := range recorderLines(t, path) {
		switch r.Event {
		case "candidate":
			if seen[r.ID] {
				t.Fatalf("candidate %d recorded twice", r.ID)
			}
			seen[r.ID] = true
			candidates = append(candidates, r)
		case "confirmed", "dropped":
			if !seen[r.ID] || ends[r.ID] != "" {
				t.Fatalf("terminal %s of candidate %d without one open candidate", r.Event, r.ID)
			}
			if r.Event == "confirmed" {
				for i := range candidates {
					if candidates[i].ID == r.ID {
						candidates[i].LocalAddr, candidates[i].RemoteAddr = r.LocalAddr, r.RemoteAddr
					}
				}
			}
			ends[r.ID] = r.Event
		case "evidence":
			if !seen[r.ID] {
				t.Fatalf("evidence of candidate %d before it opened", r.ID)
			}
		default:
			t.Fatalf("unknown event %q", r.Event)
		}
	}
	return candidates, ends
}

func confirmedLines(t *testing.T, path string) []record {
	t.Helper()
	candidates, ends := resolved(t, path)
	var confirmed []record
	for _, r := range candidates {
		if ends[r.ID] == "confirmed" {
			confirmed = append(confirmed, r)
		}
	}
	return confirmed
}

func awaitEnded(t *testing.T, path string) ([]record, map[uint64]string) {
	t.Helper()
	testwait.Until(t, "each candidate to be confirmed or dropped", func() (struct{}, bool) {
		candidates, ends := resolved(t, path)
		return struct{}{}, len(candidates) > 0 && len(ends) == len(candidates)
	})
	return resolved(t, path)
}

func requireNoResponseOwner(t *testing.T, c *connection) {
	t.Helper()
	requests.Lock()
	defer requests.Unlock()
	for _, r := range requests.responders {
		if r.connection == c {
			t.Errorf("request %d still owns a response path, want none on its connection", r.id)
		}
	}
}

func framesHold(r record, function string) bool {
	for _, f := range r.Frames {
		if strings.HasSuffix(f.Function, "."+function) {
			return true
		}
	}
	return false
}

func tracedConnection(t *testing.T, uri string, options ...nats.Option) (*nats.Conn, *socketDialer) {
	t.Helper()
	dialer := &socketDialer{}
	conn, err := nats.Connect(uri, append([]nats.Option{nats.SetCustomDialer(dialer), nats.ReconnectBufSize(-1)}, options...)...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(conn.Close)
	registerConnection(conn, Transport{Snapshot: dialer.source, Timeout: 5 * time.Second})
	return conn, dialer
}

func tracedContext(t *testing.T, conn *nats.Conn, opts ...nats.JSOpt) nats.JetStreamContext {
	t.Helper()
	js, err := conn.JetStream(LegacyTrace(conn, opts)...)
	if err != nil {
		t.Fatal(err)
	}
	return JetStream(js, conn, opts)
}

const refusedReader = `authorization { users: [
	{ user: "admin", password: "admin" },
	{ user: "reader", password: "reader", permissions: { publish: { allow: ">", deny: ["$JS.API.STREAM.NAMES", "$JS.API.STREAM.MSG.GET.KV_b"] }, subscribe: ">" } }
] }`

func startRefusing(t *testing.T) string {
	t.Helper()
	_, uri := testnats.StartConfig(t, refusedReader, []string{"-js"}, false)
	return uri
}

func asUser(uri, user string) nats.Option { return nats.UserInfo(user, user) }

func quiet(*nats.Conn, *nats.Subscription, error) {}

// TestARefusedRequestReturnsAndItsFenceConfirmsExactlyOneSite: the server refuses a traced
// STREAM.NAMES under the grant and answers nothing, so the call returns at its deadline. The fence
// after the return confirms its one candidate, with the call's frames and socket. It fails where
// only a reply confirms a candidate.
func TestARefusedRequestReturnsAndItsFenceConfirmsExactlyOneSite(t *testing.T) {
	path := recorderFile(t)
	uri := startRefusing(t)
	conn, _ := tracedConnection(t, uri, asUser(uri, "reader"), nats.ErrorHandler(quiet))
	js := tracedContext(t, conn)
	ctx, cancel := context.WithTimeout(testwait.Context(t), 200*time.Millisecond)
	defer cancel()
	if _, err := js.StreamNameBySubject("refused", nats.Context(ctx)); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("the refused request answered %v, want its deadline", err)
	}
	candidates, ends := awaitEnded(t, path)
	if len(candidates) != 1 || ends[candidates[0].ID] != "confirmed" {
		t.Fatalf("candidates %+v ended %v, want one confirmed", candidates, ends)
	}
	got := candidates[0]
	if got.Subject != "$JS.API.STREAM.NAMES" || got.Verb != "NAMES" || got.Store != "" || got.Method != "StreamNameBySubject" ||
		got.LocalAddr != conn.LocalAddr() || got.RemoteAddr == "" || !framesHold(got, "TestARefusedRequestReturnsAndItsFenceConfirmsExactlyOneSite") {
		t.Fatalf("confirmed %+v, want the call's STREAM.NAMES from %s", got, conn.LocalAddr())
	}
}

// TestACallersClientTraceRunsBesideTheRecorders: a handle built with a ClientTrace of its own, as
// internal/bus's stampedRead builds one to read the server's time off an answer, keeps that trace's
// callbacks, and the recorder still confirms the request. It fails where the recorder's trace
// replaces the caller's, since nats.go keeps only the last ClientTrace it is given.
func TestACallersClientTraceRunsBesideTheRecorders(t *testing.T) {
	path := recorderFile(t)
	uri := startRefusing(t)
	conn, _ := tracedConnection(t, uri, asUser(uri, "admin"))
	sent, answered := make(chan string, 1), make(chan string, 1)
	js := tracedContext(t, conn, nats.ClientTrace{
		RequestSent:      func(subject string, _ []byte) { sent <- subject },
		ResponseReceived: func(subject string, _ []byte, _ nats.Header) { answered <- subject },
	})
	if _, err := js.StreamInfo("absent", nats.Context(testwait.Context(t))); !errors.Is(err, nats.ErrStreamNotFound) {
		t.Fatalf("the read of a stream the server lacks answered %v, want not found", err)
	}
	const subject = "$JS.API.STREAM.INFO.absent"
	if got := testwait.Receive(t, "the caller's RequestSent", sent); got != subject {
		t.Fatalf("the caller's RequestSent saw %s, want %s", got, subject)
	}
	if got := testwait.Receive(t, "the caller's ResponseReceived", answered); got != subject {
		t.Fatalf("the caller's ResponseReceived saw %s, want %s", got, subject)
	}
	candidates, ends := awaitEnded(t, path)
	if len(candidates) != 1 || ends[candidates[0].ID] != "confirmed" || candidates[0].Subject != subject {
		t.Fatalf("candidates %+v ended %v, want the read's one confirmed", candidates, ends)
	}
}

// TestARefusalConfirmsTheParkedRequestBeforeItReturns confirms the request before its reply wait ends.
func TestARefusalConfirmsTheParkedRequestBeforeItReturns(t *testing.T) {
	path := recorderFile(t)
	uri := startRefusing(t)
	var conn *nats.Conn
	refused := make(chan struct{}, 2)
	conn, _ = tracedConnection(t, uri, asUser(uri, "reader"), nats.ErrorHandler(func(nc *nats.Conn, sub *nats.Subscription, err error) {
		if sub == nil && errors.Is(err, nats.ErrPermissionViolation) {
			Denied(nc)
			refused <- struct{}{}
		}
	}))
	js := tracedContext(t, conn)
	ctx, cancel := context.WithCancel(testwait.Context(t))
	returned := make(chan error, 1)
	go func() {
		_, err := js.StreamNameBySubject("refused", nats.Context(ctx))
		returned <- err
	}()
	testwait.Receive(t, "the server's refusal", refused)
	testwait.Until(t, "the refusal's fence to confirm the parked request", func() (struct{}, bool) {
		return struct{}{}, len(confirmedLines(t, path)) == 1
	})
	select {
	case err := <-returned:
		t.Fatalf("the request returned %v before the refusal's fence confirmed it", err)
	default:
	}
	c := connectionFor(conn)
	if batch := eligibleCandidates(c, c.source().Socket); len(batch) != 0 {
		t.Fatalf("after its confirmation a later refusal's fence would take %d candidates, want none", len(batch))
	}
	cancel()
	testwait.Receive(t, "the canceled request to return", returned)
	candidates, ends := resolved(t, path)
	if len(candidates) != 1 || len(ends) != 1 || ends[candidates[0].ID] != "confirmed" {
		t.Fatalf("candidates %+v ended %v, want one confirmed once", candidates, ends)
	}
}

// TestAKickedLegacyBucketReadKeepsItsConfirmedSite retains the refused native-created-context read.
func TestAKickedLegacyBucketReadKeepsItsConfirmedSite(t *testing.T) {
	path := recorderFile(t)
	uri := startRefusing(t)
	admin := testnats.Connect(t, uri, asUser(uri, "admin"))
	plain, err := admin.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := plain.AddStream(&nats.StreamConfig{Name: "KV_b", Subjects: []string{"$KV.b.>"}, MaxMsgsPerSubject: 1, Storage: nats.MemoryStorage}); err != nil {
		t.Fatal(err)
	}
	if _, err := plain.Publish("$KV.b.k", []byte("v")); err != nil {
		t.Fatal(err)
	}
	refused := make(chan struct{}, 1)
	conn, dialer := tracedConnection(t, uri, asUser(uri, "reader"), nats.ErrorHandler(func(nc *nats.Conn, sub *nats.Subscription, err error) {
		if sub == nil && errors.Is(err, nats.ErrPermissionViolation) {
			Denied(nc)
			select {
			case refused <- struct{}{}:
			default:
			}
		}
	}))
	kv, err := tracedContext(t, conn, nats.MaxWait(3*time.Second)).KeyValue("b")
	if err != nil {
		t.Fatal(err)
	}
	read := make(chan error, 1)
	go func() {
		_, err := kv.Get("k")
		read <- err
	}()
	testwait.Receive(t, "the server's refusal of the read", refused)
	testwait.Until(t, "the refusal's fence to confirm the read", func() (struct{}, bool) {
		for _, r := range confirmedLines(t, path) {
			if r.Subject == "$JS.API.STREAM.MSG.GET.KV_b" {
				return struct{}{}, true
			}
		}
		return struct{}{}, false
	})
	dialer.kick()
	if err := testwait.Receive(t, "the kicked read to return", read); err == nil {
		t.Fatal("the refused read answered a value")
	}
	var got []record
	for _, r := range confirmedLines(t, path) {
		if r.Subject == "$JS.API.STREAM.MSG.GET.KV_b" {
			got = append(got, r)
		}
	}
	if len(got) != 1 || got[0].Store != "KV_b" || !framesHold(got[0], "TestAKickedLegacyBucketReadKeepsItsConfirmedSite.func2") {
		t.Fatalf("confirmed reads %+v, want one with the read's frames", got)
	}
}

// TestBindAndDirectGetOpenNoStreamCandidate: a bound subscription sends no STREAM.NAMES and a
// direct get sends DIRECT.GET, so neither opens a candidate a stream request could take.
func TestBindAndDirectGetOpenNoStreamCandidate(t *testing.T) {
	path := recorderFile(t)
	_, uri := testnats.Start(t)
	conn, _ := tracedConnection(t, uri)
	plain, err := conn.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := plain.AddStream(&nats.StreamConfig{Name: "S", Subjects: []string{"s"}, AllowDirect: true, Storage: nats.MemoryStorage}); err != nil {
		t.Fatal(err)
	}
	if _, err := plain.Publish("s", []byte("value")); err != nil {
		t.Fatal(err)
	}
	if _, err := plain.AddConsumer("S", &nats.ConsumerConfig{Durable: "d", AckPolicy: nats.AckExplicitPolicy}); err != nil {
		t.Fatal(err)
	}
	js := tracedContext(t, conn)
	sub, err := js.PullSubscribe("", "d", nats.Bind("S", "d"))
	if err != nil {
		t.Fatal(err)
	}
	defer sub.Unsubscribe()
	if _, err := js.GetLastMsg("S", "s", nats.DirectGet()); err != nil {
		t.Fatal(err)
	}
	if got := recorderLines(t, path); len(got) != 0 {
		t.Fatalf("a bound subscribe and a direct get recorded %+v, want nothing", got)
	}
}

// TestARequestThatFailsBeforeItsPublishIsNeverConfirmed: a context already done, a closed
// connection and a body past the max payload put nothing on the wire, so each candidate is
// dropped. It fails where a returned error of each kind gets a fence that confirms it.
func TestARequestThatFailsBeforeItsPublishIsNeverConfirmed(t *testing.T) {
	for _, local := range []string{"canceled", "closed", "max-payload"} {
		t.Run(local, func(t *testing.T) {
			path := recorderFile(t)
			_, uri := testnats.Start(t)
			conn, _ := tracedConnection(t, uri)
			js := tracedContext(t, conn)
			ctx, cancel := context.WithCancel(testwait.Context(t))
			defer cancel()
			subject := "s"
			switch local {
			case "canceled":
				cancel()
			case "closed":
				conn.Close()
			case "max-payload":
				subject = strings.Repeat("s", int(conn.MaxPayload())+1)
			}
			if _, err := js.StreamNameBySubject(subject, nats.Context(ctx)); err == nil {
				t.Fatal("the request answered")
			}
			candidates, ends := awaitEnded(t, path)
			for _, r := range candidates {
				if ends[r.ID] != "dropped" {
					t.Fatalf("candidate %+v ended %s, want dropped", r, ends[r.ID])
				}
			}
		})
	}
}

func TestAnObserverCanceledRequestCannotBorrowASameSubjectSend(t *testing.T) {
	path := recorderFile(t)
	_, uri := testnats.Start(t)
	conn, _ := tracedConnection(t, uri)
	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	first := true
	js := tracedContext(t, conn, nats.ClientTrace{RequestSent: func(string, []byte) {
		if first {
			first = false
			cancel()
		}
	}})
	if _, err := js.StreamInfo("same", nats.Context(ctx)); !errors.Is(err, context.Canceled) {
		t.Fatalf("observer-canceled request returned %v, want canceled", err)
	}
	if _, err := js.StreamInfo("same", nats.Context(testwait.Context(t))); !errors.Is(err, nats.ErrStreamNotFound) {
		t.Fatalf("genuine request returned %v, want not found", err)
	}
	candidates, ends := awaitEnded(t, path)
	if len(candidates) != 2 || candidates[0].Subject != "$JS.API.STREAM.INFO.same" || candidates[1].Subject != candidates[0].Subject ||
		candidates[0].LocalAddr != candidates[1].LocalAddr || ends[candidates[0].ID] != "dropped" || ends[candidates[1].ID] != "confirmed" {
		t.Fatalf("candidates %+v ended %v, want the observer-canceled request dropped and only the same-subject send confirmed", candidates, ends)
	}
}

type afterSendContext struct {
	context.Context
	err error
}

func (ctx afterSendContext) Err() error {
	if ctx.Context.Err() != nil {
		return ctx.err
	}
	return nil
}

func TestCancellationAfterASendKeepsItsOwnFence(t *testing.T) {
	for _, returnedError := range []error{context.Canceled, nats.ErrInvalidContext} {
		t.Run(returnedError.Error(), func(t *testing.T) {
			path := recorderFile(t)
			uri := startRefusing(t)
			refused := make(chan struct{}, 1)
			conn, _ := tracedConnection(t, uri, asUser(uri, "reader"), nats.ErrorHandler(func(_ *nats.Conn, sub *nats.Subscription, err error) {
				if sub == nil && errors.Is(err, nats.ErrPermissionViolation) {
					refused <- struct{}{}
				}
			}))
			ctx, cancel := context.WithCancel(testwait.Context(t))
			defer cancel()
			returned := make(chan error, 1)
			go func() {
				_, err := tracedContext(t, conn).StreamNameBySubject("sent", nats.Context(afterSendContext{Context: ctx, err: returnedError}))
				returned <- err
			}()
			testwait.Receive(t, "the sent request's server refusal", refused)
			cancel()
			if err := testwait.Receive(t, "the canceled sent request", returned); !errors.Is(err, returnedError) {
				t.Fatalf("sent request returned %v, want %v", err, returnedError)
			}
			candidates, ends := awaitEnded(t, path)
			if len(candidates) != 1 || candidates[0].Subject != "$JS.API.STREAM.NAMES" || ends[candidates[0].ID] != "confirmed" {
				t.Fatalf("candidates %+v ended %v, want the actual send confirmed by its own fence", candidates, ends)
			}
		})
	}
}

// TestTwoConnectionsKeepTheirOwnRecords: two connections of one process refused the same subject
// keep a candidate each, confirmed once by its own fence, under its own socket.
func TestTwoConnectionsKeepTheirOwnRecords(t *testing.T) {
	path := recorderFile(t)
	uri := startRefusing(t)
	var addrs []string
	for range 2 {
		conn, _ := tracedConnection(t, uri, asUser(uri, "reader"), nats.ErrorHandler(quiet))
		addrs = append(addrs, conn.LocalAddr())
		ctx, cancel := context.WithTimeout(testwait.Context(t), 200*time.Millisecond)
		_, err := tracedContext(t, conn).StreamNameBySubject("refused", nats.Context(ctx))
		cancel()
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("the refused request answered %v, want its deadline", err)
		}
	}
	candidates, ends := awaitEnded(t, path)
	if len(candidates) != 2 || ends[candidates[0].ID] != "confirmed" || ends[candidates[1].ID] != "confirmed" ||
		candidates[0].LocalAddr != addrs[0] || candidates[1].LocalAddr != addrs[1] || candidates[0].Subject != candidates[1].Subject {
		t.Fatalf("candidates %+v ended %v, want one confirmed for each of %v", candidates, ends, addrs)
	}
}

// TestAnUnsentCallTakesNoRefusal: a candidate dropped as unsent is out of every later fence, so a
// refusal of another request that arrives while its call returns confirms nothing of it.
func TestAnUnsentCallTakesNoRefusal(t *testing.T) {
	path := recorderFile(t)
	source := Source{Socket: new(int), LocalAddr: "127.0.0.1:50000", RemoteAddr: "127.0.0.1:4222"}
	state := &connection{transport: Transport{Snapshot: func() Source { return source }, Timeout: time.Second}}
	r := openRequest(state, nil, "$JS.API.STREAM.NAMES", 0)
	Request{r}.Returned(nats.ErrMaxPayload)
	if batch := eligibleCandidates(state, source.Socket); len(batch) != 0 {
		t.Fatalf("a refusal's fence took %d candidates of a call proved unsent", len(batch))
	}
	if _, ends := resolved(t, path); ends[r.id] != "dropped" {
		t.Fatalf("the unsent candidate ended %q, want dropped", ends[r.id])
	}
}

// TestARequestSentLaterThanItsCallBeganKeepsItsCandidate: nats.go makes each request's context
// when the method that sends it begins, so a method that sends a request more than its handle's
// wait after the wrapper call began still sends it. The recorder takes the request's deadline from
// the moment it is about to be sent, so the candidate stays open for its reply.
func TestARequestSentLaterThanItsCallBeganKeepsItsCandidate(t *testing.T) {
	path := recorderFile(t)
	source := Source{Socket: new(int), LocalAddr: "127.0.0.1:50000", RemoteAddr: "127.0.0.1:4222"}
	state := &connection{transport: Transport{Snapshot: func() Source { return source }, Timeout: time.Second}}
	const wait = 500 * time.Millisecond
	_, end := legacyStreams.begin(nil)
	defer end(nil)
	began := time.Now()
	testwait.Until(t, "the handle's wait to pass since the call began", func() (struct{}, bool) {
		return struct{}{}, time.Since(began) > wait+100*time.Millisecond
	})
	r := openRequest(state, nil, "$JS.API.STREAM.INFO.S", wait)
	if r == nil {
		t.Fatal("the request opened no candidate")
	}
	if _, ends := resolved(t, path); ends[r.id] != "" {
		t.Fatalf("a request about to be sent within its own wait ended %q, want its candidate open", ends[r.id])
	}
}

func TestOnlyTheCandidatesNativeReceiptMakesItFenceEligible(t *testing.T) {
	path := recorderFile(t)
	left, right := net.Pipe()
	defer left.Close()
	defer right.Close()
	state := &connection{transport: Transport{Snapshot: func() Source { return Source{Socket: left} }}}
	first := openRequest(state, nil, "$JS.API.STREAM.INFO.same", 0)
	second := openRequest(state, nil, "$JS.API.STREAM.INFO.same", 0)
	defer Request{first}.Dropped()
	defer Request{second}.Dropped()
	markReturned(first)
	var socket net.Conn = left
	second.receipt.Store(&socket)
	batch := eligibleCandidates(state, left)
	if len(batch) != 1 || batch[0] != second {
		t.Fatalf("the receipt selected %v, want only the second candidate", batch)
	}
	if _, ends := resolved(t, path); ends[first.id] != "dropped" {
		t.Fatalf("the empty-receipt candidate ended %q, want dropped", ends[first.id])
	}
}

// TestAFenceConfirmsOnlyOnTheCandidatesSocket: a fence confirms a candidate only when its PONG came,
// the newest socket read after it is the receipt's and saw no failed write, and the receipt's socket
// has both endpoints. An empty receipt gives a fence nothing.
func TestAFenceConfirmsOnlyOnTheCandidatesSocket(t *testing.T) {
	for _, row := range []struct {
		name     string
		change   func(newest, receipt *Source)
		flushErr error
		want     string
	}{
		{"the same socket", func(_, _ *Source) {}, nil, "confirmed"},
		{"a PONG on a newer socket", func(newest, _ *Source) { newest.Socket = new(int) }, nil, "dropped"},
		{"a write that failed with no bytes", func(newest, _ *Source) { newest.WriteFailed = true }, nil, "dropped"},
		{"a flush the kick ended", func(_, _ *Source) {}, nats.ErrConnectionClosed, "dropped"},
		{"a receipt socket with no local endpoint", func(_, receipt *Source) { receipt.LocalAddr = "" }, nil, "dropped"},
		{"a receipt socket with no remote endpoint", func(_, receipt *Source) { receipt.RemoteAddr = "" }, nil, "dropped"},
		{"a receipt socket the dialer does not know", func(_, receipt *Source) { receipt.Socket = nil }, nil, "dropped"},
	} {
		t.Run(row.name, func(t *testing.T) {
			path := recorderFile(t)
			left, right := net.Pipe()
			defer left.Close()
			defer right.Close()
			source := Source{Socket: left, LocalAddr: "127.0.0.1:50000", RemoteAddr: "127.0.0.1:4222"}
			dialed := source
			state := &connection{transport: Transport{Snapshot: func() Source { return source }, Timeout: time.Second,
				Resolve: func(net.Conn) Source { return dialed }}}
			r := openRequest(state, nil, "$JS.API.STREAM.INFO.S", 0)
			if batch := eligibleCandidates(state, source.Socket); len(batch) != 0 {
				t.Fatalf("a call still running gave a fence %d candidates", len(batch))
			}
			var socket net.Conn = left
			r.receipt.Store(&socket)
			batch := eligibleCandidates(state, source.Socket)
			if len(batch) != 1 {
				t.Fatalf("a queued call still running gave a fence %d candidates, want 1", len(batch))
			}
			if _, ends := resolved(t, path); ends[r.id] != "" {
				t.Fatalf("a fence still running ended the candidate %q", ends[r.id])
			}
			row.change(&source, &dialed)
			finishFence(state, batch, row.flushErr)
			if _, ends := resolved(t, path); ends[r.id] != row.want {
				t.Fatalf("the fence ended the candidate %q, want %q", ends[r.id], row.want)
			}
		})
	}
}

// TestAnAnsweredRequestStaysOpenWhileItsConnectionDrains: a drain refuses new requests once it
// turns to its publishes, but a request whose answer came before the drain is still its call's to
// take. The PONG of the drain's flush is held, so the connection stays draining while the recorder
// takes the turn and the call then takes its answer, and the request ends confirmed. It fails where
// the drain's turn to its publishes drops the connection's open requests.
func TestAnAnsweredRequestStaysOpenWhileItsConnectionDrains(t *testing.T) {
	path := recorderFile(t)
	_, uri := testnats.Start(t)
	responder := testnats.Connect(t, uri)
	if _, err := responder.Subscribe("$JS.API.STREAM.INFO.S", func(m *nats.Msg) { _ = m.Respond([]byte("{}")) }); err != nil {
		t.Fatal(err)
	}
	if err := responder.Flush(); err != nil {
		t.Fatal(err)
	}
	conn, dialer := tracedConnection(t, uri)
	answers := make(chan *nats.Msg, 1)
	inbox := nats.NewInbox()
	sub, err := conn.ChanSubscribe(inbox, answers)
	if err != nil {
		t.Fatal(err)
	}
	defer Enter("answered-drain")()
	answered := Raw(testwait.Context(t), conn, "$JS.API.STREAM.INFO.S")
	func() {
		defer NativePublication(conn, "$JS.API.STREAM.INFO.S", "PublishRequest")()
		if err := conn.PublishRequest("$JS.API.STREAM.INFO.S", inbox, nil); err != nil {
			t.Fatal(err)
		}
	}()
	testwait.Receive(t, "the request's answer", answers)
	if err := sub.Unsubscribe(); err != nil {
		t.Fatal(err)
	}
	dialer.pauseReads()
	if err := conn.Drain(); err != nil {
		t.Fatal(err)
	}
	testwait.Until(t, "the recorder to take the drain's turn to its publishes", func() (bool, bool) {
		refusing := connectionFor(conn).refusing.Load()
		return refusing, refusing
	})
	testwait.Holds(200*time.Millisecond, 10*time.Millisecond, func() bool {
		_, ends := resolved(t, path)
		return ends[answered.candidate.id] != ""
	})
	answered.Answered()
	dialer.resumeReads()
	testwait.Until(t, "the drained connection to close", func() (bool, bool) { return conn.IsClosed(), conn.IsClosed() })
	candidates, ends := awaitEnded(t, path)
	if len(candidates) != 1 || ends[candidates[0].ID] != "confirmed" {
		t.Fatalf("candidates %+v ending %v, want the answered STREAM.INFO confirmed", candidates, ends)
	}
}

// TestARequestSentWhileItsConnectionDrainsIsConfirmed: a draining connection takes publishes until
// its subscriptions are gone, which is after the closing fence. A handler that runs holds the drain
// there, and the request sent then ends confirmed with no answer, while the unsent one is dropped by
// the close. It fails where only the closing fence confirms, since the close then drops a request
// that the server saw.
func TestARequestSentWhileItsConnectionDrainsIsConfirmed(t *testing.T) {
	const subject = "$JS.API.STREAM.INFO.S"
	path := recorderFile(t)
	_, uri := testnats.Start(t)
	server := testnats.Connect(t, uri)
	seen, err := server.SubscribeSync(subject)
	if err != nil {
		t.Fatal(err)
	}
	if err := server.Flush(); err != nil {
		t.Fatal(err)
	}
	conn, _ := tracedConnection(t, uri)
	handling, finish := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(finish) })
	t.Cleanup(release)
	if _, err := conn.Subscribe("held", func(*nats.Msg) {
		close(handling)
		<-finish
	}); err != nil {
		t.Fatal(err)
	}
	if err := conn.Publish("held", nil); err != nil {
		t.Fatal(err)
	}
	testwait.Receive(t, "the held subscription's handler to run", handling)
	Closing(conn)
	if err := conn.Drain(); err != nil {
		t.Fatal(err)
	}
	defer Enter("sent-while-draining")()
	sent := Raw(testwait.Context(t), conn, subject)
	func() {
		defer NativePublication(conn, subject, "PublishRequest")()
		if err := conn.PublishRequest(subject, nats.NewInbox(), nil); err != nil {
			t.Fatal(err)
		}
	}()
	if _, err := seen.NextMsgWithContext(testwait.Context(t)); err != nil {
		t.Fatalf("the server did not see the request: %v", err)
	}
	testwait.Until(t, "the request that the server saw to be confirmed while the drain is held", func() (string, bool) {
		_, ends := resolved(t, path)
		return ends[sent.candidate.id], ends[sent.candidate.id] == "confirmed"
	})
	unsent := Raw(testwait.Context(t), conn, subject)
	release()
	testwait.Until(t, "the drained connection to close", func() (bool, bool) { return conn.IsClosed(), conn.IsClosed() })
	if _, ends := awaitEnded(t, path); ends[unsent.candidate.id] != "dropped" {
		t.Fatalf("the unsent request ended %q, want dropped by the close", ends[unsent.candidate.id])
	}
}

// TestAClosingFenceConfirmsTheRequestTheCloseCutsOff confirms the queued request and drops the unsent one.
func TestAClosingFenceConfirmsTheRequestTheCloseCutsOff(t *testing.T) {
	path := recorderFile(t)
	uri := startRefusing(t)
	conn, _ := tracedConnection(t, uri, asUser(uri, "reader"), nats.ErrorHandler(quiet))
	js := tracedContext(t, conn)
	returned := make(chan error, 1)
	go func() {
		_, err := js.StreamNameBySubject("refused", nats.Context(testwait.Context(t)))
		returned <- err
	}()
	testwait.Until(t, "the refused request to queue its publication", func() (int, bool) {
		count := len(eligibleCandidates(connectionFor(conn), connectionFor(conn).source().Socket))
		return count, count == 1
	})
	unsent := Raw(testwait.Context(t), conn, "$JS.API.STREAM.INFO.S")
	Closing(conn)
	conn.Close()
	if err := testwait.Receive(t, "the cut-off request to return", returned); !errors.Is(err, nats.ErrConnectionClosed) {
		t.Fatalf("the cut-off request returned %v, want the closed connection's error", err)
	}
	candidates, ends := awaitEnded(t, path)
	if len(candidates) != 2 || candidates[0].Subject != "$JS.API.STREAM.NAMES" || ends[candidates[0].ID] != "confirmed" ||
		candidates[1].ID != unsent.candidate.id || ends[candidates[1].ID] != "dropped" {
		t.Fatalf("candidates %+v ending %v, want the parked STREAM.NAMES confirmed and the unsent STREAM.INFO dropped", candidates, ends)
	}
}

func TestAClosingFenceConfirmsAQueuedCallWhoseContextEndedBeforeReturn(t *testing.T) {
	path := recorderFile(t)
	_, uri := testnats.Start(t)
	conn, _ := tracedConnection(t, uri)
	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	defer Enter("closing-queued")()
	cut := Raw(ctx, conn, "$JS.API.STREAM.INFO.S")
	func() {
		defer NativePublication(conn, "$JS.API.STREAM.INFO.S", "PublishRequest")()
		if err := conn.PublishRequest("$JS.API.STREAM.INFO.S", conn.NewRespInbox(), nil); err != nil {
			t.Fatal(err)
		}
	}()
	cancel()
	Closing(conn)
	conn.Close()
	cut.Returned(ctx.Err())
	candidates, ends := awaitEnded(t, path)
	if len(candidates) != 1 || ends[candidates[0].ID] != "confirmed" {
		t.Fatalf("candidates %+v ending %v, want the queued STREAM.INFO confirmed before return", candidates, ends)
	}
}

func TestAClosingFenceWaitsOnlyForOtherGoroutinesEmptyReceipts(t *testing.T) {
	path := recorderFile(t)
	_, uri := testnats.Start(t)
	conn, _ := tracedConnection(t, uri)
	state := connectionFor(conn)
	state.transport.Timeout = 30 * time.Millisecond
	opened, release, returned := make(chan struct{}), make(chan struct{}), make(chan struct{})
	go func() {
		defer close(returned)
		defer Enter("closing-empty-other")()
		raw := Raw(testwait.Context(t), conn, "$JS.API.STREAM.INFO.other")
		close(opened)
		<-release
		raw.Dropped()
	}()
	testwait.Receive(t, "the other goroutine's empty-receipt candidate", opened)
	began := time.Now()
	Closing(conn)
	if time.Since(began) < state.transport.Timeout {
		t.Fatal("Closing did not wait for the other goroutine's empty receipt")
	}
	if _, ends := resolved(t, path); len(ends) != 0 {
		t.Fatalf("an empty receipt received confirmation: %v", ends)
	}
	close(release)
	testwait.Receive(t, "the other candidate to end", returned)
	defer Enter("closing-empty-self")()
	self := Raw(testwait.Context(t), conn, "$JS.API.STREAM.INFO.self")
	defer self.Dropped()
	state.transport.Timeout = 5 * time.Second
	began = time.Now()
	Closing(conn)
	if time.Since(began) >= time.Second {
		t.Fatal("Closing waited for its own goroutine's empty receipt")
	}
}

// TestAClosingFenceWaitsForARequestNotYetQueued: a request opened on another goroutine has yet to
// reach nats.go when Closing looks. Closing waits until its receipt is set and then confirms it, before
// the close. It fails where Closing fences at once, so the close drops a request the server received.
func TestAClosingFenceWaitsForARequestNotYetQueued(t *testing.T) {
	path := recorderFile(t)
	uri := startRefusing(t)
	conn, _ := tracedConnection(t, uri, asUser(uri, "reader"), nats.ErrorHandler(quiet))
	state := connectionFor(conn)
	snapshot := state.transport.Snapshot
	var looks atomic.Int64
	state.transport.Snapshot = func() Source {
		looks.Add(1)
		return snapshot()
	}
	opened, send := make(chan struct{}), make(chan struct{})
	js := tracedContext(t, conn, nats.ClientTrace{RequestSent: func(string, []byte) {
		close(opened)
		<-send
	}})
	returned := make(chan error, 1)
	go func() {
		_, err := js.StreamNameBySubject("refused", nats.Context(testwait.Context(t)))
		returned <- err
	}()
	testwait.Receive(t, "the request to open", opened)
	before := looks.Load()
	closed := make(chan struct{})
	go func() {
		Closing(conn)
		conn.Close()
		close(closed)
	}()
	waited := testwait.Until(t, "Closing to look again, or to return", func() (bool, bool) {
		select {
		case <-closed:
			return false, true
		default:
			again := looks.Load() >= before+2
			return again, again
		}
	})
	close(send)
	if !waited {
		t.Fatal("Closing returned while another goroutine's request had an empty receipt")
	}
	testwait.Receive(t, "the close", closed)
	if err := testwait.Receive(t, "the cut-off request to return", returned); !errors.Is(err, nats.ErrConnectionClosed) {
		t.Fatalf("the cut-off request returned %v, want the closed connection's error", err)
	}
	candidates, ends := awaitEnded(t, path)
	if len(candidates) != 1 || ends[candidates[0].ID] != "confirmed" {
		t.Fatalf("candidates %+v ending %v, want the late STREAM.NAMES confirmed", candidates, ends)
	}
}

func TestAClosingFenceConfirmsAReplyWokenCallBeforeAnswered(t *testing.T) {
	path := recorderFile(t)
	_, uri := testnats.Start(t)
	conn, _ := tracedConnection(t, uri)
	const subject = "$JS.API.STREAM.INFO.S"
	defer Enter("closing-reply")()
	woken := Raw(testwait.Context(t), conn, subject)
	nativeTestRequest(t, testwait.Context(t), conn, subject)
	Closing(conn)
	conn.Close()
	woken.Answered()
	woken.Returned(nil)
	candidates, ends := awaitEnded(t, path)
	if len(candidates) != 1 || ends[candidates[0].ID] != "confirmed" {
		t.Fatalf("candidates %+v ending %v, want the reply-woken STREAM.INFO confirmed", candidates, ends)
	}
}

func TestAClosingFenceTakesARequestOpenedWhileItLooks(t *testing.T) {
	path := recorderFile(t)
	uri := startRefusing(t)
	conn, _ := tracedConnection(t, uri, asUser(uri, "reader"), nats.ErrorHandler(quiet))
	js := tracedContext(t, conn)
	returned := make(chan error, 1)
	state := connectionFor(conn)
	snapshot := state.transport.Snapshot
	var opened atomic.Bool
	state.transport.Snapshot = func() Source {
		if opened.CompareAndSwap(false, true) {
			go func() {
				_, err := js.StreamNameBySubject("refused", nats.Context(testwait.Context(t)))
				returned <- err
			}()
			testwait.Until(t, "the new request to queue its native publication", func() (int, bool) {
				count := len(eligibleCandidates(state, snapshot().Socket))
				return count, count == 1
			})
		}
		return snapshot()
	}
	Closing(conn)
	conn.Close()
	if err := testwait.Receive(t, "the cut-off request to return", returned); !errors.Is(err, nats.ErrConnectionClosed) {
		t.Fatalf("the cut-off request returned %v, want the closed connection's error", err)
	}
	candidates, ends := awaitEnded(t, path)
	if len(candidates) != 1 || ends[candidates[0].ID] != "confirmed" {
		t.Fatalf("candidates %+v ending %v, want the STREAM.NAMES queued while Closing looked confirmed", candidates, ends)
	}
}

func TestAClosingFenceTakesARequestQueuedOnANewerSocketAsItReads(t *testing.T) {
	for _, row := range []struct {
		name   string
		opened bool
	}{
		{"opened on the replaced socket", true},
		{"opened on the newer socket", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			path := recorderFile(t)
			uri := startRefusing(t)
			ctx := testwait.Context(t)
			conn, dialer := tracedConnection(t, uri, asUser(uri, "reader"), nats.ReconnectWait(10*time.Millisecond), nats.ErrorHandler(quiet))
			state := connectionFor(conn)
			opened, send := make(chan struct{}), make(chan struct{})
			js := tracedContext(t, conn, nats.ClientTrace{RequestSent: func(string, []byte) {
				close(opened)
				<-send
			}})
			returned := make(chan error, 1)
			request := func() {
				_, err := js.StreamNameBySubject("refused", nats.Context(ctx))
				returned <- err
			}
			var closing atomic.Bool
			var replaced, newest Source
			state.transport.Snapshot = func() Source {
				source := dialer.source()
				if closing.CompareAndSwap(true, false) {
					replaced, newest = source, reconnected(t, conn, dialer)
					close(send)
					if !row.opened {
						go request()
					}
					testwait.Until(t, "the request to queue on the newer socket", func() (int, bool) {
						count := len(eligibleCandidates(state, newest.Socket))
						return count, count == 1
					})
				}
				return source
			}
			if row.opened {
				go request()
				testwait.Receive(t, "the request to open on the replaced socket", opened)
			}
			closing.Store(true)
			Closing(conn)
			conn.Close()
			if err := testwait.Receive(t, "the cut-off request to return", returned); !errors.Is(err, nats.ErrConnectionClosed) {
				t.Fatalf("the cut-off request returned %v, want the closed connection's error", err)
			}
			awaitEnded(t, path)
			openedOn := newest
			if row.opened {
				openedOn = replaced
			}
			lines := recorderLines(t, path)
			if len(lines) != 2 || lines[0].LocalAddr != openedOn.LocalAddr || lines[1].Event != "confirmed" ||
				lines[1].LocalAddr != newest.LocalAddr || lines[1].RemoteAddr != newest.RemoteAddr || newest.LocalAddr == replaced.LocalAddr {
				t.Fatalf("recorded %+v, want the STREAM.NAMES opened on %s and confirmed on %s", lines, openedOn.LocalAddr, newest.LocalAddr)
			}
		})
	}
}

//nolint:paralleltest // t.Setenv in recorderFile changes the process-wide recorder destination.
func TestAClosingFenceFollowsTheReplacementOfAClosedSocket(t *testing.T) {
	for _, row := range []struct {
		name string
		late bool
	}{
		{"queued before the closed socket is read", false},
		{"queued as the replacement is read", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			path := recorderFile(t)
			uri := startRefusing(t)
			ctx := testwait.Context(t)
			conn, dialer := tracedConnection(t, uri, asUser(uri, "reader"), nats.ReconnectWait(10*time.Millisecond), nats.ErrorHandler(quiet))
			state := connectionFor(conn)
			replaced := dialer.source()
			replaced.Closed = true
			newest := reconnected(t, conn, dialer)
			opened, sending := make(chan struct{}), make(chan struct{})
			send := sync.OnceFunc(func() { close(sending) })
			t.Cleanup(send)
			js := tracedContext(t, conn, nats.ClientTrace{RequestSent: func(string, []byte) {
				close(opened)
				<-sending
			}})
			returned := make(chan error, 1)
			go func() {
				_, err := js.StreamNameBySubject("refused", nats.Context(ctx))
				returned <- err
			}()
			testwait.Receive(t, "the request to open", opened)
			queue := func() {
				send()
				testwait.Until(t, "the request to queue on the replacement", func() (int, bool) {
					count := len(eligibleCandidates(state, newest.Socket))
					return count, count == 1
				})
			}
			if !row.late {
				queue()
			}
			var looks atomic.Int64
			state.transport.Snapshot = func() Source {
				look := looks.Add(1)
				if look == 1 {
					return replaced
				}
				if look == 2 && row.late {
					queue()
				}
				return newest
			}
			Closing(conn)
			conn.Close()
			send()
			if err := testwait.Receive(t, "the cut-off request to return", returned); !errors.Is(err, nats.ErrConnectionClosed) {
				t.Fatalf("the cut-off request returned %v, want the closed connection's error", err)
			}
			awaitEnded(t, path)
			requireNoResponseOwner(t, state)
			lines := recorderLines(t, path)
			if len(lines) != 2 || lines[1].Event != "confirmed" || lines[1].LocalAddr != newest.LocalAddr ||
				lines[1].RemoteAddr != newest.RemoteAddr || newest.LocalAddr == replaced.LocalAddr {
				t.Fatalf("recorded %+v, want the STREAM.NAMES confirmed on the replacement %s", lines, newest.LocalAddr)
			}
		})
	}
}

//nolint:paralleltest // t.Setenv in recorderFile changes the process-wide recorder destination.
func TestClosingALostConnectionWaitsForNoReceipt(t *testing.T) {
	path := recorderFile(t)
	_, uri := testnats.Start(t)
	ctx := testwait.Context(t)
	conn, dialer := tracedConnection(t, uri, nats.ReconnectWait(time.Hour))
	state := connectionFor(conn)
	opened, sending := make(chan struct{}), make(chan struct{})
	send := sync.OnceFunc(func() { close(sending) })
	t.Cleanup(send)
	js := tracedContext(t, conn, nats.ClientTrace{RequestSent: func(string, []byte) {
		close(opened)
		<-sending
	}})
	returned := make(chan error, 1)
	go func() {
		_, err := js.StreamInfo("lost", nats.Context(ctx))
		returned <- err
	}()
	testwait.Receive(t, "the request to open", opened)
	state.transport.Snapshot = func() Source {
		source := dialer.source()
		source.Closed = true
		return source
	}
	dialer.kick()
	testwait.Until(t, "the connection to lose its socket", func() (bool, bool) {
		reconnecting := conn.IsReconnecting()
		return reconnecting, reconnecting
	})
	began := time.Now()
	Closing(conn)
	if took := time.Since(began); took >= time.Second {
		t.Fatalf("Closing took %s on a lost connection, want no wait for its request's receipt", took)
	}
	if _, ends := resolved(t, path); len(ends) != 0 {
		t.Fatalf("Closing ended %v on a lost connection, want its request left to the close", ends)
	}
	conn.Close()
	candidates, ends := awaitEnded(t, path)
	if len(candidates) != 1 || ends[candidates[0].ID] != "dropped" {
		t.Fatalf("candidates %+v ending %v, want the unsent request dropped by the close", candidates, ends)
	}
	requireNoResponseOwner(t, state)
	send()
	if err := testwait.Receive(t, "the unsent request to return", returned); !errors.Is(err, nats.ErrConnectionClosed) {
		t.Fatalf("the unsent request returned %v, want the closed connection's error", err)
	}
}

// TestTheRecorderLetsAClosedConnectionGo: the recorder holds no connection past its close, whether
// or not it knows the connection's socket. It fails where a closed connection stays in the
// recorder's table until the process ends.
func TestTheRecorderLetsAClosedConnectionGo(t *testing.T) {
	_, uri := testnats.Start(t)
	for _, row := range []struct {
		name      string
		transport Transport
	}{
		{"with a known socket", Transport{Snapshot: func() Source { return Source{} }}},
		{"with no known socket", Transport{}},
	} {
		t.Run(row.name, func(t *testing.T) {
			conn := testnats.Connect(t, uri)
			held := func() bool {
				connections.Lock()
				defer connections.Unlock()
				return connections.by[conn] != nil
			}
			registerConnection(conn, row.transport)
			if !held() {
				t.Fatal("the recorder does not hold the open connection")
			}
			conn.Close()
			testwait.Until(t, "the recorder to let the closed connection go (the last read is whether it still held it)", func() (bool, bool) {
				still := held()
				return still, !still
			})
		})
	}
}

// TestARequestOnAConnectionClosedBeforeTheRecorderFollowsItIsDropped: a connection whose close came
// before the recorder registered for its status changes sends it no CLOSED, so the recorder reads
// its status once it has registered. A request open on it is dropped and leaves no open record. It
// fails where only a CLOSED event drops a closed connection's requests.
func TestARequestOnAConnectionClosedBeforeTheRecorderFollowsItIsDropped(t *testing.T) {
	path := recorderFile(t)
	_, uri := testnats.Start(t)
	dialer := &socketDialer{}
	conn, err := nats.Connect(uri, nats.SetCustomDialer(dialer))
	if err != nil {
		t.Fatal(err)
	}
	conn.Close()
	r := openRequest(registerConnection(conn, Transport{Snapshot: dialer.source, Timeout: time.Second}), nil, "$JS.API.STREAM.INFO.S", 0)
	testwait.Until(t, "the request on the closed connection to be dropped", func() (string, bool) {
		_, ends := resolved(t, path)
		return ends[r.id], ends[r.id] == "dropped"
	})
	requests.Lock()
	_, open := requests.open[r.id]
	requests.Unlock()
	if open {
		t.Fatal("the dropped request is still open")
	}
}

// TestAnActivationIsSelectedOnceAndNeverOutward: a native entry takes the innermost activation, once
// and only for its own connection and subject. It fails where a refused, consumed or dropped inner
// activation lets the call reach the outer candidate, whose request is equal.
func TestAnActivationIsSelectedOnceAndNeverOutward(t *testing.T) {
	recorderFile(t)
	const subject = "$JS.API.STREAM.INFO.same"
	conn := &nats.Conn{}
	state := &connection{conn: conn}
	arm := func(ctx context.Context) (*candidate, func(error)) {
		s, end := legacyStreams.start(ctx, 0)
		r := openRequest(state, s, subject, 0)
		armPublication(&r.activation, r)
		return r, end
	}
	ended, cancel := context.WithCancel(context.Background())
	cancel()
	outer, endOuter := arm(context.Background())
	for _, row := range []struct {
		name    string
		ctx     context.Context
		conn    *nats.Conn
		subject string
		want    bool
	}{
		{"its own request", context.Background(), conn, subject, true},
		{"another connection", context.Background(), &nats.Conn{}, subject, false},
		{"another subject", context.Background(), conn, "$JS.API.STREAM.INFO.other", false},
		{"a candidate already dropped", ended, conn, subject, false},
	} {
		inner, endInner := arm(row.ctx)
		if got := observePublication(row.conn, row.subject); (got != nil) != row.want || got != nil && got != &inner.receipt {
			t.Fatalf("%s: selected %p, want its own receipt %p: %t", row.name, got, &inner.receipt, row.want)
		}
		if again := observePublication(conn, subject); again != nil {
			t.Fatalf("%s: a second native entry selected %p, want none", row.name, again)
		}
		endInner(nil)
	}
	if got := observePublication(conn, subject); got != &outer.receipt {
		t.Fatalf("the outer request selected %p after its inner requests ended, want %p", got, &outer.receipt)
	}
	endOuter(nil)
	if got := observePublication(conn, subject); got != nil {
		t.Fatalf("a native entry after every request ended selected %p, want none", got)
	}
	state.refusing.Store(true)
	dropped := openRequest(state, nil, subject, 0)
	armPublication(&dropped.activation, dropped)
	if got := observePublication(conn, subject); got != nil {
		t.Fatalf("a request dropped as it opened selected %p, want none", got)
	}
	requests.Lock()
	left := requests.activations[goroutine()]
	requests.Unlock()
	if left != nil {
		t.Fatal("a dropped request outside any scope left its activation armed")
	}
}

// TestAnUnusedActivationEndsWithItsNativeApplication: a traced call or a publication adapter that ends
// without a native entry leaves nothing for the next, unhooked call of its goroutine to take.
func TestAnUnusedActivationEndsWithItsNativeApplication(t *testing.T) {
	const subject = "$JS.API.STREAM.INFO.unused"
	_, uri := testnats.Start(t)
	for _, row := range []struct {
		name  string
		apply func(ctx context.Context, conn *nats.Conn)
	}{
		{"a traced call", func(ctx context.Context, conn *nats.Conn) {
			_, end := legacyStreams.begin(ctx)
			LegacyTrace(conn, nil)[0].(nats.ClientTrace).RequestSent(subject, nil)
			end(nil)
		}},
		{"an adapter", func(ctx context.Context, conn *nats.Conn) {
			raw := Raw(ctx, conn, subject)
			NativePublication(conn, subject, "RequestWithContext")()
			raw.Returned(nil)
		}},
		{"an adapter whose call panics", func(ctx context.Context, conn *nats.Conn) {
			raw := Raw(ctx, conn, subject)
			func() {
				defer func() { _ = recover() }()
				defer NativePublication(conn, subject, "RequestWithContext")()
				panic("before the native entry")
			}()
			raw.Returned(nil)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			path := recorderFile(t)
			conn, _ := tracedConnection(t, uri)
			defer Enter("unused-activation")()
			ctx := testwait.Context(t)
			row.apply(ctx, conn)
			if got := observePublication(conn, subject); got != nil {
				t.Fatalf("an ended application left %p armed", got)
			}
			if _, err := conn.RequestWithContext(ctx, subject, nil); err != nil {
				t.Fatal(err)
			}
			candidates, ends := awaitEnded(t, path)
			if len(candidates) != 1 || ends[candidates[0].ID] != "dropped" {
				t.Fatalf("candidates %+v ended %v, want the unsent one dropped", candidates, ends)
			}
		})
	}
}

// TestANativeContextsRequestCannotTakeTheOuterReceipt: the context of a native call sends an equal,
// unhooked request before the call queues its own. The outer candidate's receipt stays empty until its
// own publication, so it is dropped where that context then ends and confirmed where it does not.
func TestANativeContextsRequestCannotTakeTheOuterReceipt(t *testing.T) {
	const subject = "$JS.API.STREAM.INFO.same"
	_, uri := testnats.Start(t)
	for _, row := range []struct {
		name             string
		traced, canceled bool
		wantErr          error
		want             string
	}{
		{"raw", false, false, nil, "confirmed"},
		{"raw canceled", false, true, context.Canceled, "dropped"},
		{"traced", true, false, nats.ErrStreamNotFound, "confirmed"},
		{"traced canceled", true, true, context.Canceled, "dropped"},
	} {
		t.Run(row.name, func(t *testing.T) {
			path := recorderFile(t)
			conn, dialer := tracedConnection(t, uri)
			base, cancelBase := context.WithTimeout(testwait.Context(t), time.Minute)
			defer cancelBase()
			outer, cancel := context.WithCancel(base)
			defer cancel()
			ctx := &reentrantRecorderContext{Context: outer, method: "Err"}
			nested := false
			call := func() {
				nested = true
				if _, err := conn.RequestWithContext(base, subject, nil); err != nil {
					t.Errorf("the nested request returned %v", err)
				}
				if batch := eligibleCandidates(connectionFor(conn), dialer.source().Socket); len(batch) != 0 {
					t.Errorf("the nested request set the receipt of %d candidates, want none", len(batch))
				}
				if row.canceled {
					cancel()
				}
			}
			var err error
			if row.traced {
				js := tracedContext(t, conn, nats.ClientTrace{RequestSent: func(string, []byte) { ctx.call = call }})
				_, err = js.StreamInfo("same", nats.Context(ctx))
			} else {
				defer Enter("native-context")()
				raw := Raw(base, conn, subject)
				ctx.call = call
				func() {
					defer NativePublication(conn, subject, "RequestWithContext")()
					_, err = conn.RequestWithContext(ctx, subject, nil)
				}()
				raw.Returned(err)
			}
			if !nested || !errors.Is(err, row.wantErr) {
				t.Fatalf("the outer request returned %v with its context asked %t, want %v", err, nested, row.wantErr)
			}
			candidates, ends := awaitEnded(t, path)
			if len(candidates) != 1 || ends[candidates[0].ID] != row.want {
				t.Fatalf("candidates %+v ended %v, want the outer one %s", candidates, ends, row.want)
			}
		})
	}
}

type streamRead func(context.Context) (string, error)

func legacyStreamRead(js nats.JetStreamContext) streamRead {
	return func(ctx context.Context) (string, error) {
		info, err := js.StreamInfo("same", nats.Context(ctx))
		if err != nil {
			return "", err
		}
		return info.Config.Name, nil
	}
}

func wrappedStreamRead(t *testing.T, conn *nats.Conn) streamRead {
	t.Helper()
	return legacyStreamRead(tracedContext(t, conn))
}

func unwrappedStreamRead(t *testing.T, conn *nats.Conn) streamRead {
	t.Helper()
	js, err := conn.JetStream(LegacyTrace(conn, nil)...)
	if err != nil {
		t.Fatal(err)
	}
	return legacyStreamRead(js)
}

func typedStreamRead(t *testing.T, conn *nats.Conn) streamRead {
	t.Helper()
	made, err := jetstream.New(conn, TypedTrace(conn, nil)...)
	if err != nil {
		t.Fatal(err)
	}
	js := JetStreamNew(made)
	return func(ctx context.Context) (string, error) {
		stream, err := js.Stream(ctx, "same")
		if err != nil {
			return "", err
		}
		return stream.CachedInfo().Config.Name, nil
	}
}

func TestAnInnerRequestsReplyNeverSettlesTheOuterRequest(t *testing.T) {
	const (
		subject = "$JS.API.STREAM.INFO.same"
		missing = `{"type":"io.nats.jetstream.api.v1.stream_info_response","error":{"code":404,"err_code":10059,"description":"stream not found"}}`
		found   = `{"type":"io.nats.jetstream.api.v1.stream_info_response","config":{"name":"same"}}`
	)
	panicked := errors.New("the inner request's context panicked")
	_, uri := testnats.StartConfig(t, `authorization { users: [
		{ user: "admin", password: "admin" },
		{ user: "reader", password: "reader", permissions: { publish: { allow: ">", deny: "refused" }, subscribe: ">" } }
	] }`, nil, false)
	for _, row := range []struct {
		name           string
		outer, inner   func(*testing.T, *nats.Conn) streamRead
		settled, ended string
		wantErr        error
		want           string
	}{
		{"fenced, then answered", wrappedStreamRead, wrappedStreamRead, "fenced", "answered", nats.ErrStreamNotFound, "confirmed"},
		{"typed, fenced, then answered", typedStreamRead, typedStreamRead, "fenced", "answered", jetstream.ErrStreamNotFound, "confirmed"},
		{"dropped as it opens, then answered", wrappedStreamRead, wrappedStreamRead, "dropped", "answered", nats.ErrStreamNotFound, "dropped"},
		{"fenced, then canceled", wrappedStreamRead, wrappedStreamRead, "fenced", "canceled", context.Canceled, "confirmed"},
		{"fenced, then panicked", wrappedStreamRead, wrappedStreamRead, "fenced", "panicked", panicked, "confirmed"},
		{"in the outer scope, answered", wrappedStreamRead, unwrappedStreamRead, "", "answered", nats.ErrStreamNotFound, "confirmed"},
		{"in the outer scope, fenced, then answered", wrappedStreamRead, unwrappedStreamRead, "fenced", "answered", nats.ErrStreamNotFound, "confirmed"},
		{"in the outer scope, fenced, then canceled", wrappedStreamRead, unwrappedStreamRead, "fenced", "canceled", context.Canceled, "confirmed"},
		{"in no scope, fenced, then answered", unwrappedStreamRead, unwrappedStreamRead, "fenced", "answered", nats.ErrStreamNotFound, "confirmed"},
		{"in no scope, fenced, then canceled", unwrappedStreamRead, unwrappedStreamRead, "fenced", "canceled", context.Canceled, "confirmed"},
	} {
		t.Run(row.name, func(t *testing.T) {
			path := recorderFile(t)
			responder, err := nats.Connect(uri, asUser(uri, "admin"))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(responder.Close)
			requested := make(chan *nats.Msg, 2)
			if _, err := responder.ChanSubscribe(subject, requested); err != nil {
				t.Fatal(err)
			}
			if err := responder.Flush(); err != nil {
				t.Fatal(err)
			}
			conn, dialer := tracedConnection(t, uri, asUser(uri, "reader"), nats.ErrorHandler(func(nc *nats.Conn, sub *nats.Subscription, err error) {
				if sub == nil && errors.Is(err, nats.ErrPermissionViolation) {
					Denied(nc)
				}
			}))
			local := conn.LocalAddr()
			readOuter, readInner := row.outer(t, conn), row.inner(t, conn)
			base, cancelBase := context.WithTimeout(testwait.Context(t), time.Minute)
			defer cancelBase()
			waiting, cancelInner := context.WithCancel(base)
			defer cancelInner()
			outer := &reentrantRecorderContext{Context: base, method: "Err"}
			inner := &reentrantRecorderContext{Context: waiting, method: "Err"}
			innerReturned := make(chan error, 1)
			var reads atomic.Int64
			var writeFailed atomic.Bool
			connectionFor(conn).transport.Snapshot = func() Source {
				source := dialer.source()
				source.WriteFailed = writeFailed.Load()
				switch reads.Add(1) {
				case 1:
					outer.call = func() {
						var err error
						defer func() {
							if failure, ok := recover().(error); ok {
								err = failure
							}
							innerReturned <- err
						}()
						_, err = readInner(inner)
					}
				case 2:
					source.Closed = row.settled == "dropped"
				}
				return source
			}
			type result struct {
				name string
				err  error
			}
			outerReturned := make(chan result, 1)
			go func() {
				name, err := readOuter(outer)
				outerReturned <- result{name, err}
			}()
			request := testwait.Receive(t, "the inner request", requested)
			if row.settled == "fenced" {
				if err := conn.Publish("refused", nil); err != nil {
					t.Fatal(err)
				}
				testwait.Until(t, "another request's refusal to fence the inner request", func() (int, bool) {
					count := len(confirmedLines(t, path))
					return count, count == 1
				})
			}
			switch row.ended {
			case "answered":
				if err := request.Respond([]byte(missing)); err != nil {
					t.Fatal(err)
				}
			case "panicked":
				inner.call = func() { panic(panicked) }
				cancelInner()
			case "canceled":
				cancelInner()
			}
			if err := testwait.Receive(t, "the inner request to return", innerReturned); !errors.Is(err, row.wantErr) {
				t.Fatalf("the inner request returned %v, want %v", err, row.wantErr)
			}
			request = testwait.Receive(t, "the outer request", requested)
			writeFailed.Store(true)
			if err := request.Respond([]byte(found)); err != nil {
				t.Fatal(err)
			}
			if got := testwait.Receive(t, "the outer request to return", outerReturned); got.err != nil || got.name != "same" {
				t.Fatalf("the outer request returned %q, %v, want its own stream", got.name, got.err)
			}
			conn.Close()
			candidates, ends := awaitEnded(t, path)
			if len(candidates) != 2 || candidates[0].Subject != subject || candidates[1].Subject != subject ||
				candidates[0].LocalAddr != local || candidates[1].LocalAddr != local ||
				ends[candidates[0].ID] != "confirmed" || ends[candidates[1].ID] != row.want {
				t.Fatalf("candidates %+v ended %v, want the outer request confirmed by its own reply and the inner one %s", candidates, ends, row.want)
			}
		})
	}
}

func TestATracedRequestEndsOnGoexit(t *testing.T) {
	path := recorderFile(t)
	_, uri := testnats.Start(t)
	conn, dialer := tracedConnection(t, uri)
	base, cancel := context.WithTimeout(testwait.Context(t), time.Minute)
	defer cancel()
	ctx := &reentrantRecorderContext{Context: base, method: "Err"}
	var first atomic.Bool
	connectionFor(conn).transport.Snapshot = func() Source {
		if first.CompareAndSwap(false, true) {
			ctx.call = runtime.Goexit
		}
		return dialer.source()
	}
	read := wrappedStreamRead(t, conn)
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = read(ctx)
		t.Error("the traced request returned after Goexit")
	}()
	testwait.Receive(t, "the traced request to end with its goroutine", done)
	candidates, ends := awaitEnded(t, path)
	if len(candidates) != 1 || ends[candidates[0].ID] != "dropped" {
		t.Fatalf("Goexit left candidates %+v ended %v, want one unsent request dropped", candidates, ends)
	}
	if name, err := read(base); name != "" || !errors.Is(err, nats.ErrStreamNotFound) {
		t.Fatalf("the later request returned %q, %v, want not found", name, err)
	}
	candidates, ends = awaitEnded(t, path)
	if len(candidates) != 2 || ends[candidates[0].ID] != "dropped" || ends[candidates[1].ID] != "confirmed" {
		t.Fatalf("candidates %+v ended %v, want only the later request confirmed", candidates, ends)
	}
}

func TestRepeatedRequestPathsHaveOnlyTheirNewestResponseOwner(t *testing.T) {
	const (
		subject = "$JS.API.STREAM.INFO.same"
		found   = `{"type":"io.nats.jetstream.api.v1.stream_info_response","config":{"name":"same"}}`
	)
	_, uri := testnats.StartConfig(t, "", nil, true)
	for _, row := range []struct {
		name                        string
		dropped, fenceNew, fenceOld bool
		wantOld, wantNew            string
	}{
		{"new request already dropped", true, false, false, "", "dropped"},
		{"new request fenced before its reply", false, true, false, "", "confirmed"},
		{"old fence finishes in the new observer", false, false, true, "confirmed", "confirmed"},
	} {
		t.Run(row.name, func(t *testing.T) {
			path := recorderFile(t)
			responder, err := nats.Connect(uri)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(responder.Close)
			requested := make(chan *nats.Msg, 2)
			if _, err := responder.ChanSubscribe(subject, requested); err != nil {
				t.Fatal(err)
			}
			if err := responder.Flush(); err != nil {
				t.Fatal(err)
			}
			conn, dialer := tracedConnection(t, uri)
			state := connectionFor(conn)
			var dropNext atomic.Bool
			state.transport.Snapshot = func() Source {
				source := dialer.source()
				source.Closed = dropNext.Swap(false)
				return source
			}
			var old *candidate
			sent := 0
			js, err := conn.JetStream(LegacyTrace(conn, []nats.JSOpt{nats.ClientTrace{
				RequestSent: func(string, []byte) {
					sent++
					if sent == 2 && row.fenceOld {
						fence(state, []*candidate{old})
					}
				},
			}})...)
			if err != nil {
				t.Fatal(err)
			}
			read := legacyStreamRead(js)
			base, cancelBase := context.WithTimeout(testwait.Context(t), time.Minute)
			defer cancelBase()
			first, cancelFirst := context.WithCancel(base)
			defer cancelFirst()
			type result struct {
				name string
				err  error
			}
			again := make(chan struct{})
			returned := make(chan result, 2)
			go func() {
				for i, ctx := range []context.Context{first, base} {
					name, err := read(ctx)
					returned <- result{name, err}
					if i == 0 {
						select {
						case <-again:
						case <-base.Done():
							return
						}
					}
				}
			}()
			testwait.Receive(t, "the first request to reach the server", requested)
			cancelFirst()
			if got := testwait.Receive(t, "the first request to return", returned); got.name != "" || !errors.Is(got.err, context.Canceled) {
				t.Fatalf("the first request returned %q, %v, want its cancellation", got.name, got.err)
			}
			initial, ends := resolved(t, path)
			if len(initial) != 1 || len(ends) != 0 {
				t.Fatalf("the unanswered first request recorded %+v, %v, want one pending candidate", initial, ends)
			}
			requests.Lock()
			old = requests.open[initial[0].ID]
			requests.Unlock()
			dropNext.Store(row.dropped)
			close(again)
			request := testwait.Receive(t, "the second request at the same call site", requested)
			if row.fenceNew {
				queued := recorderLines(t, path)
				requests.Lock()
				newest := requests.open[queued[len(queued)-1].ID]
				requests.Unlock()
				fence(state, []*candidate{newest})
			}
			if err := request.Respond([]byte(found)); err != nil {
				t.Fatal(err)
			}
			if got := testwait.Receive(t, "the second request to return", returned); got.name != "same" || got.err != nil {
				t.Fatalf("the second request returned %q, %v, want its own stream", got.name, got.err)
			}
			candidates, ends := resolved(t, path)
			if len(candidates) != 2 || ends[candidates[0].ID] != row.wantOld || ends[candidates[1].ID] != row.wantNew {
				t.Fatalf("candidates %+v ended %v, want the old request %q and the new one %q", candidates, ends, row.wantOld, row.wantNew)
			}
			conn.Close()
			candidates, ends = awaitEnded(t, path)
			wantOld := row.wantOld
			if wantOld == "" {
				wantOld = "dropped"
			}
			if ends[candidates[0].ID] != wantOld || ends[candidates[1].ID] != row.wantNew {
				t.Fatalf("after close, candidates %+v ended %v, want the old request %q and the new one %q", candidates, ends, wantOld, row.wantNew)
			}
		})
	}
}

func handleStreamInfo(t *testing.T, uri string, handle nats.MsgHandler) {
	t.Helper()
	responder, err := nats.Connect(uri)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(responder.Close)
	if _, err := responder.Subscribe("$JS.API.STREAM.INFO.same", handle); err != nil {
		t.Fatal(err)
	}
	if err := responder.Flush(); err != nil {
		t.Fatal(err)
	}
}

func respondWithStream(request *nats.Msg) error {
	return request.Respond([]byte(`{"type":"io.nats.jetstream.api.v1.stream_info_response","config":{"name":"same"}}`))
}

func TestAnUnrecordedSendTakesTheResponsePathOfAPendingRequest(t *testing.T) {
	path := recorderFile(t)
	_, uri := testnats.StartConfig(t, "", nil, true)
	base, cancelBase := context.WithTimeout(testwait.Context(t), time.Minute)
	defer cancelBase()
	recorded, cancelRecorded := context.WithCancel(base)
	defer cancelRecorded()
	handleStreamInfo(t, uri, func(request *nats.Msg) {
		if recorded.Err() == nil {
			cancelRecorded()
		} else if err := respondWithStream(request); err != nil {
			t.Errorf("answer the unrecorded request: %v", err)
		}
	})
	conn, _ := tracedConnection(t, uri)
	state := connectionFor(conn)
	read := unwrappedStreamRead(t, conn)
	for i, send := range []struct {
		name string
		ctx  context.Context
		want error
	}{
		{"recorded", recorded, context.Canceled},
		{"unrecorded", base, nil},
	} {
		if i == 1 {
			if err := os.Unsetenv(sitesVariable); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := read(send.ctx); !errors.Is(err, send.want) {
			t.Fatalf("the %s request returned %v, want %v", send.name, err, send.want)
		}
		if candidates, ends := resolved(t, path); len(candidates) != 1 || len(ends) != 0 {
			t.Fatalf("after the %s request, candidates %+v ended %v, want only the canceled one, pending", send.name, candidates, ends)
		}
	}
	t.Setenv(sitesVariable, path)
	conn.Close()
	candidates, ends := awaitEnded(t, path)
	if len(candidates) != 1 || ends[candidates[0].ID] != "dropped" {
		t.Fatalf("candidates %+v ended %v, want the canceled request dropped by the close", candidates, ends)
	}
	requireNoResponseOwner(t, state)
}

//nolint:paralleltest // t.Setenv in recorderFile changes the process-wide recorder destination.
func TestTwoGoroutinesOfOneClosureTakeTheirOwnReplies(t *testing.T) {
	path := recorderFile(t)
	_, uri := testnats.StartConfig(t, "", nil, true)
	requested := make(chan *nats.Msg, 2)
	handleStreamInfo(t, uri, func(request *nats.Msg) { requested <- request })
	conn, _ := tracedConnection(t, uri)
	state := connectionFor(conn)
	held, sending := make(chan struct{}), make(chan struct{})
	send := sync.OnceFunc(func() { close(sending) })
	t.Cleanup(send)
	var sent atomic.Int64
	js, err := conn.JetStream(LegacyTrace(conn, []nats.JSOpt{nats.ClientTrace{RequestSent: func(string, []byte) {
		if sent.Add(1) == 2 {
			close(held)
			<-sending
		}
	}}})...)
	if err != nil {
		t.Fatal(err)
	}
	read := legacyStreamRead(js)
	ctx := testwait.Context(t)
	returned := make(chan error, 2)
	request := func() {
		_, err := read(ctx)
		returned <- err
	}
	go request()
	first := testwait.Receive(t, "the first goroutine's request", requested)
	go request()
	testwait.Receive(t, "the second goroutine's request to open", held)
	var paths []string
	requests.Lock()
	for _, r := range requests.open {
		if r.connection == state {
			paths = append(paths, r.response.frames)
		}
	}
	requests.Unlock()
	if len(paths) != 2 || paths[0] == "" || paths[0] != paths[1] {
		t.Fatalf("the open requests have the frames %q, want two equal paths", paths)
	}
	if err := respondWithStream(first); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the first goroutine's request to return", returned); err != nil {
		t.Fatalf("the first goroutine's request returned %v, want its stream", err)
	}
	send()
	if err := respondWithStream(testwait.Receive(t, "the second goroutine's request", requested)); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the second goroutine's request to return", returned); err != nil {
		t.Fatalf("the second goroutine's request returned %v, want its stream", err)
	}
	conn.Close()
	candidates, ends := awaitEnded(t, path)
	if len(candidates) != 2 || ends[candidates[0].ID] != "confirmed" || ends[candidates[1].ID] != "confirmed" {
		t.Fatalf("candidates %+v ended %v, want each request confirmed by its own reply", candidates, ends)
	}
	requireNoResponseOwner(t, state)
}

func reconnected(t *testing.T, conn *nats.Conn, dialer *socketDialer) Source {
	t.Helper()
	kicked := dialer.source()
	dialer.kick()
	return testwait.Until(t, "the connection to come back on a new socket", func() (Source, bool) {
		newest := dialer.source()
		return newest, conn.IsConnected() && newest.Socket != kicked.Socket
	})
}

// TestARequestIsConfirmedOnTheSocketThatQueuedIt: a request opens on one socket, and its connection
// comes back on another before nats.go queues it. Its reply, or the fence of its unanswered call,
// confirms it with the second socket's endpoints. It fails where the opening socket decides either.
func TestARequestIsConfirmedOnTheSocketThatQueuedIt(t *testing.T) {
	for _, row := range []struct {
		user string
		want error
	}{
		{"admin", nats.ErrNoMatchingStream},
		{"reader", context.Canceled},
	} {
		t.Run(row.user, func(t *testing.T) {
			path := recorderFile(t)
			uri := startRefusing(t)
			ctx, cancel := context.WithCancel(testwait.Context(t))
			defer cancel()
			conn, dialer := tracedConnection(t, uri, asUser(uri, row.user), nats.ReconnectWait(10*time.Millisecond),
				nats.ErrorHandler(func(_ *nats.Conn, sub *nats.Subscription, err error) {
					if sub == nil && errors.Is(err, nats.ErrPermissionViolation) {
						cancel()
					}
				}))
			opened := dialer.source()
			var queued Source
			js := tracedContext(t, conn, nats.ClientTrace{RequestSent: func(string, []byte) { queued = reconnected(t, conn, dialer) }})
			if _, err := js.StreamNameBySubject("moved", nats.Context(ctx)); !errors.Is(err, row.want) {
				t.Fatalf("the request returned %v, want %v", err, row.want)
			}
			awaitEnded(t, path)
			lines := recorderLines(t, path)
			if len(lines) != 2 || lines[0].LocalAddr != opened.LocalAddr || lines[1].Event != "confirmed" ||
				lines[1].LocalAddr != queued.LocalAddr || lines[1].RemoteAddr != queued.RemoteAddr || queued.LocalAddr == opened.LocalAddr {
				t.Fatalf("recorded %+v, want the request opened on %s and confirmed on %s", lines, opened.LocalAddr, queued.LocalAddr)
			}
		})
	}
}

// TestAReplacementSocketsFenceConfirmsNoEarlierReceipt: a request queued on a socket that a reconnect
// replaced has nothing in common with the new socket's round trip, which succeeds.
func TestAReplacementSocketsFenceConfirmsNoEarlierReceipt(t *testing.T) {
	path := recorderFile(t)
	_, uri := testnats.Start(t)
	conn, dialer := tracedConnection(t, uri, nats.ReconnectWait(10*time.Millisecond))
	const subject = "$JS.API.STREAM.INFO.S"
	defer Enter("replaced-socket")()
	raw := Raw(testwait.Context(t), conn, subject)
	func() {
		defer NativePublication(conn, subject, "PublishRequest")()
		if err := conn.PublishRequest(subject, conn.NewInbox(), nil); err != nil {
			t.Fatal(err)
		}
	}()
	replaced := dialer.source()
	newest := reconnected(t, conn, dialer)
	if receipt := raw.candidate.receipt.Load(); receipt == nil || *receipt != replaced.Socket {
		t.Fatalf("the receipt is %v, want the replaced socket", receipt)
	}
	if batch := eligibleCandidates(connectionFor(conn), newest.Socket); len(batch) != 0 {
		t.Fatalf("the new socket's fence took %d candidates, want none", len(batch))
	}
	if err := conn.FlushTimeout(5 * time.Second); err != nil {
		t.Fatalf("the new socket's round trip failed: %v", err)
	}
	raw.Returned(context.Canceled)
	candidates, ends := awaitEnded(t, path)
	if len(candidates) != 1 || ends[candidates[0].ID] != "dropped" {
		t.Fatalf("candidates %+v ended %v, want the replaced socket's request dropped", candidates, ends)
	}
}

type hooklessDialer struct{ dialer *socketDialer }

func (d hooklessDialer) Dial(network, address string) (net.Conn, error) {
	return d.dialer.Dial(network, address)
}

// TestADialerWithoutTheHookConfirmsNoAnsweredRequest: a connection whose dialer lacks
// ObservePublications has no receipts, so its answered requests are dropped. It fails where a reply
// alone confirms one.
func TestADialerWithoutTheHookConfirmsNoAnsweredRequest(t *testing.T) {
	path := recorderFile(t)
	_, uri := testnats.Start(t)
	dialer := &socketDialer{}
	conn, err := nats.Connect(uri, nats.SetCustomDialer(hooklessDialer{dialer}), nats.ReconnectBufSize(-1))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(conn.Close)
	registerConnection(conn, Transport{Snapshot: dialer.source, Timeout: 5 * time.Second})
	ctx := testwait.Context(t)
	if _, err := tracedContext(t, conn).StreamInfo("S", nats.Context(ctx)); !errors.Is(err, nats.ErrStreamNotFound) {
		t.Fatalf("the traced request returned %v, want not found", err)
	}
	defer Enter("hookless")()
	raw := Raw(ctx, conn, "$JS.API.STREAM.INFO.S")
	nativeTestRequest(t, ctx, conn, "$JS.API.STREAM.INFO.S")
	raw.Answered()
	raw.Returned(nil)
	proofs, ends := latestEvidence(t, path)
	if len(proofs) != 2 || len(ends) != 2 {
		t.Fatalf("recorded %d requests with ends %v, want two dropped", len(proofs), ends)
	}
	for id, end := range ends {
		if end != "dropped" {
			t.Errorf("request %d ended %q without a receipt, want dropped", id, end)
		}
	}
}
