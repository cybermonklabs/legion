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

// The stored series' files: one per metric, each line a raw projects.timeSeries.list page as
// Cloud Monitoring answered it, read with no aggregation, so each series keeps its own kind
// (CUMULATIVE, DELTA or GAUGE) and its own labels.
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

// storedFetch is fetch.json: the window the stored pages were read for.
type storedFetch struct {
	Start time.Time `json:"start"`
	End   time.Time `json:"end"`
}

// storedPage is the part of one stored timeSeries.list page the profile reads.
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

// storedValue is a point's value: a number, or a distribution of which the count is read.
type storedValue struct {
	cloudsqlValue
	DistributionValue *struct {
		Count string `json:"count"`
	} `json:"distributionValue"`
}

// number is the value, a distribution's count.
func (v storedValue) number() (float64, bool) {
	if v.DistributionValue != nil {
		var n float64
		_, err := fmt.Sscan(v.DistributionValue.Count, &n)
		return n, err == nil
	}
	return v.cloudsqlValue.number()
}

// storedSeries is one stored series: its kind, its labels (the metric's over the resource's) and
// its points, oldest first.
type storedSeries struct {
	kind   string
	labels map[string]string
	points []storedPoint
}

// storedPoint is one point: its interval and its value.
type storedPoint struct {
	start, end time.Time
	value      float64
}

// readStoredFetch reads fetch.json from dir.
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

// readStoredSeries reads every page of dir's file of name, refusing a missing file, a line that
// does not decode and a point with no value, each by name.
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

// minuteOf is the minute of the hour from hourStart an observation over (from, to] falls in, by
// its midpoint, and false outside the hour: the minute of a live read's points, which Cloud
// Monitoring aligns to the minute.
func minuteOf(hourStart, from, to time.Time) (int, bool) {
	mid := from.Add(to.Sub(from) / 2)
	if mid.Before(hourStart) {
		return 0, false
	}
	m := int(mid.Sub(hourStart) / time.Minute)
	return m, m < 60
}

// endMinute is the minute of the hour from hourStart a stored point belongs to: its end time
// truncated to the minute, for every series alike, so that the instance's CPU, whose points end on
// the minute, pairs with the Query Insights points that end 38 s past it.
func endMinute(hourStart, end time.Time) (int, bool) {
	key := end.Truncate(time.Minute)
	if key.Before(hourStart) {
		return 0, false
	}
	m := int(key.Sub(hourStart) / time.Minute)
	return m, m < 60
}

// minutes is the series' value in each minute of the hour from hourStart, and which minutes it
// holds a value for, each point in the minute endMinute gives it: a GAUGE's value, a DELTA's
// count, and a CUMULATIVE's increase from the point before it, which after a reset (a new start,
// or a fall) is the count since the new start.
func (s storedSeries) minutes(hourStart time.Time) (neighbourMinutes, [60]bool) {
	var out neighbourMinutes
	var have [60]bool
	add := func(end time.Time, v float64) {
		if m, ok := endMinute(hourStart, end); ok {
			out[m] += v
			have[m] = true
		}
	}
	for i, p := range s.points {
		switch s.kind {
		case "GAUGE", "DELTA":
			add(p.end, p.value)
		case "CUMULATIVE":
			if i == 0 {
				continue
			}
			prev := s.points[i-1]
			if p.start.Equal(prev.start) && p.value >= prev.value {
				add(p.end, p.value-prev.value)
			} else {
				add(p.end, p.value)
			}
		}
	}
	return out, have
}

// storedByDatabase sums each database's series of a file in each minute, keyed by the database
// label and, where key is not empty, that label too ("" where the series has none).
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

// missingMinutes is the minutes of the hour have holds no value for, as offsets from its start.
func missingMinutes(have [60]bool) []int {
	var out []int
	for m, ok := range have {
		if !ok {
			out = append(out, m)
		}
	}
	return out
}
