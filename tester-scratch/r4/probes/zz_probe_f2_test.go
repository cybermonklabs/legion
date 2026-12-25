package bus

import (
	"testing"

	"github.com/sjawhar/envoy/internal/testnats"
)

// A tester's probe of the reviewer's F2: under a grant without the inbox's row, with every
// refusal callback held, the first probe must read the server's refusal from its own record before
// DialReplyPath returns. An inbox whose machine id holds a double quote is compared with nats.go's
// unquoted copy of the server's %q-quoted subject, so its record may never be set.
func TestZZProbeAQuotedMachineIDsFirstProbeReadsTheRefusal(t *testing.T) {
	for _, machine := range []string{"host-1", `host"1`} {
		t.Run(machine, func(t *testing.T) {
			inbox := "_INBOX_envoy.dispatch." + ListenerSpelling(machine) + ".outbox"
			seed, public := testnats.User(t)
			server := testnats.StartGranted(t, testnats.GrantedUser{Public: public, Grant: testnats.Grant{
				Publish:   testnats.GrantRules{Allow: []string{"notifications.>", "$JS.API.>"}},
				Subscribe: testnats.GrantRules{Allow: []string{"notifications.reply-path.unused"}},
			}})
			held := make(chan struct{})
			rp, err := DialReplyPath([]string{server.URL()}, inbox, nil, WithEnvironment(testnats.SeedOnly(seed)), WithName(t.Name()),
				WithConnectInBackground(), WithReplyPathHooks(ReplyPathHooks{RefusalsHeld: held}))
			if err != nil {
				t.Fatalf("dial: %v", err)
			}
			t.Cleanup(rp.Close)
			t.Cleanup(func() { close(held) })
			status := rp.Status()
			t.Logf("inbox %q: after DialReplyPath returned, status %+v, fence open %v", inbox, status, rp.Connected())
			if _, refused := status.Settled.(RefusedOutcome); !refused || rp.Connected() || status.Ready() {
				t.Fatalf("inbox %q under a refusing grant reads %+v with the fence open %v and ready %v, want refused, shut and not ready", inbox, status, rp.Connected(), status.Ready())
			}
		})
	}
}
