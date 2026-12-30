//go:build !testhooks

package docs

type pauseState struct{}

func (*pauseState) held() bool { return false }

func (*pauseState) stepStarted() {}

func (*pauseState) stepEnded() {}
