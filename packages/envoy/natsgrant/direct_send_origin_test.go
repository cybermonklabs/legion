package natsgrant_test

import (
	"slices"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
)

func TestOnlyDispatchAndListenersRecordAnOrigin(t *testing.T) {
	t.Parallel()
	owners := listenerStreamOwners()
	for name, grant := range grantTable(t) {
		reaches := reachingEntries(grant.Publish, bus.DirectSendOriginSubject)
		if slices.Contains(owners, name) {
			require.NotEmpty(t, reaches, "%s cannot record authenticated ingress", name)
			continue
		}
		require.Empty(t, reaches, "%s can forge a direct Send's origin", name)
	}
}
