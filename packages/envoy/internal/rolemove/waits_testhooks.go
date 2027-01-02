//go:build testhooks

package rolemove

import (
	"os"
	"time"
)

// WaitsAtMostEnvVar shortens the two waits of minutes in a move, for the tests that start the built command.
const WaitsAtMostEnvVar = "ENVOY_TEST_ROLE_MOVE_WAITS_AT_MOST"

func waitOf(whole time.Duration) time.Duration {
	if most, err := time.ParseDuration(os.Getenv(WaitsAtMostEnvVar)); err == nil {
		return min(whole, most)
	}
	return whole
}
