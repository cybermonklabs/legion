package main

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"golang.org/x/oauth2"
)

const (
	openDocsMonitoringDefaultAPI = "https://monitoring.googleapis.com"
	openDocsMonitoringPageSize   = 1000
	openDocsMonitoringMaxRetries = 5
	openDocsMetricUsedBytes      = "kubernetes.io/container/memory/used_bytes"
	openDocsMetricLimitBytes     = "kubernetes.io/container/memory/limit_bytes"
	openDocsMetricRestartCount   = "kubernetes.io/container/restart_count"
	openDocsDayRunningMargin     = 120 * time.Second
	openDocsDayLimitMatchWindow  = 60 * time.Second
)

// openDocsMemoryPoint is one [time, value] sample in a pod's memory series.
type openDocsMemoryPoint struct {
	Time  time.Time
	Value int64
}

// MarshalJSON encodes the point as a two-element JSON array [rfc3339_utc, value].
func (p openDocsMemoryPoint) MarshalJSON() ([]byte, error) {
	return json.Marshal([]any{p.Time.UTC().Format(time.RFC3339Nano), p.Value})
}

// UnmarshalJSON decodes a two-element JSON array [rfc3339_utc, value].
func (p *openDocsMemoryPoint) UnmarshalJSON(data []byte) error {
	var raw [2]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return fmt.Errorf("decode memory point: %w", err)
	}
	var ts string
	if err := json.Unmarshal(raw[0], &ts); err != nil {
		return fmt.Errorf("decode memory point time: %w", err)
	}
	t, err := time.Parse(time.RFC3339Nano, ts)
	if err != nil {
		return fmt.Errorf("parse memory point time %q: %w", ts, err)
	}
	var val int64
	if err := json.Unmarshal(raw[1], &val); err != nil {
		return fmt.Errorf("decode memory point value: %w", err)
	}
	p.Time = t.UTC()
	p.Value = val
	return nil
}

// openDocsPodMemorySeries holds one pod's time series points, newest first.
type openDocsPodMemorySeries struct {
	Pod    string                `json:"pod"`
	Points []openDocsMemoryPoint `json:"points"`
}

// openDocsMemoryExtract is the -memory / -memory-out file form.
type openDocsMemoryExtract struct {
	Source       string                    `json:"source"`
	Window       []string                  `json:"window"`
	Metrics      map[string]string         `json:"metrics"`
	WorkingSet   []openDocsPodMemorySeries `json:"working_set"`
	Limit        []openDocsPodMemorySeries `json:"limit"`
	RestartCount []openDocsPodMemorySeries `json:"restart_count,omitempty"`
}

// openDocsMonitoringReadParams names the project, container and time window for Cloud Monitoring.
type openDocsMonitoringReadParams struct {
	Project   string
	Namespace string
	Container string
	From      time.Time
	To        time.Time
}

// openDocsMonitoringClient reads container memory and restart series from Cloud Monitoring v3.
type openDocsMonitoringClient struct {
	API string
}

type openDocsMonitoringResponse struct {
	TimeSeries    []openDocsMonitoringTimeSeries `json:"timeSeries"`
	NextPageToken string                         `json:"nextPageToken"`
}

type openDocsMonitoringTimeSeries struct {
	Resource struct {
		Labels map[string]string `json:"labels"`
	} `json:"resource"`
	Points []struct {
		Interval struct {
			StartTime string `json:"startTime"`
			EndTime   string `json:"endTime"`
		} `json:"interval"`
		Value struct {
			Int64Value  string   `json:"int64Value"`
			DoubleValue *float64 `json:"doubleValue"`
		} `json:"value"`
	} `json:"points"`
}

func (c *openDocsMonitoringClient) read(ctx context.Context, p openDocsMonitoringReadParams) (openDocsMemoryExtract, error) {
	if p.Project == "" {
		return openDocsMemoryExtract{}, fmt.Errorf("-project is required when reading Cloud Monitoring")
	}
	base, ts, err := openDocsGoogleBaseAndToken(ctx, c.API, openDocsMonitoringDefaultAPI)
	if err != nil {
		return openDocsMemoryExtract{}, err
	}

	wsFilter := fmt.Sprintf(
		`metric.type=%q AND metric.labels.memory_type="non-evictable" AND resource.labels.namespace_name=%q AND resource.labels.container_name=%q`,
		openDocsMetricUsedBytes, p.Namespace, p.Container,
	)
	limitFilter := fmt.Sprintf(
		`metric.type=%q AND resource.labels.namespace_name=%q AND resource.labels.container_name=%q`,
		openDocsMetricLimitBytes, p.Namespace, p.Container,
	)
	restartFilter := fmt.Sprintf(
		`metric.type=%q AND resource.labels.namespace_name=%q AND resource.labels.container_name=%q`,
		openDocsMetricRestartCount, p.Namespace, p.Container,
	)

	ws, err := c.readMetric(ctx, base, ts, p.Project, wsFilter, p.From, p.To)
	if err != nil {
		return openDocsMemoryExtract{}, fmt.Errorf("read working_set: %w", err)
	}
	lim, err := c.readMetric(ctx, base, ts, p.Project, limitFilter, p.From, p.To)
	if err != nil {
		return openDocsMemoryExtract{}, fmt.Errorf("read limit: %w", err)
	}
	restarts, err := c.readMetric(ctx, base, ts, p.Project, restartFilter, p.From, p.To)
	if err != nil {
		return openDocsMemoryExtract{}, fmt.Errorf("read restart_count: %w", err)
	}

	return openDocsMemoryExtract{
		Source: fmt.Sprintf("Cloud Monitoring, project %s, namespace %s, container %s", p.Project, p.Namespace, p.Container),
		Window: []string{p.From.UTC().Format(time.RFC3339Nano), p.To.UTC().Format(time.RFC3339Nano)},
		Metrics: map[string]string{
			"working_set":   openDocsMetricUsedBytes + " memory_type=non-evictable",
			"limit":         openDocsMetricLimitBytes,
			"restart_count": openDocsMetricRestartCount,
		},
		WorkingSet:   ws,
		Limit:        lim,
		RestartCount: restarts,
	}, nil
}

func (c *openDocsMonitoringClient) readMetric(
	ctx context.Context,
	base string,
	ts oauth2.TokenSource,
	project, filter string,
	from, to time.Time,
) ([]openDocsPodMemorySeries, error) {
	httpClient := &http.Client{Timeout: 2 * time.Minute}
	endpoint := fmt.Sprintf("%s/v3/projects/%s/timeSeries", base, url.PathEscape(project))
	byPod := make(map[string][]openDocsMemoryPoint)
	var podOrder []string
	var pageToken string

	for {
		q := url.Values{}
		q.Set("filter", filter)
		q.Set("interval.startTime", from.UTC().Format(time.RFC3339Nano))
		q.Set("interval.endTime", to.UTC().Format(time.RFC3339Nano))
		q.Set("pageSize", strconv.Itoa(openDocsMonitoringPageSize))
		if pageToken != "" {
			q.Set("pageToken", pageToken)
		}
		reqURL := endpoint + "?" + q.Encode()

		var page openDocsMonitoringResponse
		err := openDocsGoogleCall(ctx, httpClient, ts, openDocsMonitoringMaxRetries, "cloud monitoring timeSeries.list", "cloud monitoring", func() (*http.Request, error) {
			return http.NewRequestWithContext(ctx, http.MethodGet, reqURL, nil)
		}, &page)
		if err != nil {
			return nil, err
		}

		for _, series := range page.TimeSeries {
			pod := series.Resource.Labels["pod_name"]
			if _, ok := byPod[pod]; !ok {
				podOrder = append(podOrder, pod)
			}
			for _, pt := range series.Points {
				tStr := pt.Interval.EndTime
				if tStr == "" {
					tStr = pt.Interval.StartTime
				}
				tm, err := time.Parse(time.RFC3339Nano, tStr)
				if err != nil {
					return nil, fmt.Errorf("parse monitoring point time %q: %w", tStr, err)
				}
				var val int64
				if pt.Value.Int64Value != "" {
					val, err = strconv.ParseInt(pt.Value.Int64Value, 10, 64)
					if err != nil {
						return nil, fmt.Errorf("parse monitoring int64Value %q: %w", pt.Value.Int64Value, err)
					}
				} else if pt.Value.DoubleValue != nil {
					val = int64(math.Round(*pt.Value.DoubleValue))
				}
				byPod[pod] = append(byPod[pod], openDocsMemoryPoint{Time: tm.UTC(), Value: val})
			}
		}

		if page.NextPageToken == "" {
			break
		}
		if page.NextPageToken == pageToken {
			return nil, fmt.Errorf("cloud monitoring timeSeries.list repeated page token")
		}
		pageToken = page.NextPageToken
	}

	slices.Sort(podOrder)
	out := make([]openDocsPodMemorySeries, 0, len(podOrder))
	for _, pod := range podOrder {
		pts := byPod[pod]
		// Keep newest first as Cloud Monitoring returns them.
		slices.SortFunc(pts, func(a, b openDocsMemoryPoint) int {
			return b.Time.Compare(a.Time)
		})
		out = append(out, openDocsPodMemorySeries{Pod: pod, Points: pts})
	}
	return out, nil
}

// openDocsBuildDayProcesses turns per-pod working_set, limit and optional restart_count series into
// the series.json processes list of the window [from, to], whether they came from Cloud Monitoring or
// from a kept extract that spans more: a pod's working-set points count only in (from − cadence,
// to], the intervals of the window's readings, and a pod with none there is no process of the
// window; its restart is a rise of restart_count among its points in [from − cadence, to].
func openDocsBuildDayProcesses(extract openDocsMemoryExtract, from, to time.Time, cadence time.Duration) []openDocsProcessSeries {
	from = from.UTC()
	to = to.UTC()
	lo := from.Add(-cadence)

	limitsByPod := make(map[string][]openDocsMemoryPoint, len(extract.Limit))
	for _, s := range extract.Limit {
		limitsByPod[s.Pod] = s.Points
	}
	restartsByPod := make(map[string][]openDocsMemoryPoint, len(extract.RestartCount))
	for _, s := range extract.RestartCount {
		restartsByPod[s.Pod] = openDocsPointsIn(s.Points, func(t time.Time) bool { return !t.Before(lo) && !t.After(to) })
	}

	wsSeries := slices.Clone(extract.WorkingSet)
	slices.SortFunc(wsSeries, func(a, b openDocsPodMemorySeries) int {
		return strings.Compare(a.Pod, b.Pod)
	})

	procs := make([]openDocsProcessSeries, 0, len(wsSeries))
	for _, ws := range wsSeries {
		pts := openDocsSortPointsAsc(openDocsPointsIn(ws.Points, func(t time.Time) bool { return t.After(lo) && !t.After(to) }))
		if len(pts) == 0 {
			continue
		}
		first := pts[0].Time
		last := pts[len(pts)-1].Time

		rawLimits := limitsByPod[ws.Pod]
		limPts := make([]openDocsIndexedLimit, len(rawLimits))
		for i, pt := range rawLimits {
			limPts[i] = openDocsIndexedLimit{pt: pt, idx: i}
		}
		slices.SortFunc(limPts, func(a, b openDocsIndexedLimit) int {
			return cmp.Or(a.pt.Time.Compare(b.pt.Time), cmp.Compare(a.idx, b.idx))
		})

		readings := make([]openDocsMemoryReading, 0, len(pts))
		start := 0
		for t := from; !t.After(to); t = t.Add(cadence) {
			lo := t.Add(-cadence)
			// Interval (lo, t] overlaps [first, last] iff first <= t && lo < last.
			if first.After(t) || !lo.Before(last) {
				continue
			}
			for start < len(pts) && !pts[start].Time.After(lo) {
				start++
			}
			var bestWS *openDocsMemoryPoint
			for i := start; i < len(pts); i++ {
				pt := &pts[i]
				if pt.Time.After(t) {
					break
				}
				if bestWS == nil || pt.Value > bestWS.Value {
					bestWS = pt
				}
			}
			reading := openDocsMemoryReading{
				At: t.UTC().Format(time.RFC3339Nano),
			}
			if bestWS != nil {
				wsVal := bestWS.Value
				reading.WorkingSet = &wsVal
				if limVal, ok := openDocsNearestLimit(limPts, bestWS.Time, openDocsDayLimitMatchWindow); ok {
					reading.Limit = &limVal
				}
			}
			readings = append(readings, reading)
		}

		ended := openDocsEndedRollout
		if openDocsRestartRose(restartsByPod[ws.Pod]) {
			ended = openDocsEndedRestart
		} else if to.Sub(last) <= openDocsDayRunningMargin {
			ended = openDocsEndedRunning
		}

		procs = append(procs, openDocsProcessSeries{
			Name:     ws.Pod,
			First:    first.UTC().Format(time.RFC3339Nano),
			Last:     last.UTC().Format(time.RFC3339Nano),
			Ended:    ended,
			Readings: readings,
		})
	}
	return procs
}

type openDocsIndexedLimit struct {
	pt  openDocsMemoryPoint
	idx int
}

// openDocsSortPointsAsc returns a copy of pts ordered oldest first.
func openDocsSortPointsAsc(pts []openDocsMemoryPoint) []openDocsMemoryPoint {
	sorted := slices.Clone(pts)
	slices.SortFunc(sorted, func(a, b openDocsMemoryPoint) int {
		return a.Time.Compare(b.Time)
	})
	return sorted
}

// openDocsPointsIn returns the points of pts whose time in keeps, in their order.
func openDocsPointsIn(pts []openDocsMemoryPoint, in func(time.Time) bool) []openDocsMemoryPoint {
	var kept []openDocsMemoryPoint
	for _, p := range pts {
		if in(p.Time) {
			kept = append(kept, p)
		}
	}
	return kept
}

// openDocsNearestLimit returns the value of the limit point closest to target within maxGap,
// breaking ties by the lowest original index. pts must be sorted by time ascending.
func openDocsNearestLimit(pts []openDocsIndexedLimit, target time.Time, maxGap time.Duration) (int64, bool) {
	lo, hi := target.Add(-maxGap), target.Add(maxGap)
	start := sort.Search(len(pts), func(i int) bool {
		return !pts[i].pt.Time.Before(lo)
	})
	found := false
	var bestGap time.Duration
	var bestIdx int
	var bestVal int64
	for i := start; i < len(pts) && !pts[i].pt.Time.After(hi); i++ {
		gap := pts[i].pt.Time.Sub(target)
		if gap < 0 {
			gap = -gap
		}
		if !found || gap < bestGap || (gap == bestGap && pts[i].idx < bestIdx) {
			found = true
			bestGap = gap
			bestIdx = pts[i].idx
			bestVal = pts[i].pt.Value
		}
	}
	return bestVal, found
}

// openDocsRestartRose reports whether a pod's restart_count points, those of the window
// (openDocsBuildDayProcesses), rose.
func openDocsRestartRose(pts []openDocsMemoryPoint) bool {
	if len(pts) < 2 {
		return false
	}
	sorted := openDocsSortPointsAsc(pts)
	minVal := sorted[0].Value
	for _, p := range sorted[1:] {
		if p.Value > minVal {
			return true
		}
		if p.Value < minVal {
			minVal = p.Value
		}
	}
	return false
}
