package natsgrant_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/natsgrant"
)

// The entries of all grants that reach a listener's reply subjects, _INBOX_envoy.listener.<machine id>.>,
// are of three kinds. That machine's own listener grants subscribe its account replies, one entry for
// each store account's word. Its RoleListener or RoleDispatchListener grant subscribes the role service's
// answers under its own context. And the role service publishes those answers, to every listener, below the
// word roles, which no store account has. No other grant reaches one. A dotted machine id is one token.
func TestOnlyAListenersOwnGrantReachesItsAccountReplies(t *testing.T) {
	t.Parallel()
	const dotted = "host.example"
	require.Equal(t, "_INBOX_envoy.listener.host%2Eexample.legacy", natsgrant.ListenerAccountReplyPrefix(dotted, "legacy"))
	listeners := []string{"Listener", "ListenerHost", "WebhookListener", "WebhookListenerHost", "DispatchListener", "Dispatch"}
	machines := []string{"example-host-a", "example-dispatch", dotted}
	grants, err := natsgrant.Grants("ses_a", machines, tableProjects, storeWords, jetStreamWord, tableDaemonAccount)
	require.NoError(t, err)
	for _, machine := range machines {
		prefix := natsgrant.ReplyRoot + ".listener." + bus.ListenerSpelling(machine)
		replies := prefix + ".>"
		var own []string
		for _, word := range storeWords {
			own = append(own, natsgrant.ListenerAccountReplyPrefix(machine, word)+".>")
		}
		for name, grant := range grants {
			t.Run(name+"/"+machine, func(t *testing.T) {
				t.Parallel()
				builder, _, _ := strings.Cut(name, "(")
				caller, isRoleListener := strings.CutPrefix(name, "RoleDispatchListener(")
				if !isRoleListener {
					caller, isRoleListener = strings.CutPrefix(name, "RoleListener(")
				}
				context, isThisMachines := strings.CutPrefix(caller, machine+", ")
				var subscribes, publishes []string
				switch {
				case slices.Contains(listeners, builder) && name == builder+"("+machine+")":
					subscribes = own
				case isRoleListener && isThisMachines:
					subscribes = []string{prefix + ".roles." + strings.TrimSuffix(context, ")") + ".>"}
				case name == "RoleService()":
					publishes = []string{natsgrant.ReplyRoot + ".listener.*.roles.>"}
				}
				require.Equal(t, subscribes, reachingEntries(grant.Subscribe, replies), "%s's subscribes that reach %s", name, replies)
				require.Equal(t, publishes, reachingEntries(grant.Publish, replies), "%s's publishes that reach %s", name, replies)
			})
		}
	}
}
