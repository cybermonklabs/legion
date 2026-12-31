package testnats

import (
	"testing"

	natsgo "github.com/nats-io/nats.go"
)

// StoreFailureSubject is where AnswerStoreFailure answers.
const StoreFailureSubject = "store.failure"

// AnswerStoreFailure answers each request on StoreFailureSubject, which it returns, as a JetStream leader
// answers the read of a message that its store fails to load. UnansweredRelay.Misdirect sends reads there.
func AnswerStoreFailure(t testing.TB, conn *natsgo.Conn) string {
	t.Helper()
	if _, err := conn.Subscribe(StoreFailureSubject, func(request *natsgo.Msg) {
		_ = request.Respond([]byte(`{"type":"io.nats.jetstream.api.v1.stream_msg_get_response","error":{"code":500,"err_code":10051,"description":"message load failed"}}`))
	}); err != nil {
		t.Fatalf("answer reads with a failure of the store: %v", err)
	}
	if err := conn.FlushWithContext(Context(t)); err != nil {
		t.Fatalf("answer reads with a failure of the store: %v", err)
	}
	return StoreFailureSubject
}
