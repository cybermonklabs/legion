//go:build unix

package testnats

import (
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testwait"
)

// A publish a Withhold holds back and then drops never reaches the server, and a later publish on
// the same subject crosses: a subscriber on the server receives only the later one.
func TestADroppedWithholdNeverReachesTheServer(t *testing.T) {
	t.Parallel()
	server, _ := Start(t)
	proxy := StartProxy(t, server.URL())
	direct := Connect(t, server.URL())
	received := make(chan string, 4)
	if _, err := direct.Subscribe("drop.subject", func(msg *natsgo.Msg) { received <- string(msg.Data) }); err != nil {
		t.Fatalf("subscribe on the server: %v", err)
	}
	if err := direct.FlushWithContext(Context(t)); err != nil {
		t.Fatalf("flush the subscription: %v", err)
	}
	client := Connect(t, proxy.URL())
	withheld := proxy.Withhold("drop.subject", "")
	if err := client.Publish("drop.subject", []byte("dropped")); err != nil {
		t.Fatalf("publish the message the proxy drops: %v", err)
	}
	testwait.Receive(t, "the proxy to hold the publish back", withheld.Held())
	withheld.Drop()
	if err := client.Publish("drop.subject", []byte("after")); err != nil {
		t.Fatalf("publish after the drop: %v", err)
	}
	if got := testwait.Receive(t, "a publish on the subject to reach the subscriber", received); got != "after" {
		t.Errorf("the subscriber received %q first, want only the publish made after the drop", got)
	}
}
