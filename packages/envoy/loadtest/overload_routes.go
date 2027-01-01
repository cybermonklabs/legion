package main

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
)

const overloadListedRoutes = 40

type overloadRouteTimes struct {
	Route     string  `json:"route"`
	Requests  int     `json:"requests"`
	Database  float64 `json:"share_of_database_time"`
	EachMs    float64 `json:"database_ms_each"`
	MedianMs  int64   `json:"median_ms"`
	P95Ms     int64   `json:"p95_ms"`
	P99Ms     int64   `json:"p99_ms"`
	LongestMs int64   `json:"longest_ms"`
}

func (d *overloadData) routeTimes() []overloadRouteTimes {
	from, to := d.steps[0].From.UnixNano(), d.steps[len(d.steps)-1].To.UnixNano()
	took, database, total := map[string][]int64{}, map[string]float64{}, 0.0
	for _, t := range d.tries {
		if t.serverMs < 0 || t.sent < from || t.sent >= to {
			continue
		}
		name := d.entries[t.entry].name()
		took[name] = append(took[name], int64(t.serverMs))
		database[name] += float64(t.dbMs)
		total += float64(t.dbMs)
	}
	out := make([]overloadRouteTimes, 0, len(took))
	for _, name := range sortedKeys(took) {
		ms := took[name]
		out = append(out, overloadRouteTimes{Route: name, Requests: len(ms), Database: database[name] / max(total, 1), EachMs: database[name] / float64(len(ms)),
			MedianMs: quantileInt(ms, 0.5), P95Ms: quantileInt(ms, 0.95), P99Ms: quantileInt(ms, 0.99), LongestMs: slices.Max(ms)})
	}
	slices.SortStableFunc(out, func(a, b overloadRouteTimes) int { return cmp.Compare(b.Database, a.Database) })
	return out[:min(len(out), overloadListedRoutes)]
}

func routeTimesMarkdown(routes []overloadRouteTimes) string {
	var b strings.Builder
	requests, database := 0, 0.0
	for _, r := range routes {
		requests, database = requests+r.Requests, database+r.EachMs*float64(r.Requests)
	}
	fmt.Fprintf(&b, "\n## Response times by route\n\nThe server's own times, for the %d routes with the most database time. One request of these routes has %.1f ms of database time on average.\n\n| Route | Requests | Database time | For each request | Median | p95 | p99 | Longest |\n| --- | --- | --- | --- | --- | --- | --- | --- |\n", overloadListedRoutes, database/max(float64(requests), 1))
	for _, r := range routes {
		fmt.Fprintf(&b, "| %s | %d | %.1f %% | %.1f ms | %d ms | %d ms | %d ms | %d ms |\n", mdCell(r.Route), r.Requests, 100*r.Database, r.EachMs, r.MedianMs, r.P95Ms, r.P99Ms, r.LongestMs)
	}
	return b.String()
}
