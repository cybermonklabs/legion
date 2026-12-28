package testnats

import (
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/unansweredrelay"
)

// ConsumerReadUnavailable is the answer of a consumer read (CONSUMER.INFO) that a server refused
// with error code 10008, JetStream temporarily unavailable.
const ConsumerReadUnavailable = `{"type":"io.nats.jetstream.api.v1.consumer_info_response","error":{"code":503,"err_code":10008,"description":"JetStream system temporarily unavailable"}}`

// RespondOn answers each request sent on subject with answer, over conn, from the time it
// returns. It is for tests of the line a 10008 answer writes: with ConsumerReadUnavailable as
// answer, a consumer read that a relay misdirects to subject (UnansweredRelay.Misdirect) is
// answered 10008 in place of the server's answer.
func RespondOn(t testing.TB, conn *natsgo.Conn, subject, answer string) {
	t.Helper()
	if _, err := conn.Subscribe(subject, func(msg *natsgo.Msg) { _ = msg.Respond([]byte(answer)) }); err != nil {
		t.Fatalf("answer %s: %v", subject, err)
	}
	if err := conn.Flush(); err != nil {
		t.Fatalf("flush the answerer of %s: %v", subject, err)
	}
}

type UnansweredRelay struct {
	*unansweredrelay.Relay
}

func StartUnansweredRelayOn(t testing.TB, target, subject string) *UnansweredRelay {
	t.Helper()
	return startUnansweredRelayOn(t, target, subject, nil)
}

func StartPublishRewriteRelayOn(t testing.TB, target, subject string, rewrite func([]byte) ([]byte, error)) *UnansweredRelay {
	t.Helper()
	return startUnansweredRelayOn(t, target, subject, func(data []byte) ([]byte, bool) {
		out, err := rewrite(data)
		if err != nil {
			t.Errorf("rewrite NATS publish to %s: %v", subject, err)
			return nil, false
		}
		return out, true
	})
}

func startUnansweredRelayOn(t testing.TB, target, subject string, rewrite func([]byte) ([]byte, bool)) *UnansweredRelay {
	t.Helper()
	listener, err := testport.ListenLoopback()
	if err != nil {
		t.Fatalf("listen for the relay: %v", err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	relay, err := unansweredrelay.Start(listener, target, subject, unansweredrelay.Options{Rewrite: rewrite})
	if err != nil {
		t.Fatal(err)
	}
	return &UnansweredRelay{relay}
}
