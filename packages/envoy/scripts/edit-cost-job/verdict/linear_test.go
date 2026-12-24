package main

import (
	"fmt"
	"io"
	"strings"
	"testing"
)

// spread is n samples from first, one apart.
func spread(first float64, n int) []float64 {
	values := make([]float64, n)
	for i := range values {
		values[i] = first + float64(i)
	}
	return values
}

// bytesPerRun is the allocation per replaced run seriesRows gives every point.
const bytesPerRun = 3500

// seriesRows is one benchmark's rows on one workload: the samples at 64 runs, the samples at 512,
// and those at 128 and 256 copied from 64. Each sample ran 50 iterations and allocated bytesPerRun
// bytes for each replaced run.
func seriesRows(rows map[string][]benchSample, bench, workload string, at64, at512 []float64) {
	for _, runs := range linearRuns {
		values := at64
		if runs == 512 {
			values = at512
		}
		row := fmt.Sprintf("%s/%s/runs=%d", bench, workload, runs)
		for _, value := range values {
			rows[row] = append(rows[row], benchSample{Name: row, Iters: 50, Metrics: map[string]float64{linearMetric: value, linearBytes: float64(bytesPerRun * runs)}})
		}
	}
}

// allocateAt512 sets every 512-run sample of bench on workload to allocate perRun bytes a run.
func allocateAt512(rows map[string][]benchSample, bench, workload string, perRun float64) {
	for _, sample := range rows[fmt.Sprintf("%s/%s/runs=512", bench, workload)] {
		sample.Metrics[linearBytes] = perRun * 512
	}
}

// A sorted sample of 20 is bounded by its 6th and 15th values: 100 to 119 reads [105, 114].
var (
	flat    = spread(100, 20)
	growing = spread(400, 20)
)

// headRows is a head whose two writers read writer at 512 and whose control reads control.
func headRows(writer, control []float64) map[string][]benchSample {
	rows := map[string][]benchSample{}
	for _, workload := range linearWorkloads {
		seriesRows(rows, writerUpdateDocument, workload, flat, writer)
		seriesRows(rows, writerUpdateDocumentBlocks, workload, flat, writer)
		seriesRows(rows, writerWalkingControl, workload, flat, control)
	}
	return rows
}

func TestTheLinearReadingHoldsTheBoundByTheIntervals(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		at512 []float64
		want  linearOutcome
	}{
		// 512's high 157.5 over 64's low 105 is 1.5 exactly.
		"the worst ratio on the bound":   {spread(143.5, 20), linearPass},
		"the worst ratio past the bound": {spread(143.6, 20), linearNoResult},
		// 512's low 171.1 over 64's high 114 is just past 1.5.
		"the least ratio past the bound": {spread(166.1, 20), linearFail},
		"the least ratio on the bound":   {spread(166, 20), linearNoResult},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rows := map[string][]benchSample{}
			seriesRows(rows, writerUpdateDocument, "alternating", flat, tc.at512)
			series, err := readSeries("head", writerUpdateDocument, "alternating", rows)
			if err != nil {
				t.Fatal(err)
			}
			if series.Outcome != tc.want {
				t.Errorf("reads %s (%.4f-%.4f), want %s", series.Outcome, series.Low, series.High, tc.want)
			}
		})
	}
}

func TestTheLinearReadingHoldsEachSeriesToItsExpectation(t *testing.T) {
	t.Parallel()
	baseRows := func(alternating []float64) map[string][]benchSample {
		rows := map[string][]benchSample{}
		seriesRows(rows, writerUpdateDocument, "alternating", flat, alternating)
		seriesRows(rows, writerUpdateDocument, "1MiB", flat, flat)
		return rows
	}
	allocating := func(bench string, perRun float64) map[string][]benchSample {
		rows := headRows(flat, growing)
		allocateAt512(rows, bench, "alternating", perRun)
		return rows
	}
	for name, tc := range map[string]struct {
		rows map[string]map[string][]benchSample
		want string
	}{
		"linear writers, a control that is not, a failing base": {
			rows: map[string]map[string][]benchSample{"head": headRows(flat, growing), "base": baseRows(growing)},
		},
		"no base measured": {
			rows: map[string]map[string][]benchSample{"head": headRows(flat, growing)},
		},
		"a writer that is not linear": {
			rows: map[string]map[string][]benchSample{"head": headRows(growing, growing)},
			want: "BenchmarkUpdateDocumentBlocksReplacingEveryOtherBlock on 1MiB reads not linear",
		},
		"a writer with no result": {
			rows: map[string]map[string][]benchSample{"head": headRows(spread(150, 20), growing)},
			want: "reads no result yet (512/64 between 1.36 and 1.56), not linear: a writer's walk is linear; add samples",
		},
		"a control read as linear": {
			rows: map[string]map[string][]benchSample{"head": headRows(flat, flat)},
			want: "the control shows the run sees a walk that is not linear",
		},
		"a base that holds the bound": {
			rows: map[string]map[string][]benchSample{"head": headRows(flat, growing), "base": baseRows(flat)},
			want: "the check fails at the base",
		},
		"a writer allocating 1.5 times as much a run at 512": {
			rows: map[string]map[string][]benchSample{"head": allocating(writerUpdateDocumentBlocks, 1.5*bytesPerRun)},
		},
		"a writer allocating more than 1.5 times as much a run at 512": {
			rows: map[string]map[string][]benchSample{"head": allocating(writerUpdateDocumentBlocks, 1.51*bytesPerRun)},
			want: "BenchmarkUpdateDocumentBlocksReplacingEveryOtherBlock on alternating allocates 5285 bytes per run at 512, 1.51 times its 3500 at 64",
		},
		"the control allocating more a run at 512": {
			rows: map[string]map[string][]benchSample{"head": allocating(writerWalkingControl, 3*bytesPerRun)},
		},
		"a control linear in time whose bytes per run grow past the bound": {
			rows: map[string]map[string][]benchSample{"head": func() map[string][]benchSample {
				rows := headRows(flat, flat)
				for _, workload := range linearWorkloads {
					allocateAt512(rows, writerWalkingControl, workload, 1.51*bytesPerRun)
				}
				return rows
			}()},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			err := linear(io.Discard, tc.rows)
			if tc.want == "" {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("got %v, want an error naming %q", err, tc.want)
			}
		})
	}
}

func TestTheLinearReadingRefusesTooLittleEvidence(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		edit func(map[string][]benchSample)
		want string
	}{
		"nine samples a point": {
			edit: func(rows map[string][]benchSample) {
				row := writerUpdateDocument + "/alternating/runs=512"
				rows[row] = rows[row][:9]
			},
			want: "9 samples",
		},
		"sixty-one samples a point": {
			edit: func(rows map[string][]benchSample) {
				row := writerUpdateDocument + "/alternating/runs=64"
				for len(rows[row]) < 61 {
					rows[row] = append(rows[row], rows[row][0])
				}
			},
			want: "61 samples",
		},
		"a sample of 29 iterations": {
			edit: func(rows map[string][]benchSample) {
				rows[writerUpdateDocument+"/1MiB/runs=256"][3].Iters = 29
			},
			want: "29 iterations",
		},
		"a missing point": {
			edit: func(rows map[string][]benchSample) {
				delete(rows, writerUpdateDocumentBlocks+"/1MiB/runs=128")
			},
			want: "ran no sample",
		},
		"a sample with no time per run": {
			edit: func(rows map[string][]benchSample) {
				delete(rows[writerWalkingControl+"/alternating/runs=64"][0].Metrics, linearMetric)
			},
			want: "no finite positive ns/run",
		},
		"a sample with no allocation figure": {
			edit: func(rows map[string][]benchSample) {
				delete(rows[writerUpdateDocument+"/1MiB/runs=512"][4].Metrics, linearBytes)
			},
			want: "no finite positive B/op",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rows := headRows(flat, growing)
			tc.edit(rows)
			err := linear(io.Discard, map[string]map[string][]benchSample{"head": rows})
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("got %v, want an error naming %q", err, tc.want)
			}
		})
	}
}
