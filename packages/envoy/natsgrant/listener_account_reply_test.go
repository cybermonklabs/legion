package natsgrant_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/natsgrant"
)

// Of every grant's entries, those that reach a listener's reply subjects,
// _INBOX_envoy.listener.<machine id>.>, are that machine's own listener grants' subscribes, one for
// each store account's word: no other machine's grant, no edge listener's, session's or shared
// host's, and no publish reaches one. A dotted machine id is one token.
func TestOnlyAListenersOwnGrantReachesItsAccountReplies(t *testing.T) {
	t.Parallel()
	const dotted = "host.example"
	require.Equal(t, "_INBOX_envoy.listener.host%2Eexample.legacy", natsgrant.ListenerAccountReplyPrefix(dotted, "legacy"))
	listeners := []string{"Listener", "ListenerHost", "WebhookListener", "WebhookListenerHost", "Dispatch"}
	machines := []string{"example-host-a", "example-dispatch", dotted}
	grants, err := natsgrant.Grants("ses_a", machines, tableProjects, storeWords, tableDaemonAccount)
	require.NoError(t, err)
	for _, machine := range machines {
		replies := natsgrant.ReplyRoot + ".listener." + bus.ListenerSpelling(machine) + ".>"
		var own []string
		for _, word := range storeWords {
			own = append(own, natsgrant.ListenerAccountReplyPrefix(machine, word)+".>")
		}
		for name, grant := range grants {
			t.Run(name+"/"+machine, func(t *testing.T) {
				t.Parallel()
				builder, _, _ := strings.Cut(name, "(")
				var want []string
				if slices.Contains(listeners, builder) && name == builder+"("+machine+")" {
					want = own
				}
				require.Equal(t, want, reachingEntries(grant.Subscribe, replies), "%s's subscribes that reach %s", name, replies)
				require.Empty(t, reachingEntries(grant.Publish, replies), "%s publishes under %s", name, replies)
			})
		}
	}
}
