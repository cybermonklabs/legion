package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"golang.org/x/oauth2"
)

// The reads mix-fetch and route-census make as this process's Google identity: Cloud Logging's
// entries:list over the request-log view, Cloud Monitoring's time series of the container's log
// entries and Managed Prometheus's PromQL of the listener's live sessions.

// loggingBase is Cloud Logging's v2 API.
const loggingBase = "https://logging.googleapis.com"

// loggingPageSize is the most entries one entries:list page may hold.
const loggingPageSize = 1000

// loggingPerMinute bounds the harness's Logging requests a minute: half the project's quota of 60
// (https://cloud.google.com/logging/quotas), so the reads keep room for everyone else's.
const loggingPerMinute = 30

// loggingAttempts is how many times one page is asked for before its read fails: an answer of 429
// or 5xx, or a request that did not reach Logging, is asked again after a wait that doubles.
const loggingAttempts = 4

// loggingPacing is how far apart the reads go: every is the least time between two requests,
// retry the first wait before a page is asked again. The commands read at loggingPerMinute; a
// test reads with no wait.
type loggingPacing struct {
	every time.Duration
	retry time.Duration
}

// loggingQuota is the pacing the commands read at.
var loggingQuota = loggingPacing{every: time.Minute / loggingPerMinute, retry: 10 * time.Second}

// requestFilter is the request lines of the view: the Dispatch container's lines whose message is
// the request line's, matched whole (accesslog.Message), in either form (mix_line.go): msg in the
// text form's textPayload, or message in the JSON form's jsonPayload.
const requestFilter = `resource.type="k8s_container" resource.labels.namespace_name="dispatch" resource.labels.container_name="envoy-dispatch" (textPayload:"msg=\"dispatch: request\"" OR jsonPayload.message="dispatch: request")`

// logEntryFilter selects the same container's log_entry_count series in Cloud Monitoring.
const logEntryFilter = `metric.type="logging.googleapis.com/log_entry_count" AND resource.type="k8s_container" AND resource.labels.namespace_name="dispatch" AND resource.labels.container_name="envoy-dispatch"`

// logEntryMetric is the series mixTotals.LogEntries is read from.
const logEntryMetric = "logging.googleapis.com/log_entry_count"

// timeFilter is the filter's clause of the entries from from to to, [from, to).
func timeFilter(from, to time.Time) string {
	return fmt.Sprintf(`timestamp>=%q timestamp<%q`, from.UTC().Format(time.RFC3339), to.UTC().Format(time.RFC3339))
}

// routeFilter is the filter's clause of one route's request lines, in either form: in the text
// form the line's method and route side by side, as its fixed field order writes them
// (accesslog's write), and in the JSON form the two members; the route alone for a mount that
// takes every method. The two members are grouped, since the query language binds OR tighter than
// the juxtaposition that ANDs them, and the clause is one term in parentheses wherever a filter
// puts it.
func routeFilter(method, route string) string {
	text := "route=" + route + " "
	members := "jsonPayload.route=" + strconv.Quote(route)
	if method != "" {
		text = "method=" + method + " " + text
		members = "jsonPayload.method=" + strconv.Quote(method) + " " + members
	}
	return "(textPayload:" + strconv.Quote(text) + " OR (" + members + "))"
}

// loggingReader reads entries from the views at most once each pacing.every, and counts what it
// read.
type loggingReader struct {
	client *http.Client
	base   string
	tokens oauth2.TokenSource
	views  []string
	pacing loggingPacing
	last   time.Time
	// requests, pages and lines are what every read so far asked for and read.
	requests, pages, lines int64
}

type entriesListRequest struct {
	ResourceNames []string `json:"resourceNames"`
	Filter        string   `json:"filter"`
	OrderBy       string   `json:"orderBy,omitempty"`
	PageSize      int      `json:"pageSize,omitempty"`
	PageToken     string   `json:"pageToken,omitempty"`
}

type entriesListPage struct {
	Entries       []loggingEntry `json:"entries"`
	NextPageToken string         `json:"nextPageToken"`
}

// read hands each page of the entries filter selects, oldest first, pageSize at most a page, to
// each, and asks for the next page until the answer names none or each returns false. A page
// that holds no entry and names a next one (Logging answers so while it searches) is asked on.
// A page that cannot be read is an error naming filter.
func (lr *loggingReader) read(ctx context.Context, filter string, pageSize int, each func([]loggingEntry) bool) error {
	req := entriesListRequest{ResourceNames: lr.views, Filter: filter, OrderBy: "timestamp asc", PageSize: pageSize}
	for {
		page, err := lr.page(ctx, req)
		if err != nil {
			return err
		}
		lr.pages++
		lr.lines += int64(len(page.Entries))
		if !each(page.Entries) || page.NextPageToken == "" {
			return nil
		}
		req.PageToken = page.NextPageToken
	}
}

// page is one page of req, asked again (loggingAttempts) while Logging answers 429 or 5xx.
func (lr *loggingReader) page(ctx context.Context, req entriesListRequest) (entriesListPage, error) {
	var lastErr error
	wait := lr.pacing.retry
	for attempt := 1; attempt <= loggingAttempts; attempt++ {
		if attempt > 1 {
			if !sleepUntil(ctx, time.Now().Add(wait)) {
				return entriesListPage{}, ctx.Err()
			}
			wait *= 2
		}
		if err := lr.pace(ctx); err != nil {
			return entriesListPage{}, err
		}
		page, again, err := lr.once(ctx, req)
		if err == nil {
			return page, nil
		}
		lastErr = err
		if !again {
			break
		}
	}
	return entriesListPage{}, lastErr
}

// pace waits until pacing.every has passed since the last request.
func (lr *loggingReader) pace(ctx context.Context) error {
	if lr.pacing.every > 0 && !lr.last.IsZero() {
		if !sleepUntil(ctx, lr.last.Add(lr.pacing.every)) {
			return ctx.Err()
		}
	}
	lr.last = time.Now()
	return nil
}

// once asks for one page; again is whether a failure is one to ask again after.
func (lr *loggingReader) once(ctx context.Context, req entriesListRequest) (page entriesListPage, again bool, err error) {
	body, err := json.Marshal(req)
	if err != nil {
		return page, false, err
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimSuffix(lr.base, "/")+"/v2/entries:list", bytes.NewReader(body))
	if err != nil {
		return page, false, err
	}
	bearer, err := cloudsqlBearer(lr.tokens)
	if err != nil {
		return page, false, fmt.Errorf("the read of %s: %w", req.Filter, err)
	}
	httpReq.Header.Set("Authorization", bearer)
	httpReq.Header.Set("Content-Type", "application/json")
	lr.requests++
	resp, err := lr.client.Do(httpReq)
	if err != nil {
		return page, ctx.Err() == nil, fmt.Errorf("the read of %s failed: %w", req.Filter, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<16))
		again = resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500
		return page, again, fmt.Errorf("the read of %s failed: Cloud Logging answered %d: %s", req.Filter, resp.StatusCode, trunc(b))
	}
	// The page is decoded from the answer as it streams: the reader keeps no page's bytes.
	if err := json.NewDecoder(resp.Body).Decode(&page); err != nil {
		return entriesListPage{}, true, fmt.Errorf("the read of %s failed: Cloud Logging's answer did not decode as an entries page: %w", req.Filter, err)
	}
	return page, false, nil
}

// monitoringGet is the body of a GET of Cloud Monitoring's endpoint with query q, refused by name
// on any status but 200.
func monitoringGet(ctx context.Context, client *http.Client, tokens oauth2.TokenSource, endpoint string, q url.Values, what string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint+"?"+q.Encode(), nil)
	if err != nil {
		return nil, err
	}
	bearer, err := cloudsqlBearer(tokens)
	if err != nil {
		return nil, fmt.Errorf("the read of %s: %w", what, err)
	}
	req.Header.Set("Authorization", bearer)
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("the read of %s failed: %w", what, err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 1<<24))
	if err != nil {
		return nil, fmt.Errorf("the read of %s failed: %w", what, err)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("the read of %s failed: Cloud Monitoring answered %d: %s", what, resp.StatusCode, trunc(b))
	}
	return b, nil
}

// readLogEntryCount is the container's log entries of every kind from from to to: the sum of
// logEntryMetric's points over the span, summed across its series (each log and severity) and
// aligned by the hour. A span with no point is refused: a count nobody read is no zero.
func readLogEntryCount(ctx context.Context, client *http.Client, base string, tokens oauth2.TokenSource, project string, from, to time.Time) (int64, error) {
	endpoint := strings.TrimSuffix(base, "/") + "/v3/projects/" + url.PathEscape(project) + "/timeSeries"
	var total int64
	points := 0
	pageToken := ""
	for page := 1; ; page++ {
		q := url.Values{}
		q.Set("filter", logEntryFilter)
		q.Set("interval.startTime", from.UTC().Format(time.RFC3339))
		q.Set("interval.endTime", to.UTC().Format(time.RFC3339))
		q.Set("aggregation.alignmentPeriod", "3600s")
		q.Set("aggregation.perSeriesAligner", "ALIGN_SUM")
		q.Set("aggregation.crossSeriesReducer", "REDUCE_SUM")
		if pageToken != "" {
			q.Set("pageToken", pageToken)
		}
		b, err := monitoringGet(ctx, client, tokens, endpoint, q, logEntryMetric)
		if err != nil {
			return 0, err
		}
		var answer cloudsqlTimeSeriesAnswer
		if err := json.Unmarshal(b, &answer); err != nil {
			return 0, fmt.Errorf("the read of %s failed: Cloud Monitoring's answer did not decode as a timeSeries list: %w: %s", logEntryMetric, err, trunc(b))
		}
		for _, series := range answer.TimeSeries {
			for i, p := range series.Points {
				v, ok := p.Value.number()
				if !ok {
					return 0, fmt.Errorf("point %d of %s carries no int64Value and no doubleValue", i, logEntryMetric)
				}
				total += int64(v)
				points++
			}
		}
		if answer.NextPageToken == "" {
			break
		}
		if page == cloudsqlPageMax {
			return 0, fmt.Errorf("the read of %s failed: Cloud Monitoring is still paging after %d pages", logEntryMetric, cloudsqlPageMax)
		}
		pageToken = answer.NextPageToken
	}
	if points == 0 {
		return 0, fmt.Errorf("the read of %s found nothing: Cloud Monitoring holds no point for project %s from %s to %s", logEntryMetric, project, from.UTC().Format(time.RFC3339), to.UTC().Format(time.RFC3339))
	}
	return total, nil
}

// promPoint is one sample of a PromQL range answer.
type promPoint struct {
	At    time.Time
	Value float64
}

// promRangeAnswer is Managed Prometheus's answer to query_range, in Prometheus's HTTP API shape.
type promRangeAnswer struct {
	Status string `json:"status"`
	Error  string `json:"error"`
	Data   struct {
		ResultType string `json:"resultType"`
		Result     []struct {
			Metric map[string]string `json:"metric"`
			Values [][2]any          `json:"values"`
		} `json:"result"`
	} `json:"data"`
}

// readPromRange is the one series query answers from from to to, a sample each step, read from
// Managed Prometheus's query_range. base is the Managed Prometheus query base the operator passes
// (a required flag), down to its project path and .../location/global/prometheus; this appends only
// api/v1/query_range, so no listener route is named by a literal of this package. An answer of no
// series, or of more than one, is refused: the query must name the one series it means (sum(...)
// for a series a process each).
func readPromRange(ctx context.Context, client *http.Client, base string, tokens oauth2.TokenSource, query string, from, to time.Time, step time.Duration) ([]promPoint, error) {
	endpoint := strings.TrimSuffix(base, "/") + "/api/v1/query_range"
	q := url.Values{}
	q.Set("query", query)
	q.Set("start", strconv.FormatInt(from.Unix(), 10))
	q.Set("end", strconv.FormatInt(to.Add(-step).Unix(), 10))
	q.Set("step", promDuration(step))
	b, err := monitoringGet(ctx, client, tokens, endpoint, q, query)
	if err != nil {
		return nil, err
	}
	var answer promRangeAnswer
	if err := json.Unmarshal(b, &answer); err != nil {
		return nil, fmt.Errorf("the read of %s failed: Managed Prometheus's answer did not decode: %w: %s", query, err, trunc(b))
	}
	switch {
	case answer.Status != "success":
		return nil, fmt.Errorf("the read of %s failed: Managed Prometheus answered %q: %s", query, answer.Status, answer.Error)
	case answer.Data.ResultType != "matrix":
		return nil, fmt.Errorf("the read of %s failed: Managed Prometheus answered a %q, not a matrix", query, answer.Data.ResultType)
	case len(answer.Data.Result) == 0:
		return nil, fmt.Errorf("the read of %s found nothing: Managed Prometheus holds no series from %s to %s", query, from.UTC().Format(time.RFC3339), to.UTC().Format(time.RFC3339))
	case len(answer.Data.Result) > 1:
		return nil, fmt.Errorf("%s answered %d series, not one: name the one series it means (for example sum(...))", query, len(answer.Data.Result))
	}
	values := answer.Data.Result[0].Values
	points := make([]promPoint, 0, len(values))
	for i, v := range values {
		at, okAt := v[0].(float64)
		text, okText := v[1].(string)
		value, err := strconv.ParseFloat(text, 64)
		if !okAt || !okText || err != nil {
			return nil, fmt.Errorf("sample %d of %s is no [time, \"value\"] pair: %v", i, query, v)
		}
		points = append(points, promPoint{At: time.Unix(0, int64(at*float64(time.Second))).UTC(), Value: value})
	}
	return points, nil
}
