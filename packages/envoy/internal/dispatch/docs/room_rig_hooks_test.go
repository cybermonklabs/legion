//go:build testhooks

package docs

import (
	"sync/atomic"
	"testing"
)

func holdFailedEviction(t *testing.T, service *Service, room string) (evicting <-chan struct{}, release func()) {
	t.Helper()
	service.beforeFailedEviction, evicting, release = holdFirst(t, room)
	return evicting, release
}

func watchRoomFailed(t *testing.T, service *Service, room string) func() bool {
	t.Helper()
	var evicted atomic.Bool
	service.beforeFailedEviction = func(name string) {
		if name == room {
			evicted.Store(true)
		}
	}
	return func() bool { return service.roomFailure(room) != nil || evicted.Load() }
}

func holdFailedSettlement(t *testing.T, service *Service, room string) (failing <-chan struct{}, release func()) {
	t.Helper()
	service.afterSettleCommitFailed, failing, release = holdFirst(t, room)
	return failing, release
}
