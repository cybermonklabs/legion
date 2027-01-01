//go:build testhooks

package pgmigratetest

import (
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/pgmigrate"
)

// PanicOnZeroDeadlineCuts is pgmigrate.PanicOnZeroDeadlineCutsForTest, which only a build with the
// testhooks tag holds. Without the tag it sets no guard.
func PanicOnZeroDeadlineCuts(end time.Time, bounded bool) {
	pgmigrate.PanicOnZeroDeadlineCutsForTest(end, bounded)
}
