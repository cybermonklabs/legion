package main

import (
	"testing"
	"time"
)

// TestStoredSeriesConsumersUseIntervalMidpoints: every stored series, through each of its
// consumers, goes to the minute that holds its interval's midpoint, at both edges of the hour.
func TestStoredSeriesConsumersUseIntervalMidpoints(t *testing.T) {
	hour := time.Date(2026, 11, 30, 22, 0, 0, 0, time.UTC)
	point := func(start, end time.Duration, value float64) storedPoint {
		return storedPoint{start: hour.Add(start), end: hour.Add(end), value: value}
	}
	const old = -96 * time.Hour
	for _, tt := range []struct {
		name   string
		kind   string
		points []storedPoint
		want   neighbourMinutes
		seen   []int
	}{
		{
			name: "delta_hour_edges",
			kind: "DELTA",
			points: []storedPoint{
				point(-time.Minute+time.Millisecond, 0, 11),
				point(time.Millisecond, time.Minute, 3),
				point(59*time.Minute+time.Millisecond, time.Hour, 7),
				point(time.Hour+time.Millisecond, 61*time.Minute, 13),
			},
			want: neighbourMinutes{0: 3, 59: 7},
			seen: []int{0, 59},
		},
		{
			name: "delta_midpoint_at_minute_start",
			kind: "DELTA",
			points: []storedPoint{
				point(30*time.Second, 90*time.Second, 3),
				point(40*time.Second, 80*time.Second, 7),
			},
			want: neighbourMinutes{1: 10},
			seen: []int{1},
		},
		{
			name: "cumulative_38_second_offset_and_zero_increment",
			kind: "CUMULATIVE",
			points: []storedPoint{
				point(old, -22*time.Second, 100),
				point(old, 38*time.Second, 106),
				point(old, 98*time.Second, 116),
				point(old, 158*time.Second, 116),
			},
			want: neighbourMinutes{0: 6, 1: 10},
			seen: []int{0, 1, 2},
		},
		{
			name: "cumulative_sample_endpoints_and_hour_edges",
			kind: "CUMULATIVE",
			points: []storedPoint{
				point(old, -time.Minute, 100),
				point(old, 0, 102),
				point(old, time.Minute, 105),
				point(old, 59*time.Minute, 109),
				point(old, time.Hour, 116),
				point(old, 61*time.Minute, 129),
			},
			want: neighbourMinutes{0: 3, 30: 4, 59: 7},
			seen: []int{0, 30, 59},
		},
		{
			name: "cumulative_reset_after_previous_sample",
			kind: "CUMULATIVE",
			points: []storedPoint{
				point(old, 40*time.Second, 100),
				point(50*time.Second, 70*time.Second, 3),
				point(50*time.Second, 130*time.Second, 8),
			},
			want: neighbourMinutes{1: 8},
			seen: []int{1},
		},
		{
			name: "cumulative_changed_start_uses_new_count",
			kind: "CUMULATIVE",
			points: []storedPoint{
				point(old, 40*time.Second, 100),
				point(50*time.Second, 70*time.Second, 200),
			},
			want: neighbourMinutes{1: 200},
			seen: []int{1},
		},
		{
			name: "cumulative_reset_start_before_previous_sample",
			kind: "CUMULATIVE",
			points: []storedPoint{
				point(old, 50*time.Second, 100),
				point(10*time.Second, 90*time.Second, 4),
			},
			want: neighbourMinutes{0: 4},
			seen: []int{0},
		},
		{
			name: "cumulative_fall_without_new_start",
			kind: "CUMULATIVE",
			points: []storedPoint{
				point(old, 50*time.Second, 100),
				point(old, 90*time.Second, 4),
				point(old, 150*time.Second, 9),
			},
			want: neighbourMinutes{1: 4, 2: 5},
			seen: []int{1, 2},
		},
		{
			name: "cumulative_first_sample_is_only_a_baseline",
			kind: "CUMULATIVE",
			points: []storedPoint{
				point(10*time.Second, 30*time.Second, 7),
			},
		},
		{
			name: "gauge_without_start_is_instant_at_end",
			kind: "GAUGE",
			points: []storedPoint{
				{end: hour.Add(-time.Nanosecond), value: 11},
				{end: hour, value: 3},
				{end: hour.Add(time.Hour - time.Nanosecond), value: 7},
				{end: hour.Add(time.Hour), value: 13},
			},
			want: neighbourMinutes{0: 3, 59: 7},
			seen: []int{0, 59},
		},
		{
			name: "gauge_point_with_explicit_start",
			kind: "GAUGE",
			points: []storedPoint{
				point(0, 0, 3),
				point(time.Hour, time.Hour, 13),
			},
			want: neighbourMinutes{0: 3},
			seen: []int{0},
		},
		{
			name: "gauge_interval_uses_midpoint",
			kind: "GAUGE",
			points: []storedPoint{
				point(-time.Minute, 0, 11),
				point(0, time.Minute, 3),
				point(59*time.Minute, time.Hour, 7),
			},
			want: neighbourMinutes{0: 3, 59: 7},
			seen: []int{0, 59},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			series := []storedSeries{{
				kind: tt.kind,
				labels: map[string]string{
					"database": "neighbour", "query_hash": "query", "operation_type": "insert",
				},
				points: tt.points,
			}}
			stored := neighbourStored{
				cpu: series, aggExec: series, qExec: series,
				statements: series, tuplesProcessed: series,
			}
			got := stored.figuresAt(hour)
			var wantCPU neighbourMinutes
			var wantSeen [60]bool
			for m, value := range tt.want {
				wantCPU[m] = value / 60
			}
			for _, m := range tt.seen {
				wantSeen[m] = true
			}
			for name, values := range map[string]neighbourMinutes{
				"instance CPU":       got.cpu,
				"aggregate insights": got.exec["neighbour"],
				"per-query insights": got.qExec["neighbour"]["query"],
				"write statements":   got.byOperation["neighbour"]["INSERT"],
				"write tuples":       got.tuplesByOperation["neighbour"]["INSERT"],
			} {
				want := tt.want
				if name == "instance CPU" {
					want = wantCPU
				}
				if values != want {
					t.Errorf("%s minutes = %v, want %v", name, values, want)
				}
			}
			if got.cpuSeen != wantSeen || got.execSeen != wantSeen {
				t.Errorf("observed minutes: CPU %v, insights %v; want %v", got.cpuSeen, got.execSeen, wantSeen)
			}
		})
	}
}
