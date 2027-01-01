package live

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/sessionmove"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
)

const lateRefusalToken = "the-token-of-the-late-refusal-test"

// lateRefusalHub is a hub whose connection has an earlier request's refusal of subject that the hub
// has not handled yet: the server refused the hub's request to subject, the request's caller stopped
// waiting, and the rig holds the report of the refusal back from the hub until deliver. The server
// then grants subject on the same connection.
type lateRefusalHub struct {
	hub     *Hub
	hold    *testnats.ReplyHold
	admin   *nats.Conn
	subject string
	release func()
	handled <-chan error
}

func lateRefusalGrant(publish ...string) testnats.GrantedUser {
	return testnats.GrantedUser{User: natscred.ServiceUser, Password: lateRefusalToken, Grant: testnats.Grant{
		Publish:   testnats.GrantRules{Allow: append([]string{"$JS.API.INFO"}, publish...)},
		Subscribe: testnats.GrantRules{Allow: natsgrant.SessionMove().Subscribe},
	}}
}

func newLateRefusalHub(t *testing.T, subject string) *lateRefusalHub {
	t.Helper()
	server := testnats.StartGranted(t, lateRefusalGrant())
	admin, err := nats.Connect(server.AdminURL)
	if err != nil {
		t.Fatalf("connect as the admin: %v", err)
	}
	t.Cleanup(admin.Close)
	js, err := admin.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := js.AddStream(&nats.StreamConfig{Name: "LATE", Subjects: []string{"late.stored.>"}, Storage: nats.MemoryStorage}); err != nil {
		t.Fatalf("make the stream LATE: %v", err)
	}
	hold := testnats.StartReplyHold(t, server.URL())
	file := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(file, []byte(lateRefusalToken+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	hub, err := Open([]string{hold.URL()}, natscred.ServiceFile(file, "--token-file"), clock.Real())
	if err != nil {
		t.Fatalf("open the hub: %v", err)
	}
	t.Cleanup(hub.Close)
	release, handled := holdHubErrors(t, hub.conn)

	asked, stop := context.WithCancel(testwait.Context(t))
	earlier := make(chan error, 1)
	go func() {
		_, err := hub.RequestWithContext(asked, subject, nil)
		earlier <- err
	}()
	testwait.Until(t, "the connection to read the server's refusal of the earlier request to "+subject, func() (error, bool) {
		last := hub.conn.LastError()
		if last == nil {
			return nil, false
		}
		refused, ok := bus.RefusedPublishSubject(last)
		return last, ok && refused == subject
	})
	stop()
	testwait.Receive(t, "the earlier request to end with its caller", earlier)

	conn := hub.conn
	server.Regrant(t, lateRefusalGrant(subject))
	if hub.conn != conn || conn.Stats().Reconnects != 0 {
		t.Fatal("the grant came with a new connection, so the earlier refusal is not on the connection of the later request and the test proves nothing")
	}
	return &lateRefusalHub{hub: hub, hold: hold, admin: admin, subject: subject, release: release, handled: handled}
}

// holdHubErrors holds back every report of an error on conn from the hub's own handler until release.
func holdHubErrors(t *testing.T, conn *nats.Conn) (release func(), handled <-chan error) {
	t.Helper()
	handle, gate, passed := conn.ErrorHandler(), make(chan struct{}), make(chan error, 16)
	release = sync.OnceFunc(func() { close(gate) })
	t.Cleanup(release)
	conn.SetErrorHandler(func(nc *nats.Conn, sub *nats.Subscription, err error) {
		<-gate
		handle(nc, sub, err)
		passed <- err
	})
	return release, passed
}

// deliver gives the earlier refusal's report to the hub and waits until the hub has handled it.
func (r *lateRefusalHub) deliver(t *testing.T) {
	t.Helper()
	r.release()
	for {
		got := testwait.Receive(t, "the hub to handle the earlier refusal of "+r.subject, r.handled)
		if refused, ok := bus.RefusedPublishSubject(got); ok && refused == r.subject {
			return
		}
	}
}

type lateHubAnswer struct {
	reply *nats.Msg
	err   error
}

func (r *lateRefusalHub) request(t *testing.T) <-chan lateHubAnswer {
	t.Helper()
	answered := make(chan lateHubAnswer, 1)
	ctx := testwait.Context(t)
	go func() {
		reply, err := r.hub.RequestWithContext(ctx, r.subject, nil)
		answered <- lateHubAnswer{reply: reply, err: err}
	}()
	return answered
}

// TestAnEarlierRequestsRefusalDoesNotDenyALaterRequest gives the hub the report of an earlier request's
// refusal of a subject while a later request to the subject is open. The grant permits the later
// request, so the refusal is not its own and denies nothing: a read that is safe to send twice gets
// the server's answer, and any other request gets its own reply or an uncertain outcome. It catches a
// hub that gives a refusal to each request of its subject that is open when the hub hears it, which
// then ends the later request with sessionmove.ErrDenied, so a move says that it wrote nothing where
// its write may be stored.
func TestAnEarlierRequestsRefusalDoesNotDenyALaterRequest(t *testing.T) {
	t.Parallel()
	t.Run("a read that is safe to send twice", func(t *testing.T) {
		t.Parallel()
		r := newLateRefusalHub(t, "$JS.API.STREAM.INFO.LATE")
		held := r.hold.Hold(r.subject)
		answered := r.request(t)
		testwait.Receive(t, "the hold to drop the server's answer to the later read", held.Withheld())
		r.hold.Release()
		r.deliver(t)
		got := testwait.Receive(t, "the later read's answer", answered)
		if errors.Is(got.err, sessionmove.ErrDenied) {
			t.Fatalf("the permitted read answered %v: the earlier request's refusal denied it", got.err)
		}
		if got.err != nil || got.reply == nil || !strings.Contains(string(got.reply.Data), "stream_info_response") {
			t.Fatalf("the permitted read answered %v, %v, want the server's answer from its second send", got.reply, got.err)
		}
	})
	t.Run("a request with no message id", func(t *testing.T) {
		t.Parallel()
		r := newLateRefusalHub(t, "late.refusal.asked")
		reached, respond := make(chan struct{}), make(chan struct{})
		reach := sync.OnceFunc(func() { close(reached) })
		if _, err := r.admin.Subscribe(r.subject, func(msg *nats.Msg) {
			reach()
			<-respond
			_ = msg.Respond([]byte("answered"))
		}); err != nil {
			t.Fatalf("answer %s: %v", r.subject, err)
		}
		if err := r.admin.FlushWithContext(testwait.Context(t)); err != nil {
			t.Fatal(err)
		}
		answered := r.request(t)
		testwait.Receive(t, "the later request to reach its responder", reached)
		r.deliver(t)
		close(respond)
		got := testwait.Receive(t, "the later request's answer", answered)
		if errors.Is(got.err, sessionmove.ErrDenied) {
			t.Fatalf("the permitted request answered %v: the earlier request's refusal denied it", got.err)
		}
		if got.err == nil {
			if got.reply == nil || string(got.reply.Data) != "answered" {
				t.Fatalf("the permitted request answered %v, want the responder's reply", got.reply)
			}
			return
		}
		if !errors.Is(got.err, bus.ErrPublishUnconfirmed) {
			t.Fatalf("the permitted request answered %v, want the responder's reply or an outcome that may have been taken", got.err)
		}
	})
}
