package main

import (
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
)

// prodLatencySelectorRoute reads the "<METHOD> <pattern>" a bucket-rate selector names from its
// method and route labels, or the pattern alone when it names no method (a path-only mount).
var prodLatencySelectorRe = regexp.MustCompile(`rate\(` + regexp.QuoteMeta(prodLatencyMetric) + `_bucket\{(.*?)\}\[`)

// TestProdLatencyQueryCoversTheFamilysRoutes: for every readable family the PromQL the prod-latency
// read sends names exactly that family's routes (K2's (method, pattern) pairs), and no route of
// another family. The expected routes are read from familyTable here by hand, never from the query
// builder under test.
func TestProdLatencyQueryCoversTheFamilysRoutes(t *testing.T) {
	// everyRoute maps each "<METHOD> <pattern>" (or path-only pattern) to its one family, so a
	// family's query is checked to name none of another family's.
	everyRoute := map[string]routeFamily{}
	for _, group := range familyTable {
		for _, route := range group.routes {
			everyRoute[route] = group.family
		}
	}

	read := 0
	for _, group := range familyTable {
		if group.family == familyOther {
			continue
		}
		read++
		want := slices.Clone(group.routes)
		slices.Sort(want)

		query := prodLatencyQuery(group.family, 0.95, time.Hour)
		if !strings.HasPrefix(query, "histogram_quantile(0.95, sum by (le) (") {
			t.Errorf("family %s: query is not a histogram_quantile sum by (le): %s", group.family, query)
			continue
		}
		var got []string
		for _, m := range prodLatencySelectorRe.FindAllStringSubmatch(query, -1) {
			got = append(got, routeOfLabels(t, m[1]))
		}
		slices.Sort(got)
		for _, route := range got {
			if everyRoute[route] != group.family {
				t.Errorf("family %s: query names %q, a route of family %q", group.family, route, everyRoute[route])
			}
		}
		if !slices.Equal(got, want) {
			t.Errorf("family %s: query names\n %v\nwant exactly\n %v", group.family, got, want)
		}
	}
	if read == 0 {
		t.Fatal("no readable family was checked")
	}
}

// routeOfLabels reconstructs "<METHOD> <pattern>" (or the pattern alone) from a selector's label
// text, method="GET",route="/a" or route="/a".
func routeOfLabels(t *testing.T, labels string) string {
	t.Helper()
	method := labelValue(labels, "method")
	route := labelValue(labels, "route")
	if route == "" {
		t.Fatalf("a selector names no route: %q", labels)
	}
	if method == "" {
		return route
	}
	return method + " " + route
}

// labelValue reads the value of label name from a selector's label text, "" when absent.
func labelValue(labels, name string) string {
	re := regexp.MustCompile(name + `="((?:[^"\\]|\\.)*)"`)
	m := re.FindStringSubmatch(labels)
	if m == nil {
		return ""
	}
	return m[1]
}
