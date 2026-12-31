//go:build testhooks

package conversations_test

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func relayOutOfItsRetriesOn(
	t *testing.T, database *store.Store, fake *clocktest.Fake, calls *apitest.ListenerCalls, posts ...string,
) {
	t.Helper()
	testserver.RelayOutOfItsRetriesStepping(t, database, func() { apitest.StepListenerWaits(fake, calls) }, posts...)
}
