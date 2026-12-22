package main

import (
	"strings"
	"testing"
)

// A store wait part's cell is p50 / p95 / p99 as the upper bound of the bucket each falls in, with
// the count; a part past the last bound reads "> 10,000", and a part with nothing reads "-".
func TestHoldPartTextReadsQuantilesOffTheBuckets(t *testing.T) {
	t.Parallel()
	got := holdPartText(map[string]uint64{"1": 0, "50": 50, "200": 45, "1000": 4, "inf": 1})
	if want := "50 / 200 / 1,000 (100)"; got != want {
		t.Errorf("holdPartText = %q, want %q", got, want)
	}
	if got := holdPartText(map[string]uint64{"10": 0, "inf": 2}); got != "> 10,000 / > 10,000 / > 10,000 (2)" {
		t.Errorf("holdPartText past the last bound = %q", got)
	}
	if got := holdPartText(map[string]uint64{"10": 0}); got != "-" {
		t.Errorf("holdPartText of nothing = %q, want -", got)
	}
}

// The hold check judges each step with editors on its three judgments: 1, the hold's
// own part (commit to release) p95 at most 50 ms and p99 at most 200 ms; 2, for each marker edit,
// its delivery delay minus its own store wait, p95 at most 50 ms and p99 at most 200 ms over at
// least 1,000 paired markers; 3, delivery p95 at most 500 ms and p99 at most 2 s, with the longest
// store wait under 10 s. A step whose editors sent under 90% of their target rate, judgment 2
// on a step with under 1,000 paired markers, and judgments 2 and 3 on a step with a marker the
// probe never found, cannot pass: a judgment it passes is UNKNOWN, one it fails on what was
// measured is FAIL. A judgment with nothing measured is UNKNOWN: no parts served for the first, no
// paired marker for the second, no delivery for the third; and the third with no store wait
// measured reads FAIL on failing delivery limits and UNKNOWN otherwise.
func TestTheHoldCheckJudgesEachLimitAndCallsAStarvedStepUnknown(t *testing.T) {
	t.Parallel()
	parts := func(released map[string]uint64) *roomsSummary {
		return &roomsSummary{Batches: &dispatchRooms{HoldMs: map[string]map[string]uint64{"released": released}}}
	}
	editors := func(target, sent, p95, p99, storeMax float64, paired int, over stat) *editorsSummary {
		return &editorsSummary{TargetPerS: target, SentPerS: sent, RelayMs: stat{N: 1000, P95: p95, P99: p99},
			Markers: 1000, MarkersFound: 1000, DurableMs: stat{Max: storeMax}, PairedMarkers: paired, DeliveryOverStoreMs: over}
	}
	unmeasured := func(e *editorsSummary, change func(*editorsSummary)) *editorsSummary {
		change(e)
		return e
	}
	const one, two, three = "1: hold's own part p95 ≤ 50, p99 ≤ 200 ms", "2: delivery − own store wait p95 ≤ 50, p99 ≤ 200 ms", "3: delivery p95 ≤ 500 ms, p99 ≤ 2 s, longest store wait < 10 s"
	steps := []stepData{
		{name: "10x-s1", sum: summary{
			Editors: editors(400, 398.5, 790, 1241, 1430, 1403, stat{P95: 32, P99: 61}),
			Rooms:   parts(map[string]uint64{"5": 900, "20": 40, "50": 45, "200": 15}),
		}},
		{name: "10x-s1-late", sum: summary{
			Editors: editors(400, 398.5, 830, 1241, 1430, 1403, stat{P95: 45, P99: 240}),
			Rooms:   parts(map[string]uint64{"5": 980, "500": 20}),
		}},
		{name: "10x-s1-few", sum: summary{
			Editors: editors(400, 398.5, 830, 1241, 1430, 999, stat{P95: 10, P99: 20}),
			Rooms:   parts(map[string]uint64{"5": 100}),
		}},
		{name: "5x-s1", sum: summary{
			Editors: editors(200, 199.6, 90, 332, 496, 703, stat{P95: 12, P99: 30}),
			Rooms:   parts(map[string]uint64{"5": 100}),
		}},
		{name: "5x-s1-stuck", sum: summary{
			Editors: editors(200, 199.6, 90, 332, 12048, 703, stat{P95: 12, P99: 30}),
			Rooms:   parts(map[string]uint64{"5": 100}),
		}},
		{name: "5x-s1-control", sum: summary{
			Editors: editors(200, 190, 6000, 7122, 9600, 1200, stat{P95: 100, P99: 900}),
			Rooms:   parts(map[string]uint64{"5": 10, "100": 90}),
		}},
		{name: "10x-starved", sum: summary{
			Editors: editors(400, 44.9, 162, 324, 534, 165, stat{P95: 8, P99: 12}),
			Rooms:   parts(map[string]uint64{"5": 100}),
		}},
		{name: "5x-short-control", sum: summary{
			Editors: editors(200, 168.5, 6007, 6521, 9897, 567, stat{P95: 31, P99: 112}),
			Rooms:   parts(map[string]uint64{"5": 10, "100": 90}),
		}},
		{name: "10x-few-fail", sum: summary{
			Editors: editors(400, 398.5, 830, 1241, 1430, 567, stat{P95: 100, P99: 150}),
			Rooms:   parts(map[string]uint64{"5": 100}),
		}},
		{name: "10x-no-pairs", sum: summary{
			Editors: editors(400, 398.5, 830, 1241, 1430, 0, stat{}),
			Rooms:   parts(map[string]uint64{"5": 100}),
		}},
		{name: "5x-no-relay", sum: summary{
			Editors: unmeasured(editors(200, 199.6, 0, 0, 496, 703, stat{}), func(e *editorsSummary) { e.RelayMs = stat{} }),
		}},
		{name: "5x-no-relay-stuck", sum: summary{
			Editors: unmeasured(editors(200, 199.6, 0, 0, 12048, 703, stat{}), func(e *editorsSummary) { e.RelayMs = stat{} }),
		}},
		{name: "5x-no-store-fail", sum: summary{
			Editors: unmeasured(editors(200, 199.6, 6000, 7000, 0, 0, stat{}), func(e *editorsSummary) { e.MarkersFound = 0 }),
		}},
		{name: "5x-no-store-pass", sum: summary{
			Editors: unmeasured(editors(200, 199.6, 100, 200, 0, 0, stat{}), func(e *editorsSummary) { e.MarkersFound = 0 }),
		}},
		// Two markers the probe never found: their store waits are unknown, and may be the longest.
		{name: "5x-s1-unfound", sum: summary{
			Editors: unmeasured(editors(200, 199.6, 90, 332, 496, 703, stat{P95: 12, P99: 30}), func(e *editorsSummary) { e.Markers, e.MarkersFound = 705, 703 }),
		}},
		{name: "5x-s1-unfound-fail", sum: summary{
			Editors: unmeasured(editors(200, 199.6, 600, 2500, 496, 703, stat{P95: 12, P99: 30}), func(e *editorsSummary) { e.Markers, e.MarkersFound = 705, 703 }),
		}},
		// Two 10x markers the probe never found: their deliveries beyond their stores are unknown,
		// and may be the largest.
		{name: "10x-s1-unfound", sum: summary{
			Editors: unmeasured(editors(400, 398.5, 790, 1241, 1430, 1403, stat{P95: 32, P99: 61}), func(e *editorsSummary) { e.Markers, e.MarkersFound = 1405, 1403 }),
		}},
		{name: "10x-s1-unfound-fail", sum: summary{
			Editors: unmeasured(editors(400, 398.5, 790, 1241, 1430, 1403, stat{P95: 120, P99: 160}), func(e *editorsSummary) { e.Markers, e.MarkersFound = 1405, 1403 }),
		}},
		// Markers the probe never found, by their delivery: delivered (read but never stored),
		// delivery that cannot be told, and neither stored nor delivered (no measurement, no floor).
		{name: "10x-delivered-unfound", sum: summary{
			Editors: unmeasured(editors(400, 398.5, 790, 1241, 1430, 1403, stat{P95: 32, P99: 61}), func(e *editorsSummary) {
				e.Markers, e.MarkersFound, e.MarkersDeliveredNotFound = 1405, 1403, 2
			}),
		}},
		{name: "10x-unknown-unfound", sum: summary{
			Editors: unmeasured(editors(400, 398.5, 790, 1241, 1430, 1403, stat{P95: 32, P99: 61}), func(e *editorsSummary) {
				e.Markers, e.MarkersFound, e.MarkersDeliveryUnknownNotFound = 1405, 1403, 2
			}),
		}},
		{name: "10x-neither", sum: summary{
			Editors: unmeasured(editors(400, 398.5, 790, 1241, 1430, 1403, stat{P95: 32, P99: 61}), func(e *editorsSummary) {
				e.Markers, e.MarkersFound, e.MarkersNeitherStoredNorDelivered = 1404, 1403, 1
			}),
		}},
		{name: "5x-neither", sum: summary{
			Editors: unmeasured(editors(200, 199.6, 90, 332, 496, 703, stat{P95: 12, P99: 30}), func(e *editorsSummary) {
				e.Markers, e.MarkersFound, e.MarkersNeitherStoredNorDelivered = 705, 703, 2
			}),
		}},
		{name: "10x-f0", sum: summary{
			Editors: editors(400, 398.5, 25, 100, 1845, 1403, stat{P95: -700, P99: -400}),
		}},
	}
	var md markdown
	holdCheckTable(&md, steps)
	text := md.String()
	for _, c := range []struct{ row, column, want string }{
		{"10x-s1", one, "PASS (≤ 50 / ≤ 200)"},
		{"10x-s1", two, "PASS (32 / 61 (1,403))"},
		{"10x-s1", three, "FAIL (790 / 1,241, store max 1,430)"},
		{"10x-s1-late", one, "FAIL (≤ 5 / ≤ 500)"},
		{"10x-s1-late", two, "FAIL (45 / 240 (1,403))"},
		{"10x-s1-few", two, "UNKNOWN (999 paired markers)"},
		{"5x-s1", three, "PASS (90 / 332, store max 496)"},
		{"5x-s1-stuck", three, "FAIL (90 / 332, store max 12,048)"},
		{"5x-s1-control", one, "FAIL (≤ 100 / ≤ 100)"},
		{"5x-s1-control", three, "FAIL (6,000 / 7,122, store max 9,600)"},
		{"10x-starved", "editors sent of target", "11%"},
		{"10x-starved", one, "UNKNOWN (editors sent 11% of target)"},
		{"10x-starved", three, "UNKNOWN (editors sent 11% of target)"},
		{"5x-short-control", one, "FAIL (≤ 100 / ≤ 100; editors sent 84%)"},
		{"5x-short-control", two, "UNKNOWN (editors sent 84% of target; 567 paired markers)"},
		{"5x-short-control", three, "FAIL (6,007 / 6,521, store max 9,897; editors sent 84%)"},
		{"10x-few-fail", two, "FAIL (100 / 150 (567))"},
		{"10x-no-pairs", two, "UNKNOWN (no paired markers)"},
		{"5x-no-relay", three, "UNKNOWN (no delivery measured)"},
		{"5x-no-relay-stuck", three, "FAIL (no delivery measured, store max 12,048)"},
		{"5x-no-store-fail", three, "FAIL (6,000 / 7,000, store not measured)"},
		{"5x-no-store-pass", three, "UNKNOWN (no store wait measured)"},
		{"5x-s1-unfound", three, "UNKNOWN (2 of 705 markers not found, delivery not recorded)"},
		{"5x-s1-unfound-fail", three, "FAIL (600 / 2,500, store max 496)"},
		{"10x-s1-unfound", two, "UNKNOWN (2 of 1,405 markers not found, delivery not recorded)"},
		{"10x-s1-unfound-fail", two, "FAIL (120 / 160 (1,403))"},
		{"10x-delivered-unfound", two, "FAIL (32 / 61 (1,403); 2 markers delivered, never stored)"},
		{"10x-delivered-unfound", three, "FAIL (790 / 1,241, store max 1,430; 2 markers delivered, never stored)"},
		{"10x-unknown-unfound", two, "UNKNOWN (2 markers not found, delivery not told)"},
		{"10x-neither", two, "PASS (32 / 61 (1,403)), 1 marker neither stored nor delivered"},
		{"5x-neither", three, "PASS (90 / 332, store max 496), 2 markers neither stored nor delivered"},
		{"10x-f0", one, "UNKNOWN (no parts served)"},
	} {
		if got := cellOf(t, text, c.row+" |", c.column); got != c.want {
			t.Errorf("%s %q = %q, want %q", c.row, c.column, got, c.want)
		}
	}
}

func cellOf(t *testing.T, text, step, column string) string {
	t.Helper()
	cells := func(first string) []string {
		for line := range strings.SplitSeq(text, "\n") {
			if strings.HasPrefix(line, "| "+first) {
				return strings.Split(strings.TrimSuffix(strings.TrimPrefix(line, "| "), " |"), " | ")
			}
		}
		return nil
	}
	row := cells(step)
	for index, heading := range cells("") {
		if heading == column && index < len(row) {
			return row[index]
		}
	}
	t.Fatalf("no %q cell in the row of %s:\n%s", column, step, text)
	return ""
}
