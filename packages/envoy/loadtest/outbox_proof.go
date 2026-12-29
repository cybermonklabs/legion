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
			return c.At, c.At.Add(time.Minute), ""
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
			if kind == "owner_topic" && metric.name == outboxRoundTripMetric && h.guaranteedCount() <= 0 {
				count.Value, count.State, count.Reason = nil, measureUnmeasured, "no guaranteed in-window owner-topic acknowledgement"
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

type outboxACKReading struct {
	Sent              int64     `json:"sent"`
	Stamped           int64     `json:"stamped"`
	Unstamped         int64     `json:"unstamped"`
	Live              float64   `json:"live"`
	SlowAfterStart    float64   `json:"slow_after_start"`
	Through           time.Time `json:"through"`
	Reason            string    `json:"reason,omitempty"`
	MembershipReason  string    `json:"membership_reason,omitempty"`
	BeforeCommitGapMS float64   `json:"before_commit_gap_ms,omitempty"`
}

func outboxACKReadingOf(batches []outboxSentBatch, procs []dispatchProcess, from time.Time, sampler *outboxSamplerReading, uncertainty float64) *outboxACKReading {
	r := &outboxACKReading{}
	for _, batch := range batches {
		r.BeforeCommitGapMS = max(r.BeforeCommitGapMS, batch.BeforeCommitGapMS)
	}
	bad := func(pod, why string) *outboxACKReading {
		r.Reason = fmt.Sprintf("pod %s: %s", pod, why)
		return r
	}
	if sampler == nil || len(procs) == 0 {
		return bad("unknown", "no lifetime log coverage and process population")
	}
	if uncertainty < 0 || math.IsNaN(uncertainty) || math.IsInf(uncertainty, 0) {
		return bad("unknown", "ACK clock uncertainty is unavailable")
	}
	seenPods := map[string]bool{}
	for _, p := range procs {
		if p.Pod == "" || seenPods[p.Pod] {
			return bad(p.Pod, "process identity is absent or reused")
		}
		seenPods[p.Pod] = true
		var captured *outboxProductProcess
		for i := range sampler.ProductProcesses {
			if sampler.ProductProcesses[i].Pod == p.Pod {
				captured = &sampler.ProductProcesses[i]
			}
		}
		if captured == nil || captured.StartedAt.IsZero() || !captured.StartedAt.Equal(p.StartTime) {
			return bad(p.Pod, "serving container start does not match the process record")
		}
		continuous := false
		for _, coverage := range sampler.LogCoverage {
			if coverage.Pod == p.Pod && coverage.UID == captured.UID && coverage.ContainerID == captured.ContainerID && coverage.Complete {
				continuous = true
			}
		}
		if !continuous {
			return bad(p.Pod, "lifetime log follower coverage is incomplete")
		}
		if p.Final == nil || !p.Final.Complete {
			return bad(p.Pod, "no complete final lifetime counters")
		}
		if p.Final.Restarts != 1 || p.Final.Startup.IsZero() || p.Final.Startup.Before(p.StartTime) || p.Final.Through.Before(p.Final.Startup) || p.Final.Through.Before(from) {
			return bad(p.Pod, "startup prefix or final log timestamp is missing, or multiple processes share the log")
		}
		last, ok := busCountAndSlowAt(p.Final.Series, 1-uncertainty)
		if !ok {
			return bad(p.Pod, "final bus histogram is incomplete")
		}
		base := [2]float64{}
		baseSlowLower := 0.0
		var baseAt, through time.Time
		for _, s := range p.Scrapes {
			if s.Series == nil || s.CompletedAt.IsZero() {
				continue
			}
			if s.CompletedAt.After(through) {
				through = s.CompletedAt
			}
			if !s.CompletedAt.After(from) && (baseAt.IsZero() || s.CompletedAt.After(baseAt)) {
				base, ok = busCountAndSlowAt(s.Series, 1-uncertainty)
				if !ok {
					return bad(p.Pod, "pre-start bus histogram is incomplete")
				}
				baseAt = s.CompletedAt
				baseSlowLower = busSlowLowerBound(s.Series, 1+uncertainty)
			}
		}
		if through.IsZero() || (baseAt.IsZero() && p.StartTime.Before(from)) {
			return bad(p.Pod, "no complete timestamped pre-start scrape")
		}
		if last[0] < base[0] {
			return bad(p.Pod, "bus counters fell within one process")
		}
		var stamped, unstamped int64
		seen := map[outboxSentBatch]bool{}
		for _, b := range batches {
			if b.Pod != p.Pod || seen[b] {
				continue
			}
			seen[b] = true
			logged, logErr := time.Parse(time.RFC3339Nano, b.Logged)
			started, startErr := time.Parse(time.RFC3339Nano, b.Started)
			marker, markerErr := time.Parse(time.RFC3339Nano, b.Startup)
			if b.Unmeasured != "" || b.Instance == "" || logErr != nil || startErr != nil || markerErr != nil || !marker.Equal(p.Final.Startup) || marker.After(started) || started.After(logged) || logged.After(p.Final.Through) {
				return bad(p.Pod, "batch identity, startup prefix or timestamp is incomplete")
			}
			sentStamped := max(0, b.SentStamped)
			stamped += int64(sentStamped)
			unstamped += int64(b.Unstamped)
			r.Sent += int64(max(0, b.Sent))
			if b.Membership {
				sets, why := b.publishedMembership()
				if why != "" {
					r.MembershipReason = fmt.Sprintf("pod %s: %s", p.Pod, why)
				} else if len(sets[1]) > 0 || len(sets[3]) > 0 {
					r.MembershipReason = fmt.Sprintf("pod %s: published membership includes unstamped or unacked events", p.Pod)
				}
			} else if b.Published > 0 && b.coverageProblem() != "" {
				r.MembershipReason = fmt.Sprintf("pod %s: %s", p.Pod, b.coverageProblem())
			}
		}
		if float64(stamped+unstamped) != last[0] {
			return bad(p.Pod, "lifetime ACK fields do not equal this process's final live.bus count")
		}
		r.Stamped, r.Unstamped = r.Stamped+stamped, r.Unstamped+unstamped
		r.Live += last[0]
		r.SlowAfterStart += max(0, last[1]-baseSlowLower)
		if r.Through.IsZero() || p.Final.Through.Before(r.Through) {
			r.Through = p.Final.Through
		}
	}
	for _, b := range batches {
		if !seenPods[b.Pod] {
			return bad(b.Pod, "batch log has no matching process record")
		}
	}
	return r
}

func busCountAndSlowAt(series map[string]float64, threshold float64) ([2]float64, bool) {
	count, ok := series[metricKey(liveDeliveryMetric+"_count", map[string]string{"path": "bus"})]
	if !ok || count < 0 || math.IsNaN(count) || math.IsInf(count, 0) {
		return [2]float64{}, false
	}
	h := aggregateHistogram(series, liveDeliveryMetric, func(labels map[string]string) bool { return labels["path"] == "bus" })
	if len(h.Buckets) == 0 || !math.IsInf(h.Buckets[len(h.Buckets)-1].le, 1) || h.Buckets[len(h.Buckets)-1].count != count {
		return [2]float64{}, false
	}
	below, previous := 0.0, 0.0
	for _, bucket := range h.Buckets {
		if math.IsNaN(bucket.count) || bucket.count < previous || bucket.count > count {
			return [2]float64{}, false
		}
		previous = bucket.count
		if bucket.le <= threshold {
			below = bucket.count
		}
	}
	return [2]float64{count, count - below}, true
}

func busSlowLowerBound(series map[string]float64, threshold float64) float64 {
	h := aggregateHistogram(series, liveDeliveryMetric, func(labels map[string]string) bool { return labels["path"] == "bus" })
	fastUpper, edge := h.Count, math.Inf(1)
	for _, bucket := range h.Buckets {
		if bucket.le >= threshold && bucket.le < edge {
			fastUpper, edge = bucket.count, bucket.le
		}
	}
	return max(0, h.Count-fastUpper)
}

func outboxPopulationMeasure(in judgeInput) measure {
	m := measure{ID: "outbox.commit_to_bus_ack.population", Unit: unitCount, State: measureUnmeasured}
	m.Reason = "bounded post-drain eligible-unsent snapshot, including all starts before window end; complete lifetime sent-batch/live.bus reconciliation; conservative slow-tail bound through final metrics"
	r, a := in.OutboxPopulation, in.OutboxACKs
	if a != nil && (a.Reason != "" || a.MembershipReason != "") {
		m.Reason += "; " + strings.Trim(strings.Join([]string{a.Reason, a.MembershipReason}, "; "), "; ")
		return m
	}
	if r == nil || a == nil || a.Reason != "" || !r.Window.From.Equal(in.Measured.From) || !r.Window.To.Equal(in.Measured.To) || r.At.Before(in.Measured.To) || a.Through.Before(r.At) || r.Unsent < 0 || r.OpenTransactions < 0 || r.HiddenTransactions < 0 || r.Prepared < 0 {
		m.Reason += "; missing, mismatched or incomplete snapshot/counters/logs"
		return m
	}
	if r.Unsent != 0 || r.OpenTransactions != 0 || r.HiddenTransactions != 0 || r.Prepared != 0 {
		m.Reason += "; eligible unsent events, pre-end open/prepared transactions or hidden transaction state leave the population censored"
		return m
	}
	h := in.Window.histogram(liveDeliveryMetric, func(labels map[string]string) bool { return labels["path"] == "bus" })
	if in.Window.Unmeasured || h.guaranteedCount() <= 0 || h.Count > a.Live {
		m.Reason += "; measured-window bus population cannot be reconciled with final counters"
		return m
	}
	limit, slow := h.guaranteedCount()*0.01, a.SlowAfterStart
	m.Value, m.Limit, m.Comparison, m.State = &slow, &limit, compareAtMost, measurePass
	if slow > limit {
		m.State = measureFail
	}
	m.Reason += fmt.Sprintf("; %.0f acknowledgements above 1 s from the pre-start scrape through final metrics, including the drain, versus 1%% of %.0f guaranteed in-window acknowledgements; %d send attempts reported separately from %d stamped plus %d unstamped ACK observations, final live.bus %.0f",
		slow, h.guaranteedCount(), a.Sent, a.Stamped, a.Unstamped, a.Live)
	return m
}
