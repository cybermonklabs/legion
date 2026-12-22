package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"golang.org/x/oauth2"
	"golang.org/x/oauth2/google"
)

// cloudsqlCPUMetric is Cloud Monitoring's metric for a Cloud SQL instance's CPU: the fraction of
// the instance's vCPUs in use, a gauge Cloud SQL writes every 60 s. The database of the load-test
// deployment is a Cloud SQL instance, not a container, so this is where its CPU comes from.
const cloudsqlCPUMetric = "cloudsql.googleapis.com/database/cpu/utilization"

// cloudsqlMemoryMetric is Cloud Monitoring's metric for the memory the instance's database uses:
// "Total RAM usage in bytes. This metric reports the RAM usage of the database process, including
// the buffer/cache", a gauge written every 60 s like the CPU
// (https://cloud.google.com/monitoring/api/metrics_gcp_c, cloudsql). It is the one R6's "memory
// of … Postgres" means beside the containers' memory, which is each container's own working set,
// page cache included; database/memory/usage, the other candidate, leaves the buffer cache out
// and so reads far below what the instance is actually holding.
const cloudsqlMemoryMetric = "cloudsql.googleapis.com/database/memory/total_usage"

// cloudsqlMemoryQuotaMetric is the instance's RAM: "Maximum RAM size in bytes", the limit the
// memory above is a share of, as limit_cores is for the CPU. A window with no quota point is not
// a failure of the read: the memory is the reading R6 asks for, and the share of the quota is
// what the file can add when the instance reports one.
const cloudsqlMemoryQuotaMetric = "cloudsql.googleapis.com/database/memory/quota"

// The instance's disk reads and writes, its memory's components, its data cache and its Postgres
// data cache's hits and misses (https://cloud.google.com/monitoring/api/metrics_gcp_c, cloudsql),
// each written every 60 s: the bytes read and written and the hits and misses are DELTA counts,
// the cache's use and quota GAUGEs of bytes, and the memory's components a GAUGE of percents, one
// series for each component label. The data cache is Cloud SQL Enterprise Plus's, so an instance
// without one writes no point of its series.
const (
	cloudsqlDiskReadBytesMetric    = "cloudsql.googleapis.com/database/disk/read_bytes_count"
	cloudsqlDiskWriteBytesMetric   = "cloudsql.googleapis.com/database/disk/write_bytes_count"
	cloudsqlMemoryComponentsMetric = "cloudsql.googleapis.com/database/memory/components"
	cloudsqlMemoryComponentLabel   = "component"
	cloudsqlDataCacheUsedMetric    = "cloudsql.googleapis.com/database/data_cache/bytes_used"
	cloudsqlDataCacheQuotaMetric   = "cloudsql.googleapis.com/database/data_cache/quota"
	cloudsqlDataCacheHitsMetric    = "cloudsql.googleapis.com/database/postgresql/data_cache/hit_count"
	cloudsqlDataCacheMissesMetric  = "cloudsql.googleapis.com/database/postgresql/data_cache/miss_count"
)

// cloudsqlAlignment is the alignment period the read asks for: 60 s, the period Cloud SQL writes
// these metrics at, so one aligned point stands for one written sample and no point is invented.
const cloudsqlAlignment = 60 * time.Second

// The aligners a read asks for: a GAUGE's points are averaged in each period, and a DELTA's
// summed, so a period that took two of its points holds both counts.
const (
	cloudsqlAlignMean = "ALIGN_MEAN"
	cloudsqlAlignSum  = "ALIGN_SUM"
)

// cloudsqlIOFileName is the step file judge -job writes the instance's reads, memory and data
// cache over the window into.
const cloudsqlIOFileName = "cloudsql-io.json"

// cloudsqlMonitoringBase is Cloud Monitoring's v3 API.
const cloudsqlMonitoringBase = "https://monitoring.googleapis.com"

// googleCloudScope is the scope the harness's Google reads ask a token for: Cloud Monitoring's and
// Cloud Logging's reads both fall under it.
const googleCloudScope = "https://www.googleapis.com/auth/cloud-platform"

// googleTokenSource is the harness's one source of Google access tokens (F-dispatch-server-456):
// the Google client library's Application Default Credentials, so a pod reads its workload
// identity, a VM its service account and a person's shell gcloud's login, each as that library
// reads it, and caches and refreshes the token.
func googleTokenSource(ctx context.Context) (oauth2.TokenSource, error) {
	ts, err := google.DefaultTokenSource(ctx, googleCloudScope)
	if err != nil {
		return nil, fmt.Errorf("this process has no Google identity (Application Default Credentials): %w", err)
	}
	return ts, nil
}

// cloudsqlDefaultVCPUs is the vCPU count a utilization fraction is turned into cores with:
// production's tier is db-custom-32-212992, 32 vCPUs.
const cloudsqlDefaultVCPUs = 32.0

// cloudsqlPageMax is how many pages of time series one window may take; a 60 s alignment over a
// step's window is at most a few hundred points, so a longer walk is a paging loop, not a window.
const cloudsqlPageMax = 32

// cloudsqlCPUFile is a step's cloudsql-cpu.json: the Cloud SQL instance's CPU and memory over the
// step's window, from Cloud Monitoring. The instance is not a container, so the file carries the
// two figures the pass rule judges a container by (cores_mean against limit_cores, as
// cgroup.json's roles do) beside the fraction Cloud Monitoring reports, and every sample behind
// them; R6 asks for Postgres's memory beside its CPU, and memory_bytes_mean is that reading.
type cloudsqlCPUFile struct {
	// Source names where the reading comes from: cloudsqlCPUSource for this file, podCPUSource
	// for a step's db-cpu.json (podcpu.go).
	Source      string    `json:"source,omitempty"`
	Project     string    `json:"project"`
	Instance    string    `json:"instance"`
	DatabaseID  string    `json:"database_id"`
	Metric      string    `json:"metric"`
	WindowStart time.Time `json:"window_start"`
	WindowEnd   time.Time `json:"window_end"`
	WindowS     float64   `json:"window_s"`
	// AlignmentPeriodS is the alignment the read asked for, so a reader knows what one point is.
	AlignmentPeriodS float64 `json:"alignment_period_s"`
	Samples          int     `json:"samples"`
	// UtilizationMean, UtilizationP95 and UtilizationMax are the metric itself: the share of the
	// instance's vCPUs in use, over the window's aligned points. Each aligned point is a 60 s
	// mean (ALIGN_MEAN), so UtilizationP95 is the p95 of the 1-minute means (db.cpu.p95_1m) and
	// UtilizationMax the highest minute (db.cpu.max_1m), the two the judge holds to their limits.
	UtilizationMean float64 `json:"utilization_mean"`
	UtilizationP95  float64 `json:"utilization_p95_1m"`
	UtilizationMax  float64 `json:"utilization_max"`
	// LimitCores is -vcpus, the instance's vCPU count the fraction is of; CoresMean and
	// CoresPeak60s are the fractions as cores, so criterion (d)'s rule (mean cores under 0.9 of
	// the limit) reads here as it reads on a container's cores_mean and limit_cores.
	LimitCores   float64            `json:"limit_cores"`
	CoresMean    float64            `json:"cores_mean"`
	CoresPeak60s float64            `json:"cores_peak_60s"`
	Points       []cloudsqlCPUPoint `json:"points"`
	// The memory of the same instance over the same window: which series it is, how many points
	// it had, and the mean and peak of them. A window Cloud Monitoring holds no memory point for
	// is refused, never written as 0 bytes.
	MemoryMetric    string  `json:"memory_metric"`
	MemorySamples   int     `json:"memory_samples"`
	MemoryBytesMean float64 `json:"memory_bytes_mean"`
	MemoryBytesMax  float64 `json:"memory_bytes_max"`
	// MemoryLimitBytes is the instance's RAM, from the quota series, and
	// MemoryUtilizationMean the mean memory as a share of it. Both are null on a window the
	// quota series holds no point for: the memory above is the reading, and its share of a
	// quota nobody reported is not 0.
	MemoryLimitBytes      *float64              `json:"memory_limit_bytes"`
	MemoryUtilizationMean *float64              `json:"memory_utilization_mean"`
	MemoryPoints          []cloudsqlMemoryPoint `json:"memory_points"`
}

// cloudsqlCPUPoint is one aligned sample: the end of its alignment period, the fraction, and the
// cores that fraction is of the stated vCPU count.
type cloudsqlCPUPoint struct {
	At          time.Time `json:"at"`
	Utilization float64   `json:"utilization"`
	Cores       float64   `json:"cores"`
}

// cloudsqlMemoryPoint is one aligned memory sample.
type cloudsqlMemoryPoint struct {
	At    time.Time `json:"at"`
	Bytes float64   `json:"bytes"`
}

// cloudsqlPoint is one aligned point of any of these series, as the read gives it: the end of its
// alignment period and its value, whichever of the API's value fields carried it.
type cloudsqlPoint struct {
	At    time.Time
	Value float64
}

// cloudsqlTimeSeriesAnswer is the part of projects.timeSeries.list's answer this read needs. A
// DOUBLE series (the CPU's fraction) carries doubleValue and an INT64 series (the memory's bytes)
// int64Value, which protobuf's JSON writes as a string, so both are read; a metric with labels,
// such as the memory's components, answers one series for each value of them.
type cloudsqlTimeSeriesAnswer struct {
	TimeSeries []struct {
		Metric struct {
			Labels map[string]string `json:"labels"`
		} `json:"metric"`
		Points []struct {
			Interval struct {
				StartTime time.Time `json:"startTime"`
				EndTime   time.Time `json:"endTime"`
			} `json:"interval"`
			Value cloudsqlValue `json:"value"`
		} `json:"points"`
	} `json:"timeSeries"`
	NextPageToken string `json:"nextPageToken"`
}

// cloudsqlValue is one point's value in either of the two forms these series use.
type cloudsqlValue struct {
	DoubleValue *float64 `json:"doubleValue"`
	Int64Value  *string  `json:"int64Value"`
}

// number is the value as a float, and false when the point carries neither form or an int64Value
// that is not a number.
func (v cloudsqlValue) number() (float64, bool) {
	if v.DoubleValue != nil {
		return *v.DoubleValue, true
	}
	if v.Int64Value != nil {
		n, err := strconv.ParseFloat(*v.Int64Value, 64)
		return n, err == nil
	}
	return 0, false
}

// cloudsqlDatabaseID is the database_id label of a Cloud SQL instance's monitored resource,
// <project>:<instance>.
func cloudsqlDatabaseID(project, instance string) string { return project + ":" + instance }

// cloudsqlFilter selects one instance's series of one metric.
func cloudsqlFilter(metric, databaseID string) string {
	return fmt.Sprintf("metric.type=%q AND resource.labels.database_id=%q", metric, databaseID)
}

// cloudsqlBearer is the Authorization header of a read: the token tokens gives now. Every failure
// is named: a read that cannot say who it is must not look like an instance with no CPU.
func cloudsqlBearer(tokens oauth2.TokenSource) (string, error) {
	token, err := tokens.Token()
	if err != nil {
		return "", fmt.Errorf("this process's Google identity gave no access token: %w", err)
	}
	if token.AccessToken == "" {
		return "", errors.New("this process's Google identity gave a token that carries no access token")
	}
	return token.Type() + " " + token.AccessToken, nil
}

// readCloudSQLSeries is the instance's points of one metric from ws to we, each period aligned by
// aligner, oldest first. It calls projects.timeSeries.list, the API's GET of a project's time
// series with the filter, the interval and the aggregation as query parameters, following its
// pages, each page with the access token tokens gives then.
//
// The read is refused by name, never written as a zero: no access token, a 403 (an identity that
// may not read the project's time series), a 404 (no such project or route), any other status, an
// answer that does not decode, a filter that matched more than one instance, and a point with no
// value. A window with no point at all is the empty slice, which each caller judges: a window
// with no CPU and no memory is a failed reading (errNoCloudSQLSample), and one with no quota point
// is a file without the share of the quota.
func readCloudSQLSeries(ctx context.Context, client *http.Client, base string, tokens oauth2.TokenSource, project, metric, aligner, databaseID string, ws, we time.Time) ([]cloudsqlPoint, error) {
	series, err := readCloudSQLSeriesBy(ctx, client, base, tokens, project, metric, aligner, databaseID, "", ws, we)
	return series[""], err
}

// readCloudSQLSeriesBy is readCloudSQLSeries for a metric that answers one series of the instance
// for each value of its label: each value's points, oldest first. With label "" it is
// readCloudSQLSeries, every point under "" and a second series refused.
func readCloudSQLSeriesBy(ctx context.Context, client *http.Client, base string, tokens oauth2.TokenSource, project, metric, aligner, databaseID, label string, ws, we time.Time) (map[string][]cloudsqlPoint, error) {
	endpoint := strings.TrimSuffix(base, "/") + "/v3/projects/" + url.PathEscape(project) + "/timeSeries"
	points := map[string][]cloudsqlPoint{}
	pageToken := ""
	for page := 1; ; page++ {
		q := url.Values{}
		q.Set("filter", cloudsqlFilter(metric, databaseID))
		q.Set("interval.startTime", ws.UTC().Format(time.RFC3339))
		q.Set("interval.endTime", we.UTC().Format(time.RFC3339))
		q.Set("aggregation.alignmentPeriod", promDuration(cloudsqlAlignment))
		q.Set("aggregation.perSeriesAligner", aligner)
		if pageToken != "" {
			q.Set("pageToken", pageToken)
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint+"?"+q.Encode(), nil)
		if err != nil {
			return nil, err
		}
		bearer, err := cloudsqlBearer(tokens)
		if err != nil {
			return nil, fmt.Errorf("the read of %s for %s: %w", metric, databaseID, err)
		}
		req.Header.Set("Authorization", bearer)
		resp, err := client.Do(req)
		if err != nil {
			return nil, fmt.Errorf("the read of %s for %s failed: %w", metric, databaseID, err)
		}
		b, readErr := io.ReadAll(io.LimitReader(resp.Body, 1<<22))
		resp.Body.Close()
		if readErr != nil {
			return nil, fmt.Errorf("the read of %s for %s failed: %w", metric, databaseID, readErr)
		}
		switch resp.StatusCode {
		case http.StatusOK:
		case http.StatusForbidden:
			return nil, fmt.Errorf("the read of %s for %s was answered 403 by Cloud Monitoring: this process's Google identity may not read project %s's time series: %s",
				metric, databaseID, project, trunc(b))
		case http.StatusNotFound:
			return nil, fmt.Errorf("the read of %s for %s was answered 404 by Cloud Monitoring: project %s or the timeSeries route is not there: %s",
				metric, databaseID, project, trunc(b))
		default:
			return nil, fmt.Errorf("the read of %s for %s was answered %d by Cloud Monitoring: %s",
				metric, databaseID, resp.StatusCode, trunc(b))
		}
		var answer cloudsqlTimeSeriesAnswer
		if err := json.Unmarshal(b, &answer); err != nil {
			return nil, fmt.Errorf("Cloud Monitoring's answer for %s did not decode as a timeSeries list: %w: %s", databaseID, err, trunc(b))
		}
		if label == "" && len(answer.TimeSeries) > 1 {
			return nil, fmt.Errorf("the filter for %s matched %d series of %s, not one; name one instance", databaseID, len(answer.TimeSeries), metric)
		}
		for _, series := range answer.TimeSeries {
			key := series.Metric.Labels[label]
			for i, p := range series.Points {
				v, ok := p.Value.number()
				if !ok {
					return nil, fmt.Errorf("point %d of Cloud Monitoring's %s series for %s carries no doubleValue and no int64Value", i, metric, databaseID)
				}
				points[key] = append(points[key], cloudsqlPoint{At: p.Interval.EndTime, Value: v})
			}
		}
		if answer.NextPageToken == "" {
			break
		}
		if page == cloudsqlPageMax {
			return nil, fmt.Errorf("Cloud Monitoring is still paging the window of %s after %d pages", databaseID, cloudsqlPageMax)
		}
		pageToken = answer.NextPageToken
	}
	for _, ps := range points {
		slices.SortFunc(ps, func(a, b cloudsqlPoint) int { return a.At.Compare(b.At) })
	}
	return points, nil
}

// errNoCloudSQLSample refuses a window Cloud Monitoring holds no point of a reading for. The
// step's file must not carry a 0 for it: an instance nobody measured is not an idle instance.
func errNoCloudSQLSample(metric, databaseID string, ws, we time.Time) error {
	return fmt.Errorf("Cloud Monitoring holds no sample of %s for %s from %s to %s: a window with no sample is not 0",
		metric, databaseID, ws.UTC().Format(time.RFC3339), we.UTC().Format(time.RFC3339))
}

// summarizeCloudSQLCPU is the file the step directory keeps: the window, the mean and peak of the
// aligned fractions, each of them as cores of the stated vCPU count, and the same window's memory
// in bytes, as a share of the instance's RAM where the quota series answered.
func summarizeCloudSQLCPU(project, instance string, ws, we time.Time, vcpus float64, points, memory, quota []cloudsqlPoint) cloudsqlCPUFile {
	f := cloudsqlCPUFile{
		Source:           cloudsqlCPUSource,
		Project:          project,
		Instance:         instance,
		DatabaseID:       cloudsqlDatabaseID(project, instance),
		Metric:           cloudsqlCPUMetric,
		WindowStart:      ws,
		WindowEnd:        we,
		WindowS:          we.Sub(ws).Seconds(),
		AlignmentPeriodS: cloudsqlAlignment.Seconds(),
		Samples:          len(points),
		LimitCores:       vcpus,
		Points:           make([]cloudsqlCPUPoint, 0, len(points)),
		MemoryMetric:     cloudsqlMemoryMetric,
		MemorySamples:    len(memory),
		MemoryPoints:     make([]cloudsqlMemoryPoint, 0, len(memory)),
	}
	sum := 0.0
	for _, p := range points {
		sum += p.Value
		f.UtilizationMax = max(f.UtilizationMax, p.Value)
		f.Points = append(f.Points, cloudsqlCPUPoint{At: p.At, Utilization: p.Value, Cores: p.Value * vcpus})
	}
	f.UtilizationMean = sum / float64(len(points))
	f.UtilizationP95 = cloudsqlP95(points)
	f.CoresMean, f.CoresPeak60s = f.UtilizationMean*vcpus, f.UtilizationMax*vcpus
	bytes := 0.0
	for _, p := range memory {
		bytes += p.Value
		f.MemoryBytesMax = max(f.MemoryBytesMax, p.Value)
		f.MemoryPoints = append(f.MemoryPoints, cloudsqlMemoryPoint{At: p.At, Bytes: p.Value})
	}
	f.MemoryBytesMean = bytes / float64(len(memory))
	if len(quota) > 0 {
		limit := 0.0
		for _, p := range quota {
			limit = max(limit, p.Value)
		}
		f.MemoryLimitBytes, f.MemoryUtilizationMean = new(limit), new(f.MemoryBytesMean/limit)
	}
	return f
}

// cloudsqlP95 is the p95 of the aligned points' values by the nearest-rank method: the value at
// rank ceil(0.95 n) of the points sorted low to high, so a window's p95 is one of its own minute
// means and no value is interpolated. An empty window has no p95 and gives 0.
func cloudsqlP95(points []cloudsqlPoint) float64 {
	if len(points) == 0 {
		return 0
	}
	values := make([]float64, len(points))
	for i, p := range points {
		values[i] = p.Value
	}
	slices.Sort(values)
	return nearestRank(values, 0.95)
}

func runCloudSQLCPU(args []string) error { return cloudSQLCPUCommand(args, googleTokenSource) }

// readCloudSQLCPUForWindow reads the instance's CPU, memory and memory-quota series over [ws, we)
// from Cloud Monitoring and summarizes them into a cloudsqlCPUFile; the body loadgen cloudsql-cpu
// and the judge's -job CPU read share. An empty CPU or memory series is refused by name.
func readCloudSQLCPUForWindow(ctx context.Context, api string, tokens oauth2.TokenSource, project, instance string, vcpus float64, ws, we time.Time) (cloudsqlCPUFile, error) {
	databaseID := cloudsqlDatabaseID(project, instance)
	points, err := readCloudSQLSeries(ctx, shortClient, api, tokens, project, cloudsqlCPUMetric, cloudsqlAlignMean, databaseID, ws, we)
	if err != nil {
		return cloudsqlCPUFile{}, err
	}
	if len(points) == 0 {
		return cloudsqlCPUFile{}, errNoCloudSQLSample(cloudsqlCPUMetric, databaseID, ws, we)
	}
	memory, err := readCloudSQLSeries(ctx, shortClient, api, tokens, project, cloudsqlMemoryMetric, cloudsqlAlignMean, databaseID, ws, we)
	if err != nil {
		return cloudsqlCPUFile{}, err
	}
	if len(memory) == 0 {
		return cloudsqlCPUFile{}, errNoCloudSQLSample(cloudsqlMemoryMetric, databaseID, ws, we)
	}
	quota, err := readCloudSQLSeries(ctx, shortClient, api, tokens, project, cloudsqlMemoryQuotaMetric, cloudsqlAlignMean, databaseID, ws, we)
	if err != nil {
		return cloudsqlCPUFile{}, err
	}
	return summarizeCloudSQLCPU(project, instance, ws, we, vcpus, points, memory, quota), nil
}

// cloudsqlIOFile is a step's cloudsql-io.json: the instance's disk reads and writes over the window,
// its memory as the CPU read gave it and its memory's components, and its data cache. A reading
// with no sample is null, never 0.
type cloudsqlIOFile struct {
	Project          string                   `json:"project"`
	Instance         string                   `json:"instance"`
	DatabaseID       string                   `json:"database_id"`
	WindowStart      time.Time                `json:"window_start"`
	WindowEnd        time.Time                `json:"window_end"`
	AlignmentPeriodS float64                  `json:"alignment_period_s"`
	ReadOps          cloudsqlRate             `json:"read_ops"`
	ReadBytes        cloudsqlRate             `json:"read_bytes"`
	WriteOps         cloudsqlRate             `json:"write_ops"`
	WriteBytes       cloudsqlRate             `json:"write_bytes"`
	Memory           cloudsqlIOMemory         `json:"memory"`
	MemoryComponents cloudsqlMemoryComponents `json:"memory_components"`
	DataCache        cloudsqlDataCache        `json:"data_cache"`
}

// cloudsqlRate is a DELTA count's window: each minute's delta, their total, and their mean, the
// nearest-rank p95 of its minutes and its highest minute as a rate a second.
type cloudsqlRate struct {
	Metric    string               `json:"metric"`
	Samples   int                  `json:"samples"`
	Total     float64              `json:"total"`
	PerSMean  *float64             `json:"per_s_mean"`
	PerSP95   *float64             `json:"per_s_p95_1m"`
	PerSMax1m *float64             `json:"per_s_max_1m"`
	Points    []cloudsqlDeltaPoint `json:"points"`
}

// cloudsqlMemoryComponents is the memory's components over the window, each a share of the
// instance's memory in percent, by Cloud Monitoring's component label.
type cloudsqlMemoryComponents struct {
	Metric     string                    `json:"metric"`
	Components []cloudsqlMemoryComponent `json:"components"`
}

// cloudsqlMemoryComponent is one component's minutes, their mean and their highest, in percent.
type cloudsqlMemoryComponent struct {
	Component string               `json:"component"`
	MeanPct   float64              `json:"mean_pct"`
	MaxPct    float64              `json:"max_pct"`
	Points    []cloudsqlGaugePoint `json:"points"`
}

// cloudsqlGaugePoint is one minute's value of a gauge, or of a ratio of two counts.
type cloudsqlGaugePoint struct {
	At    time.Time `json:"at"`
	Value float64   `json:"value"`
}

// cloudsqlDeltaPoint is one minute's delta of a count.
type cloudsqlDeltaPoint struct {
	At    time.Time `json:"at"`
	Delta float64   `json:"delta"`
}

// cloudsqlIOMemory is the instance's highest total memory use over the window and its RAM, from the
// CPU read's series (cloudsqlCPUFile), the quota null where that series answered nothing.
type cloudsqlIOMemory struct {
	Metric             string   `json:"metric"`
	QuotaMetric        string   `json:"quota_metric"`
	TotalUsageMaxBytes float64  `json:"total_usage_max_bytes"`
	QuotaBytes         *float64 `json:"quota_bytes"`
}

// cloudsqlDataCache is the data cache over the window: its highest use, its quota, and its hit
// ratio, the Postgres data cache's hits over its hits and misses, each beside its minutes. Absent
// says why an instance has no data cache reading, every value then null; HitRatio is null too
// where no read reached it, and a minute no read reached has no hit ratio.
type cloudsqlDataCache struct {
	Absent           string               `json:"absent,omitempty"`
	BytesUsedMetric  string               `json:"bytes_used_metric"`
	QuotaMetric      string               `json:"quota_metric"`
	HitsMetric       string               `json:"hits_metric"`
	MissesMetric     string               `json:"misses_metric"`
	BytesUsedSamples int                  `json:"bytes_used_samples"`
	BytesUsedMax     *float64             `json:"bytes_used_max"`
	QuotaBytes       *float64             `json:"quota_bytes"`
	Hits             *float64             `json:"hits"`
	Misses           *float64             `json:"misses"`
	HitRatio         *float64             `json:"hit_ratio"`
	BytesUsedPoints  []cloudsqlGaugePoint `json:"bytes_used_points"`
	HitRatioPoints   []cloudsqlGaugePoint `json:"hit_ratio_points"`
}

// readCloudSQLIOForWindow reads the instance's disk reads and writes, its bytes read and written,
// its memory's components and its data cache over [ws, we) from Cloud Monitoring, beside cpu, the
// CPU read of the same window, whose memory it carries. An instance whose data cache quota has no
// point above 0 has no data cache, and its cache's other series are not read.
func readCloudSQLIOForWindow(ctx context.Context, api string, tokens oauth2.TokenSource, project, instance string, ws, we time.Time, cpu cloudsqlCPUFile) (cloudsqlIOFile, error) {
	databaseID := cloudsqlDatabaseID(project, instance)
	read := func(metric, aligner string) ([]cloudsqlPoint, error) {
		return readCloudSQLSeries(ctx, shortClient, api, tokens, project, metric, aligner, databaseID, ws, we)
	}
	f := cloudsqlIOFile{
		Project: project, Instance: instance, DatabaseID: databaseID, WindowStart: ws, WindowEnd: we,
		AlignmentPeriodS: cloudsqlAlignment.Seconds(),
		Memory: cloudsqlIOMemory{Metric: cloudsqlMemoryMetric, QuotaMetric: cloudsqlMemoryQuotaMetric,
			TotalUsageMaxBytes: cpu.MemoryBytesMax, QuotaBytes: cpu.MemoryLimitBytes},
		MemoryComponents: cloudsqlMemoryComponents{Metric: cloudsqlMemoryComponentsMetric, Components: []cloudsqlMemoryComponent{}},
		DataCache: cloudsqlDataCache{BytesUsedMetric: cloudsqlDataCacheUsedMetric, QuotaMetric: cloudsqlDataCacheQuotaMetric,
			HitsMetric: cloudsqlDataCacheHitsMetric, MissesMetric: cloudsqlDataCacheMissesMetric},
	}
	for _, r := range []struct {
		metric string
		into   *cloudsqlRate
	}{
		{cloudsqlDiskReadOpsMetric, &f.ReadOps}, {cloudsqlDiskReadBytesMetric, &f.ReadBytes},
		{cloudsqlDiskWriteOpsMetric, &f.WriteOps}, {cloudsqlDiskWriteBytesMetric, &f.WriteBytes},
	} {
		points, err := read(r.metric, cloudsqlAlignSum)
		if err != nil {
			return cloudsqlIOFile{}, err
		}
		*r.into = cloudsqlRateOf(r.metric, points)
	}
	components, err := readCloudSQLSeriesBy(ctx, shortClient, api, tokens, project, cloudsqlMemoryComponentsMetric, cloudsqlAlignMean, databaseID, cloudsqlMemoryComponentLabel, ws, we)
	if err != nil {
		return cloudsqlIOFile{}, err
	}
	for _, name := range sortedKeys(components) {
		points := components[name]
		c := cloudsqlMemoryComponent{Component: name, Points: gaugePoints(points)}
		for _, p := range points {
			c.MeanPct += p.Value / float64(len(points))
			c.MaxPct = max(c.MaxPct, p.Value)
		}
		f.MemoryComponents.Components = append(f.MemoryComponents.Components, c)
	}

	quota, err := read(cloudsqlDataCacheQuotaMetric, cloudsqlAlignMean)
	if err != nil {
		return cloudsqlIOFile{}, err
	}
	q, ok := maxOfPoints(quota)
	if !ok || q <= 0 {
		f.DataCache.Absent = fmt.Sprintf("the instance has no data cache: Cloud Monitoring holds no point of %s above 0 for %s in the window, and the data cache is Cloud SQL Enterprise Plus's",
			cloudsqlDataCacheQuotaMetric, databaseID)
		return f, nil
	}
	f.DataCache.QuotaBytes = new(q)
	used, err := read(cloudsqlDataCacheUsedMetric, cloudsqlAlignMean)
	if err != nil {
		return cloudsqlIOFile{}, err
	}
	f.DataCache.BytesUsedSamples, f.DataCache.BytesUsedPoints = len(used), gaugePoints(used)
	if u, ok := maxOfPoints(used); ok {
		f.DataCache.BytesUsedMax = new(u)
	}
	hits, err := read(cloudsqlDataCacheHitsMetric, cloudsqlAlignSum)
	if err != nil {
		return cloudsqlIOFile{}, err
	}
	misses, err := read(cloudsqlDataCacheMissesMetric, cloudsqlAlignSum)
	if err != nil {
		return cloudsqlIOFile{}, err
	}
	if len(hits) > 0 || len(misses) > 0 {
		h, m := sumCloudSQLPoints(hits), sumCloudSQLPoints(misses)
		f.DataCache.Hits, f.DataCache.Misses = new(h), new(m)
		if h+m > 0 {
			f.DataCache.HitRatio = new(h / (h + m))
		}
	}
	f.DataCache.HitRatioPoints = hitRatioPoints(hits, misses)
	return f, nil
}

// gaugePoints are points as the file writes them.
func gaugePoints(points []cloudsqlPoint) []cloudsqlGaugePoint {
	out := make([]cloudsqlGaugePoint, 0, len(points))
	for _, p := range points {
		out = append(out, cloudsqlGaugePoint{At: p.At, Value: p.Value})
	}
	return out
}

// hitRatioPoints are each minute's hits over its hits and misses, oldest first; a minute no read
// reached has no ratio and is left out.
func hitRatioPoints(hits, misses []cloudsqlPoint) []cloudsqlGaugePoint {
	type counts struct{ hits, misses float64 }
	by := map[time.Time]*counts{}
	add := func(points []cloudsqlPoint, hit bool) {
		for _, p := range points {
			c := by[p.At]
			if c == nil {
				c = &counts{}
				by[p.At] = c
			}
			if hit {
				c.hits += p.Value
			} else {
				c.misses += p.Value
			}
		}
	}
	add(hits, true)
	add(misses, false)
	out := []cloudsqlGaugePoint{}
	for _, at := range slices.SortedFunc(maps.Keys(by), time.Time.Compare) {
		if c := by[at]; c.hits+c.misses > 0 {
			out = append(out, cloudsqlGaugePoint{At: at, Value: c.hits / (c.hits + c.misses)})
		}
	}
	return out
}

// cloudsqlRateOf is a DELTA count's window from its minute points, summed in each minute.
func cloudsqlRateOf(metric string, points []cloudsqlPoint) cloudsqlRate {
	r := cloudsqlRate{Metric: metric, Samples: len(points), Points: make([]cloudsqlDeltaPoint, 0, len(points))}
	if len(points) == 0 {
		return r
	}
	highest := points[0].Value
	for _, p := range points {
		r.Total += p.Value
		highest = max(highest, p.Value)
		r.Points = append(r.Points, cloudsqlDeltaPoint{At: p.At, Delta: p.Value})
	}
	period := cloudsqlAlignment.Seconds()
	r.PerSMean, r.PerSMax1m = new(r.Total/float64(len(points))/period), new(highest/period)
	r.PerSP95 = new(cloudsqlP95(points) / period)
	return r
}

func maxOfPoints(points []cloudsqlPoint) (float64, bool) {
	if len(points) == 0 {
		return 0, false
	}
	highest := points[0].Value
	for _, p := range points[1:] {
		highest = max(highest, p.Value)
	}
	return highest, true
}

// cloudSQLCPUCommand is loadgen cloudsql-cpu with where its access tokens come from: the command
// takes them from googleTokenSource, a test from a static source.
func cloudSQLCPUCommand(args []string, tokenSource func(context.Context) (oauth2.TokenSource, error)) error {
	fs := newCommandFlagSet("cloudsql-cpu", "", "")
	step := fs.String("step", "", "the step directory whose meta.json gives the window (required)")
	project := fs.String("project", "", "the Google project the instance lives in (required)")
	instance := fs.String("instance", "", "the Cloud SQL instance's name, which resource.labels.database_id carries as <project>:<instance> (required)")
	out := fs.String("out", "", "where the JSON is written (default <step>/cloudsql-cpu.json)")
	vcpus := fs.Float64("vcpus", cloudsqlDefaultVCPUs, "the instance's vCPUs, which the utilization fraction is of (production's db-custom-32-212992 has 32)")
	api := fs.String("api", cloudsqlMonitoringBase, "Cloud Monitoring's base URL, for a test server")
	fs.Usage = func() {
		_, _ = fmt.Fprintln(fs.Output(), "usage: loadgen cloudsql-cpu -step <step dir> -project <project> -instance <name> [-out <file>] [-vcpus <n>]")
		_, _ = fmt.Fprintln(fs.Output(), "Reads "+cloudsqlCPUMetric+" and "+cloudsqlMemoryMetric+" over the step's")
		_, _ = fmt.Fprintf(fs.Output(), "window, aligned to %s, as this process's Google identity (Application Default Credentials),\n", cloudsqlAlignment)
		_, _ = fmt.Fprintln(fs.Output(), "and writes their means and every sample as cloudsql-cpu.json.")
		fs.PrintDefaults()
	}
	if err := parseCommandFlags(fs, args); err != nil {
		return err
	}
	switch {
	case fs.NArg() > 0:
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	case *step == "":
		return errors.New("-step is required: the step directory whose meta.json gives the window")
	case *project == "":
		return errors.New("-project is required: the Google project the Cloud SQL instance lives in")
	case *instance == "":
		return errors.New("-instance is required: the Cloud SQL instance's name")
	case *vcpus <= 0:
		return fmt.Errorf("-vcpus must be above 0, not %g", *vcpus)
	case *api == "":
		return errors.New("-api is required: Cloud Monitoring's base URL")
	}
	if *out == "" {
		*out = filepath.Join(*step, cloudsqlCPUFileName)
	}
	ws, we, _, err := readStepWindow(*step)
	if err != nil {
		return err
	}
	ctx := context.Background()
	tokens, err := tokenSource(ctx)
	if err != nil {
		return err
	}
	databaseID := cloudsqlDatabaseID(*project, *instance)
	f, err := readCloudSQLCPUForWindow(ctx, *api, tokens, *project, *instance, *vcpus, ws, we)
	if err != nil {
		return err
	}
	if err := writeIndentedJSON(*out, f); err != nil {
		return err
	}
	newLogger("cloudsql-cpu").Printf("wrote %s: %d samples of %s, mean %.3f of %g vCPUs (%.2f cores), peak %.2f cores; memory mean %.0f MiB over %d samples",
		*out, f.Samples, databaseID, f.UtilizationMean, f.LimitCores, f.CoresMean, f.CoresPeak60s, mib(f.MemoryBytesMean), f.MemorySamples)
	return nil
}
