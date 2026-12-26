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

const prodLatencyDefaultQuantile = 0.95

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

func prodLatencyRouteSelector(route string, rateWindow time.Duration) string {
	method, pattern, hasMethod := strings.Cut(route, " ")
	labels := fmt.Sprintf(`route=%q`, route)
	if hasMethod {
		labels = fmt.Sprintf(`method=%q,route=%q`, method, pattern)
	}
	return fmt.Sprintf(`rate(%s_bucket{%s}[%s])`, httpDurationMetric, labels, promDuration(rateWindow))
}

func prodLatencyQuery(family routeFamily, quantile float64, rateWindow time.Duration) string {
	routes := routesOfFamily(family)
	selectors := make([]string, len(routes))
	for i, route := range routes {
		selectors[i] = prodLatencyRouteSelector(route, rateWindow)
	}
	return fmt.Sprintf(`histogram_quantile(%g, sum by (le) (%s))`,
		quantile, strings.Join(selectors, " or "))
}

func promDuration(d time.Duration) string { return fmt.Sprintf("%ds", int(d.Seconds())) }

func prodLatencyRequestFilter(family routeFamily, from, to time.Time) string {
	var methods []string
	routesByMethod := map[string][]string{}
	for _, route := range routesOfFamily(family) {
		method, pattern, hasMethod := strings.Cut(route, " ")
		if !hasMethod {
			method, pattern = "", method
		}
		if _, seen := routesByMethod[method]; !seen {
			methods = append(methods, method)
		}
		routesByMethod[method] = append(routesByMethod[method], pattern)
	}
	clauses := make([]string, len(methods))
	for i, method := range methods {
		clauses[i] = routeFilter(method, routesByMethod[method]...)
	}
	return requestFilter + " (" + strings.Join(clauses, " OR ") + ") " + timeFilter(from, to)
}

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

func requestLineP95Seconds(elapsedMS []int64, quantile float64) (float64, bool) {
	if len(elapsedMS) == 0 {
		return 0, false
	}
	sorted := slices.Clone(elapsedMS)
	slices.Sort(sorted)
	return float64(nearestRank(sorted, quantile)) / 1000, true
}

func runProdLatency(args []string) error { return prodLatencyCommand(args, googleTokenSource) }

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
