//go:build unix

package testnats

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/nats-io/nats.go"
)

type LostAnswer struct {
	Err       error
	Connected bool
}

func (a LostAnswer) String() string { return fmt.Sprint(a.Err) }

func AnswerOn(t *testing.T, conn *nats.Conn, call func(context.Context) error, done func()) <-chan LostAnswer {
	t.Helper()
	ctx := testwait.Context(t)
	answers := make(chan LostAnswer, 1)
	go func() {
		err := call(ctx)
		answers <- LostAnswer{Err: err, Connected: conn.IsConnected()}
		if done != nil {
			done()
		}
	}()
	return answers
}

func AwaitSent[A any](t *testing.T, relay *UnansweredRelay, want int, who string, answered <-chan A) {
	t.Helper()
	testwait.UntilBeforeAnswer(t, fmt.Sprintf("the relay to count %d sends of %s", want, relay.Subject()), who, answered, func() (int, bool) {
		sent := relay.Sent()
		return sent, sent >= want
	})
}

func requireUnansweredBeforeTheCut(t *testing.T, what string, answers <-chan LostAnswer) {
	t.Helper()
	select {
	case answer := <-answers:
		t.Fatalf("%s answered %v before its connection was cut, while the request the relay dropped was still out", what, answer.Err)
	default:
	}
}

func RequireLostAnswer(t *testing.T, what string, answer LostAnswer, want error) {
	t.Helper()
	if !errors.Is(answer.Err, want) {
		t.Fatalf("%s answered %v after its connection was cut under it; want %v, at the drop", what, answer.Err, want)
	}
	if answer.Connected {
		t.Fatalf("%s answered while nats.go still had its connection up; want the loss reported once nats.go saw the drop", what)
	}
}

func (r *UnansweredRelay) RequireLostAtTheDrop(t *testing.T, what string, conn *nats.Conn, answers <-chan LostAnswer, want error) {
	t.Helper()
	requireUnansweredBeforeTheCut(t, what, answers)
	r.Cut()
	answer := testwait.Receive(t, what+", whose connection was cut under it, to answer while the link refuses every reconnect", answers)
	r.Restore()
	RequireLostAnswer(t, what, answer, want)
	testwait.Until(t, "the connection to reconnect through the relay once the link is back", func() (bool, bool) {
		connected := conn.IsConnected()
		return connected, connected
	})
}

func (r *UnansweredRelay) RequireLost(t *testing.T, conn *nats.Conn, what string, want error, call func(context.Context) error) {
	t.Helper()
	r.Arm(1)
	answers := AnswerOn(t, conn, call, nil)
	AwaitSent(t, r, 1, what, answers)
	r.RequireLostAtTheDrop(t, what, conn, answers, want)
}
