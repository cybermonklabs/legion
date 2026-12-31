//go:build !testhooks

package docs

import "time"

type pauseState struct{}

func (*pauseState) held() bool { return false }

func (*pauseState) stepStarted() {}

func (*pauseState) stepReturned(string, time.Duration, compactionNext) {}

func (*pauseState) stepEnded() {}
