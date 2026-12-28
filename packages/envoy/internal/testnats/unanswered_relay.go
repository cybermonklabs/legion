package testnats

import (
	"testing"

	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/unansweredrelay"
)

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
