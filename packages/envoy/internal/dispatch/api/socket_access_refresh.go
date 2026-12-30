package api

import (
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/access"
)

const socketAccessRefreshInterval = 5 * time.Second

func (s *server) startSocketAccessRefresh() {
	s.SocketAccessRefresh.Go(s.keepSocketAccessFresh)
}

func (s *server) keepSocketAccessFresh() {
	ticks := clock.NewTicker(s.Clock(), socketAccessRefreshInterval, false)
	defer ticks.Stop()
	for {
		select {
		case <-s.Lifetime.Done():
			return
		case <-ticks.C():
			ticks.Took()
			s.refreshSocketAccess()
			ticks.Next()
		}
	}
}

func (s *server) refreshSocketAccess() {
	if s.UpgradedLiveSockets.Load() == 0 {
		return
	}
	bounded, cancel := s.Clock().WithTimeout(s.Lifetime, socketAccessRefreshInterval)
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
