package main

import (
	"fmt"
	"time"

	"github.com/sjawhar/envoy/loadtest/githubfake"
)

// The results family: the two routes that read an issue's checks with their results (both serve
// readIssueChecks), judged together, each route also reported alone.
var resultsRoutes = []struct{ method, pattern string }{
	{"GET", "/api/v1/issues/{key}/results"},
	{"GET", "/api/v2/issues/{key}/checks"},
}

// The results family's measure ids and limits: the read family's p95 and p99, and 1 request in
// 1,000 with a 5xx answer. The family is judged from resultsFamilyJudged requests in the window:
// under it one 5xx answer already passes 1 in 1,000.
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

// githubRequestsMetric is the server's count of its calls to GitHub, by installation, resource,
// caller kind and status class; githubResultsCaller is the caller kind of the results read. The
// load test does not import the server, so TestThePerReadCounterAndCallerAreTheServers holds
// these to the server's own names.
const (
	githubRequestsMetric = "envoy_dispatch_github_requests_total"
	githubResultsCaller  = "results"
)

// The GitHub measures' ids, and the shares of an installation's hourly limit each budget line
// holds its calls to: half the limit (gated), 80% in the busiest hour (gated for a window of one
// hour) and 40% (reported).
const (
	githubBudgetIDFormat   = "github.%s.%s.%s" // installation label, counter, line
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

// resultsMeasures are, for a run whose mix holds a results route, the results family's three
// gated measures and each route's p95 and p99 reported ungated; and, for a run that named the
// GitHub fake, the GitHub requests of each results read. A run whose mix holds neither route has no
// family line, as a family the mix does not hold has none, while one whose mix holds a route and
// that served under 1,000 of them is unmeasured, so it cannot pass.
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
	family := aggregateHistogram(in.Window.Delta, httpDurationMetric, keepResults)
	if in.ResultsMix {
		out = append(out, resultsFamilyMeasures(in.Window.Delta, family, unmeasured)...)
	}
	if in.GitHubFake != nil {
		out = append(out, githubRequestsPerRead(in.Window.Delta, family.Count))
	}
	return out
}

// resultsFamilyMeasures are the family's three gated measures over family, the two routes'
// histogram, unmeasured under resultsFamilyJudged requests, and each route's p95 and p99 ungated.
func resultsFamilyMeasures(delta map[string]float64, family seriesHist, unmeasured func(id, unit string, limit float64, reason string) measure) []measure {
	var out []measure
	if family.Count < resultsFamilyJudged {
		reason := fmt.Sprintf("the results family served %d requests in the window, under %d", int64(family.Count), resultsFamilyJudged)
		out = append(out,
			unmeasured(measureResultsP95, unitSeconds, resultsP95Limit, reason),
			unmeasured(measureResultsP99, unitSeconds, resultsP99Limit, reason),
			unmeasured(measureResults5xx, unitRatio, errorShareLimitFamily, reason))
	} else {
		out = append(out,
			percentileMeasure(measureResultsP95, family, 0.95, resultsP95Limit),
			percentileMeasure(measureResultsP99, family, 0.99, resultsP99Limit),
			errorShareMeasure(measureResults5xx, delta, keepResults, errorShareLimitFamily))
	}
	for _, r := range resultsRoutes {
		h := aggregateHistogram(delta, httpDurationMetric, keepRoute(r.method, r.pattern))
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

// githubRequestsPerRead is the GitHub requests the server counted under the caller kind results
// in the window over the results family's reads. The counter's family and the caller kind results
// came in one change, and the counter makes a series on its first call, so a window that holds the
// family and no results series counted no results request: 0. A window without the family is from
// a server with no call counter, which is unmeasured, never 0.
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

// githubBudgetMeasures are, for a run that named the GitHub fake, each installation's two
// budgets as calls an hour over the measured window, from the fake's counts at its start and its
// end; the App's own calls an hour, which GitHub names no limit for; and the requests the fake had
// no route for.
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
			out = append(out, atMostMeasure(id("calls_per_hour"), value, githubBudgetShare*limit, unitCallsPerHour), busiest, f349)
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
	// Every path the fake had no route for since it started, the server's start included, not
	// only those of the window: a path the routes miss is a defect of the fake whenever it comes.
	out = append(out, atMostMeasure(measureFakeUnhandled, float64(fake.To.Unhandled), unhandledLimit, unitCount))
	return out
}
