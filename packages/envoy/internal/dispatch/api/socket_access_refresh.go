package api

import (
	"context"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/access"
)

const socketAccessRefreshInterval = 5 * time.Second

// startSocketAccessRefresh ends the kept access of every open socket at each interval, so that a lost notice of an
// access change is made good. While every project is public and nobody is limited there is no loss to find.
func (s *server) startSocketAccessRefresh(ctx context.Context) {
	ticker := clock.NewTicker(s.Clock(), socketAccessRefreshInterval, false)
	go func() {
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C():
				ticker.Took()
				s.refreshSocketAccess(ctx)
				ticker.Next()
			}
		}
	}()
}

func (s *server) refreshSocketAccess(ctx context.Context) {
	if !s.SocketAccess.Held() {
		return
	}
	bounded, cancel := s.Clock().WithTimeout(ctx, socketAccessRefreshInterval)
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
