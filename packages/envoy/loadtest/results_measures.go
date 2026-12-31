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
	var out []measure
	if in.Window.Unmeasured {
		if in.ResultsMix {
			for _, g := range gated {
				out = append(out, unmeasured(g.id, g.unit, g.limit, in.Window.Reason))
			}
		}
		if in.GitHubFake != nil {
			out = append(out, unmeasured(measureResultsPerRead, unitCount, 0, in.Window.Reason))
		}
		return out
	}
	family := in.Window.histogram(httpDurationMetric, keepResults)
	if in.ResultsMix {
		out = append(out, resultsFamilyMeasures(in.Window, family, unmeasured)...)
	}
	if in.GitHubFake != nil {
		m := githubRequestsPerRead(in.Window.Delta, family.guaranteedCount())
		if edges := family.edgeReason(); edges != "" {
			if m.Reason != "" {
				m.Reason += "; "
			}
			m.Reason += edges
		}
		out = append(out, m)
	}
	return out
}

func resultsFamilyMeasures(window windowSeries, family seriesHist, unmeasured func(id, unit string, limit float64, reason string) measure) []measure {
	var out []measure
	if family.guaranteedCount() < resultsFamilyJudged {
		reason := fmt.Sprintf("the results family served at least %d requests in the window, under %d", int64(family.guaranteedCount()), resultsFamilyJudged)
		if edges := family.edgeReason(); edges != "" {
			reason += "; " + edges
		}
		out = append(out,
			unmeasured(measureResultsP95, unitSeconds, resultsP95Limit, reason),
			unmeasured(measureResultsP99, unitSeconds, resultsP99Limit, reason),
			unmeasured(measureResults5xx, unitRatio, errorShareLimitFamily, reason))
	} else {
		out = append(out,
			percentileMeasure(measureResultsP95, family, 0.95, resultsP95Limit),
			percentileMeasure(measureResultsP99, family, 0.99, resultsP99Limit),
			errorShareMeasure(measureResults5xx, window, keepResults, errorShareLimitFamily))
	}
	for _, r := range resultsRoutes {
		h := window.histogram(httpDurationMetric, keepRoute(r.method, r.pattern))
		if h.Count <= 0 {
			continue
		}
		for _, p := range []struct {
			stat     string
			quantile float64
			limit    float64
		}{{"p95", 0.95, resultsP95Limit}, {"p99", 0.99, resultsP99Limit}} {
			m := percentileMeasure(fmt.Sprintf(resultsRouteIDFormat, r.method, r.pattern, p.stat), h, p.quantile, p.limit)
			m.Gated = false
			out = append(out, m)
		}
	}
	return out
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
		return []measure{{ID: measureFakeUnhandled, Unit: unitCount, Limit: &unhandledLimit, Comparison: compareAtMost, State: measureUnmeasured, Reason: reason}}
	}
	processReason := githubFakeProcessReason(fake.From, fake.To)
	perHour := func(calls int) float64 { return float64(calls) * time.Hour.Seconds() / span.Seconds() }
	pricing, graphQLReason := graphQLPricingWindow(fake.From, fake.To)
	if graphQLReason == "" {
		graphQLReason = backwardsGraphQLPoints(fake.From, fake.To)
	}
	var out []measure
	installations := make(map[string]bool, len(fake.From.Installations)+len(fake.To.Installations))
	for label := range fake.From.Installations {
		installations[label] = true
	}
	for label := range fake.To.Installations {
		installations[label] = true
	}
	for _, label := range sortedKeys(installations) {
		to, from := fake.To.Installations[label], fake.From.Installations[label]
		for _, counter := range []struct {
			name     string
			from, to githubfake.Budget
		}{{"core", from.Core, to.Core}, {"graphql", from.GraphQL, to.GraphQL}} {
			value := perHour(counter.to.Charged - counter.from.Charged)
			limit := float64(counter.to.Limit)
			if _, held := fake.To.Installations[label]; !held {
				limit = float64(counter.from.Limit)
			}
			id := func(line string) string { return fmt.Sprintf(githubBudgetIDFormat, label, counter.name, line) }
			busiest := atMostMeasure(id("busiest_hour"), value, githubBusiestHourShare*limit, unitCallsPerHour)
			busiest.Gated = false
			if span != time.Hour {
				busiest.Reason = fmt.Sprintf("the window is %s, not one hour: its calls scaled to an hour estimate the busiest hour", span)
			}
			f349 := atMostMeasure(id("f349"), value, githubF349Share*limit, unitCallsPerHour)
			f349.Gated = false
			calls := atMostMeasure(id("calls_per_hour"), value, githubBudgetShare*limit, unitCallsPerHour)
			calls.Gated = false
			lines := []measure{calls, busiest, f349}
			if counter.name == "graphql" {
				lines[0].Reason = pricedByFormula(pricing)
			}
			lineReason := processReason
			if lineReason == "" && counter.to.Charged < counter.from.Charged {
				lineReason = fmt.Sprintf("the GitHub fake's %s points charged decreased in the window: %s went from %d to %d", counter.name, label, counter.from.Charged, counter.to.Charged)
			}
			if lineReason == "" && counter.name == "graphql" {
				lineReason = graphQLReason
			}
			if lineReason != "" {
				for i := range lines {
					lines[i].State, lines[i].Value, lines[i].Reason = measureUnmeasured, nil, lineReason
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
	app := diagnostic(measureGitHubApp, perHour(appCalls), unitCallsPerHour)
	unhandled := atMostMeasure(measureFakeUnhandled, float64(fake.To.Unhandled), unhandledLimit, unitCount)
	unhandled.Gated = false
	if processReason != "" {
		app.State, app.Value, app.Reason = measureUnmeasured, nil, processReason
		unhandled.State, unhandled.Value, unhandled.Reason = measureUnmeasured, nil, processReason
	} else if fake.To.Unhandled < fake.From.Unhandled {
		unhandled.State, unhandled.Value = measureUnmeasured, nil
		unhandled.Reason = "the GitHub fake's unhandled request count decreased in the window"
	}
	out = append(out, app, unhandled)
	return out
}
