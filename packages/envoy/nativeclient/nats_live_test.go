//go:build natslive

package nativeclient_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"testing/synctest"
	"time"
	_ "unsafe"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/nativeclient"
)

type liveRig struct {
	server  *testnats.Server
	url     string
	service *nats.Conn
	asked   chan *nats.Msg
}

func newLiveRig(t *testing.T, config string) *liveRig {
	t.Helper()
	server, uri := testnats.StartConfig(t, config, nil, true)
	service, err := testnats.ConnectSeed(t, uri, "")
	if err != nil {
		t.Fatalf("connect the services' side: %v", err)
	}
	t.Cleanup(service.Close)
	return &liveRig{server: server, url: uri, service: service, asked: make(chan *nats.Msg, 256)}
}

func (r *liveRig) serve(t *testing.T) {
	t.Helper()
	for _, subjects := range []string{"envoy.roles.v1.>", "envoy.catchup.v1.>"} {
		if _, err := r.service.ChanSubscribe(subjects, r.asked); err != nil {
			t.Fatalf("serve %s: %v", subjects, err)
		}
	}
	if err := r.service.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("serve the two services: %v", err)
	}
}

func (r *liveRig) publish(t *testing.T, subject string, header nats.Header, body string) {
	t.Helper()
	if err := r.service.PublishMsg(&nats.Msg{Subject: subject, Header: header, Data: []byte(body)}); err != nil {
		t.Fatalf("publish on %s: %v", subject, err)
	}
}

func (r *liveRig) config(t *testing.T) nativeclient.NATSConfig {
	return nativeclient.NATSConfig{Servers: []string{r.url}, Session: mySession, Name: "host of " + t.Name(), Drops: new(nativeclient.NATSDrops)}
}

func (r *liveRig) listed(t *testing.T, name string) (subscriptions []string) {
	t.Helper()
	return liveListed(t, r.server, name)
}

func liveConnections(t *testing.T, server *testnats.Server) (names []string, subscriptions [][]string) {
	t.Helper()
	response, err := http.Get(server.MonitorURL() + "/connz?subs=1")
	if err != nil {
		t.Errorf("list the server's connections: %v", err)
		return nil, nil
	}
	defer response.Body.Close()
	var connz struct {
		Connections []struct {
			Name          string   `json:"name"`
			Subscriptions []string `json:"subscriptions_list"`
		} `json:"connections"`
	}
	if err := json.NewDecoder(response.Body).Decode(&connz); err != nil {
		t.Errorf("read the list of the server's connections: %v", err)
		return nil, nil
	}
	for _, c := range connz.Connections {
		names, subscriptions = append(names, c.Name), append(subscriptions, slices.Sorted(slices.Values(c.Subscriptions)))
	}
	return names, subscriptions
}

func liveNames(t *testing.T, server *testnats.Server) []string {
	t.Helper()
	names, _ := liveConnections(t, server)
	return names
}

func liveListed(t *testing.T, server *testnats.Server, name string) []string {
	t.Helper()
	names, subscriptions := liveConnections(t, server)
	at := slices.Index(names, name)
	if at < 0 {
		t.Errorf("the server lists the connections %q, want one named %q", names, name)
		return nil
	}
	return subscriptions[at]
}

type liveEnd struct {
	nativeclient.Connection
	pushes chan string
	lost   chan error
	failed chan error
	drops  *nativeclient.NATSDrops
}

func liveTry(t *testing.T, cfg nativeclient.NATSConfig, under nativeclient.Rights) (*liveEnd, error) {
	t.Helper()
	end := &liveEnd{pushes: make(chan string, 16), lost: make(chan error, 16), failed: make(chan error, 16), drops: cfg.Drops}
	conn, err := nativeclient.NATS(cfg)(testnats.Context(t), under, nativeclient.Events{
		Push:   func(body []byte) { end.pushes <- string(body) },
		Lost:   func(err error) { end.lost <- err },
		Failed: func(err error) { end.failed <- err },
	})
	if err != nil {
		return nil, err
	}
	t.Cleanup(conn.Close)
	end.Connection = conn
	return end, nil
}

func liveDial(t *testing.T, cfg nativeclient.NATSConfig, under nativeclient.Rights) *liveEnd {
	t.Helper()
	end, err := liveTry(t, cfg, under)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	return end
}

func liveDialled(t *testing.T, cfg nativeclient.NATSConfig) (*liveEnd, *nats.Conn) {
	t.Helper()
	connected := make(chan *nats.Conn, 1)
	under := rights("full")
	under.NATS = []nats.Option{nats.ConnectHandler(func(c *nats.Conn) { connected <- c })}
	end := liveDial(t, cfg, under)
	return end, testwait.Receive(t, "the connection of nats.go", connected)
}

func liveSubjects(t *testing.T, under nativeclient.Rights) (role, heartbeat string) {
	t.Helper()
	role, err := native.RoleCallSubject(native.RoleCallVerbRead, mySession, under.Context)
	if err != nil {
		t.Fatal(err)
	}
	heartbeat, err = native.SessionServiceSubject(native.HeartbeatVerb, mySession, under.Context)
	if err != nil {
		t.Fatal(err)
	}
	return role, heartbeat
}

var liveIDs atomic.Uint64

func liveID() string { return fmt.Sprintf("%032x", liveIDs.Add(1)) }

func liveSend(t *testing.T, end *liveEnd, subject, body, id string) nativeclient.Pending {
	t.Helper()
	pending, err := end.Send(subject, nats.Header{native.RoleAuthorityHeader: {"full"}}, []byte(body), id)
	if err != nil {
		t.Fatalf("send %s on %s: %v", body, subject, err)
	}
	return pending
}

func (r *liveRig) ask(t *testing.T, end *liveEnd, subject, body string) (pending nativeclient.Pending, address string) {
	t.Helper()
	id := liveID()
	pending = liveSend(t, end, subject, body, id)
	m := testwait.Receive(t, "the request "+body+" at its service", r.asked)
	if m.Subject != subject || string(m.Data) != body || m.Header.Get("Envoy-Role-Authority") != "full" {
		t.Errorf("the service got %q with %v on %s, want the request as it was sent on %s", m.Data, m.Header, m.Subject, subject)
	}
	parts := strings.Split(subject, ".")
	service, named := "roles", true
	if parts[1] == "catchup" {
		service, named = "catchup", false
	}
	address = strings.Join([]string{"_INBOX_envoy.session", parts[5], parts[6], service, id}, ".")
	if named && m.Reply != address || !named && m.Reply != "" {
		t.Errorf("a request on %s asks for its answer on %q, want %q or, from the read service, nothing", subject, m.Reply, address)
	}
	return pending, address
}

type liveAnswer struct {
	body string
	err  error
}

func liveWait(t *testing.T, pending nativeclient.Pending) <-chan liveAnswer {
	ctx := testnats.Context(t)
	answers := make(chan liveAnswer, 1)
	go func() {
		raw, err := pending.Answer(ctx)
		answers <- liveAnswer{string(raw), err}
	}()
	return answers
}

func liveWant(t *testing.T, what string, pending nativeclient.Pending, want string) {
	t.Helper()
	if got := testwait.Receive(t, what, liveWait(t, pending)); got != (liveAnswer{body: want}) {
		t.Errorf("%s is %q (%v), want %q", what, got.body, got.err, want)
	}
}

func liveWantEnded(t *testing.T, what string, answers <-chan liveAnswer) {
	t.Helper()
	got := testwait.Receive(t, what, answers)
	if got.err == nil || errors.Is(got.err, nativeclient.ErrNoAnswer) {
		t.Errorf("%s ends with %q (%v), want the error of a connection that has ended", what, got.body, got.err)
	}
}

func liveAwaitDrops(t *testing.T, end *liveEnd, want uint64) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("%d dropped answers", want), func() (uint64, bool) {
		n := end.drops.Answers()
		return n, n >= want
	})
	if n := end.drops.Answers(); n != want {
		t.Fatalf("%d answers are counted as dropped, want %d", n, want)
	}
}

func liveGoroutines() []uint64 {
	return slices.Concat(goroutinetest.Running("nats.go:"), goroutinetest.Running("connend.go:"))
}

func liveAwaitGone(t *testing.T, before []uint64) {
	t.Helper()
	testwait.Until(t, "the end of the connection's goroutines", func() ([]uint64, bool) {
		left := slices.DeleteFunc(liveGoroutines(), func(id uint64) bool { return slices.Contains(before, id) })
		return left, len(left) == 0
	})
}

type liveDialer func(net.Conn) net.Conn

func (d liveDialer) DialContext(ctx context.Context, network, address string) (net.Conn, error) {
	conn, err := new(net.Dialer).DialContext(ctx, network, address)
	if err != nil {
		return nil, err
	}
	return d(conn), nil
}

type liveCut struct {
	net.Conn
	afterTheFlush bool
	seen          []byte
}

func (c *liveCut) flushed() bool {
	const handshake = 1
	return bytes.Count(c.seen, []byte("PONG\r\n")) > handshake
}

func (c *liveCut) Read(p []byte) (int, error) {
	broken := &net.OpError{Op: "read", Net: "tcp", Addr: c.RemoteAddr(), Err: os.NewSyscallError("read", syscall.ECONNRESET)}
	if c.flushed() {
		return 0, broken
	}
	n, err := c.Conn.Read(p)
	c.seen = append(c.seen, p[:n]...)
	if c.flushed() && !c.afterTheFlush {
		return 0, broken
	}
	return n, err
}

type liveExpiry struct {
	net.Conn
	isOver *atomic.Bool
	isTold bool
}

func (c *liveExpiry) Read(p []byte) (int, error) {
	if c.isTold {
		return 0, io.EOF
	}
	n, err := c.Conn.Read(p)
	if err == nil && c.isOver.Load() {
		c.isTold = true
		return copy(p, "-ERR 'User Authentication Expired'\r\n"), nil
	}
	return n, err
}

func liveWantNoURL(t *testing.T, err error, uri string) {
	t.Helper()
	server, parseErr := url.Parse(uri)
	if parseErr != nil {
		t.Fatal(parseErr)
	}
	for _, part := range []string{"nats://", "someone", "secret", server.Hostname(), ":" + server.Port()} {
		if strings.Contains(err.Error(), part) {
			t.Errorf("the error %q holds %q, a part of the server's URL", err, part)
		}
	}
}

func withLogin(uri string) string {
	return strings.Replace(uri, "nats://", "nats://someone:secret@", 1)
}

func TestNATSAnAnswerComesUnderThePrefixOfItsService(t *testing.T) {
	t.Parallel()
	r := newLiveRig(t, "")
	r.serve(t)
	under := rights("full")
	end := liveDial(t, r.config(t), under)
	role, heartbeat := liveSubjects(t, under)
	for _, subject := range []string{role, heartbeat, role, heartbeat} {
		pending, address := r.ask(t, end, subject, "asked")
		r.publish(t, address, nil, "answered")
		liveWant(t, "the answer to the request on "+subject, pending, "answered")
	}
	if n := end.drops.Answers(); n != 0 {
		t.Errorf("%d answers are counted as dropped, want none", n)
	}
}

func TestNATSRefusesASubjectOfNeitherService(t *testing.T) {
	t.Parallel()
	r := newLiveRig(t, "")
	all := make(chan *nats.Msg, 16)
	if _, err := r.service.ChanSubscribe(">", all); err != nil {
		t.Fatal(err)
	}
	r.serve(t)
	end := liveDial(t, r.config(t), rights("full"))
	for _, subject := range []string{"", "envoy.roles.v2.read.session.a.b", "envoy.live.session.a.b", "x.envoy.roles.v1.read"} {
		if _, err := end.Send(subject, nil, []byte("refused"), liveID()); err == nil {
			t.Errorf("a request on %q is taken, want it refused", subject)
		}
	}
	role, _ := liveSubjects(t, rights("full"))
	r.ask(t, end, role, "taken")
	if m := testwait.Receive(t, "the first message of the connection", all); string(m.Data) != "taken" {
		t.Errorf("the connection sent %q on %s, a request that it refused", m.Data, m.Subject)
	}
}

func TestNATSAnAnswerCountsOnceAndForItsOpenRequestAlone(t *testing.T) {
	t.Parallel()
	r := newLiveRig(t, "")
	r.serve(t)
	under := rights("full")
	end := liveDial(t, r.config(t), under)
	role, heartbeat := liveSubjects(t, under)
	over, cancel := context.WithCancel(t.Context())
	cancel()
	dropped := uint64(0)
	for _, c := range []struct{ subject, below string }{{role, "roles"}, {heartbeat, "catchup"}} {
		open, opened := r.ask(t, end, c.subject, "open")
		twice, m := r.ask(t, end, c.subject, "answered twice")
		r.publish(t, m, nil, "the first")
		r.publish(t, m, nil, "the second")
		dropped++
		liveAwaitDrops(t, end, dropped)
		liveWant(t, "the answer to a request that is answered twice", twice, "the first")

		late, m := r.ask(t, end, c.subject, "given up")
		if raw, err := late.Answer(over); !errors.Is(err, nativeclient.ErrNoAnswer) {
			t.Errorf("a request whose time is over ends with %q (%v), want ErrNoAnswer", raw, err)
		}
		r.publish(t, m, nil, "late")
		dropped++
		liveAwaitDrops(t, end, dropped)

		r.publish(t, "_INBOX_envoy.session."+mySession+"."+under.Context+"."+c.below+".00000000000000000000000000000000", nil, "nobody's")
		dropped++
		liveAwaitDrops(t, end, dropped)

		r.publish(t, opened, nil, "its own")
		liveWant(t, "the answer to the request that stayed open", open, "its own")
	}
	liveAwaitDrops(t, end, dropped)
	if n := end.drops.Frames(); n != 0 {
		t.Errorf("%d frames are counted, want none", n)
	}
}

func TestNATSNobodyListensIsNoAnswerAtOnce(t *testing.T) {
	t.Parallel()
	r := newLiveRig(t, "")
	under := rights("full")
	end := liveDial(t, r.config(t), under)
	role, _ := liveSubjects(t, under)
	ctx := testnats.Context(t)
	raw, err := liveSend(t, end, role, "nobody", liveID()).Answer(ctx)
	if !errors.Is(err, nativeclient.ErrNoAnswer) || ctx.Err() != nil {
		t.Errorf("a role call that nobody listens for ends with %q (%v), want ErrNoAnswer before its time is over (%v)", raw, err, ctx.Err())
	}
	r.serve(t)
	pending, m := r.ask(t, end, role, "somebody")
	r.publish(t, m, nats.Header{"Status": {"503"}}, "a body")
	liveWant(t, "an answer with the status and a body", pending, "a body")
	if n := end.drops.Answers(); n != 0 {
		t.Errorf("%d answers are counted as dropped, want none", n)
	}
}

func TestNATSAPushReachesTheSessionAndAFrameOfSessionMailDoesNot(t *testing.T) {
	t.Parallel()
	r := newLiveRig(t, "")
	end := liveDial(t, r.config(t), rights("full"))
	live := "envoy.live.session." + mySession + "." + rights("full").Context
	r.publish(t, live, nats.Header{"Nats-Stream": {"ENVOY_MAILBOXES"}, "Nats-Sequence": {"7"}}, "a frame")
	r.publish(t, live, nil, "a push")
	r.publish(t, live, nats.Header{"Envoy-Other": {"1"}}, "a push with a header")
	for _, want := range []string{"a push", "a push with a header"} {
		if got := testwait.Receive(t, want, end.pushes); got != want {
			t.Errorf("the session is pushed %q, want %q", got, want)
		}
	}
	if frames, answers := end.drops.Frames(), end.drops.Answers(); frames != 1 || answers != 0 {
		t.Errorf("%d frames and %d answers are counted as dropped, want 1 and 0", frames, answers)
	}
}

func TestNATSSendKeepsTheOrderAndNeverWaitsForTheNetwork(t *testing.T) {
	t.Parallel()
	const sends = 200
	r := newLiveRig(t, "")
	r.serve(t)
	hold := testnats.StartHandshakeHold(t, r.url)
	cfg := r.config(t)
	cfg.Servers = []string{hold.URL()}
	end, conn := liveDialled(t, cfg)
	role, heartbeat := liveSubjects(t, rights("full"))
	release := hold.HoldWriteLock(t, conn)
	testwait.Returns(t, "every Send while a write of nats.go is stuck", func() {
		for i := range sends {
			subject := role
			if i%3 == 0 {
				subject = heartbeat
			}
			if _, err := end.Send(subject, nil, []byte(strconv.Itoa(i)), liveID()); err != nil {
				t.Errorf("send %d: %v", i, err)
			}
		}
	})
	release()
	for i := range sends {
		if m := testwait.Receive(t, fmt.Sprintf("request %d", i), r.asked); string(m.Data) != strconv.Itoa(i) {
			t.Fatalf("request %s comes in the place of request %d", m.Data, i)
		}
	}
}

func TestNATSARequestThatCannotBeSentEndsAtOnce(t *testing.T) {
	t.Parallel()
	r := newLiveRig(t, "max_payload: 1024\n")
	r.serve(t)
	end := liveDial(t, r.config(t), rights("full"))
	role, _ := liveSubjects(t, rights("full"))
	ctx := testnats.Context(t)
	raw, err := liveSend(t, end, role, strings.Repeat("x", 1025), liveID()).Answer(ctx)
	if !errors.Is(err, nats.ErrMaxPayload) || ctx.Err() != nil {
		t.Errorf("a request past the server's limit ends with %q (%v), want nats.ErrMaxPayload before its time is over (%v)", raw, err, ctx.Err())
	}
	if err := testwait.Receive(t, "the word of the request that cannot be sent", end.failed); !errors.Is(err, nats.ErrMaxPayload) {
		t.Errorf("the session hears %v, want nats.ErrMaxPayload", err)
	}
	pending, m := r.ask(t, end, role, "the next one")
	r.publish(t, m, nil, "answered")
	liveWant(t, "the answer to the next request", pending, "answered")
}

//nolint:paralleltest // it reads the goroutines of the whole process
func TestNATSTheServerEndsTheConnection(t *testing.T) {
	r := newLiveRig(t, "")
	r.serve(t)
	before := liveGoroutines()
	end := liveDial(t, r.config(t), rights("full"))
	role, heartbeat := liveSubjects(t, rights("full"))
	var open []<-chan liveAnswer
	for _, subject := range []string{role, heartbeat, role} {
		pending, _ := r.ask(t, end, subject, "open")
		open = append(open, liveWait(t, pending))
	}
	r.server.Stop(t)
	if err := testwait.Receive(t, "the word that the connection is lost", end.lost); err == nil {
		t.Error("the loss names no reason")
	}
	for i, answers := range open {
		liveWantEnded(t, fmt.Sprintf("open request %d", i), answers)
	}
	if _, err := end.Send(role, nil, []byte("too late"), liveID()); err == nil {
		t.Error("a request is taken after the connection has ended")
	}
	liveAwaitGone(t, before)
	end.Close()
	if len(end.lost) != 0 {
		t.Errorf("the loss is told again: %v", <-end.lost)
	}
}

//nolint:paralleltest // it reads the goroutines of the whole process
func TestNATSCloseEndsEveryAnswerAndIsNoLoss(t *testing.T) {
	r := newLiveRig(t, "")
	r.serve(t)
	before := liveGoroutines()
	end := liveDial(t, r.config(t), rights("full"))
	role, heartbeat := liveSubjects(t, rights("full"))
	var open []<-chan liveAnswer
	for _, subject := range []string{role, heartbeat, role} {
		pending, _ := r.ask(t, end, subject, "open")
		open = append(open, liveWait(t, pending))
	}
	end.Close()
	for i, answers := range open {
		liveWantEnded(t, fmt.Sprintf("open request %d", i), answers)
	}
	if _, err := end.Send(role, nil, []byte("too late"), liveID()); err == nil {
		t.Error("a request is taken after Close")
	}
	end.Close()
	liveAwaitGone(t, before)
	if len(end.lost) != 0 {
		t.Errorf("Close is told as a loss: %v", <-end.lost)
	}
}

func TestNATSCloseDoesNotWaitForTheNetwork(t *testing.T) {
	t.Parallel()
	r := newLiveRig(t, "")
	hold := testnats.StartHandshakeHold(t, r.url)
	cfg := r.config(t)
	cfg.Servers = []string{hold.URL()}
	end, conn := liveDialled(t, cfg)
	role, _ := liveSubjects(t, rights("full"))
	release := hold.HoldWriteLock(t, conn)
	open := liveWait(t, liveSend(t, end, role, "open", liveID()))
	testwait.Returns(t, "Close while a write of nats.go is stuck", end.Close)
	liveWantEnded(t, "the open request", open)
	release()
	testwait.Until(t, "the end of nats.go's connection", func() (nats.Status, bool) { return conn.Status(), conn.IsClosed() })
}

func TestNATSTheEndOfASignInHasAnErrorOfItsOwn(t *testing.T) {
	t.Parallel()
	r := newLiveRig(t, "")
	cfg, isOver := r.config(t), new(atomic.Bool)
	cfg.Dialer = liveDialer(func(conn net.Conn) net.Conn { return &liveExpiry{Conn: conn, isOver: isOver} })
	end := liveDial(t, cfg, rights("full"))
	isOver.Store(true)
	role, _ := liveSubjects(t, rights("full"))
	liveSend(t, end, role, "the last request", liveID())
	if err := testwait.Receive(t, "the word that the sign-in has ended", end.failed); !errors.Is(err, nats.ErrAuthExpired) {
		t.Errorf("the end of the sign-in is told as %v", err)
	}
	if err := testwait.Receive(t, "the word that the connection is lost", end.lost); err == nil {
		t.Error("the loss names no reason")
	}
}

func TestNATSAForcedReconnectEndsTheConnection(t *testing.T) {
	t.Parallel()
	r := newLiveRig(t, "")
	r.serve(t)
	end, conn := liveDialled(t, r.config(t))
	role, _ := liveSubjects(t, rights("full"))
	pending, _ := r.ask(t, end, role, "open")
	open := liveWait(t, pending)
	if err := conn.ForceReconnect(); err != nil {
		t.Fatalf("force a reconnect: %v", err)
	}
	if err := testwait.Receive(t, "the word that the connection is lost", end.lost); err == nil {
		t.Error("the loss names no reason")
	}
	liveWantEnded(t, "the open request", open)
	testwait.Until(t, "the end of nats.go's connection", func() (nats.Status, bool) { return conn.Status(), conn.IsClosed() })
	if len(end.lost) != 0 {
		t.Errorf("the loss is told again: %v", <-end.lost)
	}
}

func TestNATSALossBeforeTheDialReturnsIsTold(t *testing.T) {
	t.Parallel()
	r := newLiveRig(t, "")
	cfg := r.config(t)
	cfg.Dialer = liveDialer(func(conn net.Conn) net.Conn { return &liveCut{Conn: conn, afterTheFlush: true} })
	end := liveDial(t, cfg, rights("full"))
	err := testwait.Receive(t, "the word that the connection is lost", end.lost)
	if err == nil {
		t.Fatal("the loss names no reason")
	}
	liveWantNoURL(t, err, r.url)
}

func TestNATSAFailedDialNamesNATSAndNoPartOfAURL(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name string
		dial func(t *testing.T) (uri string, err error)
	}{
		{"nobody listens", func(t *testing.T) (string, error) {
			host, ports, err := testport.LoopbackPorts(1)
			if err != nil {
				t.Fatal(err)
			}
			uri := withLogin(fmt.Sprintf("nats://%s:%d", host, ports[0]))
			_, err = liveTry(t, nativeclient.NATSConfig{Servers: []string{uri}, Session: mySession, Name: "host"}, rights("full"))
			return uri, err
		}},
		{"the connection breaks while it subscribes", func(t *testing.T) (string, error) {
			r := newLiveRig(t, "")
			cfg := r.config(t)
			cfg.Servers = []string{withLogin(r.url)}
			cfg.Dialer = liveDialer(func(conn net.Conn) net.Conn { return &liveCut{Conn: conn} })
			_, err := liveTry(t, cfg, rights("full"))
			return cfg.Servers[0], err
		}},
		{"the server refuses a subscription", func(t *testing.T) (string, error) {
			r := newLiveRig(t, `authorization { users = [
  { user: "anyone", password: "open" }
  { user: "someone", password: "secret", permissions: { publish: ">", subscribe: "_INBOX_envoy.session.>" } }
] }
no_auth_user: "anyone"
`)
			cfg := r.config(t)
			cfg.Servers = []string{withLogin(r.url)}
			quiet := rights("full")
			quiet.NATS = []nats.Option{nats.ErrorHandler(func(*nats.Conn, *nats.Subscription, error) {})}
			_, err := liveTry(t, cfg, quiet)
			return cfg.Servers[0], err
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			uri, err := c.dial(t)
			if err == nil {
				t.Fatal("the dial succeeds, want an error")
			}
			if !strings.Contains(err.Error(), "NATS") {
				t.Errorf("the error %q does not name NATS", err)
			}
			liveWantNoURL(t, err, uri)
		})
	}
}

type liveHub struct {
	lookUp func() []string
	reach  func(address string) (net.Conn, error)
}

func (h liveHub) LookupHost(context.Context, string) ([]string, error) { return h.lookUp(), nil }

func (h liveHub) DialContext(_ context.Context, _, address string) (net.Conn, error) {
	return h.reach(address)
}

func liveSimulated(ctx context.Context, uri string, hub liveHub) <-chan error {
	dial := nativeclient.NATS(nativeclient.NATSConfig{Servers: []string{uri}, Session: mySession, Name: "host", Resolver: hub, Dialer: hub})
	ended := make(chan error, 1)
	go func() {
		_, err := dial(ctx, rights("full"), nativeclient.Events{})
		ended <- err
	}()
	synctest.Wait()
	return ended
}

func liveWantFailed(t *testing.T, when, uri string, ended <-chan error) {
	t.Helper()
	select {
	case err := <-ended:
		if err == nil || !strings.Contains(err.Error(), "NATS") {
			t.Fatalf("the dial ends %s with %v, want an error that names NATS", when, err)
		}
		liveWantNoURL(t, err, uri)
	default:
		t.Fatalf("the dial still runs %s, want its end", when)
	}
}

func TestNATSALookupAndTwoAddressesThatHangEndAtOneLimit(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		const uri = "nats://someone:secret@hub.example:4222"
		const limit = time.Minute
		hang := limit * 2 / 5
		c := clocktest.New(time.Now())
		ctx, cancel := c.WithTimeout(t.Context(), limit)
		defer cancel()
		late, far := net.Pipe()
		defer far.Close()
		var reached []string
		ended := liveSimulated(ctx, uri, liveHub{
			lookUp: func() []string {
				_ = c.Sleep(t.Context(), hang)
				return []string{"192.0.2.1", "192.0.2.2"}
			},
			reach: func(address string) (net.Conn, error) {
				reached = append(reached, address)
				first := len(reached) == 1
				_ = c.Sleep(t.Context(), hang)
				if first {
					return nil, &net.OpError{Op: "dial", Net: "tcp", Err: syscall.ETIMEDOUT}
				}
				return late, nil
			},
		})
		for _, d := range []time.Duration{hang, hang, limit - 2*hang - 1} {
			c.Advance(d)
			synctest.Wait()
		}
		if len(reached) != 2 || len(ended) != 0 {
			t.Fatalf("just before its limit the dial has reached %q and ended %d times, want both addresses and no end", reached, len(ended))
		}
		c.Advance(1)
		synctest.Wait()
		liveWantFailed(t, fmt.Sprintf("%s after its start", limit), uri, ended)
		c.Advance(hang)
		synctest.Wait()
		_ = far.SetReadDeadline(time.Now())
		if _, err := far.Read(make([]byte, 1)); !errors.Is(err, io.EOF) {
			t.Errorf("a connection that comes after the limit stays open: its other end reads %v, want io.EOF", err)
		}
	})
}

func TestNATSAServerThatClosesEarlyFailsTheDialAtOnce(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		const uri = "nats://someone:secret@192.0.2.1:4222"
		near, far := net.Pipe()
		_ = far.Close()
		ended := liveSimulated(t.Context(), uri, liveHub{reach: func(string) (net.Conn, error) { return near, nil }})
		liveWantFailed(t, "while time stands", uri, ended)
	})
}

// NATS tells the connection, and not the request, that the rights do not allow its subject.
func TestNATSARefusedSubjectIsToldAndEndsNothing(t *testing.T) {
	t.Parallel()
	role, heartbeat := liveSubjects(t, rights("full"))
	r := newLiveRig(t, fmt.Sprintf(`authorization { users = [
  { user: "services", password: "open" }
  { user: "someone", password: "secret", permissions: { publish: %q, subscribe: ">" } }
] }
no_auth_user: "services"
`, role))
	r.serve(t)
	cfg := r.config(t)
	cfg.Servers = []string{withLogin(r.url)}
	end := liveDial(t, cfg, rights("full"))
	refused := liveWait(t, liveSend(t, end, heartbeat, "refused", liveID()))
	err := testwait.Receive(t, "the word that the subject is refused", end.failed)
	if !errors.Is(err, nats.ErrPermissionViolation) || !strings.Contains(err.Error(), heartbeat) {
		t.Errorf("NATS's refusal is told as %q, want one that names %s", err, heartbeat)
	}
	pending, address := r.ask(t, end, role, "allowed")
	r.publish(t, address, nil, "answered")
	liveWant(t, "the answer to the request that is allowed", pending, "answered")
	select {
	case got := <-refused:
		t.Errorf("the refused request ended with %q (%v), want that it goes on without an answer", got.body, got.err)
	case err := <-end.lost:
		t.Errorf("the connection is lost: %v", err)
	default:
	}
}

func TestNATSAHostWithoutRolesNeedsNoRightToThem(t *testing.T) {
	t.Parallel()
	under := rights("full")
	role, heartbeat := liveSubjects(t, under)
	own := mySession + "." + under.Context
	r := newLiveRig(t, fmt.Sprintf(`authorization { users = [
  { user: "services", password: "open" }
  { user: "someone", password: "secret", permissions: { publish: "envoy.catchup.v1.>", subscribe: [%q, %q] } }
] }
no_auth_user: "services"
`, "envoy.live.session."+own, "_INBOX_envoy.session."+own+".catchup.>"))
	r.serve(t)
	cfg := r.config(t)
	cfg.Servers = []string{withLogin(r.url)}
	if _, err := liveTry(t, cfg, under); err == nil || !strings.Contains(err.Error(), "subscriptions") {
		t.Fatalf("with roles the dial ends with %v, want that NATS does not take the subscriptions", err)
	}

	cfg.NoRoles = true
	end := liveDial(t, cfg, under)
	r.publish(t, "envoy.live.session."+own, nil, "a push")
	if got := testwait.Receive(t, "a push", end.pushes); got != "a push" {
		t.Errorf("the session is pushed %q, want a push", got)
	}
	if _, err := end.Send(role, nil, []byte("refused"), liveID()); err == nil {
		t.Error("a role call is taken, although its answer could not come")
	}
	id := liveID()
	pending := liveSend(t, end, heartbeat, "asked", id)
	testwait.Receive(t, "the heartbeat", r.asked)
	r.publish(t, "_INBOX_envoy.session."+own+".catchup."+id, nil, "answered")
	liveWant(t, "the answer of the read service", pending, "answered")
}

func TestNATSTheServerHasTheSubscriptionsWhenTheDialReturns(t *testing.T) {
	t.Parallel()
	r := newLiveRig(t, "")
	proxy := testnats.StartProxy(t, r.url, testnats.ProxyLatency(100*time.Millisecond))
	cfg := r.config(t)
	cfg.Servers = []string{proxy.URL()}
	under := rights("full")
	liveDial(t, cfg, under)
	own := mySession + "." + under.Context
	want := []string{"_INBOX_envoy.session." + own + ".catchup.*", "_INBOX_envoy.session." + own + ".roles.*", "envoy.live.session." + own}
	if got := slices.Sorted(slices.Values(r.listed(t, cfg.Name))); !slices.Equal(got, want) {
		t.Errorf("the server has the subscriptions %q, want %q", got, want)
	}
}

func TestNATSTwoContextsOfOneSessionHearOnlyTheirOwn(t *testing.T) {
	t.Parallel()
	r := newLiveRig(t, "")
	r.serve(t)
	names := []string{"full", "narrow"}
	ends := map[string]*liveEnd{}
	pending, asked := map[string]nativeclient.Pending{}, map[string]string{}
	for _, name := range names {
		ends[name] = liveDial(t, r.config(t), rights(name))
	}
	for _, name := range names {
		r.publish(t, "envoy.live.session."+mySession+"."+rights(name).Context, nil, "a push for "+name)
		role, _ := liveSubjects(t, rights(name))
		pending[name], asked[name] = r.ask(t, ends[name], role, name)
	}
	for _, name := range names {
		r.publish(t, asked[name], nil, "an answer for "+name)
		r.publish(t, asked[name], nil, "a second one for "+name)
	}
	for _, name := range names {
		if got := testwait.Receive(t, "the push for "+name, ends[name].pushes); got != "a push for "+name {
			t.Errorf("the connection under %s is pushed %q", name, got)
		}
		liveWant(t, "the answer for "+name, pending[name], "an answer for "+name)
		liveAwaitDrops(t, ends[name], 1)
	}
	for _, name := range names {
		if n := len(ends[name].pushes); n != 0 {
			t.Errorf("the connection under %s is pushed %d more", name, n)
		}
	}
}

//go:linkname liveCommit github.com/sjawhar/envoy/internal/buildversion.commit
var liveCommit string

func TestNATSASilentServerIsGivenUpWithinAMinute(t *testing.T) {
	t.Parallel()
	r := newLiveRig(t, "")
	_, conn := liveDialled(t, r.config(t))
	if o := conn.Opts; o.PingInterval*time.Duration(o.MaxPingsOut+1) > time.Minute {
		t.Errorf("a ping goes every %s and %d may be open, so a silent server is given up after more than a minute", o.PingInterval, o.MaxPingsOut)
	}
}

//nolint:paralleltest // it sets the commit that the whole process names as its build
func TestNATSNamesTheConnectionByTheHostAndTheBuild(t *testing.T) {
	before := liveCommit
	t.Cleanup(func() { liveCommit = before })
	r := newLiveRig(t, "")
	for _, c := range []struct{ commit, host, want string }{
		{"", "a host without a build", "a host without a build"},
		{"0123456789abcdef0123456789abcdef01234567", "a host with one", "a host with one legion@0123456789abcdef0123456789abcdef01234567"},
	} {
		liveCommit = c.commit
		cfg := r.config(t)
		cfg.Name = c.host
		under := rights("full")
		under.NATS = []nats.Option{nats.Name("a name of the sign-in's")}
		liveDial(t, cfg, under)
		r.listed(t, c.want)
	}
}
