package service

import (
	"encoding/json"
	"time"

	"github.com/sjawhar/envoy/internal/fanout/scan"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/listenerwire"
)

// The mark series, which the service serves from each partition's MarkStats.
const (
	CopyUnhandledAgeSeries     = "envoy_marks_copy_unhandled_age_seconds"
	CopyAgeReadsPendingSeries  = "envoy_marks_copy_age_reads_pending"
	RestoredUntouchedSeries    = "envoy_marks_restored_untouched"
	HeldSessionsSeries         = "envoy_marks_held_sessions"
	ReconcileHeldSeries        = "envoy_marks_reconcile_held"
	StartGuardFailingSeries    = "envoy_marks_start_guard_failing"
	MarksOnObjectSeries        = "envoy_fanout_marks_on_object"
	EndsLagSeries              = "envoy_marks_ends_lag_seconds"
	PartitionsConfiguredSeries = "envoy_marks_partitions_configured"
)

// reconcileSteps are the reconcile's hold steps (scan.ReconcileHold.Step), each of which a
// partition serves with an empty key from its activation, at 1 while it holds.
var reconcileSteps = []string{"fence", "planted_key", "reconcile_put"}

// registerMarkSeries registers the mark series on the service's registry, computed at each scrape
// from the MarkStats of each partition the replica runs, each partition's read once.
func (s *Service) registerMarkSeries() {
	s.registry.NewGaugeGroupFunc([]metrics.GaugeFamily{
		{Name: CopyUnhandledAgeSeries, Help: "The age of the oldest unhandled copy at any marked session of the replica's partitions, a pending age read counted from its partition's activation."},
		{Name: CopyAgeReadsPendingSeries, Help: "The copy age reads still pending after a start or a takeover."},
		{Name: RestoredUntouchedSeries, Help: "The restored standing records no owner's mark or end has touched since the restore wake."},
		{Name: HeldSessionsSeries, Help: "Each partition's held sessions: its markheld.<sid> keys and the sessions whose view a reconcile's write-back left pending."},
		{Name: ReconcileHeldSeries, Help: "Each partition's reconcile holds by step, 1 while held; key names an unreadable identity record or a planted key, and is empty otherwise."},
		{Name: StartGuardFailingSeries, Help: "1 while a partition's start guard refuses its probe, with the guards' last answer."},
		{Name: MarksOnObjectSeries, Help: "1 where ENVOY_MARKS_ON_OBJECT names the marks-on object and its last read found it, 0 for none or an absent object; absent while unknown."},
		{Name: EndsLagSeries, Help: "Each partition's lag on ends: now minus its ends frontier, 0 while it holds nothing; served once its activation has read its checkpoint record."},
		{Name: PartitionsConfiguredSeries, Help: "The partition count of the replica's configuration."},
	}, s.markSamples)
}

// markSamples are the mark series' samples now, in registerMarkSeries' order.
func (s *Service) markSamples() [][]metrics.GaugeSample {
	stats := s.marks.ownedStats(s.arm.Owned())
	var oldest time.Duration
	var pending, untouched, failing int
	var held, reconcile, lag []metrics.GaugeSample
	refused, answered := false, len(stats) > 0
	for _, p := range stats {
		token := listenerwire.PartitionToken(p.partition)
		oldest = max(oldest, p.OldestCopyAge)
		pending += p.AgeReadsPending
		untouched += p.RestoredUntouched
		held = append(held, metrics.GaugeSample{Labels: [][2]string{{"partition", token}}, Value: int64(p.Held)})
		reconcile = append(reconcile, reconcileSamples(token, p.ReconcileHeld)...)
		if p.EndsLagExported {
			lag = append(lag, metrics.GaugeSample{Labels: [][2]string{{"partition", token}}, FloatValue: p.EndsLagSeconds})
		}
		failing = max(failing, p.GuardFailing)
		refused = refused || p.GuardLastAnswer == scan.GuardRefused
		answered = answered && p.GuardLastAnswer == scan.GuardAnswered
	}
	last := scan.GuardNone
	switch {
	case refused:
		last = scan.GuardRefused
	case answered:
		last = scan.GuardAnswered
	}
	var object []metrics.GaugeSample
	if v, ok := s.marks.object.Series(); ok {
		object = []metrics.GaugeSample{{Value: int64(v)}}
	}
	if !s.wakeUnread() {
		oldest = 0
	}
	return [][]metrics.GaugeSample{
		{{FloatValue: oldest.Seconds()}},
		{{Value: int64(pending)}},
		{{Value: int64(untouched)}},
		held,
		reconcile,
		{{Labels: [][2]string{{"last_answer", string(last)}}, Value: int64(failing)}},
		object,
		lag,
		{{Value: int64(s.settings.Partitions)}},
	}
}

func (s *Service) wakeUnread() bool {
	for _, owner := range s.settings.OwnerLanes {
		msg, err := s.conn.Request("$JS.API.CONSUMER.INFO.ENVOY_NOTIFICATIONS.owner-lane-"+owner, nil, time.Second)
		if err != nil {
			continue
		}
		var info struct {
			NumPending uint64 `json:"num_pending"`
			Delivered  struct {
				Last *time.Time `json:"last_active"`
			} `json:"delivered"`
		}
		if json.Unmarshal(msg.Data, &info) != nil || info.NumPending == 0 {
			continue
		}
		if info.Delivered.Last == nil || time.Since(*info.Delivered.Last) > 2*s.marks.opts.RewakeInterval {
			return true
		}
	}
	return false
}

// reconcileSamples are partition token's reconcile series of its holds: each step with an empty
// key, 1 where held, and each held key at 1.
func reconcileSamples(token string, holds []scan.ReconcileHold) []metrics.GaugeSample {
	samples := make([]metrics.GaugeSample, 0, len(reconcileSteps)+len(holds))
	for _, step := range reconcileSteps {
		var v int64
		for _, h := range holds {
			if h.Step == step && h.Key == "" {
				v = 1
			}
		}
		samples = append(samples, metrics.GaugeSample{Labels: [][2]string{{"partition", token}, {"step", step}, {"key", ""}}, Value: v})
	}
	for _, h := range holds {
		if h.Key != "" {
			samples = append(samples, metrics.GaugeSample{Labels: [][2]string{{"partition", token}, {"step", h.Step}, {"key", h.Key}}, Value: 1})
		}
	}
	return samples
}
