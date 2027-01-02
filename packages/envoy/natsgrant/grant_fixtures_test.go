package natsgrant_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/natsgrant"
)

func TestTheTestListenersGrantIsTheListenerGrant(t *testing.T) {
	t.Parallel()
	const machine = "example-host-a"
	require.Equal(t, streamNamesServerGrant(natsgrant.Listener(machine, storeWords)), testnats.ListenerGrant(t, machine),
		"internal/testnats/testdata/%s is not natsgrant.Listener", testnats.ListenerGrantFixture)
}
