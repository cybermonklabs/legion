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

	"github.com/sjawhar/envoy/clock"
	"golang.org/x/oauth2"
	"golang.org/x/oauth2/google"
)

const cloudsqlCPUMetric = "cloudsql.googleapis.com/database/cpu/utilization"

const cloudsqlMemoryMetric = "cloudsql.googleapis.com/database/memory/total_usage"

const cloudsqlMemoryQuotaMetric = "cloudsql.googleapis.com/database/memory/quota"

const (
	cloudsqlDiskReadBytesMetric    = "cloudsql.googleapis.com/database/disk/read_bytes_count"
	cloudsqlDiskWriteBytesMetric   = "cloudsql.googleapis.com/database/disk/write_bytes_count"
	cloudsqlSentBytesMetric        = "cloudsql.googleapis.com/database/network/sent_bytes_count"
	cloudsqlSentBytesLabel         = "destination"
	cloudsqlMemoryComponentsMetric = "cloudsql.googleapis.com/database/memory/components"
	cloudsqlMemoryComponentLabel   = "component"
	cloudsqlDataCacheUsedMetric    = "cloudsql.googleapis.com/database/data_cache/bytes_used"
	cloudsqlDataCacheQuotaMetric   = "cloudsql.googleapis.com/database/data_cache/quota"
	cloudsqlDataCacheHitsMetric    = "cloudsql.googleapis.com/database/postgresql/data_cache/hit_count"
	cloudsqlDataCacheMissesMetric  = "cloudsql.googleapis.com/database/postgresql/data_cache/miss_count"
)

const cloudsqlAlignment = 60 * time.Second

const (
	cloudsqlAlignMean = "ALIGN_MEAN"
	cloudsqlAlignSum  = "ALIGN_SUM"
)

const cloudsqlIOFileName = "cloudsql-io.json"

const cloudsqlMonitoringBase = "https://monitoring.googleapis.com"

const googleCloudScope = "https://www.googleapis.com/auth/cloud-platform"

func googleTokenSource(ctx context.Context) (oauth2.TokenSource, error) {
	ts, err := google.DefaultTokenSource(ctx, googleCloudScope)
	if err != nil {
		return nil, fmt.Errorf("this process has no Google identity (Application Default Credentials): %w", err)
	}
	return ts, nil
}

const cloudsqlDefaultVCPUs = 32.0

const cloudsqlPageMax = 32

type cloudsqlCPUFile struct {
	Source                string                `json:"source,omitempty"`
	Project               string                `json:"project"`
	Instance              string                `json:"instance"`
	DatabaseID            string                `json:"database_id"`
	Metric                string                `json:"metric"`
	WindowStart           time.Time             `json:"window_start"`
	WindowEnd             time.Time             `json:"window_end"`
	WindowS               float64               `json:"window_s"`
	AlignmentPeriodS      float64               `json:"alignment_period_s"`
	Samples               int                   `json:"samples"`
	UtilizationMean       float64               `json:"utilization_mean"`
	UtilizationP95        float64               `json:"utilization_p95_1m"`
	UtilizationMax        float64               `json:"utilization_max"`
	LimitCores            float64               `json:"limit_cores"`
	CoresMean             float64               `json:"cores_mean"`
	CoresPeak60s          float64               `json:"cores_peak_60s"`
	Points                []cloudsqlCPUPoint    `json:"points"`
	MemoryMetric          string                `json:"memory_metric"`
	MemorySamples         int                   `json:"memory_samples"`
	MemoryBytesMean       float64               `json:"memory_bytes_mean"`
	MemoryBytesMax        float64               `json:"memory_bytes_max"`
	MemoryLimitBytes      *float64              `json:"memory_limit_bytes"`
	MemoryUtilizationMean *float64              `json:"memory_utilization_mean"`
	MemoryPoints          []cloudsqlMemoryPoint `json:"memory_points"`
}

type cloudsqlCPUPoint struct {
	At          time.Time `json:"at"`
	Utilization float64   `json:"utilization"`
	Cores       float64   `json:"cores"`
}

type cloudsqlMemoryPoint struct {
	At    time.Time `json:"at"`
	Bytes float64   `json:"bytes"`
}

type cloudsqlPoint struct {
	At    time.Time
	Value float64
}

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

type cloudsqlValue struct {
	DoubleValue *float64 `json:"doubleValue"`
	Int64Value  *string  `json:"int64Value"`
}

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

func cloudsqlDatabaseID(project, instance string) string { return project + ":" + instance }

func cloudsqlFilter(metric, databaseID string) string {
	return fmt.Sprintf("metric.type=%q AND resource.labels.database_id=%q", metric, databaseID)
}

func cloudsqlBearer(tokens oauth2.TokenSource) (string, error) {
	token, err := tokens.Token()
	if err != nil {
		return "", fmt.Errorf("%w: %w", errNoAccessToken, err)
	}
	if token.AccessToken == "" {
		return "", errors.New("this process's Google identity gave a token that carries no access token")
	}
	return token.Type() + " " + token.AccessToken, nil
}

func readCloudSQLSeries(ctx context.Context, client *http.Client, base string, tokens oauth2.TokenSource, project, metric, aligner, databaseID string, ws, we time.Time) ([]cloudsqlPoint, error) {
	series, err := readCloudSQLSeriesBy(ctx, client, base, tokens, project, metric, aligner, databaseID, "", ws, we)
	return series[""], err
}

// readCloudSQLSeriesBy reads a metric's series by one of its labels, aligned to the minute by aligner, or, with
// none, as the instance's samples stand.
func readCloudSQLSeriesBy(ctx context.Context, client *http.Client, base string, tokens oauth2.TokenSource, project, metric, aligner, databaseID, label string, ws, we time.Time) (map[string][]cloudsqlPoint, error) {
	endpoint := strings.TrimSuffix(base, "/") + "/v3/projects/" + url.PathEscape(project) + "/timeSeries"
	points := map[string][]cloudsqlPoint{}
	pageToken := ""
	for page := 1; ; page++ {
		q := url.Values{}
		q.Set("filter", cloudsqlFilter(metric, databaseID))
		q.Set("interval.startTime", ws.UTC().Format(time.RFC3339))
		q.Set("interval.endTime", we.UTC().Format(time.RFC3339))
		if aligner != "" {
			q.Set("aggregation.alignmentPeriod", promDuration(cloudsqlAlignment))
			q.Set("aggregation.perSeriesAligner", aligner)
		}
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
			return nil, fmt.Errorf("%w: the read of %s for %s failed: %w", errMonitoringDown, metric, databaseID, err)
		}
		b, readErr := io.ReadAll(io.LimitReader(resp.Body, 1<<22))
		resp.Body.Close()
		if readErr != nil {
			return nil, fmt.Errorf("%w: the read of %s for %s failed: %w", errMonitoringDown, metric, databaseID, readErr)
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
			return nil, monitoringStatus(resp.StatusCode, fmt.Errorf("the read of %s for %s was answered %d by Cloud Monitoring: %s",
				metric, databaseID, resp.StatusCode, trunc(b)))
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

// errMonitoringLate is a read of a window that Cloud Monitoring holds in part: a sample of Query Insights
// ends some seconds past the full minute, and Google holds each sample some minutes later.
// errMonitoringDown is a read that Cloud Monitoring did not answer, and may answer when asked again.
var (
	errMonitoringLate = errors.New("Cloud Monitoring holds the window in part")
	errMonitoringDown = errors.New("Cloud Monitoring did not answer")
	errNoAccessToken  = errors.New("this process's Google identity gave no access token")
)

const cloudsqlCPUFileName = "cloudsql-cpu.json"

const (
	monitoringPoll = 20 * time.Second
	monitoringWait = 10 * time.Minute
)

func monitoringStatus(status int, err error) error {
	if status == http.StatusTooManyRequests || status >= http.StatusInternalServerError {
		return fmt.Errorf("%w: %w", errMonitoringDown, err)
	}
	return err
}

// readMonitoring reads again while the read is late, until monitoringWait past the window's end, and
// while Cloud Monitoring or the identity does not answer, until monitoringWait past the first try.
func readMonitoring(ctx context.Context, c clock.Clock, windowEnd time.Time, read func() error) error {
	late, down := windowEnd.Add(monitoringWait), c.Now().Add(monitoringWait)
	for {
		err := read()
		again := errors.Is(err, errMonitoringLate) && c.Now().Before(late) ||
			(errors.Is(err, errMonitoringDown) || errors.Is(err, errNoAccessToken)) && c.Now().Before(down)
		if !again || !sleepUntilOn(ctx, c, c.Now().Add(monitoringPoll)) {
			return err
		}
	}
}

func errNoCloudSQLSample(metric, databaseID string, ws, we time.Time) error {
	return fmt.Errorf("%w: no sample of %s for %s from %s to %s: a window with no sample is not 0",
		errMonitoringLate, metric, databaseID, ws.UTC().Format(time.RFC3339), we.UTC().Format(time.RFC3339))
}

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
	SentBytes        cloudsqlRate             `json:"sent_bytes"`
	Memory           cloudsqlIOMemory         `json:"memory"`
	MemoryComponents cloudsqlMemoryComponents `json:"memory_components"`
	DataCache        cloudsqlDataCache        `json:"data_cache"`
}

type cloudsqlRate struct {
	Metric    string               `json:"metric"`
	Samples   int                  `json:"samples"`
	Total     float64              `json:"total"`
	PerSMean  *float64             `json:"per_s_mean"`
	PerSP95   *float64             `json:"per_s_p95_1m"`
	PerSMax1m *float64             `json:"per_s_max_1m"`
	Points    []cloudsqlDeltaPoint `json:"points"`
}

type cloudsqlMemoryComponents struct {
	Metric     string                    `json:"metric"`
	Components []cloudsqlMemoryComponent `json:"components"`
}

type cloudsqlMemoryComponent struct {
	Component string               `json:"component"`
	MeanPct   float64              `json:"mean_pct"`
	MaxPct    float64              `json:"max_pct"`
	Points    []cloudsqlGaugePoint `json:"points"`
}

type cloudsqlGaugePoint struct {
	At    time.Time `json:"at"`
	Value float64   `json:"value"`
}

type cloudsqlDeltaPoint struct {
	At    time.Time `json:"at"`
	Delta float64   `json:"delta"`
}

type cloudsqlIOMemory struct {
	Metric             string   `json:"metric"`
	QuotaMetric        string   `json:"quota_metric"`
	TotalUsageMaxBytes float64  `json:"total_usage_max_bytes"`
	QuotaBytes         *float64 `json:"quota_bytes"`
}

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
	sent, err := readCloudSQLSeriesBy(ctx, shortClient, api, tokens, project, cloudsqlSentBytesMetric, cloudsqlAlignSum, databaseID, cloudsqlSentBytesLabel, ws, we)
	if err != nil {
		return cloudsqlIOFile{}, err
	}
	f.SentBytes = cloudsqlRateOf(cloudsqlSentBytesMetric, sumCloudSQLSeries(sent))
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

func sumCloudSQLSeries(series map[string][]cloudsqlPoint) []cloudsqlPoint {
	by := map[time.Time]float64{}
	for _, points := range series {
		for _, p := range points {
			by[p.At] += p.Value
		}
	}
	out := make([]cloudsqlPoint, 0, len(by))
	for _, at := range slices.SortedFunc(maps.Keys(by), time.Time.Compare) {
		out = append(out, cloudsqlPoint{At: at, Value: by[at]})
	}
	return out
}

func gaugePoints(points []cloudsqlPoint) []cloudsqlGaugePoint {
	out := make([]cloudsqlGaugePoint, 0, len(points))
	for _, p := range points {
		out = append(out, cloudsqlGaugePoint{At: p.At, Value: p.Value})
	}
	return out
}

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
