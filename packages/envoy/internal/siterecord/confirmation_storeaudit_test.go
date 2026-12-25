//go:build storeaudit

package siterecord

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// socketDialer keeps the newest socket it dialed, as internal/bus's severable dialer does, and can
// hold what each of its sockets reads (pauseReads) until resumeReads.
type socketDialer struct {
	mu     sync.Mutex
	newest net.Conn
	paused chan struct{}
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

// pausableConn hands nats.go what it read only once its dialer holds no pause, so a read already
// waiting when the pause begins holds its bytes too.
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

// resolved is each candidate of path with its one terminal event, "" while it has none. A second
// candidate or terminal line of one id fails t.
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
			ends[r.ID] = r.Event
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

// awaitEnded waits until each candidate of path has its terminal event.
func awaitEnded(t *testing.T, path string) ([]record, map[uint64]string) {
	t.Helper()
	testwait.Until(t, "each candidate to be confirmed or dropped", func() (struct{}, bool) {
		candidates, ends := resolved(t, path)
		return struct{}{}, len(candidates) > 0 && len(ends) == len(candidates)
	})
	return resolved(t, path)
}

func framesHold(r record, function string) bool {
	for _, f := range r.Frames {
		if strings.HasSuffix(f.Function, "."+function) {
			return true
		}
	}
	return false
}

// tracedConnection is a connection whose source the recorder reads from its dialer.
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

// TestARefusalConfirmsTheParkedRequestBeforeItReturns: a refusal's fence confirms the refused
// request still parked in its wait, from the goroutine dump; once confirmed, it is no later fence's
// candidate, and its return adds no terminal line. It fails where the parked check does not match
// the dump this build prints.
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
	if batch := eligibleCandidates(c, c.source().Socket, newestOpen(c), parkedRequests(allStacks())); len(batch) != 0 {
		t.Fatalf("after its confirmation a later refusal's fence would take %d candidates, want none", len(batch))
	}
	cancel()
	testwait.Receive(t, "the canceled request to return", returned)
	candidates, ends := resolved(t, path)
	if len(candidates) != 1 || len(ends) != 1 || ends[candidates[0].ID] != "confirmed" {
		t.Fatalf("candidates %+v ended %v, want one confirmed once", candidates, ends)
	}
}

// TestAKickedLegacyBucketReadKeepsItsConfirmedSite: a legacy bucket's Get builds its own context
// and has no wrapper, so only the refusal's fence, from the dump, can confirm its refused
// STREAM.MSG.GET. A kick that then ends its wait keeps that confirmation and the read's frames.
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
	if batch := eligibleCandidates(state, source.Socket, map[uint64]uint64{r.goroutine: r.id}, map[uint64]bool{r.goroutine: true}); len(batch) != 0 {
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

// TestParkedRequestsRequireTheSelectAfterThePublish: only a goroutine parked in the select of
// requestWithContext, under RequestWithContext from a traced or hooked caller, is in the write
// buffer; a goroutine waiting for the connection lock before its publish, and one under any other
// caller, are not.
func TestParkedRequestsRequireTheSelectAfterThePublish(t *testing.T) {
	lib := natsSource()
	request := lib.legacy + ".(*Conn).requestWithContext(0x1, {0x2, 0x3})\n\t" + lib.legacyDir + "/context.go:67 +0x123\n"
	public := lib.legacy + ".(*Conn).RequestWithContext(...)\n\t" + lib.legacyDir + "/context.go:37\n"
	traced := lib.legacy + ".(*js).apiRequestWithContext(0x4, {0x5, 0x6})\n\t" + lib.legacyDir + "/js.go:3749 +0x77\n"
	for _, row := range []struct {
		name, stack string
		want        bool
	}{
		{"parked after its publish", "goroutine 42 [select]:\n" + request + public + traced, true},
		{"parked for minutes", "goroutine 42 [select, 3 minutes]:\n" + request + public + traced, true},
		{"waiting for the connection lock", "goroutine 42 [sync.Mutex.Lock]:\nsync.runtime_SemacquireMutex(0x1)\n\t/go/src/runtime/sema.go:95 +0x25\n" + request + public + traced, false},
		{"another line of requestWithContext", "goroutine 42 [select]:\n" + strings.Replace(request, "context.go:67", "context.go:60", 1) + public + traced, false},
		{"RequestMsgWithContext", "goroutine 42 [select]:\n" + request + strings.Replace(public, "RequestWithContext", "RequestMsgWithContext", 1) + traced, false},
		{"an untraced caller", "goroutine 42 [select]:\n" + request + public + "example.com/unhooked.call(0x1)\n\t/src/unhooked.go:12 +0x9\n", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			if got := parkedRequests([]byte(row.stack))[42]; got != row.want {
				t.Fatalf("parked = %t, want %t", got, row.want)
			}
		})
	}
}

// TestAFenceConfirmsOnlyOnTheCandidatesSocket: a fence confirms a returned candidate only when
// its PONG came and the newest socket, read after it, is still the candidate's and saw no failed
// write. A call still running has nothing for a fence to confirm, and a fence still running has
// confirmed nothing.
func TestAFenceConfirmsOnlyOnTheCandidatesSocket(t *testing.T) {
	for _, row := range []struct {
		name     string
		change   func(*Source)
		flushErr error
		want     string
	}{
		{"the same socket", func(*Source) {}, nil, "confirmed"},
		{"a PONG on a newer socket", func(s *Source) { s.Socket = new(int) }, nil, "dropped"},
		{"a write that failed with no bytes", func(s *Source) { s.WriteFailed = true }, nil, "dropped"},
		{"a flush the kick ended", func(*Source) {}, nats.ErrConnectionClosed, "dropped"},
	} {
		t.Run(row.name, func(t *testing.T) {
			path := recorderFile(t)
			source := Source{Socket: new(int), LocalAddr: "127.0.0.1:50000", RemoteAddr: "127.0.0.1:4222"}
			state := &connection{transport: Transport{Snapshot: func() Source { return source }, Timeout: time.Second}}
			r := openRequest(state, nil, "$JS.API.STREAM.INFO.S", 0)
			if batch := eligibleCandidates(state, source.Socket, nil, nil); len(batch) != 0 {
				t.Fatalf("a call still running gave a fence %d candidates", len(batch))
			}
			markReturned(r, nil)
			batch := eligibleCandidates(state, source.Socket, nil, nil)
			if len(batch) != 1 {
				t.Fatalf("a returned call gave a fence %d candidates, want 1", len(batch))
			}
			if _, ends := resolved(t, path); ends[r.id] != "" {
				t.Fatalf("a fence still running ended the candidate %q", ends[r.id])
			}
			row.change(&source)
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
	answered := Raw(testwait.Context(t), conn, "$JS.API.STREAM.INFO.S")
	if err := conn.PublishRequest("$JS.API.STREAM.INFO.S", inbox, nil); err != nil {
		t.Fatal(err)
	}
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

// TestAClosingFenceConfirmsTheRequestTheCloseCutsOff: the server refuses a traced STREAM.NAMES and
// answers nothing, so the call waits parked after its publish when the connection closes, as a
// process's own wait does when it stops or exits. Closing fences it on its socket before the
// close, so the close that ends the wait leaves it confirmed. A request opened but not sent when
// Closing runs has nothing that proves it sent: the fence leaves it open, and the close drops it.
// It fails where only a reply or a later fence confirms a request, where Closing takes a request it
// cannot prove sent, and where the close leaves a request open.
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
	testwait.Until(t, "the refused request to park after its publish", func() (int, bool) {
		parked := len(parkedRequests(allStacks()))
		return parked, parked == 1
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

// TestAClosingFenceWaitsForACallWhoseContextEndedBeforeTheClose: a stop cancels a call's context
// after its request is on the wire and closes the connection before the call has returned, so the
// call is neither parked in nats.go's wait nor returned when Closing runs. Closing waits for it to
// return and then confirms it by its PONG, before the close. It fails where Closing fences at once,
// so the close drops a request the server received.
func TestAClosingFenceWaitsForACallWhoseContextEndedBeforeTheClose(t *testing.T) {
	path := recorderFile(t)
	_, uri := testnats.Start(t)
	conn, _ := tracedConnection(t, uri)
	ctx, cancel := context.WithCancel(testwait.Context(t))
	cut := Raw(ctx, conn, "$JS.API.STREAM.INFO.S")
	if err := conn.PublishRequest("$JS.API.STREAM.INFO.S", conn.NewRespInbox(), nil); err != nil {
		t.Fatal(err)
	}
	if err := conn.Flush(); err != nil {
		t.Fatal(err)
	}
	cancel()
	closed := make(chan struct{})
	go func() {
		Closing(conn)
		conn.Close()
		close(closed)
	}()
	testwait.Until(t, "Closing to wait for the call that has not returned", func() (bool, bool) {
		waiting := strings.Contains(string(allStacks()), "siterecord.Closing(")
		return waiting, waiting
	})
	cut.Returned(ctx.Err())
	testwait.Receive(t, "the close", closed)
	candidates, ends := awaitEnded(t, path)
	if len(candidates) != 1 || ends[candidates[0].ID] != "confirmed" {
		t.Fatalf("candidates %+v ending %v, want the cut-off STREAM.INFO confirmed", candidates, ends)
	}
}

// TestAClosingFenceWaitsForACallCanceledWhileItLooks: a stop can cancel a call after Closing has
// looked for calls whose context ended and before it reads the goroutines, as the bus's Close
// cancels its periodic reads from a goroutine of its own (Client.untilStopped). The call has then
// left nats.go's wait without having returned, so the goroutines show it neither parked nor
// returned. Closing waits for it to return and confirms it by its PONG, before the close. It fails
// where Closing reads the goroutines once, so the close drops a request the server received.
func TestAClosingFenceWaitsForACallCanceledWhileItLooks(t *testing.T) {
	path := recorderFile(t)
	_, uri := testnats.Start(t)
	dialer := &socketDialer{}
	conn, err := nats.Connect(uri, nats.SetCustomDialer(dialer), nats.ReconnectBufSize(-1))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(conn.Close)
	var armed atomic.Bool
	looking, look := make(chan struct{}), make(chan struct{})
	registerConnection(conn, Transport{Timeout: 5 * time.Second, Snapshot: func() Source {
		if armed.CompareAndSwap(true, false) {
			close(looking)
			<-look
		}
		return dialer.source()
	}})
	ctx, cancel := context.WithCancel(testwait.Context(t))
	cut := Raw(ctx, conn, "$JS.API.STREAM.INFO.S")
	if err := conn.PublishRequest("$JS.API.STREAM.INFO.S", conn.NewRespInbox(), nil); err != nil {
		t.Fatal(err)
	}
	if err := conn.Flush(); err != nil {
		t.Fatal(err)
	}
	armed.Store(true)
	closed := make(chan struct{})
	go func() {
		Closing(conn)
		conn.Close()
		close(closed)
	}()
	testwait.Receive(t, "Closing to read the connection's socket once it has looked for ended calls", looking)
	cancel()
	close(look)
	waiting := testwait.Until(t, "Closing to wait for the canceled call, or to return", func() (bool, bool) {
		select {
		case <-closed:
			return false, true
		default:
		}
		waiting := strings.Contains(string(allStacks()), "siterecord.awaitEndedCalls(")
		return waiting, waiting
	})
	if !waiting {
		t.Fatal("Closing returned before the canceled call returned, so the close dropped a request the server received")
	}
	cut.Returned(ctx.Err())
	testwait.Receive(t, "the close", closed)
	candidates, ends := awaitEnded(t, path)
	if len(candidates) != 1 || ends[candidates[0].ID] != "confirmed" {
		t.Fatalf("candidates %+v ending %v, want the canceled STREAM.INFO confirmed", candidates, ends)
	}
}

func watchedConnection(t *testing.T, uri string, looked func(), options ...nats.Option) *nats.Conn {
	t.Helper()
	dialer := &socketDialer{}
	conn, err := nats.Connect(uri, append([]nats.Option{nats.SetCustomDialer(dialer), nats.ReconnectBufSize(-1)}, options...)...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(conn.Close)
	registerConnection(conn, Transport{Timeout: 5 * time.Second, Snapshot: func() Source {
		looked()
		return dialer.source()
	}})
	return conn
}

// TestAClosingFenceWaitsForACallItsReplyHasJustWoken: a call whose reply has come has left nats.go's
// wait, and has yet to take its answer, when the connection closes; its context still runs. Closing
// waits for the call to take the answer, which confirms it. It fails where Closing waits only for a
// call whose context ended, so the close drops a request the server answered.
func TestAClosingFenceWaitsForACallItsReplyHasJustWoken(t *testing.T) {
	path := recorderFile(t)
	_, uri := testnats.Start(t)
	var looks atomic.Int64
	conn := watchedConnection(t, uri, func() { looks.Add(1) })
	const subject = "$JS.API.STREAM.INFO.S"
	woken := Raw(testwait.Context(t), conn, subject)
	if _, err := conn.RequestWithContext(testwait.Context(t), subject, nil); err != nil {
		t.Fatal(err)
	}
	before := looks.Load()
	closed := make(chan struct{})
	go func() {
		Closing(conn)
		conn.Close()
		close(closed)
	}()
	waited := testwait.Until(t, "Closing to look at the connection again, or to return", func() (bool, bool) {
		select {
		case <-closed:
			return false, true
		default:
			again := looks.Load() >= before+2
			return again, again
		}
	})
	if !waited {
		t.Fatal("Closing returned before the answered call took its reply, so the close dropped a request the server answered")
	}
	woken.Answered()
	testwait.Receive(t, "the close", closed)
	candidates, ends := awaitEnded(t, path)
	if len(candidates) != 1 || ends[candidates[0].ID] != "confirmed" {
		t.Fatalf("candidates %+v ending %v, want the answered STREAM.INFO confirmed", candidates, ends)
	}
}

// TestAClosingFenceTakesARequestOpenedWhileItLooks: a request opens, is sent and parks in nats.go's
// wait after Closing has read the open requests and before it reads the goroutines. Closing looks
// again and confirms it by its PONG, before the close. It fails where Closing takes only the requests
// its first read found, so the close drops a request the server received.
func TestAClosingFenceTakesARequestOpenedWhileItLooks(t *testing.T) {
	path := recorderFile(t)
	uri := startRefusing(t)
	var armed atomic.Bool
	var js nats.JetStreamContext
	returned := make(chan error, 1)
	conn := watchedConnection(t, uri, func() {
		if !armed.CompareAndSwap(true, false) {
			return
		}
		go func() {
			_, err := js.StreamNameBySubject("refused", nats.Context(testwait.Context(t)))
			returned <- err
		}()
		testwait.Until(t, "the refused request to park after its publish", func() (int, bool) {
			parked := len(parkedRequests(allStacks()))
			return parked, parked == 1
		})
	}, asUser(uri, "reader"), nats.ErrorHandler(quiet))
	js = tracedContext(t, conn)
	armed.Store(true)
	Closing(conn)
	conn.Close()
	if err := testwait.Receive(t, "the cut-off request to return", returned); !errors.Is(err, nats.ErrConnectionClosed) {
		t.Fatalf("the cut-off request returned %v, want the closed connection's error", err)
	}
	candidates, ends := awaitEnded(t, path)
	if len(candidates) != 1 || ends[candidates[0].ID] != "confirmed" {
		t.Fatalf("candidates %+v ending %v, want the STREAM.NAMES sent while Closing looked confirmed", candidates, ends)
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

// TestAParkedGoroutineConfirmsOnlyTheRequestItWasParkedOn: a fence that reads the goroutines parked
// in nats.go's wait takes, of each, only the request it was parked on when the fence read them. Not
// one its goroutine opened after that read, which nothing has shown sent though the parked state the
// fence read stays true of the goroutine; nor one its goroutine left for another request, on another
// connection or for a subject that is no stream request. It fails where the fence takes each
// goroutine's newest request after it read the goroutines, or the newest of the fenced connection.
func TestAParkedGoroutineConfirmsOnlyTheRequestItWasParkedOn(t *testing.T) {
	fresh := func(t *testing.T) (*connection, any) {
		recorderFile(t)
		source := Source{Socket: new(int), LocalAddr: "127.0.0.1:50000", RemoteAddr: "127.0.0.1:4222"}
		return &connection{transport: Transport{Snapshot: func() Source { return source }, Timeout: time.Second}}, source.Socket
	}
	t.Run("a request opened after the goroutines were read", func(t *testing.T) {
		state, socket := fresh(t)
		first := openRequest(state, nil, "$JS.API.STREAM.INFO.A", 0)
		newest := newestOpen(state)
		parked := map[uint64]bool{first.goroutine: true}
		Request{first}.Answered()
		openRequest(state, nil, "$JS.API.STREAM.INFO.B", 0)
		if batch := eligibleCandidates(state, socket, newest, parked); len(batch) != 0 {
			t.Fatalf("the fence took %+v, want none", batch[0])
		}
	})
	for _, next := range []struct {
		name string
		open func()
	}{
		{"a request on another connection", func() {
			other := Source{Socket: new(int), LocalAddr: "127.0.0.1:50001", RemoteAddr: "127.0.0.1:4222"}
			openRequest(&connection{transport: Transport{Snapshot: func() Source { return other }}}, nil, "$JS.API.STREAM.INFO.B", 0)
		}},
		{"a request that is no stream request", func() {
			openRequest(&connection{}, nil, "$JS.API.CONSUMER.INFO.S.d", 0)
		}},
	} {
		t.Run(next.name, func(t *testing.T) {
			state, socket := fresh(t)
			first := openRequest(state, nil, "$JS.API.STREAM.INFO.A", 0)
			next.open()
			if batch := eligibleCandidates(state, socket, newestOpen(state), map[uint64]bool{first.goroutine: true}); len(batch) != 0 {
				t.Fatalf("the fence took %+v, want none", batch[0])
			}
		})
	}
}
