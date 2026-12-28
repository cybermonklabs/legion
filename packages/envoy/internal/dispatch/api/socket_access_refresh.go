package api

import (
	"context"
	"time"

	"github.com/sjawhar/envoy/clock"
)

const socketAccessRefreshInterval = 5 * time.Second

func (s *server) startSocketAccessRefresh(ctx context.Context) {
	ticker := clock.NewTicker(s.clock(), socketAccessRefreshInterval, false)
	go func() {
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C():
				ticker.Took()
				s.socketAccess.Invalidate()
				ticker.Next()
			}
		}
	}()
}
