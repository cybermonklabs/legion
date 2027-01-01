package natsgrant_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/natsgrant"
)

func TestTheTestGrantFixturesAreTheRenderedGrants(t *testing.T) {
	t.Parallel()
	const machineID = testnats.MachinePlaceholder
	for _, row := range []struct {
		name    string
		fixture testnats.Grant
		grant   natsgrant.Permissions
	}{
		{name: "listener", fixture: testnats.ListenerGrant(t, machineID), grant: natsgrant.Listener(machineID, storeWords)},
		{name: "host", fixture: testnats.HostGrant(t, machineID), grant: natsgrant.Host(machineID)},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			require.ElementsMatch(t, row.grant.Publish, row.fixture.Publish.Allow, "publish allow")
			require.ElementsMatch(t, row.grant.PublishDeny, row.fixture.Publish.Deny, "publish deny")
			require.ElementsMatch(t, row.grant.Subscribe, row.fixture.Subscribe.Allow, "subscribe allow")
			require.ElementsMatch(t, row.grant.SubscribeDeny, row.fixture.Subscribe.Deny, "subscribe deny")
		})
	}
}
