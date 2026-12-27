package dbgauge

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// The four Cloud Monitoring metrics the Cloud SQL gauge reads for its instance, each a gauge Cloud
// SQL writes every 60 s (https://cloud.google.com/monitoring/api/metrics_gcp_c, cloudsql):
// utilization is the fraction of the reserved cores in use, reserved_cores how many cores the
// instance had then, bytes_used the data disk in use, and quota the data disk's size.
const (
	cpuUtilizationMetric = "cloudsql.googleapis.com/database/cpu/utilization"
	reservedCoresMetric  = "cloudsql.googleapis.com/database/cpu/reserved_cores"
	diskUsedMetric       = "cloudsql.googleapis.com/database/disk/bytes_used"
	diskQuotaMetric      = "cloudsql.googleapis.com/database/disk/quota"
)

const (
	defaultMonitoringBase = "https://monitoring.googleapis.com"
	defaultAdminBase      = "https://sqladmin.googleapis.com"
	// defaultTokenURL is the metadata server's access token for the Google identity the process
	// runs as: a pod's Workload Identity, or a VM's service account. The read carries the
	// Metadata-Flavor: Google header the metadata server requires.
	defaultTokenURL = "http://metadata.google.internal/computeMetadata/v1/instance/service-accounts/default/token"

	// diskWindow is how far back the disk reads reach for their newest point: the series are
	// written every 60 s, so ten minutes holds several points and tolerates a late write.
	diskWindow = 10 * time.Minute
	// alignment is each read's alignment period: 60 s, the period Cloud SQL writes these metrics
	// at, so one aligned point stands for one written sample and no point is invented.
	alignment = 60 * time.Second
	// servicePageSize is timeSeries.list's pageSize in service: it counts points in the default
	// FULL view, so one page holds a whole window.
	servicePageSize = 1000
	// CapturePageSize is the pageSize `envoy-dispatch database-gauge --capture` reads with, so that
	// each 15-point CPU series comes back in two pages and a capture shows the paging.
	CapturePageSize = 10
	// pageMax is how many pages one series may take: a window is at most a few dozen points, so a
	// longer walk is a paging loop, not a window.
	pageMax = 32
	// requestTimeout bounds each request of a read when the gauge has no client of its own.
	requestTimeout = 30 * time.Second
	// bodyLimit is the most of one answer a read takes.
	bodyLimit = 1 << 22
	// autoResizeCeilingGB is the disk automatic storage increase may grow to when the instance sets
	// no limit (storageAutoResizeLimit 0): Cloud SQL's largest disk for a dedicated-core instance,
	// 64 TB (https://cloud.google.com/sql/docs/quotas, "Storage limits").
	autoResizeCeilingGB = 65536
)

// CloudSQL reads one Cloud SQL instance's disk and CPU from Cloud Monitoring and the Cloud SQL
// Admin API, with the access token of the identity the process runs as. Its reads need
// monitoring.timeSeries.list on the instance's project and cloudsql.instances.get on the instance.
type CloudSQL struct {
	Project, Region, Instance           string
	Client                              *http.Client // nil: a client whose requests end after 30 s
	MonitoringBase, AdminBase, TokenURL string       // production endpoints when empty
	PageSize                            int          // timeSeries.list pageSize; 0 = 1000; --capture uses 10
	Now                                 func() time.Time
}

// connectionNameRule is a Cloud SQL instance's connection name, <project>:<region>:<instance>, as
// infra/gcp's connectionNameRule reads one: a project id (a lowercase letter, then 4 to 28
// lowercase letters, digits or hyphens, and a lowercase letter or digit), which a domain-scoped
// project prefixes with its domain (example.com:example-project); a region (us-central1); and the
// instance's name (a lowercase letter, then at most 97 lowercase letters, digits or hyphens, ending
// in a letter or digit).
var connectionNameRule = regexp.MustCompile(`^(?:[a-z0-9](?:[-a-z0-9]*[a-z0-9])?(?:\.[a-z0-9](?:[-a-z0-9]*[a-z0-9])?)+:)?[a-z][-a-z0-9]{4,28}[a-z0-9]:[a-z]+-[a-z]+[0-9]+:[a-z](?:[-a-z0-9]{0,96}[a-z0-9])?$`)

// ParseConnectionName is the gauge of the instance a connection name names, with production
// endpoints.
func ParseConnectionName(name string) (CloudSQL, error) {
	if !connectionNameRule.MatchString(name) {
		return CloudSQL{}, fmt.Errorf("%q is not a Cloud SQL connection name, <project>:<region>:<instance> in lowercase", name)
	}
	instanceAt := strings.LastIndexByte(name, ':')
	regionAt := strings.LastIndexByte(name[:instanceAt], ':')
	return CloudSQL{Project: name[:regionAt], Region: name[regionAt+1 : instanceAt], Instance: name[instanceAt+1:]}, nil
}

// ConnectionName is the instance's connection name, <project>:<region>:<instance>.
func (g CloudSQL) ConnectionName() string { return g.Project + ":" + g.Region + ":" + g.Instance }

// databaseID is the database_id label of the instance's monitored resource, <project>:<instance>.
func (g CloudSQL) databaseID() string { return g.Project + ":" + g.Instance }

// Read reads the instance once. Every failure is an error that names the read, never a zero.
func (g CloudSQL) Read(ctx context.Context) (Reading, error) {
	return g.read(ctx, nil)
}

// CaptureRecordFile is the file of a capture directory that says what was read and when.
const CaptureRecordFile = "capture.json"

// CaptureRecord is a capture directory's capture.json: the instance, the time the read's windows
// end at, the pageSize it read with, and each request it sent with the status and the file of its
// answer, in the order it sent them. The access token's request is not recorded, and its answer is
// never written.
type CaptureRecord struct {
	ConnectionName string            `json:"connection_name"`
	CapturedAt     time.Time         `json:"captured_at"`
	PageSize       int               `json:"page_size"`
	Requests       []CapturedRequest `json:"requests"`
}

// CapturedRequest is one request of a capture and its answer.
type CapturedRequest struct {
	Method string     `json:"method"`
	Path   string     `json:"path"`
	Query  url.Values `json:"query,omitempty"`
	Status int        `json:"status"`
	File   string     `json:"file"`
}

// Capture reads the instance as Read does, writes every answer as it came, a failed one included,
// into dir with capture.json, and returns the reading those same answers give, so a person can
// read the reading's values from the files. dir must be empty or absent; no file is overwritten.
func (g CloudSQL) Capture(ctx context.Context, dir string) (Reading, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return Reading{}, fmt.Errorf("make the capture directory: %w", err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return Reading{}, fmt.Errorf("read the capture directory: %w", err)
	}
	if len(entries) != 0 {
		return Reading{}, fmt.Errorf("the capture directory %s is not empty; a capture never overwrites one", dir)
	}
	rec := &recorder{dir: dir, record: CaptureRecord{ConnectionName: g.ConnectionName(), PageSize: g.pageSize()}}
	reading, readErr := g.read(ctx, rec)
	return reading, errors.Join(readErr, rec.close())
}

// recorder keeps a capture's answers.
type recorder struct {
	dir    string
	record CaptureRecord
	err    error
}

// keep writes one answer under name and records its request, the first failure kept for close.
func (r *recorder) keep(name string, req *http.Request, status int, body []byte) {
	if r == nil || r.err != nil {
		return
	}
	file, err := os.OpenFile(filepath.Join(r.dir, name), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err == nil {
		_, err = file.Write(body)
		err = errors.Join(err, file.Close())
	}
	if err != nil {
		r.err = fmt.Errorf("write the capture's %s: %w", name, err)
		return
	}
	query := req.URL.Query()
	if len(query) == 0 {
		query = nil
	}
	r.record.Requests = append(r.record.Requests, CapturedRequest{Method: req.Method, Path: req.URL.Path, Query: query, Status: status, File: name})
}

// close writes capture.json.
func (r *recorder) close() error {
	if r.err != nil {
		return r.err
	}
	var data bytes.Buffer
	encoder := json.NewEncoder(&data)
	encoder.SetEscapeHTML(false)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(r.record); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(r.dir, CaptureRecordFile), data.Bytes(), 0o600); err != nil {
		return fmt.Errorf("write the capture's %s: %w", CaptureRecordFile, err)
	}
	return nil
}

func (g CloudSQL) client() *http.Client {
	if g.Client != nil {
		return g.Client
	}
	return &http.Client{Timeout: requestTimeout}
}

func (g CloudSQL) pageSize() int {
	if g.PageSize > 0 {
		return g.PageSize
	}
	return servicePageSize
}

func orDefault(value, fallback string) string {
	if value != "" {
		return strings.TrimSuffix(value, "/")
	}
	return fallback
}

// read is one reading: the token, the Admin API's instance, the window's CPU series and the disk
// series' newest points, each answer kept by rec when it is not nil.
func (g CloudSQL) read(ctx context.Context, rec *recorder) (Reading, error) {
	now := time.Now
	if g.Now != nil {
		now = g.Now
	}
	end := now().UTC().Truncate(time.Second)
	if rec != nil {
		rec.record.CapturedAt = end
	}
	client := g.client()
	token, err := g.token(ctx, client)
	if err != nil {
		return Reading{}, err
	}
	instance, err := g.instance(ctx, client, token, rec)
	if err != nil {
		return Reading{}, err
	}
	cores, err := tierCores(instance.Settings.Tier)
	if err != nil {
		return Reading{}, fmt.Errorf("the Cloud SQL Admin API's instance %s: %w", g.ConnectionName(), err)
	}
	if instance.Settings.DataDiskSizeGB <= 0 {
		return Reading{}, fmt.Errorf("the Cloud SQL Admin API's instance %s carries no settings.dataDiskSizeGb", g.ConnectionName())
	}
	cpuStart := end.Add(-Window)
	utilization, err := g.series(ctx, client, token, rec, cpuUtilizationMetric, cpuStart, end)
	if err != nil {
		return Reading{}, err
	}
	reserved, err := g.series(ctx, client, token, rec, reservedCoresMetric, cpuStart, end)
	if err != nil {
		return Reading{}, err
	}
	// Cloud SQL writes the two series apart, so the newest minute of utilization often has no
	// reserved_cores point yet (a capture read 14 utilization points against 13). A sample counts
	// only with its own minute's reserved cores: a neighbour's would be wrong across a resize, and
	// a sample left out is not a zero. NewestSample is then the newest sample that counted.
	reservedAt := make(map[time.Time]float64, len(reserved))
	for _, p := range reserved {
		reservedAt[p.At] = p.Value
	}
	samples := make([]Sample, 0, len(utilization))
	for _, u := range utilization {
		if reservedCores, ok := reservedAt[u.At]; ok {
			samples = append(samples, Sample{End: u.At, Utilization: u.Value, ReservedCores: reservedCores})
		}
	}
	busy, newest, err := Summarize(samples)
	if err != nil {
		return Reading{}, fmt.Errorf("no %s point of %s from %s to %s has its minute's %s point: %w",
			cpuUtilizationMetric, g.databaseID(), cpuStart.Format(time.RFC3339), end.Format(time.RFC3339), reservedCoresMetric, err)
	}
	diskStart := end.Add(-diskWindow)
	used, err := g.newest(ctx, client, token, rec, diskUsedMetric, diskStart, end)
	if err != nil {
		return Reading{}, err
	}
	quota, err := g.newest(ctx, client, token, rec, diskQuotaMetric, diskStart, end)
	if err != nil {
		return Reading{}, err
	}
	settingsBytes := instance.Settings.DataDiskSizeGB << 30
	provisioned, err := Provisioned(int64(math.Round(quota)), settingsBytes)
	if err != nil {
		return Reading{}, fmt.Errorf("%s of %s: %w", diskQuotaMetric, g.databaseID(), err)
	}
	return Reading{
		ProvisionedBytes: provisioned,
		FreeBytes:        provisioned - int64(math.Round(used)),
		ReserveBytes:     ReserveBytes(provisioned),
		GrowableBytes:    instance.growableBytes(),
		CurrentCores:     cores,
		BusyCores:        busy,
		NewestSample:     newest,
		ReadAt:           end,
	}, nil
}

// token is the access token of the identity the process runs as. It is never recorded.
func (g CloudSQL) token(ctx context.Context, client *http.Client) (string, error) {
	tokenURL := orDefault(g.TokenURL, defaultTokenURL)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, tokenURL, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Metadata-Flavor", "Google")
	resp, err := client.Do(req)
	if err != nil {
		return "", fmt.Errorf("the metadata server at %s gave no access token: %w", tokenURL, err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<16))
	if err != nil {
		return "", fmt.Errorf("the metadata server at %s gave no access token: %w", tokenURL, err)
	}
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("the metadata server at %s answered %d, so the gauge has no access token: %s", tokenURL, resp.StatusCode, excerpt(body))
	}
	var answer struct {
		AccessToken string `json:"access_token"`
	}
	if err := json.Unmarshal(body, &answer); err != nil || answer.AccessToken == "" {
		return "", fmt.Errorf("the metadata server's answer at %s carries no access_token", tokenURL)
	}
	return answer.AccessToken, nil
}

// get sends one GET with the token and returns its body; a status other than 200 is an error that
// names the read, its status and what the answer says. rec keeps the answer under name.
func get(ctx context.Context, client *http.Client, token, endpoint, name, read string, rec *recorder) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%s failed: %w", read, err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, bodyLimit))
	if err != nil {
		return nil, fmt.Errorf("%s failed: %w", read, err)
	}
	rec.keep(name, req, resp.StatusCode, body)
	switch resp.StatusCode {
	case http.StatusOK:
		return body, nil
	case http.StatusForbidden:
		return nil, fmt.Errorf("%s was answered 403: the gauge's identity lacks the permission it needs: %s", read, excerpt(body))
	case http.StatusNotFound:
		return nil, fmt.Errorf("%s was answered 404: no such project, instance or route: %s", read, excerpt(body))
	}
	return nil, fmt.Errorf("%s was answered %d: %s", read, resp.StatusCode, excerpt(body))
}

// adminInstance is the part of the Admin API's instance the gauge reads.
type adminInstance struct {
	Settings struct {
		Tier                   string `json:"tier"`
		DataDiskSizeGB         int64  `json:"dataDiskSizeGb,string"`
		StorageAutoResize      bool   `json:"storageAutoResize"`
		StorageAutoResizeLimit int64  `json:"storageAutoResizeLimit,string"`
	} `json:"settings"`
}

// instance is the Admin API's instance: projects.instances.get.
func (g CloudSQL) instance(ctx context.Context, client *http.Client, token string, rec *recorder) (adminInstance, error) {
	endpoint := orDefault(g.AdminBase, defaultAdminBase) + "/v1/projects/" + url.PathEscape(g.Project) + "/instances/" + url.PathEscape(g.Instance)
	read := fmt.Sprintf("the Cloud SQL Admin API's read of instance %s (cloudsql.instances.get)", g.ConnectionName())
	body, err := get(ctx, client, token, endpoint, "instance.json", read, rec)
	if err != nil {
		return adminInstance{}, err
	}
	var instance adminInstance
	if err := json.Unmarshal(body, &instance); err != nil {
		return adminInstance{}, fmt.Errorf("the answer to %s does not decode: %w", read, err)
	}
	return instance, nil
}

// growableBytes is what automatic storage increase could add to the disk later: nothing when it is
// off, else from the disk's size up to its limit, or up to Cloud SQL's largest disk with no limit.
func (instance adminInstance) growableBytes() int64 {
	if !instance.Settings.StorageAutoResize {
		return 0
	}
	limit := instance.Settings.StorageAutoResizeLimit
	if limit == 0 {
		limit = autoResizeCeilingGB
	}
	return max(limit-instance.Settings.DataDiskSizeGB, 0) << 30
}

// tierRule reads the cores of a tier: db-custom-<cpus>-<mib>, an N4 one's db-custom-N4-<cpus>-<mib>, or
// db-perf-optimized-N-<cpus>.
var tierRule = regexp.MustCompile(`^(?:db-custom-(?:N4-)?([1-9][0-9]*)-[1-9][0-9]*|db-perf-optimized-N-([1-9][0-9]*))$`)

// tierCores is the instance's current cores, which its tier names.
func tierCores(tier string) (float64, error) {
	match := tierRule.FindStringSubmatch(tier)
	if match == nil {
		return 0, fmt.Errorf("its tier %q names no core count the gauge reads (db-custom-<cpus>-<mib>, db-custom-N4-<cpus>-<mib>, db-perf-optimized-N-<cpus>)", tier)
	}
	cores, err := strconv.ParseFloat(match[1]+match[2], 64)
	if err != nil {
		return 0, fmt.Errorf("its tier %q: %w", tier, err)
	}
	return cores, nil
}

// point is one aligned point of a series: the end of its alignment period and its value.
type point struct {
	At    time.Time
	Value float64
}

// timeSeriesAnswer is the part of projects.timeSeries.list's answer the gauge reads. An aligned
// series carries doubleValue; an unaligned INT64 one int64Value, which protobuf's JSON writes as a
// string, so both are read.
type timeSeriesAnswer struct {
	TimeSeries []struct {
		Points []struct {
			Interval struct {
				EndTime time.Time `json:"endTime"`
			} `json:"interval"`
			Value struct {
				DoubleValue *float64 `json:"doubleValue"`
				Int64Value  *string  `json:"int64Value"`
			} `json:"value"`
		} `json:"points"`
	} `json:"timeSeries"`
	NextPageToken string `json:"nextPageToken"`
}

// series is the instance's aligned points of one metric from start to end, oldest first, through
// projects.timeSeries.list, following its pages.
func (g CloudSQL) series(ctx context.Context, client *http.Client, token string, rec *recorder, metric string, start, end time.Time) ([]point, error) {
	endpoint := orDefault(g.MonitoringBase, defaultMonitoringBase) + "/v3/projects/" + url.PathEscape(g.Project) + "/timeSeries"
	read := fmt.Sprintf("Cloud Monitoring's read of %s for %s (monitoring.timeSeries.list)", metric, g.databaseID())
	file := strings.ReplaceAll(strings.TrimPrefix(metric, "cloudsql.googleapis.com/database/"), "/", "-")
	var points []point
	pageToken := ""
	for page := 1; ; page++ {
		query := url.Values{}
		query.Set("filter", fmt.Sprintf("metric.type=%q AND resource.labels.database_id=%q", metric, g.databaseID()))
		query.Set("interval.startTime", start.Format(time.RFC3339))
		query.Set("interval.endTime", end.Format(time.RFC3339))
		query.Set("aggregation.alignmentPeriod", fmt.Sprintf("%ds", int(alignment.Seconds())))
		query.Set("aggregation.perSeriesAligner", "ALIGN_MEAN")
		query.Set("pageSize", strconv.Itoa(g.pageSize()))
		if pageToken != "" {
			query.Set("pageToken", pageToken)
		}
		body, err := get(ctx, client, token, endpoint+"?"+query.Encode(), fmt.Sprintf("%s-page-%d.json", file, page), read, rec)
		if err != nil {
			return nil, err
		}
		var answer timeSeriesAnswer
		if err := json.Unmarshal(body, &answer); err != nil {
			return nil, fmt.Errorf("page %d of %s does not decode as a timeSeries list: %w", page, read, err)
		}
		if len(answer.TimeSeries) > 1 {
			return nil, fmt.Errorf("page %d of %s holds %d series, not one; the filter names one instance", page, read, len(answer.TimeSeries))
		}
		for _, series := range answer.TimeSeries {
			for i, p := range series.Points {
				value, ok := number(p.Value.DoubleValue, p.Value.Int64Value)
				if !ok {
					return nil, fmt.Errorf("point %d of page %d of %s carries no doubleValue and no int64Value", i, page, read)
				}
				points = append(points, point{At: p.Interval.EndTime, Value: value})
			}
		}
		if answer.NextPageToken == "" {
			break
		}
		if page == pageMax {
			return nil, fmt.Errorf("%s is still paging after %d pages", read, pageMax)
		}
		pageToken = answer.NextPageToken
	}
	slices.SortFunc(points, func(a, b point) int { return a.At.Compare(b.At) })
	if len(points) == 0 {
		return nil, noPoint(metric, g.databaseID(), start, end)
	}
	return points, nil
}

// newest is the value of a metric's newest point from start to end.
func (g CloudSQL) newest(ctx context.Context, client *http.Client, token string, rec *recorder, metric string, start, end time.Time) (float64, error) {
	points, err := g.series(ctx, client, token, rec, metric, start, end)
	if err != nil {
		return 0, err
	}
	return points[len(points)-1].Value, nil
}

// number is a point's value in either form, and false when it carries neither or an int64Value
// that is no number.
func number(double *float64, int64Value *string) (float64, bool) {
	if double != nil {
		return *double, true
	}
	if int64Value != nil {
		n, err := strconv.ParseFloat(*int64Value, 64)
		return n, err == nil
	}
	return 0, false
}

// noPoint refuses a window Cloud Monitoring holds no point of a metric for: an instance nobody
// measured is not an idle or an empty one.
func noPoint(metric, databaseID string, start, end time.Time) error {
	return fmt.Errorf("no point of %s for %s from %s to %s is in Cloud Monitoring: a window with no point is not 0",
		metric, databaseID, start.Format(time.RFC3339), end.Format(time.RFC3339))
}

// excerpt is the start of an answer, for an error.
func excerpt(body []byte) string {
	const most = 512
	text := strings.TrimSpace(string(body))
	if len(text) > most {
		return text[:most] + "…"
	}
	return text
}
