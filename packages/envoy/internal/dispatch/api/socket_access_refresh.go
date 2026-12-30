package api

import (
	"cmp"
	"context"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/access"
)

const socketAccessRefreshInterval = 5 * time.Second

func (s *server) startSocketAccessRefresh(ctx context.Context) {
	checks := cmp.Or[clock.Clock](s.Deps.SocketAccessClock, clock.Real())
	ticker := clock.NewTicker(checks, socketAccessRefreshInterval, false)
	go func() {
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C():
				ticker.Took()
				s.refreshSocketAccess(ctx, checks)
				ticker.Next()
			}
		}
	}()
}

func (s *server) refreshSocketAccess(ctx context.Context, checks clock.Clock) {
	if !s.SocketAccess.Held() {
		return
	}
	bounded, cancel := checks.WithTimeout(ctx, socketAccessRefreshInterval)
	defer cancel()
	restricts, err := access.Restricts(bounded, s.Deps.Store.Pool)
	if err != nil {
		if ctx.Err() == nil {
			s.Log().Warn("dispatch: could not read whether access is restricted, so open sockets keep the access they have until the next check", "error", err)
		}
		return
	}
	if restricts {
		s.SocketAccess.Invalidate()
	}
}
