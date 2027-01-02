package main

import (
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
)

const (
	measureHubDirtyAgeP99   = "hub.dirty_age.p99"
	measureHubRecomputeP95  = "hub.recompute.p95"
	measureHubRecomputeP99  = "hub.recompute.p99"
	measureHubMergesUnacked = "hub.merges.unacked"
	measureHubGitHubPerHead = "hub.github_requests_per_changed_head"
	measureHubViews         = "hub.views"
	hubDirtyAgeLimit        = 3.0
	hubRecomputeP95Limit    = 0.3
	hubRecomputeP99Limit    = 1.0
	hubObservationsJudged   = 100
	hubDirtyAgeMetric       = "envoy_dispatch_delivery_view_dirty_age_seconds"
	hubRecomputeMetric      = "envoy_dispatch_delivery_view_recompute_seconds"
)

const hubRecomputeScope = "the hub's expiry of a view, which encodes and sends it with no recompute, is outside the recompute series"

func keepAll(map[string]string) bool { return true }

func hubMeasures(in judgeInput) []measure {
	if in.Merges == nil {
		return nil
	}
	out := []measure{
		hubPercentile(in.Window, hubDirtyAgeMetric, measureHubDirtyAgeP99, 0.99, hubDirtyAgeLimit),
		hubPercentile(in.Window, hubRecomputeMetric, measureHubRecomputeP95, 0.95, hubRecomputeP95Limit),
		hubPercentile(in.Window, hubRecomputeMetric, measureHubRecomputeP99, 0.99, hubRecomputeP99Limit),
	}
	for i := 1; i < len(out); i++ {
		if out[i].Reason == "" {
			out[i].Reason = hubRecomputeScope
		} else {
			out[i].Reason += "; " + hubRecomputeScope
		}
	}
	unacked := atMostMeasure(measureHubMergesUnacked, float64(in.Merges.Unacked), 0, unitCount)
	unacked.Gated = false
	unacked.Reason = fmt.Sprintf("%d merge attempts, %d notified to the fake, %d planned envelopes, %d transport publication writes (including retransmissions), %d stream acknowledgements", in.Merges.Attempts, in.Merges.Merges, in.Merges.Envelopes, in.Merges.Written, in.Merges.Acked)
	if in.Merges.Envelopes == 0 {
		unacked.Value, unacked.State = nil, measureUnmeasured
		unacked.Reason = fmt.Sprintf("the run planned no envelope (%d notified merges), so no acknowledgement was asked of the stream", in.Merges.Merges)
	}
	views := diagnostic(measureHubViews, float64(in.Merges.Views), unitCount)
	views.Reason = fmt.Sprintf("%d of them answered with a snapshot", in.Merges.ViewsAnswered)
	if in.Merges.SettingsGiven {
		views.Reason += fmt.Sprintf("; the load test gave the copy delivery settings it did not hold (loadgen delivery-settings), which are not production's, so the server's delivery reconcile every %v on the copy is R15's scenario and not production's load, and can only make the run heavier", delivery.ReconcileInterval)
	}
	return append(out, unacked, views, hubGitHubPerChangedHead(in.GitHubFake, in.Merges))
}

func hubPercentile(window windowSeries, metric, id string, quantile, limit float64) measure {
	l := limit
	m := measure{ID: id, Unit: unitSeconds, Limit: &l, Comparison: compareAtMost, State: measureUnmeasured}
	if window.Unmeasured {
		m.Reason = window.Reason
		return m
	}
	if !window.exports(metric) {
		m.Reason = "the measured build exports no " + metric + ", and nothing else of the run times the hub's work on a view"
		return m
	}
	h := window.histogram(metric, keepAll)
	if h.guaranteedCount() < hubObservationsJudged {
		m.Reason = fmt.Sprintf("the hub recomputed at least %d views in the window, under %d", int64(h.guaranteedCount()), hubObservationsJudged)
		if edges := h.edgeReason(); edges != "" {
			m.Reason += "; " + edges
		}
		return m
	}
	m = percentileMeasure(id, h, quantile, limit)
	m.Gated = false
	return m
}

func hubGitHubPerChangedHead(fake *githubFakeWindow, merges *mergesRecord) measure {
	m := measure{ID: measureHubGitHubPerHead, Unit: unitCount, State: measureUnmeasured}
	switch {
	case fake == nil:
		m.Reason = "the run named no GitHub fake"
		return m
	case fake.From == nil || fake.To == nil:
		m.Reason = "the run read the GitHub fake's counts at only one end of the window: " + fake.Error
		return m
	case merges.Merges == 0:
		m.Reason = "the run notified the fake of no merge"
		return m
	}
	if reason := githubFakeProcessReason(fake.From, fake.To); reason != "" {
		m.Reason = reason
		return m
	}
	requests := 0
	for _, byToken := range fake.To.Requests {
		for _, n := range byToken {
			requests += n
		}
	}
	for _, byToken := range fake.From.Requests {
		for _, n := range byToken {
			requests -= n
		}
	}
	value := float64(requests) / float64(merges.Merges)
	m.Value, m.State = &value, measurePass
	m.Reason = fmt.Sprintf("%d requests of the GitHub fake over %d notified merges", requests, merges.Merges)
	return m
}
