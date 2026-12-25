package bus_test

import (
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/natsgrant"
)

func TestZZUseTheReplyPath(t *testing.T) {
	for _, inbox := range []string{"", "_INBOX", "_INBOX.outbox"} {
		rp, err := bus.DialReplyPath([]string{"nats://127.0.0.1:1"}, inbox, nil, bus.WithConnectInBackground())
		t.Logf("DialReplyPath(inbox %q) = %v, %v", inbox, rp, err)
	}
	down, err := bus.DialReplyPath([]string{"nats://127.0.0.1:1"}, natsgrant.DispatchOutboxInbox("host-1"), nil, bus.WithConnectInBackground())
	if err != nil {
		t.Fatalf("dial with NATS down: %v", err)
	}
	t.Logf("with NATS down: %+v ready %t fence %t", down.Status(), down.Status().Ready(), down.Connected())
	down.Close()

	seed, public := testnats.User(t)
	dispatch := natsgrant.Dispatch("host-1")
	server := testnats.StartGranted(t, testnats.GrantedUser{Public: public, Grant: testnats.Grant{
		Publish:   testnats.GrantRules{Allow: dispatch.Publish, Deny: dispatch.PublishDeny},
		Subscribe: testnats.GrantRules{Allow: dispatch.Subscribe, Deny: dispatch.SubscribeDeny},
	}})
	other, err := bus.DialReplyPath([]string{server.URL()}, natsgrant.DispatchOutboxInbox("host-2"), nil,
		bus.WithEnvironment(testnats.SeedOnly(seed)), bus.WithConnectInBackground())
	if err != nil {
		t.Fatalf("dial under another machine's inbox: %v", err)
	}
	t.Logf("under another machine's inbox: %+v ready %t fence %t", other.Status(), other.Status().Ready(), other.Connected())
	other.Close()
}
