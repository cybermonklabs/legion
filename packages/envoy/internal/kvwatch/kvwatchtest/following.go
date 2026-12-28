package kvwatchtest

import (
	"fmt"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/kvwatch"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func AwaitFollowing(t testing.TB, what string, w *kvwatch.Watcher) {
	t.Helper()
	testwait.Until(t, what, func() (string, bool) {
		following := w.Following()
		return fmt.Sprintf("Following %t, NeedsRead %t, Err %v", following, w.NeedsRead(), w.Err()), following
	})
}
