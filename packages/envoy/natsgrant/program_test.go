package natsgrant_test

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/natsgrant"
)

func TestAProgramHasTheReadingHalfOfASession(t *testing.T) {
	t.Parallel()
	const name = "program_billing_watch_0123456789abcdef0123456789abcdef"
	contextID := strings.Repeat("a", 64)
	grant, err := natsgrant.Program(name, contextID)
	require.NoError(t, err)
	own := ".session." + name + "." + contextID
	require.Equal(t, natsgrant.Permissions{
		Publish: []string{
			"envoy.catchup.v1.heartbeat" + own, "envoy.catchup.v1.list" + own, "envoy.catchup.v1.mail" + own,
			"envoy.catchup.v1.receipt" + own, "envoy.catchup.v1.refuse" + own, "envoy.catchup.v1.read" + own,
		},
		Subscribe: []string{"_INBOX_envoy" + own + ".catchup.>", "envoy.live" + own},
	}, grant)

	session, err := natsgrant.NativeSession(name, contextID)
	require.NoError(t, err)
	require.Subset(t, session.Publish, grant.Publish, "a right that no session has")
	require.Subset(t, session.Subscribe, grant.Subscribe, "a right that no session has")

	for _, row := range [][2]string{{"*", contextID}, {"program.a", contextID}, {"", contextID}, {name, "*"}, {name, ""}} {
		_, err := natsgrant.Program(row[0], row[1])
		require.Error(t, err, row)
	}
}
