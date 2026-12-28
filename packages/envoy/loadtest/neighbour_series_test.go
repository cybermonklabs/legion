package main

import (
	"testing"
	"time"
)

// TestStoredSeriesConsumersShareOutASampleByTime: every stored series, through each of its
// consumers, gives each clock minute the part of a sample's increment that the minute's part of the
// sample's time holds, at both edges of the hour, and holds a minute as read only where samples of at
// most 90 s cover it.
func TestStoredSeriesConsumersShareOutASampleByTime(t *testing.T) {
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
			name: "delta_on_the_minute_at_the_hours_edges",
			kind: "DELTA",
			points: []storedPoint{
				point(-time.Minute, 0, 11),
				point(0, time.Minute, 3),
				point(59*time.Minute, time.Hour, 7),
				point(time.Hour, 61*time.Minute, 13),
			},
			want: neighbourMinutes{0: 3, 59: 7},
			seen: []int{0, 59},
		},
		{
			name: "cumulative_32_seconds_past_the_minute",
			kind: "CUMULATIVE",
			points: []storedPoint{
				point(old, -28*time.Second, 100),
				point(old, 32*time.Second, 160),
				point(old, 92*time.Second, 280),
				point(old, 152*time.Second, 280),
			},
			want: neighbourMinutes{0: 32 + 56, 1: 64},
			seen: []int{0, 1},
		},
		{
			name: "cumulative_past_the_hours_end",
			kind: "CUMULATIVE",
			points: []storedPoint{
				point(old, 59*time.Minute-28*time.Second, 100),
				point(old, 59*time.Minute+32*time.Second, 160),
				point(old, time.Hour+32*time.Second, 220),
			},
			want: neighbourMinutes{58: 28, 59: 60},
			seen: []int{59},
		},
		{
			name: "a_sample_over_a_gap_fills_its_minutes_and_reads_none",
			kind: "CUMULATIVE",
			points: []storedPoint{
				point(old, 0, 100),
				point(old, time.Minute, 103),
				point(old, 4*time.Minute, 109),
				point(old, 5*time.Minute, 116),
			},
			want: neighbourMinutes{0: 3, 1: 2, 2: 2, 3: 2, 4: 7},
			seen: []int{0, 4},
		},
		{
			name: "cumulative_reset_counts_from_its_new_start",
			kind: "CUMULATIVE",
			points: []storedPoint{
				point(old, 40*time.Second, 100),
				point(50*time.Second, 70*time.Second, 200),
				point(50*time.Second, 130*time.Second, 206),
			},
			want: neighbourMinutes{0: 100, 1: 105, 2: 1},
			seen: []int{1},
		},
		{
			name: "cumulative_fall_without_new_start",
			kind: "CUMULATIVE",
			points: []storedPoint{
				point(old, time.Minute, 100),
				point(old, 2*time.Minute, 4),
				point(old, 3*time.Minute, 9),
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
				if !nearNeighbourMinutes(values, want) {
					t.Errorf("%s minutes = %v, want %v", name, values, want)
				}
			}
			if got.cpuSeen != wantSeen || got.execSeen != wantSeen {
				t.Errorf("observed minutes: CPU %v, insights %v; want %v", got.cpuSeen, got.execSeen, wantSeen)
			}
		})
	}
}
