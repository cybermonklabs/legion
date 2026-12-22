package main

import (
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
)

// The live hub's measures, for a run that drove the merges driver (merges.json): the dirty age at
// p99, held to viewMaxWait and one recompute at its p99; the recompute time at p95 and p99, the
// read family's limits, since a recompute is the Delivery route's own read and a pure compute;
// each judged from hubObservationsJudged recomputes, since under it a p99 rests on one; every
// envelope of a merge the stream acknowledged; and, reported, the GitHub requests of the run for
// each head a merge changed, which follow the merges and not the views when the hub reads GitHub
// for none of its views.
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
	// The hub's two series, by the names the server registers them under; the load test does not
	// import the server, so TestTheHubSeriesAreTheServers holds these to the server's own names.
	hubDirtyAgeMetric  = "envoy_dispatch_delivery_view_dirty_age_seconds"
	hubRecomputeMetric = "envoy_dispatch_delivery_view_recompute_seconds"
)

// hubRecomputeScope is what each recompute measure's line says the series leaves out: the series
// is the time of one recompute of a view, and the hub's expiry of a view encodes and sends it with
// no recompute, so no expiry's work is in it.
const hubRecomputeScope = "the hub's expiry of a view, which encodes and sends it with no recompute, is outside the recompute series"

func keepAll(map[string]string) bool { return true }

// hubMeasures are the live hub's measures for a run that published merges; a run that published
// none has none of them.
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
	unacked.Reason = fmt.Sprintf("%d merges, %d envelopes, %d acknowledged", in.Merges.Merges, in.Merges.Envelopes, in.Merges.Acked)
	if in.Merges.Envelopes == 0 {
		unacked.Value, unacked.State = nil, measureUnmeasured
		unacked.Reason = fmt.Sprintf("the run published no envelope (%d merges), so no acknowledgement was asked of the stream", in.Merges.Merges)
	}
	views := diagnostic(measureHubViews, float64(in.Merges.Views), unitCount)
	views.Reason = fmt.Sprintf("%d of them answered with a snapshot", in.Merges.ViewsAnswered)
	if in.Merges.SettingsGiven {
		views.Reason += fmt.Sprintf("; the load test gave the copy delivery settings it did not hold (loadgen pr-heads -delivery-settings), which are not production's, so the server's delivery reconcile every %v on the copy is R15's scenario and not production's load, and can only make the run heavier", delivery.ReconcileInterval)
	}
	return append(out, unacked, views, hubGitHubPerChangedHead(in.GitHubFake, in.Merges))
}

// hubPercentile is the quantile of the hub's histogram metric over the window, held to limit by
// the bucket rule, and unmeasured under hubObservationsJudged recomputes or in an unmeasured
// window.
func hubPercentile(window windowSeries, metric, id string, quantile, limit float64) measure {
	l := limit
	m := measure{ID: id, Unit: unitSeconds, Limit: &l, Comparison: compareAtMost, Gated: true, State: measureUnmeasured}
	if window.Unmeasured {
		m.Reason = window.Reason
		return m
	}
	h := aggregateHistogram(window.Delta, metric, keepAll)
	if h.Count < hubObservationsJudged {
		m.Reason = fmt.Sprintf("the hub recomputed %d views in the window, under %d", int64(h.Count), hubObservationsJudged)
		return m
	}
	return percentileMeasure(id, h, quantile, limit)
}

// hubGitHubPerChangedHead is the GitHub fake's requests over the measured window for each merge
// published, reported and not gated: a value that rises with the views would show the hub reading
// GitHub for each view.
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
		m.Reason = "the run published no merge"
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
	m.Reason = fmt.Sprintf("%d requests of the GitHub fake over %d merges", requests, merges.Merges)
	return m
}
