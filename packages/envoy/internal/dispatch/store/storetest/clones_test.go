package storetest

import (
	"bytes"
	"testing"
	"time"
)

func TestCloneWall(t *testing.T) {
	t.Parallel()
	base := time.Unix(0, 0)
	interval := func(from, to time.Duration) cloneInterval {
		return cloneInterval{base.Add(from * time.Second), base.Add(to * time.Second)}
	}
	for _, row := range []struct {
		name      string
		intervals []cloneInterval
		want      time.Duration
	}{
		{"overlapping", []cloneInterval{interval(2, 5), interval(0, 3)}, 5 * time.Second},
		{"nested", []cloneInterval{interval(0, 5), interval(1, 2), interval(3, 6)}, 6 * time.Second},
		{"disjoint", []cloneInterval{interval(5, 9), interval(1, 3)}, 6 * time.Second},
		{"empty", nil, 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			if got := cloneWall(row.intervals); got != row.want {
				t.Errorf("cloneWall = %v; want %v", got, row.want)
			}
		})
	}
}

func TestCloneStatsPrint(t *testing.T) {
	t.Parallel()
	base := time.Unix(0, 0)
	for _, row := range []struct {
		name    string
		timings []cloneTiming
		want    string
	}{
		{
			name: "no completed clone",
			timings: []cloneTiming{
				{start: base, wait: time.Second},
			},
			want: "storetest clones: n=0 wait_s=0.000 wait_max_s=0.000 create_s=0.000 create_max_s=0.000 open_s=0.000 in_progress_s=0.000 tests_s=0.000\n",
		},
		{
			name: "overlapping clones",
			timings: []cloneTiming{
				{start: base.Add(500 * time.Millisecond), end: base.Add(2 * time.Second), wait: 250 * time.Millisecond, create: 1250 * time.Millisecond},
				{start: base, end: base.Add(time.Second), wait: 125 * time.Millisecond, create: 375 * time.Millisecond, open: 500 * time.Millisecond},
			},
			want: "storetest clones: n=2 wait_s=0.375 wait_max_s=0.250 create_s=1.625 create_max_s=1.250 open_s=0.500 in_progress_s=2.000 tests_s=3.000\n",
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			var stats cloneStats
			for i := range row.timings {
				stats.record(&row.timings[i])
			}
			var output bytes.Buffer
			stats.print(&output, 3*time.Second)
			if got := output.String(); got != row.want {
				t.Errorf("summary = %q; want %q", got, row.want)
			}
		})
	}
}
