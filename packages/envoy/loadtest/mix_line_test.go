package main

import (
	"testing"
	"time"
)

// A search's request line names why its answer was marked degraded in search_degraded and, for
// meaning_partial, the cause in search_meaning_partial; a line with neither names no mark. Only
// meaning_partial for a missing or cold meaning graph is an answer without a warm meaning graph.
func TestParseRequestLineReadsTheSearchDegradedMarks(t *testing.T) {
	const line = `time=2026-12-22T10:00:00Z level=INFO msg="dispatch: request" method=GET route=/api/v1/search path=/api/v1/search status=200 elapsed_ms=40 search_shape=keyword`
	for _, c := range []struct {
		what, marks, reason, cause string
		coldGraph                  bool
	}{
		{"no mark", "", "", "", false},
		{"a reason alone", " search_degraded=meaning_timeout", "meaning_timeout", "", false},
		{"a cold meaning graph", " search_degraded=meaning_partial search_meaning_partial=graph_cold", "meaning_partial", "graph_cold", true},
		{"a missing meaning graph", " search_degraded=meaning_partial search_meaning_partial=graph_missing", "meaning_partial", "graph_missing", true},
		{"a partial meaning answer of another cause", " search_degraded=meaning_partial search_meaning_partial=reach_failed", "meaning_partial", "reach_failed", false},
		{"a cold graph's cause under another reason", " search_degraded=indexes_building search_meaning_partial=graph_cold", "indexes_building", "graph_cold", false},
	} {
		got, ok := parseRequestLine(time.Time{}, line+c.marks)
		if !ok {
			t.Fatalf("%s: %q is no request line", c.what, line+c.marks)
		}
		if got.SearchDegraded != c.reason || got.SearchMeaningPartial != c.cause || got.coldGraph() != c.coldGraph {
			t.Errorf("%s: reason %q, cause %q, cold graph %t; want %q, %q, %t",
				c.what, got.SearchDegraded, got.SearchMeaningPartial, got.coldGraph(), c.reason, c.cause, c.coldGraph)
		}
	}
}

// A line that carries search_degraded empty carries the mark of an answer not degraded, which a
// line with no such field does not: only the first shows that its build writes the mark at all.
func TestParseRequestLineTellsAnEmptyMarkFromNone(t *testing.T) {
	const line = `time=2026-12-22T10:00:00Z level=INFO msg="dispatch: request" method=GET route=/api/v1/search path=/api/v1/search status=200 elapsed_ms=40`
	for _, c := range []struct {
		what, marks, reason string
		marked              bool
	}{
		{"no field", "", "", false},
		{"an empty field", ` search_degraded=""`, "", true},
		{"a reason", " search_degraded=meaning_timeout", "meaning_timeout", true},
	} {
		got, ok := parseRequestLine(time.Time{}, line+c.marks)
		if !ok {
			t.Fatalf("%s: %q is no request line", c.what, line+c.marks)
		}
		if got.SearchDegradedMarked != c.marked || got.SearchDegraded != c.reason {
			t.Errorf("%s: marked %t, reason %q; want %t, %q", c.what, got.SearchDegradedMarked, got.SearchDegraded, c.marked, c.reason)
		}
	}
}
