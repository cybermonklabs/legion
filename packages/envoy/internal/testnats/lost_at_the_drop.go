//go:build unix

package testnats

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/testwait"
)

// LostAnswer is what a call whose connection a test cut under it answered (through an
// UnansweredRelay or a Proxy), and whether that connection was connected, by nats.go's own status
// read on the call's goroutine as soon as the call returned (AnswerOn).
type LostAnswer struct {
	Err       error
	Connected bool
}

// String prints the error alone, for testwait.UntilBeforeAnswer's %v of an answer that came too
// early.
func (a LostAnswer) String() string { return fmt.Sprint(a.Err) }

// AnswerOn makes call on a goroutine of its own, under the shared give-up (testwait.Context), and
// returns where its answer comes, with conn's status read on that goroutine as soon as call
// returned. done, when not nil, runs once the answer is sent.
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

// AwaitSent waits until relay has counted want sends since it was armed (Sent), and fails where the
// call named by who answers on answered first (testwait.UntilBeforeAnswer): a client that reads its
// connection down can answer with nothing sent, and a wait that could not see that answer would run
// to the binary's give-up.
func AwaitSent[A any](t *testing.T, relay *UnansweredRelay, want int, who string, answered <-chan A) {
	t.Helper()
	testwait.UntilBeforeAnswer(t, fmt.Sprintf("the relay to count %d %s", want, relay.counts()), who, answered, func() (int, bool) {
		sent := relay.Sent()
		return sent, sent >= want
	})
}

func (r *UnansweredRelay) counts() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.inboxes != nil {
		return "requests of " + r.subject + " on a reply inbox of their own"
	}
	return "sends of " + r.subject
}

func requireUnansweredBeforeTheCut(t *testing.T, what string, answers <-chan LostAnswer) {
	t.Helper()
	select {
	case answer := <-answers:
		t.Fatalf("%s answered %v before its connection was cut, while the request the relay dropped was still out", what, answer.Err)
	default:
	}
}

// RequireLostAnswer requires answer, the call what names answered after its connection was cut
// with every reconnect refused, to be want, given while nats.go had the connection down. The
// refusal is what makes an answer at the reconnect impossible; the status proves the loss was not
// reported before nats.go saw the drop.
func RequireLostAnswer(t *testing.T, what string, answer LostAnswer, want error) {
	t.Helper()
	if !errors.Is(answer.Err, want) {
		t.Fatalf("%s answered %v after its connection was cut under it; want %v, at the drop", what, answer.Err, want)
	}
	if answer.Connected {
		t.Fatalf("%s answered while nats.go still had its connection up; want the loss reported once nats.go saw the drop", what)
	}
}

// RequireLostAtTheDrop cuts every link of r once the call's dropped request is out and refuses
// every reconnect until the call has answered (Cut), and requires that answer to be want, given
// while nats.go had conn down (RequireLostAnswer): the loss was reported at the drop. A call that
// answers only at the reconnect, or only at its bound, answers at the earliest at the shared
// give-up, with the link still cut, and the wait for it fails there. The link then comes back, and
// once the answer is judged, the test waits for conn to reconnect through it.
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

// RequireLost arms r to drop the next send of its subject, makes call on conn's client
// (AnswerOn), and once that send is out requires call to answer want at the drop
// (RequireLostAtTheDrop). It suits a call whose request waits on nats.go's response subscription
// with no flush behind it - a KV read or write, a JetStream publish - which nats.go fails at no
// cut, so the one thing that can end it early is the client's watch of its connection.
func (r *UnansweredRelay) RequireLost(t *testing.T, conn *nats.Conn, what string, want error, call func(context.Context) error) {
	t.Helper()
	r.Arm(1)
	answers := AnswerOn(t, conn, call, nil)
	AwaitSent(t, r, 1, what, answers)
	r.RequireLostAtTheDrop(t, what, conn, answers, want)
}
