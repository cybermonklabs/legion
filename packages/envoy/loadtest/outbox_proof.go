package main

import (
	"fmt"
	"math"
	"slices"
	"strings"
	"time"
)

const (
	outboxUnsentMetric        = "envoy_dispatch_outbox_unsent"
	outboxUnsentAgeMetric     = "envoy_dispatch_outbox_unsent_age_seconds"
	outboxReadTimestampMetric = "envoy_dispatch_outbox_unsent_read_timestamp_seconds"
	outboxReadFailuresMetric  = "envoy_dispatch_outbox_unsent_read_failures_total"
	outboxSendMetric          = "envoy_dispatch_outbox_send_seconds"
)

var outboxDestinationKinds = []string{"owner_topic", "session", "task_dependency", "role_forward", "role_kept", "delivery_intent", "other"}

type outboxProofSample struct {
	At     time.Time          `json:"at"`
	Pod    string             `json:"pod"`
	Series map[string]float64 `json:"series"`
}

func outboxProofSeries(name string) bool {
	return name == outboxUnsentMetric || name == outboxUnsentAgeMetric || name == outboxReadTimestampMetric || name == outboxReadFailuresMetric || strings.HasPrefix(name, outboxRoundTripMetric+"_") || strings.HasPrefix(name, outboxSendMetric+"_") || strings.HasPrefix(name, liveDeliveryMetric+"_")
}

func outboxProofSamples(procs []dispatchProcess) []outboxProofSample {
	var out []outboxProofSample
	for _, p := range procs {
		for _, s := range p.Scrapes {
			series := map[string]float64{}
			for key, value := range s.Series {
				name, _ := splitMetricKey(key)
				if name == outboxUnsentMetric || name == outboxUnsentAgeMetric || name == outboxReadTimestampMetric || name == outboxReadFailuresMetric {
					series[key] = value
				}
			}
			out = append(out, outboxProofSample{At: s.At, Pod: p.Address, Series: series})
		}
	}
	return out
}

type outboxIndependentRead struct {
	at     time.Time
	ages   map[string]float64
	counts map[string]float64
}

func outboxReads(samples []outboxProofSample, from, to time.Time) ([]outboxIndependentRead, string) {
	var reads []outboxIndependentRead
	seen := map[float64]bool{}
	failures := map[string]float64{}
	samples = slices.Clone(samples)
	slices.SortStableFunc(samples, func(a, b outboxProofSample) int { return a.At.Compare(b.At) })
	for _, s := range samples {
		if s.At.Before(from.Add(-10*time.Second)) || !s.At.Before(to.Add(5*time.Second)) {
			continue
		}
		n, failureOK := s.Series[outboxReadFailuresMetric]
		if failureOK {
			if n < 0 || math.IsNaN(n) || math.IsInf(n, 0) {
				return nil, "invalid unsent-read failure counter"
			}
			if prev, existed := failures[s.Pod]; existed && n > prev && !s.At.Before(from) {
				return nil, "an unsent read failed during this minute"
			}
			failures[s.Pod] = n
		}
		stamp, ok := s.Series[outboxReadTimestampMetric]
		if !ok || stamp <= 0 || math.IsNaN(stamp) || math.IsInf(stamp, 0) {
			continue
		}
		at := time.Unix(0, int64(stamp*float64(time.Second))).UTC()
		if at.Before(from) || !at.Before(to) || seen[stamp] {
			continue
		}
		if !failureOK {
			return nil, "unsent read has no failure counter"
		}
		if at.After(s.At.Add(10*time.Second)) || s.At.Sub(at) > 30*time.Second {
			return nil, "unsent read timestamp is outside the 30 s freshness lifetime or ahead of its collection"
		}
		r := outboxIndependentRead{at: at, ages: map[string]float64{}, counts: map[string]float64{}}
		for _, kind := range outboxDestinationKinds {
			labels := map[string]string{"destination": kind}
			age, ageOK := s.Series[metricKey(outboxUnsentAgeMetric, labels)]
			count, countOK := s.Series[metricKey(outboxUnsentMetric, labels)]
			if !ageOK || !countOK || age < 0 || count < 0 || math.IsNaN(age) || math.IsNaN(count) || math.IsInf(age, 0) || math.IsInf(count, 0) || (count == 0 && age != 0) {
				return nil, "unsent read is incomplete or inconsistent for destination " + kind
			}
			r.ages[kind], r.counts[kind] = age, count
		}
		seen[stamp] = true
		reads = append(reads, r)
	}
	slices.SortFunc(reads, func(a, b outboxIndependentRead) int { return a.at.Compare(b.at) })
	if len(reads) == 0 {
		return nil, "no complete, fresh independent unsent read in this minute"
	}
	previous := from
	for _, r := range reads {
		if r.at.Sub(previous) > 10*time.Second {
			return nil, "independent unsent reads leave a gap above 10 s"
		}
		previous = r.at
	}
	if to.Sub(previous) > 10*time.Second {
		return nil, "independent unsent reads do not cover this minute's end within 10 s"
	}
	return reads, ""
}

func busiestOutboxMinute(in judgeInput) (time.Time, time.Time, string) {
	var busiest *minuteFailures
	for i := range in.Minutes {
		m := &in.Minutes[i]
		if m.Minute.Before(in.Measured.From) || m.Minute.Add(time.Minute).After(in.Measured.To) {
			continue
		}
		if busiest == nil || m.Requests > busiest.Requests || (m.Requests == busiest.Requests && m.Minute.Before(busiest.Minute)) {
			busiest = m
		}
	}
	if busiest == nil {
		return time.Time{}, time.Time{}, "no complete measured minute with replay request counts"
	}
	return busiest.Minute, busiest.Minute.Add(time.Minute), ""
}

func burstOutboxMinute(in judgeInput) (time.Time, time.Time, string) {
	for _, m := range attributionBurstMeasures(in.AttributionPasses) {
		if m.ID == measureAchievedSpike && m.State != measurePass {
			return time.Time{}, time.Time{}, "no qualified achieved 230-event committed spike"
		}
	}
	commits := slices.Clone(in.AttributionPasses.Commits)
	slices.SortFunc(commits, func(a, b attributionCommit) int { return a.At.Compare(b.At) })
	for i, c := range commits {
		if c.At.Before(in.Measured.From) || !c.At.Before(in.Measured.To) {
			continue
		}
		if i+229 < len(commits) && commits[i+229].At.Sub(c.At) < time.Second && commits[i+229].At.Before(in.Measured.To) {
			index := c.At.Sub(in.Measured.From) / time.Minute
			from := in.Measured.From.Add(index * time.Minute)
			if from.Add(time.Minute).After(in.Measured.To) {
				return time.Time{}, time.Time{}, "the achieved spike has no complete measured minute"
			}
			return from, from.Add(time.Minute), ""
		}
	}
	return time.Time{}, time.Time{}, "no committed spike in the measured window"
}

func outboxAgeMeasures(in judgeInput, from, to time.Time, suffix, context, why string) []measure {
	var reads []outboxIndependentRead
	if why == "" {
		if in.Outbox == nil {
			why = "no outbox observations"
		} else {
			reads, why = outboxReads(in.Outbox.Samples, from, to)
		}
	}
	basis := fmt.Sprintf("%s [%s, %s); server reads every 5 s; cached scrapes deduplicated by read timestamp; nearest-rank p99 over independent reads; gaps above 10 s unavailable", context, from.Format(time.RFC3339Nano), to.Format(time.RFC3339Nano))
	var out []measure
	for _, kind := range outboxDestinationKinds {
		m := measure{ID: fmt.Sprintf("outbox.destination.%s.%s.p99", kind, suffix), Unit: unitSeconds, Limit: new(2.0), Comparison: compareAtMost, State: measureUnmeasured, Reason: basis + "; " + why}
		count := measure{ID: fmt.Sprintf("outbox.destination.%s.unsent.max", kind), Unit: unitCount, State: measureUnmeasured, Reason: m.Reason}
		if why == "" {
			var ages []float64
			below, maxCount := int64(0), 0.0
			for _, r := range reads {
				ages = append(ages, r.ages[kind])
				if r.ages[kind] <= 2 {
					below++
				}
				maxCount = max(maxCount, r.counts[kind])
			}
			slices.Sort(ages)
			value := ages[int(math.Ceil(float64(len(ages))*0.99))-1]
			m.Value, m.State, m.Reason = &value, measurePass, basis
			m.Basis = &measureBasis{Total: int64(len(ages)), AtOrBelow: below}
			if value > 2 {
				m.State = measureFail
			}
			count.Value, count.State, count.Reason = &maxCount, measurePass, basis
		}
		out = append(out, m)
		if suffix == "oldest_age" {
			out = append(out, count)
		}
	}
	return out
}

func outboxProofMeasures(in judgeInput) []measure {
	from, to, why := busiestOutboxMinute(in)
	out := outboxAgeMeasures(in, from, to, "oldest_age", "busiest complete replay-request minute", why)
	from, to, why = burstOutboxMinute(in)
	out = append(out, outboxAgeMeasures(in, from, to, "burst_oldest_age", "achieved committed-spike minute", why)...)
	for _, kind := range outboxDestinationKinds {
		for _, metric := range []struct {
			name, id string
		}{{outboxRoundTripMetric, "publish_round_trip"}, {outboxSendMetric, "send"}} {
			h := in.Window.histogram(metric.name, func(labels map[string]string) bool { return labels["destination"] == kind })
			count := measure{ID: fmt.Sprintf("outbox.destination.%s.%s.count", kind, metric.id), Unit: unitCount, State: measureUnmeasured, Reason: "destination histogram is absent"}
			if _, exists := in.Window.Delta[metricKey(metric.name+"_count", map[string]string{"destination": kind})]; exists && !in.Window.Unmeasured {
				count.Value, count.State, count.Reason = new(h.Count), measurePass, h.edgeReason()
			}
			out = append(out, count)
			for _, q := range []struct {
				name  string
				value float64
			}{{"p50", 0.5}, {"p99", 0.99}} {
				m := measure{ID: fmt.Sprintf("outbox.destination.%s.%s.%s", kind, metric.id, q.name), Unit: unitSeconds, State: measureUnmeasured, Reason: "no observed send or unavailable histogram"}
				if value, ok := h.interpolatedPercentile(q.value); ok && !in.Window.Unmeasured {
					m.Value, m.State, m.ValueKind, m.Reason = &value, measurePass, valueInterpolated, h.edgeReason()
				}
				out = append(out, m)
			}
		}
	}
	h := in.Window.histogram(liveDeliveryMetric, func(labels map[string]string) bool { return labels["path"] == "bus" })
	count := measure{ID: "outbox.commit_to_bus_ack.count", Unit: unitCount, State: measureUnmeasured, Reason: "no complete commit-to-bus-ack population"}
	if h.guaranteedCount() > 0 && !in.Window.Unmeasured {
		count.Value, count.State, count.Reason = new(h.Count), measurePass, h.edgeReason()
	}
	return append(out, count)
}
