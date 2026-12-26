package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"golang.org/x/oauth2"
)

const loggingBase = "https://logging.googleapis.com"

const loggingPageSize = 1000

const loggingPerMinute = 30

const loggingAttempts = 4

type loggingPacing struct {
	every time.Duration
	retry time.Duration
}

var loggingQuota = loggingPacing{every: time.Minute / loggingPerMinute, retry: 10 * time.Second}

var requestFilter = `resource.type="k8s_container" resource.labels.namespace_name="dispatch" resource.labels.container_name="envoy-dispatch" (textPayload:"msg=\"dispatch: request\"" OR jsonPayload.message="dispatch: request" OR ` + jsonTextFilter("message", "dispatch: request") + `)`

const logEntryFilter = `metric.type="logging.googleapis.com/log_entry_count" AND resource.type="k8s_container" AND resource.labels.namespace_name="dispatch" AND resource.labels.container_name="envoy-dispatch"`

const logEntryMetric = "logging.googleapis.com/log_entry_count"

func timeFilter(from, to time.Time) string {
	return fmt.Sprintf(`timestamp>=%q timestamp<%q`, from.UTC().Format(time.RFC3339), to.UTC().Format(time.RFC3339))
}

func jsonTextFilter(field string, values ...string) string {
	const space = `[ \t\r\n]*`
	const text = `"(?:[^"\\\x00-\x1f]|\\(?:["\\/bfnrt]|u[0-9a-fA-F]{4}))*"`
	const scalar = `(?:` + text + `|true|false|null|-?(?:0|[1-9][0-9]*)(?:\.[0-9]+)?(?:[eE][+-]?[0-9]+)?)`
	const member = text + space + `:` + space + scalar
	patterns := make([]string, len(values))
	for i, value := range values {
		patterns[i] = regexp.QuoteMeta(strconv.Quote(value))
	}
	pattern := `^` + space + `\{` + space + `(?:` + member + space + `,` + space + `)*` +
		regexp.QuoteMeta(strconv.Quote(field)) + space + `:` + space + `(?:` + strings.Join(patterns, "|") + `)` +
		`(?:` + space + `,` + space + member + `)*` + space + `\}` + space + `$`
	return "textPayload=~" + strconv.Quote(pattern)
}

func routeFilter(method string, routes ...string) string {
	paths := make([]string, len(routes))
	members := make([]string, len(routes))
	for i, route := range routes {
		paths[i] = regexp.QuoteMeta(route)
		members[i] = "jsonPayload.route=" + strconv.Quote(route)
	}
	text := "route=(?:" + strings.Join(paths, "|") + ") "
	structured := "(" + strings.Join(members, " OR ") + ")"
	encoded := jsonTextFilter("route", routes...)
	if method != "" {
		const space = `[ \t\r\n]*`
		text = "method=" + regexp.QuoteMeta(method) + " " + text
		structured = "jsonPayload.method=" + strconv.Quote(method) + " " + structured
		encoded = "textPayload=~" + strconv.Quote(`(?:\{|,)`+space+`"method"`+space+`:`+space+
			regexp.QuoteMeta(strconv.Quote(method))+space+`(?:,|\})`) + " " + encoded
	}
	return "(textPayload=~" + strconv.Quote("(?i)"+text) + " OR (" + structured + ") OR (" + encoded + "))"
}

type loggingReader struct {
	client                 *http.Client
	base                   string
	tokens                 oauth2.TokenSource
	views                  []string
	pacing                 loggingPacing
	last                   time.Time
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

const loggingTimestampFields = "entries(timestamp),nextPageToken"

func (lr *loggingReader) read(ctx context.Context, filter string, pageSize int, each func([]loggingEntry) bool) error {
	return lr.readFields(ctx, filter, "", pageSize, each)
}

func (lr *loggingReader) readFields(ctx context.Context, filter, fields string, pageSize int, each func([]loggingEntry) bool) error {
	req := entriesListRequest{ResourceNames: lr.views, Filter: filter, OrderBy: "timestamp asc", PageSize: pageSize}
	for {
		page, err := lr.page(ctx, req, fields)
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

func (lr *loggingReader) page(ctx context.Context, req entriesListRequest, fields string) (entriesListPage, error) {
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
		page, again, err := lr.once(ctx, req, fields)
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

func (lr *loggingReader) pace(ctx context.Context) error {
	if lr.pacing.every > 0 && !lr.last.IsZero() {
		if !sleepUntil(ctx, lr.last.Add(lr.pacing.every)) {
			return ctx.Err()
		}
	}
	lr.last = time.Now()
	return nil
}

func (lr *loggingReader) once(ctx context.Context, req entriesListRequest, fields string) (page entriesListPage, again bool, err error) {
	body, err := json.Marshal(req)
	if err != nil {
		return page, false, err
	}
	endpoint := strings.TrimSuffix(lr.base, "/") + "/v2/entries:list"
	if fields != "" {
		endpoint += "?" + url.Values{"fields": {fields}}.Encode()
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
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
	if err := json.NewDecoder(resp.Body).Decode(&page); err != nil {
		return entriesListPage{}, true, fmt.Errorf("the read of %s failed: Cloud Logging's answer did not decode as an entries page: %w", req.Filter, err)
	}
	return page, false, nil
}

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

type promPoint struct {
	At    time.Time
	Value float64
}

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
