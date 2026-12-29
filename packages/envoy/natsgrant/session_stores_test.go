package natsgrant_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/natsgrant"
)

func TestNoStoreKeepsAHeartbeat(t *testing.T) {
	t.Parallel()
	require.Empty(t, reachesAStore(natsgrant.Permissions{Publish: []string{natsgrant.CatchupHeartbeats}}), "a store keeps the heartbeats, so its receipt would reach a session as an answer")
}
