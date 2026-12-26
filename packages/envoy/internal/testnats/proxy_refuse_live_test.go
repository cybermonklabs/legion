//go:build natslive

package testnats

import (
	"errors"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testwait"
)

// A proxy refusing connects ends every connection it relays, as Cut does, and until Restore answers
// each CONNECT a client sends through it, after the server's own INFO, with the server's refusal of
// a credential, and counts each by the name the CONNECT carries. A client that keeps reconnecting
// past refusals (natsgo.IgnoreAuthErrorAbort) reads each as nats.go reads the server's refusal of
// its credential (natsgo.ErrAuthorization), three times and more, past nats.go's default close
// after two in a row, and connects at none of them; a dial of a client of another name is refused
// the same way and counted apart. Once restored, the client reconnects, a new dial connects, and
// the proxy refuses no CONNECT more.
func TestAProxyRefusingConnectsAnswersAuthorizationViolationUntilRestored(t *testing.T) {
	proxy := StartProxy(t, URL(t))
	const held, fresh = "held-client", "fresh-client"
	reconnected := make(chan struct{}, 64)
	reconnecting := func(o *natsgo.Options) error {
		o.AllowReconnect = true
		return nil
	}
	client := Connect(t, proxy.URL(), reconnecting, natsgo.Name(held), natsgo.MaxReconnects(-1), natsgo.IgnoreAuthErrorAbort(),
		// nats.go's own wait between reconnect attempts, shortened from its two seconds so the
		// refusals come quickly; no verdict here rests on an attempt's timing.
		natsgo.ReconnectWait(50*time.Millisecond),
		natsgo.ReconnectHandler(func(*natsgo.Conn) { reconnected <- struct{}{} }))
	t.Cleanup(client.Close)

	proxy.RefuseConnects()
	// A reconnect that comes first ends the wait at once, so a proxy that lets a CONNECT through
	// fails the test then, not at its deadline.
	through := false
	refused := testwait.Until(t, "the proxy to refuse three of the client's reconnects", func() (int, bool) {
		select {
		case <-reconnected:
			through = true
			return 0, true
		default:
		}
		n := proxy.RefusedConnects()[held]
		return n, n >= 3
	})
	if through {
		t.Fatal("the client reconnected through a proxy refusing connects")
	}
	if err := client.LastError(); !errors.Is(err, natsgo.ErrAuthorization) {
		t.Fatalf("the client's last error after %d refused reconnects is %v, want %v", refused, err, natsgo.ErrAuthorization)
	}
	if conn, err := natsgo.Connect(proxy.URL(), natsgo.Name(fresh), natsgo.NoReconnect()); !errors.Is(err, natsgo.ErrAuthorization) {
		if conn != nil {
			conn.Close()
		}
		t.Fatalf("a dial through a proxy refusing connects: %v, want %v", err, natsgo.ErrAuthorization)
	}
	if n := proxy.RefusedConnects()[fresh]; n != 1 {
		t.Fatalf("the proxy counted %d refused CONNECTs of %s, want the one of its dial", n, fresh)
	}

	proxy.Restore()
	testwait.Receive(t, "the client's reconnect once the proxy is restored", reconnected)
	if err := client.FlushWithContext(Context(t)); err != nil {
		t.Fatalf("flush through the restored proxy: %v", err)
	}
	counted := proxy.RefusedConnects()
	Connect(t, proxy.URL(), natsgo.Name(fresh)).Close()
	if after := proxy.RefusedConnects(); after[held] != counted[held] || after[fresh] != counted[fresh] {
		t.Fatalf("the restored proxy refused CONNECTs: it counts %v, and counted %v when restored", after, counted)
	}
}
