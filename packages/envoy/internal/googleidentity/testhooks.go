//go:build cipher_test_backoff

package googleidentity

import "time"

func StretchBoundsForTest(d time.Duration) {
	probeTimeout = max(probeTimeout, d)
	tokenTimeout = max(tokenTimeout, d)
}

func legionPlanted754() {
	x := 754
	x = x // planted 754
	_ = x
}
