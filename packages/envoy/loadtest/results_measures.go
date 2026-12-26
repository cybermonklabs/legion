package main

import (
	"fmt"
	"time"

	"github.com/sjawhar/envoy/loadtest/githubfake"
)

var resultsRoutes = []struct{ method, pattern string }{
	{"GET", "/api/v1/issues/{key}/results"},
	{"GET", "/api/v2/issues/{key}/checks"},
}

const (
	measureResultsP95     = "results.p95"
	measureResultsP99     = "results.p99"
	measureResults5xx     = "results.5xx_rate"
	measureResultsPerRead = "results.github_requests_per_read"
	resultsRouteIDFormat  = "results.route.%s %s.%s"
	resultsP95Limit       = 0.3
	resultsP99Limit       = 1.0
	resultsFamilyJudged   = 1000
)

const (
	githubRequestsMetric = "envoy_dispatch_github_requests_total"
	githubResultsCaller  = "results"
)

const (
	githubBudgetIDFormat   = "github.%s.%s.%s"
	measureGitHubApp       = "github.app.calls_per_hour"
	measureFakeUnhandled   = "github.fake.unhandled"
	githubBudgetShare      = 0.5
	githubBusiestHourShare = 0.8
	githubF349Share        = 0.4
	unitCallsPerHour       = "calls/h"
)

func keepResults(labels map[string]string) bool {
	for _, r := range resultsRoutes {
		if labels["method"] == r.method && labels["route"] == r.pattern {
			return true
		}
	}
	return false
}

func resultsMeasures(in judgeInput) []measure {
	gated := []struct {
		id    string
		unit  string
		limit float64
	}{
		{measureResultsP95, unitSeconds, resultsP95Limit},
		{measureResultsP99, unitSeconds, resultsP99Limit},
		{measureResults5xx, unitRatio, errorShareLimitFamily},
	}
	unmeasured := func(id, unit string, limit float64, reason string) measure {
		l := limit
		return measure{ID: id, Unit: unit, Limit: &l, Comparison: compareAtMost, Gated: true, State: measureUnmeasured, Reason: reason}
	}
	history := in.ResultsHistory != nil && !in.ResultsHistory.FillOnly
	var out []measure
	if in.Window.Unmeasured {
		if in.ResultsMix {
			for _, g := range gated {
				out = append(out, unmeasured(g.id, g.unit, g.limit, in.Window.Reason))
			}
		}
		if history {
			for _, r := range resultsRoutes {
				for _, g := range []struct {
					stat, unit string
					limit      float64
				}{{"p95", unitSeconds, resultsP95Limit}, {"p99", unitSeconds, resultsP99Limit}, {"5xx_rate", unitRatio, errorShareLimitFamily}} {
					out = append(out, unmeasured(fmt.Sprintf(resultsRouteIDFormat, r.method, r.pattern, g.stat), g.unit, g.limit, in.Window.Reason))
				}
			}
		}
		if in.GitHubFake != nil {
			out = append(out, resultsPerReadUnder(history, unmeasured(measureResultsPerRead, unitCount, 0, in.Window.Reason)))
		}
		return out
	}
	family := aggregateHistogram(in.Window.Delta, httpDurationMetric, keepResults)
	if in.ResultsMix {
		out = append(out, resultsFamilyMeasures(in.Window.Delta, family, unmeasured)...)
	}
	if in.ResultsMix || history {
		out = append(out, resultsRouteMeasures(in.Window.Delta, history)...)
	}
	if in.GitHubFake != nil {
		out = append(out, resultsPerReadUnder(history, githubRequestsPerRead(in.Window.Delta, family.Count)))
	}
	return out
}

func resultsFamilyMeasures(delta map[string]float64, family seriesHist, unmeasured func(id, unit string, limit float64, reason string) measure) []measure {
	if family.Count < resultsFamilyJudged {
		reason := fmt.Sprintf("the results family served %d requests in the window, under %d", int64(family.Count), resultsFamilyJudged)
		return []measure{
			unmeasured(measureResultsP95, unitSeconds, resultsP95Limit, reason),
			unmeasured(measureResultsP99, unitSeconds, resultsP99Limit, reason),
			unmeasured(measureResults5xx, unitRatio, errorShareLimitFamily, reason)}
	}
	return []measure{
		percentileMeasure(measureResultsP95, family, 0.95, resultsP95Limit),
		percentileMeasure(measureResultsP99, family, 0.99, resultsP99Limit),
		errorShareMeasure(measureResults5xx, delta, keepResults, errorShareLimitFamily)}
}

func resultsRouteMeasures(delta map[string]float64, gated bool) []measure {
	var out []measure
	for _, r := range resultsRoutes {
		keep := keepRoute(r.method, r.pattern)
		h := aggregateHistogram(delta, httpDurationMetric, keep)
		if h.Count <= 0 && !gated {
			continue
		}
		id := func(stat string) string { return fmt.Sprintf(resultsRouteIDFormat, r.method, r.pattern, stat) }
		p95, p99 := percentileMeasure(id("p95"), h, 0.95, resultsP95Limit), percentileMeasure(id("p99"), h, 0.99, resultsP99Limit)
		if !gated {
			p95.Gated, p99.Gated = false, false
			out = append(out, p95, p99)
			continue
		}
		out = append(out, p95, p99, errorShareMeasure(id("5xx_rate"), delta, keep, errorShareLimitFamily))
	}
	return out
}

const resultsPerReadReported = "reported with the results history part, under which a results GET may send a required comparison of two fixed commits; " +
	measureCompleteReadsCalls + " and " + measureGetNonComparisonSends + " gate the results reads' GitHub requests"

func resultsPerReadUnder(history bool, m measure) measure {
	if !history {
		return m
	}
	m.Gated = false
	if m.Reason == "" {
		m.Reason = resultsPerReadReported
	} else {
		m.Reason += "; " + resultsPerReadReported
	}
	return m
}

func githubRequestsPerRead(delta map[string]float64, reads float64) measure {
	limit := 0.0
	m := measure{ID: measureResultsPerRead, Unit: unitCount, Limit: &limit, Comparison: compareAtMost, Gated: true}
	var requests float64
	counted := false
	for key, v := range delta {
		name, labels := splitMetricKey(key)
		if name != githubRequestsMetric {
			continue
		}
		counted = true
		if labels["caller"] == githubResultsCaller {
			requests += v
		}
	}
	switch {
	case !counted:
		m.State, m.Reason = measureUnmeasured, "the server serves no GitHub call counter"
		return m
	case reads <= 0:
		m.State, m.Reason = measureUnmeasured, "no results read in the window"
		return m
	}
	value := requests / reads
	m.Value = &value
	m.State = measurePass
	if value > limit {
		m.State = measureFail
	}
	m.Basis = &measureBasis{AtOrBelow: int64(requests), Total: int64(reads)}
	return m
}

func githubBudgetMeasures(fake *githubFakeWindow, window reportWindow) []measure {
	unhandledLimit := 0.0
	span := window.To.Sub(window.From)
	reason := ""
	switch {
	case fake.Error != "":
		reason = "the run could not read the GitHub fake's counts: " + fake.Error
	case fake.From == nil || fake.To == nil:
		reason = "the run read the GitHub fake's counts at only one end of the window"
	case span <= 0:
		reason = "the run names no measured window"
	}
	if reason != "" {
		return []measure{{ID: measureFakeUnhandled, Unit: unitCount, Limit: &unhandledLimit, Comparison: compareAtMost, Gated: true, State: measureUnmeasured, Reason: reason}}
	}
	perHour := func(calls int) float64 { return float64(calls) * time.Hour.Seconds() / span.Seconds() }
	_, graphQLReason := graphQLPricingWindow(fake.From, fake.To)
	if graphQLReason == "" {
		graphQLReason = backwardsGraphQLPoints(fake.From, fake.To)
	}
	var out []measure
	for _, label := range sortedKeys(fake.To.Installations) {
		to, from := fake.To.Installations[label], fake.From.Installations[label]
		for _, counter := range []struct {
			name     string
			from, to githubfake.Budget
		}{{"core", from.Core, to.Core}, {"graphql", from.GraphQL, to.GraphQL}} {
			value := perHour(counter.to.Charged - counter.from.Charged)
			limit := float64(counter.to.Limit)
			id := func(line string) string { return fmt.Sprintf(githubBudgetIDFormat, label, counter.name, line) }
			busiest := atMostMeasure(id("busiest_hour"), value, githubBusiestHourShare*limit, unitCallsPerHour)
			if span != time.Hour {
				busiest.Gated = false
				busiest.Reason = fmt.Sprintf("the window is %s, not one hour: its calls scaled to an hour estimate the busiest hour", span)
			}
			f349 := atMostMeasure(id("f349"), value, githubF349Share*limit, unitCallsPerHour)
			f349.Gated = false
			lines := []measure{atMostMeasure(id("calls_per_hour"), value, githubBudgetShare*limit, unitCallsPerHour), busiest, f349}
			if counter.name == "graphql" && graphQLReason != "" {
				for i := range lines {
					lines[i].State, lines[i].Value, lines[i].Reason = measureUnmeasured, nil, graphQLReason
				}
			}
			out = append(out, lines...)
		}
	}
	appCalls := 0
	for _, byToken := range fake.To.Requests {
		appCalls += byToken[githubfake.TokenAppJWT]
	}
	for _, byToken := range fake.From.Requests {
		appCalls -= byToken[githubfake.TokenAppJWT]
	}
	out = append(out, diagnostic(measureGitHubApp, perHour(appCalls), unitCallsPerHour))
	out = append(out, atMostMeasure(measureFakeUnhandled, float64(fake.To.Unhandled), unhandledLimit, unitCount))
	return out
}
