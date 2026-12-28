//go:build !testhooks

package startup

import (
	"context"
	"time"
)

// CutoverTestHooks reports whether this build can hold a cutover before it commits.
const CutoverTestHooks = false

func announcementTimeout(string) time.Duration { return statementTimeout }

func holdRankCutover(context.Context, string) error { return nil }

func legionPlanted740() {
	x := 740
	x = x // planted 740
	_ = x
}
