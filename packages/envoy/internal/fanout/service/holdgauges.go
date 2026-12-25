package service

import (
	"time"

	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// StandingMarksSeries and StandingMarkOldestAgeSeries are the standing-mark series each replica
// exports from its registered standing-mark reader (RegisterStandingMark): the count of standing
// marks, and now less the oldest marked_at, 0 with none. Each carries no label beyond the
// scrape's and reads the same on every replica, since the reader lists every standing mark
// whatever partition owns its session, so a reader of them takes their max across replicas, never
// their sum. A scrape whose reader answers an error exports neither, so an absent series reads as
// unknown, not as no marks.
const (
	StandingMarksSeries         = "envoy_fanout_standing_marks"
	StandingMarkOldestAgeSeries = "envoy_fanout_standing_mark_oldest_age_seconds"
)

func (s *Service) registerHoldGauges() {
	s.registry.NewGaugeGroupFunc([]metrics.GaugeFamily{
		{Name: native.FanoutHoldSecondsSeries, Help: "Seconds of the longest session hold over the held sessions of the replica's partitions that have presence or a standing mark, from the hold's hold_at; 0 with none."},
		{Name: native.FanoutHoldOldestAgeSeries, Help: "Seconds since the stored time of the oldest source a hold position names over the held sessions of the replica's partitions that have presence or a standing mark; 0 with none."},
		{Name: StandingMarksSeries, Help: "Standing marks, as the replica's standing-mark reader lists them; not exported while the reader fails."},
		{Name: StandingMarkOldestAgeSeries, Help: "Seconds since the oldest standing mark's marked_at, 0 with none; not exported while the reader fails."},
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
