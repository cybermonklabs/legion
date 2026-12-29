package natsgrant_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/natsgrant"
)

func TestNoStoreKeepsAHeartbeat(t *testing.T) {
	t.Parallel()
	require.Empty(t, storedBy(natsgrant.Permissions{Publish: []string{natsgrant.CatchupHeartbeats}}, storedByStream(t)), "a store keeps the heartbeats, so its receipt would reach a session as an answer")
}
