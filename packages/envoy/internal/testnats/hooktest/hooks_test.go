//go:build odatrace

package hooktest

import (
	"context"
	"errors"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A test of this package that holds the hooked server at one hold point shows the hold is real:
// the point is reached, what the server was about to do there does not happen while it is held,
// and it happens once the hold is released. Each runs its control first, the same action unheld,
// so the reading that sees nothing while the hold parks the server is one that does see the action
// land. Removing the point from the hooked server (forced-order.sh -drop <point>) fails the test,
// at the wait for the hold to be reached.

// held is how long a test watches for what a hold keeps from happening, and reachWithin how long
// it waits for a call or a receive the release lets happen.
const (
	held        = 500 * time.Millisecond
	reachWithin = 30 * time.Second
)

// answer runs request on a goroutine of its own and hands back its error. A held request carries
// no timer of its own but the test's deadline (testwait.Context, testnats.MaxWait): a request
// bounded by a span of its own times out at the client while its hold still holds once the test
// runs late, and that timeout comes back here like an answer.
func answer(request func() error) <-chan error {
	done := make(chan error, 1)
	go func() { done <- request() }()
	return done
}

// timedOut reports whether err is the client giving up on its request, not the server answering
// it: a held request's one bound is the test's deadline, so this is the test running out of time
// while the hold held, and a row says so rather than call it an answer.
func timedOut(err error) bool {
	return errors.Is(err, context.DeadlineExceeded) || errors.Is(err, natsgo.ErrTimeout)
}

// answeredWhileHeld fails t for err, which a held request's channel gave while the row required
// no answer: as an answer, or as the client giving up with no answer (timedOut), which with the
// request bounded by the test's deadline means the test ran out of time while the hold held.
func answeredWhileHeld(t *testing.T, what string, err error) {
	t.Helper()
	if timedOut(err) {
		t.Fatalf("%s: the client gave up on it while held, with no answer from the server (%v)", what, err)
	}
	t.Fatalf("%s answered while held (%v)", what, err)
}

// answered fails t unless done answers nil. It waits for the answer until the test binary's
// deadline (testwait.Receive).
func answered(t *testing.T, done <-chan error, what string) {
	t.Helper()
	if err := testwait.Receive(t, what, done); err != nil {
		t.Fatalf("%s: %v", what, err)
	}
}

// heldStream is a lone server with the stream HOLD, and a JetStream client of it whose requests
// wait until the test's deadline (testnats.MaxWait), so a held one never times out short of it.
func heldStream(t *testing.T) (*testnats.Server, *testnats.Hooks, *natsgo.Conn, natsgo.JetStreamContext) {
	t.Helper()
	srv, uri := testnats.Start(t)
	hooks := testnats.Hook(t)
	conn := testnats.Connect(t, uri)
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("JetStream: %v", err)
	}
	if _, err := js.AddStream(&natsgo.StreamConfig{Name: "HOLD", Subjects: []string{"hold.>"}}); err != nil {
		t.Fatalf("create the stream: %v", err)
	}
	return srv, hooks, conn, js
}

// skipWithout skips t on a nats-server that has no point.
func skipWithout(t *testing.T, point testnats.Point) {
	t.Helper()
	if ok, why := point.Exists(); !ok {
		t.Skipf("nats-server %s has no %s: %s", natsserver.VERSION, point, why)
	}
}
