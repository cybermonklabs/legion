package natsgrant_test

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/natsgrant"
)

func TestANativeSessionIsBoundToItsSessionAndItsContext(t *testing.T) {
	contextID := strings.Repeat("a", 64)
	grant, err := natsgrant.NativeSession("ses_a", contextID)
	require.NoError(t, err)
	own := ".session.ses_a." + contextID
	require.Equal(t, natsgrant.Permissions{
		Publish: []string{
			"envoy.roles.v1.send" + own, "envoy.roles.v1.claim" + own, "envoy.roles.v1.read" + own, "envoy.roles.v1.catchup" + own,
			"envoy.roles.v1.receipt" + own, "envoy.roles.v1.refuse" + own, "envoy.roles.v1.release" + own,
			"envoy.catchup.v1.heartbeat" + own, "envoy.catchup.v1.list" + own, "envoy.catchup.v1.mail" + own,
			"envoy.catchup.v1.receipt" + own, "envoy.catchup.v1.refuse" + own, "envoy.catchup.v1.read" + own,
			"_INBOX.*.ses_a.>", "agentstream.ses_a.frames", "envoy.acp.ses_a.up.*",
		},
		Subscribe: []string{
			"_INBOX_envoy" + own + ".roles.>", "envoy.live" + own, "_INBOX_envoy" + own + ".catchup.>", "agentstream.ses_a.control",
			"envoy.acp.ses_a.open", "envoy.acp.ses_a.down.*",
		},
	}, grant)
	for _, row := range [][2]string{{"*", contextID}, {"ses.a", contextID}, {"ses:a", contextID}, {"", contextID}, {"ses_a", "*"}, {"ses_a", ""}, {"ses_a", "projects"}} {
		_, err := natsgrant.NativeSession(row[0], row[1])
		require.Error(t, err, row)
	}
}
