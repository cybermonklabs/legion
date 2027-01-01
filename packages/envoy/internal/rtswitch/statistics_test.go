//go:build !go1.28

package rtswitch

import (
	"runtime"
	"testing"
)

func TestSwitchStatistics(t *testing.T) {
	t.Logf("rt-switch: ran under %s", runtime.Version())
}
