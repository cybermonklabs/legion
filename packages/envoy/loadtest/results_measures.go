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

	measureResultsGitHubCommit  = "results.github_requests.commit_without_pull_request"
	measureResultsGitHubDeploy  = "results.github_requests.after_deploy"
	measureResultsGitHubOther   = "results.github_requests.other"
	measureResultsGitHubRefused = "results.github_requests.4xx"
	measureResultsGitHubUnread  = "results.github_requests.cause_unread"

	resultsRouteIDFormat = "results.route.%s %s.%s"
	resultsP95Limit      = 0.3
	resultsP99Limit      = 1.0
	resultsFamilyJudged  = 1000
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
			out = append(out, unmeasuredDiagnostic(measureResultsPerRead, unitCount, in.Window.Reason))
		}
		return out
	}
	family := aggregateHistogram(in.Window.Delta, httpDurationMetric, keepResults)
	if in.ResultsMix {
		out = append(out, resultsFamilyMeasures(in.Window.Delta, family, unmeasured)...)
	}
	if in.GitHubFake != nil {
		out = append(out, resultsGitHubMeasures(in.Window.Delta, family.Count, in.ResultsGitHub)...)
	}
	return out
}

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

// resultsGitHubMeasures is the results reads' calls to GitHub. They have no limit: production's server asks
// GitHub on a results read too, so a count above 0 is no fault of the server that the run measures.
func resultsGitHubMeasures(delta map[string]float64, reads float64, split *resultsGitHubSplit) []measure {
	var requests, refused, refusedOfAll float64
	counted := false
	for key, v := range delta {
		name, labels := splitMetricKey(key)
		if name != githubRequestsMetric {
			continue
		}
		counted = true
		results, is4xx := labels["caller"] == githubResultsCaller, labels["status_class"] == "4xx"
		if results {
			requests += v
		}
		if is4xx {
			refusedOfAll += v
		}
		if results && is4xx {
			refused += v
		}
	}
	if !counted {
		return []measure{unmeasuredDiagnostic(measureResultsPerRead, unitCount, "the server serves no GitHub call counter")}
	}
	perRead := unmeasuredDiagnostic(measureResultsPerRead, unitCount, "no results read in the window")
	if reads > 0 {
		perRead = diagnostic(measureResultsPerRead, requests/reads, unitCount)
		perRead.Basis = &measureBasis{AtOrBelow: int64(requests), Total: int64(reads)}
	}
	refusals := diagnostic(measureResultsGitHubRefused, refused, unitCount)
	refusals.Reason = fmt.Sprintf("the server's counter: GitHub answered 4xx to %.0f calls of the results reads, and to %.0f of every caller", refused, refusedOfAll)
	out := []measure{perRead, refusals}
	unread := ""
	switch {
	case split == nil:
		unread = "the judge's input holds no split of the calls"
	case split.Unmeasured != "":
		unread = split.Unmeasured
	}
	if unread != "" {
		for _, id := range []string{measureResultsGitHubCommit, measureResultsGitHubDeploy, measureResultsGitHubOther, measureResultsGitHubUnread} {
			out = append(out, unmeasuredDiagnostic(id, unitCount, unread))
		}
		return out
	}
	found := split.CommitPulls + split.Compares + split.Rest
	for _, line := range []struct {
		id     string
		n      float64
		reason string
	}{
		{measureResultsGitHubCommit, float64(split.CommitPulls), "the read holds a result of a commit that heads no stored pull request, and asks for the commit's pull requests"},
		{measureResultsGitHubDeploy, float64(split.Compares), "the read compares two commits: the first read of an environment after a deploy, or a read of a superseded result"},
		{measureResultsGitHubOther, float64(split.Rest), "each other call that did not end in 4xx"},
		{measureResultsGitHubUnread, max(requests-refused-float64(found), 0), fmt.Sprintf("the server's counter holds %.0f calls that did not end in 4xx, and the pods' logs give the cause of %d", requests-refused, found)},
	} {
		m := diagnostic(line.id, line.n, unitCount)
		m.Reason = line.reason
		out = append(out, m)
	}
	return out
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
	pricing, graphQLReason := graphQLPricingWindow(fake.From, fake.To)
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
			if counter.name == "graphql" {
				lines[0].Reason = pricedByFormula(pricing)
			}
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
