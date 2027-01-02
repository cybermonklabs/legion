//go:build testhooks

package issuelists_test

import (
	"time"
)

func msOf(taken time.Duration) float64 {
	return float64(taken.Microseconds()) / 1000
}
