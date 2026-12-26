package service

import (
	"context"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
)

func (s *Service) watchSkew(ctx context.Context) {
	ticks := clock.NewTicker(s.clock, s.skewEvery, true)
	defer ticks.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticks.C():
			ticks.Took()
			reading, cancel := context.WithTimeout(ctx, storeReadTimeout)
			_, err := s.arm.ClockSkew().Read(reading, s.client, bus.Stream, "")
			cancel()
			if err != nil && ctx.Err() == nil {
				s.log.Debug("fan-out could not read its clock skew", "error", err)
			}
			if held := s.arm.ClockSkew().Held(); held != nil {
				s.mu.Lock()
				stop := s.cancelServing
				s.mu.Unlock()
				if stop != nil {
					stop(held)
				}
			}
			select {
			case s.skewChanged <- struct{}{}:
			default:
			}
			ticks.Next()
		}
	}
}

func (s *Service) awaitSkew(ctx context.Context) error {
	for s.arm.ClockSkew().Held() != nil {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-s.skewChanged:
		}
	}
	return nil
}
