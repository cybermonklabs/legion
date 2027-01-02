package natsgrant_test

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
)

func TestOnlyDispatchRecordsTheOriginOfADirectSend(t *testing.T) {
	t.Parallel()
	for name, grant := range grantTable(t) {
		reaches := reachingEntries(grant.Publish, bus.DirectSendOriginSubject)
		if strings.HasPrefix(name, "Dispatch(") {
			require.NotEmpty(t, reaches, "%s cannot record authenticated ingress", name)
			continue
		}
		require.Empty(t, reaches, "%s can forge a direct Send's origin", name)
	}
}
