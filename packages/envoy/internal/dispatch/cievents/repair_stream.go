package cievents

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/metrics"
)

// CIRepairStreamCeiling is the share of its limit, in percent, at which the stream of the answers
// (lanerepair.AnswersStream) stops the reads of lost objects: from there on the repair sends no
// request for one and publishes no answer of one. Webhooks come in on the same stream, which
// refuses every message at its limit and gets emptier only by age, so what brings back lost events
// may never push out living ones.
const CIRepairStreamCeiling = 60

// CIRepairNeedsStreamCeiling is the share at which the same stream stops the reads of the objects
// that the record proves incomplete. It is higher, since open pull requests wait for those and the
// lower stop can hold for days.
const CIRepairNeedsStreamCeiling = 65

var errStreamFull = errors.New("the stream of the answers is too full for these reads")

const streamFillTimeout = 10 * time.Second

type streamStop struct {
	reads   string
	percent int64
	mu      sync.Mutex
	held    error
}

func (s *RepairStep) streamRoom(ctx context.Context, stop *streamStop) error {
	stop.mu.Lock()
	defer stop.mu.Unlock()
	if stop.held != nil {
		return stop.held
	}
	ask, cancel := context.WithTimeout(ctx, streamFillTimeout)
	defer cancel()
	fill, err := s.Publisher.AnswersFill(ask)
	switch {
	case ctx.Err() != nil:
		return ctx.Err()
	case err != nil:
		stop.held = fmt.Errorf("%w: %w", errStreamFull, err)
		s.log().Error("dispatch ci repair: the pass cannot ask how full the stream of the answers is, so these reads stop",
			"reads", stop.reads, "error", err)
	case fill.Reached(stop.percent):
		stop.held = errStreamFull
		s.log().Warn("dispatch ci repair: the stream of the answers is too full, so these reads stop for this pass",
			"reads", stop.reads, "stream_bytes", fill.Bytes, "stream_limit", fill.Limit, "stop_percent", stop.percent)
	}
	return stop.held
}

type streamStops struct {
	samples []metrics.GaugeSample
	until   time.Time
}

func (s *RepairStep) noteStreamStops(p *repairPass) {
	stops := streamStops{until: p.start.Add(2 * p.interval)}
	for _, stop := range []*streamStop{&p.lostStop, &p.needsStop, &p.outboxStop} {
		sample := metrics.GaugeSample{Labels: [][2]string{{"reads", stop.reads}}}
		stop.mu.Lock()
		if stop.held != nil {
			sample.Value = 1
		}
		stop.mu.Unlock()
		stops.samples = append(stops.samples, sample)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.streamStops = stops
}

func (s *RepairStep) registerStreamStops(registry *metrics.Registry) {
	registry.NewGaugeSetFunc("envoy_dispatch_ci_repair_stream_stop",
		"1 where the last pass of the CI repair stopped these reads, else 0: the stream of the answers was too full or did not answer, or, for lost_stored, the stored answers took too many bytes",
		func() []metrics.GaugeSample {
			s.mu.Lock()
			defer s.mu.Unlock()
			if !time.Now().Before(s.streamStops.until) {
				return nil
			}
			return s.streamStops.samples
		})
}
