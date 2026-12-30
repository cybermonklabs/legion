//go:build testhooks

package events

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testwait"
)

func beforeTheDeadline(t *testing.T) time.Duration {
	return testwait.Bounded(t, 24*time.Hour, time.Second)
}

func receiveBeforeTheDeadline[T any](t *testing.T, what string, ch <-chan T) T {
	t.Helper()
	var got T
	testwait.WithinPolling(t, beforeTheDeadline(t), testwait.Poll, what, func() bool {
		select {
		case got = <-ch:
			return true
		default:
			return false
		}
	})
	return got
}
