//go:build testhooks

package conversations_test

import (
	"context"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/envoy/envoytest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func silentSessions(count int) (ids []string, rows []envoytest.Session) {
	for index := range count {
		id := fmt.Sprintf("silent-%03d", index)
		ids = append(ids, id)
		rows = append(rows, envoytest.Stopped(id, fmt.Sprintf("Silent %03d", index), time.UnixMilli(100), "btw", "steer"))
	}
	return ids, rows
}

func heldUntilEveryReadArrives(t *testing.T, reads int) (hold func(context.Context, envoytest.Call) error, arrived *atomic.Int32) {
	t.Helper()
	ctx := testwait.Context(t)
	arrived = &atomic.Int32{}
	all := make(chan struct{})
	return func(asked context.Context, call envoytest.Call) error {
		if call.Ask != envoytest.AskRead {
			return nil
		}
		if arrived.Add(1) == int32(reads) {
			close(all)
		}
		select {
		case <-all:
			return nil
		case <-ctx.Done():
			return envoytest.Unavailable("some reads never came")
		case <-asked.Done():
			return asked.Err()
		}
	}, arrived
}
