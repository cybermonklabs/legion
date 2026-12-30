package api

import (
	"cmp"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/access"
)

const socketAccessRefreshInterval = 5 * time.Second

func (s *server) startSocketAccessRefresh() {
	s.SocketAccessRefresh.Go(s.keepSocketAccessFresh)
}

func (s *server) keepSocketAccessFresh() {
	checks := cmp.Or[clock.Clock](s.Deps.SocketAccessClock, clock.Real())
	ticks := clock.NewTicker(checks, socketAccessRefreshInterval, false)
	defer ticks.Stop()
	for {
		select {
		case <-s.Lifetime.Done():
			return
		case <-ticks.C():
			ticks.Took()
			s.refreshSocketAccess(checks)
			ticks.Next()
		}
	}
}

func (s *server) refreshSocketAccess(checks clock.Clock) {
	if s.UpgradedLiveSockets.Load() == 0 {
		return
	}
	bounded, cancel := checks.WithTimeout(s.Lifetime, socketAccessRefreshInterval)
	defer cancel()
	restricts, err := access.Restricts(bounded, s.Deps.Store.Pool)
	if err != nil {
		if s.Lifetime.Err() == nil {
			s.Log().Warn("dispatch: could not read whether access is restricted, so open sockets keep the access they have until the next check", "error", err)
		}
		return
	}
	if restricts {
		s.SocketAccess.Invalidate()
	}
}
