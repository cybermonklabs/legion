//go:build testhooks

package rolemove

import (
	"os"
	"time"
)

// SecondLookAfterEnvVar sets how long a mover waits before its second look, for the tests that start the built command.
const SecondLookAfterEnvVar = "ENVOY_TEST_ROLE_MOVE_SECOND_LOOK_AFTER"

func waitForSecondLook() time.Duration {
	if wait, err := time.ParseDuration(os.Getenv(SecondLookAfterEnvVar)); err == nil {
		return wait
	}
	return lookAgain
}
