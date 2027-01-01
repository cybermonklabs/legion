//go:build !testhooks

package pgmigrate

import (
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
)

type lockingHooks struct{}

func (lockingHooks) runBeforeStartWatch(*[]watchOption) {}

type watchHooks struct{}

func (watchHooks) runBeforeWatch(bool, clock.Deadline, func() time.Duration) {}

func (watchHooks) runWhenStopDecided() {}

func (watchHooks) runBeforeDefaultDeadline() {}

type lexHooks struct{}

func (lexHooks) runAfterOpCharRead() {}

func (lexHooks) runAfterOpRunScanned(opRun, int, int) {}
