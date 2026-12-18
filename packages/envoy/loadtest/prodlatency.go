package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"golang.org/x/oauth2"
)

// loadgen prod-latency reads production's own latency of one route family two ways and prints them
// side by side, for c-metrics: the p95 of the server's latency histogram
// (accesslog.RequestDurationMetric) summed over the family's routes and over pods, read from
// Managed Prometheus with a PromQL query (prodLatencyQuery), and the p95 of the same hour's
// request lines of that family from the request-log view. The two should agree within the 10%
// c-metrics asks, since the histogram's buckets (metrics.LimitBuckets) are close enough that a
// percentile interpolated inside one lands near the request lines' own.

// prodLatencyDefaultQuantile is the percentile prod-latency reports: the p95 the judge holds a
// read family to.
const prodLatencyDefaultQuantile = 0.95

// routesOfFamily are the family's routes as familyTable spells each, "<METHOD> <pattern>" or the
// path alone for a mount that takes every method, sorted so the query is the same from one run to
// the next. A route of the family is a (method, pattern) pair, because the same pattern can be of
// one family under GET (the issue read) and of another under PATCH (an issue write), so the query
// names the pair, not the pattern alone.
func routesOfFamily(family routeFamily) []string {
	var routes []string
	for _, group := range familyTable {
		if group.family != family {
			continue
		}
		routes = append(routes, group.routes...)
	}
	slices.Sort(routes)
	return routes
}

// prodLatencyRouteSelector is the bucket-rate selector of one route of the family: its method and
// route label named exactly, so the selector matches that route alone and no route of another
// family that shares its pattern. A path-only mount names its route label alone (every method).
func prodLatencyRouteSelector(route string, rateWindow time.Duration) string {
	method, pattern, hasMethod := strings.Cut(route, " ")
	labels := fmt.Sprintf(`route=%q`, route)
	if hasMethod {
		labels = fmt.Sprintf(`method=%q,route=%q`, method, pattern)
	}
	return fmt.Sprintf(`rate(%s_bucket{%s}[%s])`, httpDurationMetric, labels, promDuration(rateWindow))
}

// prodLatencyQuery is the PromQL that reads the family's p95 from the server's duration histogram:
// histogram_quantile over the per-le rate of each of the family's routes, the rates joined with
// `or` and summed by le (over every method and code of each route and every pod). It names each
// of K2's routes of the family, exactly those and no other; rateWindow is the range the rate is
// taken over, the read's whole window.
func prodLatencyQuery(family routeFamily, quantile float64, rateWindow time.Duration) string {
	routes := routesOfFamily(family)
	selectors := make([]string, len(routes))
	for i, route := range routes {
		selectors[i] = prodLatencyRouteSelector(route, rateWindow)
	}
	return fmt.Sprintf(`histogram_quantile(%g, sum by (le) (%s))`,
		quantile, strings.Join(selectors, " or "))
}

// promDuration is a PromQL range duration in whole seconds.
func promDuration(d time.Duration) string { return fmt.Sprintf("%ds", int(d.Seconds())) }

// prodLatencyRequestFilter restricts the request-line read to the family's routes: the request
// filter, the family's routes ORed as routeFilter clauses, and the time clause, so the view returns
// only the family's lines. classifyRoute still gates each line, since two families can share a
// pattern under different methods.
func prodLatencyRequestFilter(family routeFamily, from, to time.Time) string {
	routes := routesOfFamily(family)
	clauses := make([]string, len(routes))
	for i, route := range routes {
		method, pattern, hasMethod := strings.Cut(route, " ")
		if !hasMethod {
			method, pattern = "", method
		}
		clauses[i] = routeFilter(method, pattern)
	}
	return requestFilter + " (" + strings.Join(clauses, " OR ") + ") " + timeFilter(from, to)
}

// prodLatencyFamily parses the -family flag into one of the classifier's families, refusing a
// name that classifies no route of its own (none, and other, which is a catch-all with no fixed
// routes to read the histogram over).
func prodLatencyFamily(name string) (routeFamily, error) {
	var readable []string
	for _, group := range familyTable {
		if group.family == familyOther {
			continue
		}
		readable = append(readable, string(group.family))
		if string(group.family) == name {
			return group.family, nil
		}
	}
	return "", fmt.Errorf("-family %q is no readable route family; one of %s", name, strings.Join(readable, ", "))
}

// requestLineP95Seconds is the p95 of the request lines' elapsed times, in seconds, by the
// nearest-rank method, and false when no line was read.
func requestLineP95Seconds(elapsedMS []int64, quantile float64) (float64, bool) {
	if len(elapsedMS) == 0 {
		return 0, false
	}
	sorted := slices.Clone(elapsedMS)
	slices.Sort(sorted)
	return float64(nearestRank(sorted, quantile)) / 1000, true
}

func runProdLatency(args []string) error { return prodLatencyCommand(args, googleTokenSource) }

// prodLatencyCommand is loadgen prod-latency with where its Google access tokens come from.
func prodLatencyCommand(args []string, tokenSource func(context.Context) (oauth2.TokenSource, error)) error {
	fs := newCommandFlagSet("prod-latency", "", "")
	familyFlag := fs.String("family", "", "the route family to read, one of the baseline's families (required)")
	fromFlag := fs.String("from", "", "the window's start, RFC3339 (required)")
	toFlag := fs.String("to", "", "the window's end, RFC3339 (required)")
	view := fs.String("view", "", "the request-log view's resource name, projects/<p>/locations/<l>/buckets/<b>/views/<v> (required)")
	prometheusAPI := fs.String("prometheus-api", "", "the Managed Prometheus query base, down to .../location/global/prometheus of the project (required)")
	loggingAPI := fs.String("logging-api", loggingBase, "Cloud Logging's base URL, for a test server")
	fs.Usage = func() {
		_, _ = fmt.Fprintln(fs.Output(), "usage: loadgen prod-latency -family <f> -from <t> -to <t+1h> -view <view> -prometheus-api <url>")
		_, _ = fmt.Fprintln(fs.Output(), "Reads the family's p95 from the server's latency histogram (Managed Prometheus) and from the same")
		_, _ = fmt.Fprintln(fs.Output(), "window's request lines (the request-log view), as this process's Google identity, and prints both.")
		fs.PrintDefaults()
	}
	if err := parseCommandFlags(fs, args); err != nil {
		return err
	}
	switch {
	case fs.NArg() > 0:
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	case *familyFlag == "":
		return errors.New("-family is required: the route family to read")
	case *fromFlag == "" || *toFlag == "":
		return errors.New("-from and -to are required: the window to read")
	case *view == "":
		return errors.New("-view is required: the request-log view's resource name")
	case *prometheusAPI == "":
		return errors.New("-prometheus-api is required: the Managed Prometheus query base")
	}
	family, err := prodLatencyFamily(*familyFlag)
	if err != nil {
		return err
	}
	from, err := time.Parse(time.RFC3339, *fromFlag)
	if err != nil {
		return fmt.Errorf("-from %q is not RFC3339: %w", *fromFlag, err)
	}
	to, err := time.Parse(time.RFC3339, *toFlag)
	if err != nil {
		return fmt.Errorf("-to %q is not RFC3339: %w", *toFlag, err)
	}
	if !to.After(from) {
		return fmt.Errorf("-to %s is not after -from %s", to.Format(time.RFC3339), from.Format(time.RFC3339))
	}
	window := to.Sub(from)
	ctx := context.Background()
	tokens, err := tokenSource(ctx)
	if err != nil {
		return err
	}

	query := prodLatencyQuery(family, prodLatencyDefaultQuantile, window)
	points, err := readPromRange(ctx, shortClient, *prometheusAPI, tokens, query, to, to.Add(window), window)
	if err != nil {
		return fmt.Errorf("the server's latency histogram for %s: %w", family, err)
	}
	if len(points) == 0 {
		return fmt.Errorf("the server's latency histogram for %s held no point over %s to %s", family, from.Format(time.RFC3339), to.Format(time.RFC3339))
	}
	seriesP95 := points[len(points)-1].Value

	lr := &loggingReader{client: &http.Client{Timeout: 2 * time.Minute}, base: *loggingAPI, tokens: tokens, views: []string{*view}, pacing: loggingQuota}
	elapsed, readErr := prodLatencyLineElapsed(ctx, lr, family, from, to)
	if readErr != nil {
		return fmt.Errorf("the request lines of %s: %w", family, readErr)
	}
	lineP95, ok := requestLineP95Seconds(elapsed, prodLatencyDefaultQuantile)
	logger := newLogger("prod-latency")
	if !ok {
		logger.Printf("family %s over %s to %s: series p95 %.3f s from the histogram; the request-log view held no line of the family in the window",
			family, from.Format(time.RFC3339), to.Format(time.RFC3339), seriesP95)
		return nil
	}
	logger.Printf("family %s over %s to %s: series p95 %.3f s (histogram), request-line p95 %.3f s over %d lines; agreement %.1f%%",
		family, from.Format(time.RFC3339), to.Format(time.RFC3339), seriesP95, lineP95, len(elapsed), 100*agreement(seriesP95, lineP95))
	return nil
}

// agreement is how close two readings are, 1 for equal and 0 for one of them zero against a
// positive other, so a report says how far the series' p95 is from the request lines'.
func agreement(a, b float64) float64 {
	if a == 0 && b == 0 {
		return 1
	}
	hi := max(a, b)
	if hi == 0 {
		return 0
	}
	return 1 - (hi-min(a, b))/hi
}

// prodLatencyLineElapsed is the elapsed time, in ms, of each of the family's request lines from
// from to to, in either form, read by lr. classifyRoute gates each line, since two families can
// share a pattern under different methods.
func prodLatencyLineElapsed(ctx context.Context, lr *loggingReader, family routeFamily, from, to time.Time) ([]int64, error) {
	var elapsed []int64
	err := lr.read(ctx, prodLatencyRequestFilter(family, from, to), loggingPageSize, func(entries []loggingEntry) bool {
		for _, e := range entries {
			line, ok := parseRequestLine(e.Timestamp, e.line())
			if ok && classifyRoute(line.Method, line.Route).Family == family {
				elapsed = append(elapsed, line.ElapsedMS)
			}
		}
		return true
	})
	return elapsed, err
}
