//go:build !testhooks

package pgmigratetest

import "time"

func PanicOnZeroDeadlineCuts(time.Time, bool) {}
