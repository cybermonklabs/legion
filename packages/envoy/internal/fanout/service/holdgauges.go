package service

import (
	"time"

	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func (s *Service) registerHoldGauges() {
	s.registry.NewGaugeGroupFunc([]metrics.GaugeFamily{
		{Name: native.FanoutHoldSecondsSeries, Help: "Seconds of the longest session hold over the held sessions of the replica's partitions that have presence or a standing mark, from the hold's hold_at; 0 with none."},
		{Name: native.FanoutHoldOldestAgeSeries, Help: "Seconds since the stored time of the oldest source a hold position names over the held sessions of the replica's partitions that have presence or a standing mark; 0 with none."},
		{Name: listenerwire.FanoutStandingMarksSeries, Help: "Standing marks, as the replica's standing-mark reader lists them; not exported while the reader fails."},
		{Name: listenerwire.FanoutStandingMarkOldestAgeSeries, Help: "Seconds since the oldest standing mark's marked_at, 0 with none; not exported while the reader fails."},
	}, s.holdGauges)
}

func (s *Service) holdGauges() [][]metrics.GaugeSample {
	now := s.clock.Now()
	marks, err := s.hooks.standingMarks()
	if err != nil {
		s.log.Warn("the standing-mark reader failed; the hold gauges count every held session as standing, and the standing-mark series are not exported", "error", err)
	}
	held := s.arm.HeldSessions(now)
	var standing map[string]struct{}
	if err == nil && len(held) > 0 && len(marks) > 0 {
		standing = make(map[string]struct{}, len(marks))
		for _, m := range marks {
			standing[m.SID] = struct{}{}
		}
	}
	var hold, age time.Duration
	for _, h := range held {
		if _, marked := standing[h.SID]; err == nil && !marked && !h.Present {
			continue
		}
		hold = max(hold, now.Sub(h.HoldAt))
		if !h.SourceStoredAt.IsZero() {
			age = max(age, now.Sub(h.SourceStoredAt))
		}
	}
	gauges := [][]metrics.GaugeSample{{seconds(hold)}, {seconds(age)}}
	if err != nil {
		return gauges
	}
	var oldest time.Duration
	for _, m := range marks {
		oldest = max(oldest, now.Sub(m.MarkedAt))
	}
	return append(gauges, []metrics.GaugeSample{{Value: int64(len(marks))}}, []metrics.GaugeSample{seconds(oldest)})
}

func seconds(d time.Duration) metrics.GaugeSample {
	return metrics.GaugeSample{FloatValue: d.Seconds()}
}
