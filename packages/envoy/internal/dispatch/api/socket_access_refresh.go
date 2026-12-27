package api

import (
	"context"
	"time"

	"github.com/sjawhar/envoy/clock"
)

const socketAccessRefreshInterval = 5 * time.Second

// startSocketAccessRefresh ends every socket's kept access at each interval, so that a lost notice of an
// access change is made good. While the privacy answer is held open there is no restriction to miss, and
// a refresh would only close sockets whose viewer read is slow.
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
				if answer := s.deps.PrivacyAnswer; answer == nil || !answer.HeldOpen() {
					s.socketAccess.Invalidate()
				}
				ticker.Next()
			}
		}
	}()
}
