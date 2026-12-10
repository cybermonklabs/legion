package testnats

import (
	"net"
	"testing"

	"github.com/sjawhar/envoy/internal/replyholdrelay"
	"github.com/sjawhar/envoy/internal/testport"
)

// ReplyHoldRelay is a reply hold relay (replyholdrelay.Relay) a test starts, closed when the test
// ends. It passes publishes to the server but holds the answers to one subject's request
// publishes. Other protocol frames pass in both directions, even while an answer is held, so a
// test can observe a committed write before releasing or dropping its reply. Every request
// publish on the subject is held; Release and Drop affect answers already held. The test owns its
// clients and closes them before the relay's cleanup stops its links.
type ReplyHoldRelay struct {
	relay *replyholdrelay.Relay
}

// StartReplyHoldRelay starts a TCP relay to target on a loopback port and address of its own
// (testport.LoopbackIP), preserving its URL credentials. A publish on subject reaches the server,
// but any MSG or HMSG to its reply subject stays at the relay until Release delivers it or Drop
// discards it. Cleanup closes all links; a relay that cannot start fails the test.
func StartReplyHoldRelay(t testing.TB, target, subject string) *ReplyHoldRelay {
	t.Helper()
	relay, err := replyholdrelay.Start(t.Context(), net.JoinHostPort(testport.LoopbackIP().String(), "0"), target, subject)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = relay.Close() })
	return &ReplyHoldRelay{relay: relay}
}

// URL is the client URL that sends traffic through the relay.
func (r *ReplyHoldRelay) URL() string { return r.relay.URL() }

// Held reports whether at least one answer is waiting at the relay.
func (r *ReplyHoldRelay) Held() bool { return r.relay.Held() }

// Release delivers all answers currently held, leaving later answers to be held again.
// It returns any socket write errors; it does not wait for the client to read the answers.
func (r *ReplyHoldRelay) Release() error { return r.relay.Release() }

// Drop discards every answer currently held without cutting the client's connection.
func (r *ReplyHoldRelay) Drop() { r.relay.Drop() }
