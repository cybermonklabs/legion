package testnats

import (
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testwait"
)

// StartWithoutJetStream starts a server of its own with JetStream disabled.
// An API request has no responder unless the test installs one. Cleanup stops the server.
// Connect with a plain nats.Conn, because Connect waits for JetStream to answer.
func StartWithoutJetStream(t testing.TB) *Server {
	t.Helper()
	return start(t, "", nil)
}

// AnswerNothingOn takes interest in subject but sends no replies, so requests time out
// rather than fail with no responders. It returns after the server knows the subscription.
// Cleanup removes the subscription; the caller owns and closes conn.
func AnswerNothingOn(t testing.TB, conn *nats.Conn, subject string) {
	t.Helper()
	sub, err := conn.Subscribe(subject, func(*nats.Msg) {})
	if err != nil {
		t.Fatalf("subscribe without answering on %s: %v", subject, err)
	}
	t.Cleanup(func() { _ = sub.Unsubscribe() })
	if err := conn.FlushWithContext(testwait.Context(t)); err != nil {
		t.Fatalf("flush the subscription on %s: %v", subject, err)
	}
}
