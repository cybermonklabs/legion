package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"time"
)

const (
	neighbourSeriesFetch = "fetch.json"

	neighbourSeriesCPUUsage   = "instance-cpu-usage_time"
	neighbourSeriesBlocksRead = "instance-postgresql-blocks_read_count"
	neighbourSeriesDataBytes  = "instance-disk-bytes_used_by_data_type"

	neighbourSeriesAggExec   = "aggregate-execution_time"
	neighbourSeriesAggIO     = "aggregate-io_time"
	neighbourSeriesAggLock   = "aggregate-lock_time"
	neighbourSeriesAggCalls  = "aggregate-latencies"
	neighbourSeriesAggBlocks = "aggregate-shared_blk_access_count"

	neighbourSeriesQueryExec   = "perquery-execution_time"
	neighbourSeriesQueryCalls  = "perquery-latencies"
	neighbourSeriesQueryIO     = "perquery-io_time"
	neighbourSeriesQueryLock   = "perquery-lock_time"
	neighbourSeriesQueryBlocks = "perquery-shared_blk_access_count"

	neighbourSeriesTransactions    = "database-transaction_count"
	neighbourSeriesStatements      = "database-statements_executed_count"
	neighbourSeriesTuplesFetched   = "database-tuples_fetched_count"
	neighbourSeriesTuplesProcessed = "database-tuples_processed_count"
)

type storedFetch struct {
	Start time.Time `json:"start"`
	End   time.Time `json:"end"`
}

type storedPage struct {
	TimeSeries []struct {
		Metric struct {
			Type   string            `json:"type"`
			Labels map[string]string `json:"labels"`
		} `json:"metric"`
		Resource struct {
			Labels map[string]string `json:"labels"`
		} `json:"resource"`
		MetricKind string `json:"metricKind"`
		Points     []struct {
			Interval struct {
				StartTime time.Time `json:"startTime"`
				EndTime   time.Time `json:"endTime"`
			} `json:"interval"`
			Value storedValue `json:"value"`
		} `json:"points"`
	} `json:"timeSeries"`
}

type storedValue struct {
	cloudsqlValue
	DistributionValue *struct {
		Count string `json:"count"`
	} `json:"distributionValue"`
}

func (v storedValue) number() (float64, bool) {
	if v.DistributionValue != nil {
		var n float64
		_, err := fmt.Sscan(v.DistributionValue.Count, &n)
		return n, err == nil
	}
	return v.cloudsqlValue.number()
}

type storedSeries struct {
	kind   string
	labels map[string]string
	points []storedPoint
}

type storedPoint struct {
	start, end time.Time
	value      float64
}

func readStoredFetch(dir string) (storedFetch, error) {
	var f storedFetch
	b, err := os.ReadFile(filepath.Join(dir, neighbourSeriesFetch))
	if err != nil {
		return f, fmt.Errorf("-series: %w", err)
	}
	if err := json.Unmarshal(b, &f); err != nil {
		return f, fmt.Errorf("-series %s: %s does not decode: %w", dir, neighbourSeriesFetch, err)
	}
	if !f.End.After(f.Start) {
		return f, fmt.Errorf("-series %s: %s holds no window", dir, neighbourSeriesFetch)
	}
	return f, nil
}

func readStoredSeries(dir, name string) ([]storedSeries, error) {
	path := filepath.Join(dir, name+".jsonl")
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("-series: %w", err)
	}
	defer f.Close()
	var out []storedSeries
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 1<<28)
	for line := 1; sc.Scan(); line++ {
		var page storedPage
		if err := json.Unmarshal(sc.Bytes(), &page); err != nil {
			return nil, fmt.Errorf("%s line %d does not decode as a timeSeries.list page: %w", path, line, err)
		}
		for _, s := range page.TimeSeries {
			series := storedSeries{kind: s.MetricKind, labels: map[string]string{}}
			for k, v := range s.Resource.Labels {
				series.labels[k] = v
			}
			for k, v := range s.Metric.Labels {
				series.labels[k] = v
			}
			for i, p := range s.Points {
				v, ok := p.Value.number()
				if !ok {
					return nil, fmt.Errorf("%s line %d: point %d of %s %v carries no value", path, line, i, s.Metric.Type, series.labels)
				}
				series.points = append(series.points, storedPoint{start: p.Interval.StartTime, end: p.Interval.EndTime, value: v})
			}
			slices.SortFunc(series.points, func(a, b storedPoint) int { return a.end.Compare(b.end) })
			out = append(out, series)
		}
	}
	if err := sc.Err(); err != nil {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	return out, nil
}

func minuteOf(hourStart, from, to time.Time) (int, bool) {
	mid := from.Add(to.Sub(from) / 2)
	if mid.Before(hourStart) {
		return 0, false
	}
	m := int(mid.Sub(hourStart) / time.Minute)
	return m, m < 60
}

func (s storedSeries) minutes(hourStart time.Time) (neighbourMinutes, [60]bool) {
	var out neighbourMinutes
	var have [60]bool
	add := func(from, to time.Time, v float64) {
		if m, ok := minuteOf(hourStart, from, to); ok {
			out[m] += v
			have[m] = true
		}
	}
	for i, p := range s.points {
		switch s.kind {
		case "GAUGE":
			from := p.start
			if from.IsZero() {
				from = p.end
			}
			add(from, p.end, p.value)
		case "DELTA":
			add(p.start, p.end, p.value)
		case "CUMULATIVE":
			if i == 0 {
				continue
			}
			prev := s.points[i-1]
			from, value := prev.end, p.value
			if !p.start.Equal(prev.start) {
				from = p.start
			} else if p.value >= prev.value {
				value -= prev.value
			}
			add(from, p.end, value)
		}
	}
	return out, have
}

func storedByDatabase(series []storedSeries, hourStart time.Time, key string) (map[string]map[string]neighbourMinutes, [60]bool) {
	out := map[string]map[string]neighbourMinutes{}
	var seen [60]bool
	for _, s := range series {
		db := s.labels["database"]
		if out[db] == nil {
			out[db] = map[string]neighbourMinutes{}
		}
		k := ""
		if key != "" {
			k = s.labels[key]
		}
		v, have := s.minutes(hourStart)
		sum := out[db][k]
		for m := range sum {
			sum[m] += v[m]
			seen[m] = seen[m] || have[m]
		}
		out[db][k] = sum
	}
	return out, seen
}

func totalOf(byKey map[string]neighbourMinutes) neighbourMinutes {
	var out neighbourMinutes
	for _, v := range byKey {
		for m := range out {
			out[m] += v[m]
		}
	}
	return out
}

func missingMinutes(have [60]bool) []int {
	var out []int
	for m, ok := range have {
		if !ok {
			out = append(out, m)
		}
	}
	return out
}
