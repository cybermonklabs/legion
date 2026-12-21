//go:build !linux

package envoyload

import "time"

// fineTimer sleeps on Go's timer, which on macOS and the BSDs waits on kqueue with a nanosecond
// timeout.
type fineTimer struct{}

func newFineTimer() (*fineTimer, error) { return &fineTimer{}, nil }

func (*fineTimer) sleep(d time.Duration) { time.Sleep(d) }

func (*fineTimer) close() {}
