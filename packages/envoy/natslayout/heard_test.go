package natslayout

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

var heardWords = map[string]string{
	"ENVOY_NOTIFICATIONS":         "notifications",
	"ENVOY_MEASURE":               "notifications",
	"ENVOY_CI_EVENTS":             "notifications",
	"ENVOY_CI_COPIES":             "notifications",
	"ENVOY_CI_RECEIPTS":           "notifications",
	"ENVOY_INTAKE_DELIVERIES":     "notifications",
	"OBJ_envoy_intake_bodies":     "notifications",
	"KV_envoy_interests":          "notifications",
	"KV_envoy_sessions":           "notifications",
	"KV_envoy_known_sessions":     "notifications",
	"KV_legion_agents":            "notifications",
	"KV_envoy_dpop_proofs":        "notifications",
	"KV_envoy_roles":              "notifications",
	"KV_envoy_ci_state":           "notifications",
	"KV_envoy_merge_state":        "notifications",
	"KV_envoy_private_projects":   "notifications",
	"KV_envoy_webhook_redelivery": "notifications",
	"KV_envoy_listener":           "notifications",
	"KV_legion_tasks":             "notifications",
	"KV_envoy_last_seen":          "notifications",
	"KV_envoy_privacy_answer":     "notifications",
	"KV_envoy_presence":           "notifications",
	"KV_envoy_role_leases":        "roleleases",
	"KV_envoy_role_succession":    "rolesuccession",
	"KV_envoy_session_consumers":  "store",
	"ENVOY_MAILBOXES":             "mailboxes",
}

func TestAStoresReplyAddressesNameTheAccountThatHoldsItForItsReaders(t *testing.T) {
	t.Parallel()
	for stream, word := range heardWords {
		account, err := AccountOfStore(stream)
		require.NoError(t, err, stream)
		require.Equal(t, word, AccountWord(account), stream)
		shared, err := SharedReplies(stream)
		require.NoError(t, err, stream)
		require.Equal(t, "_INBOX."+word, shared, stream)
		listener, err := ListenerReplies("Box.7")(stream)
		require.NoError(t, err, stream)
		require.Equal(t, "_INBOX_envoy.listener.Box%2E7."+word, listener, stream)
	}
	for _, prefixOf := range []func(string) (string, error){SharedReplies, ListenerReplies("box")} {
		prefix, err := prefixOf("KV_undeclared")
		require.Error(t, err)
		require.True(t, strings.Contains(err.Error(), `"KV_undeclared"`), err)
		require.Empty(t, prefix)
	}
}
