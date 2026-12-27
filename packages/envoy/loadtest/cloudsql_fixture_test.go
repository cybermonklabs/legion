package main

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"

	"golang.org/x/oauth2"
)

const (
	cloudsqlTestProject  = "example-project"
	cloudsqlTestInstance = "dispatch-example"
	cloudsqlTestToken    = "ya29.test-token"
)

var (
	cgWinStart = time.Date(2026, 10, 28, 12, 0, 0, 0, time.UTC)
	cgWinEnd   = cgWinStart.Add(10 * time.Minute)
)

func cloudsqlTestTokens(context.Context) (oauth2.TokenSource, error) {
	return oauth2.StaticTokenSource(&oauth2.Token{AccessToken: cloudsqlTestToken, TokenType: "Bearer"}), nil
}

func cloudsqlSeriesAnswer(metric string, int64Value bool, nextPageToken string, points ...cloudsqlPoint) string {
	var b strings.Builder
	fmt.Fprintf(&b, `{"timeSeries":[{"metric":{"type":%q,"labels":{}},`, metric)
	fmt.Fprintf(&b, `"resource":{"type":"cloudsql_database","labels":{"database_id":%q,"project_id":%q,"region":"us-central1"}},`,
		cloudsqlDatabaseID(cloudsqlTestProject, cloudsqlTestInstance), cloudsqlTestProject)
	kind := `"metricKind":"GAUGE","valueType":"DOUBLE","points":[`
	if int64Value {
		kind = `"metricKind":"GAUGE","valueType":"INT64","points":[`
	}
	b.WriteString(kind)
	for i, p := range points {
		if i > 0 {
			b.WriteString(",")
		}
		value := fmt.Sprintf(`{"doubleValue":%g}`, p.Value)
		if int64Value {
			value = fmt.Sprintf(`{"int64Value":"%d"}`, int64(p.Value))
		}
		fmt.Fprintf(&b, `{"interval":{"startTime":%q,"endTime":%q},"value":%s}`,
			p.At.Add(-cloudsqlAlignment).Format(time.RFC3339), p.At.Format(time.RFC3339), value)
	}
	b.WriteString(`]}],"unit":"10^2.%"`)
	if nextPageToken != "" {
		fmt.Fprintf(&b, `,"nextPageToken":%q`, nextPageToken)
	}
	b.WriteString("}")
	return b.String()
}

func cloudsqlLabeledAnswer(metric, label string, series map[string][]cloudsqlPoint) string {
	var b strings.Builder
	b.WriteString(`{"timeSeries":[`)
	for i, value := range slices.Sorted(maps.Keys(series)) {
		if i > 0 {
			b.WriteString(",")
		}
		fmt.Fprintf(&b, `{"metric":{"type":%q,"labels":{%q:%q}},"resource":{"type":"cloudsql_database","labels":{"database_id":%q}},"metricKind":"GAUGE","valueType":"DOUBLE","points":[`,
			metric, label, value, cloudsqlDatabaseID(cloudsqlTestProject, cloudsqlTestInstance))
		for j, p := range series[value] {
			if j > 0 {
				b.WriteString(",")
			}
			fmt.Fprintf(&b, `{"interval":{"startTime":%q,"endTime":%q},"value":{"doubleValue":%g}}`,
				p.At.Add(-cloudsqlAlignment).Format(time.RFC3339), p.At.Format(time.RFC3339), p.Value)
		}
		b.WriteString("]}")
	}
	b.WriteString(`],"unit":"%"}`)
	return b.String()
}

func cloudsqlMetricOf(r *http.Request) string {
	_, rest, ok := strings.Cut(r.URL.Query().Get("filter"), `metric.type="`)
	if !ok {
		return ""
	}
	metric, _, _ := strings.Cut(rest, `"`)
	return metric
}

type failingTokenSource struct{ err error }

func (s failingTokenSource) Token() (*oauth2.Token, error) { return nil, s.err }

func minutePoints(values ...float64) []cloudsqlPoint {
	points := make([]cloudsqlPoint, len(values))
	for i, v := range values {
		points[i] = cloudsqlPoint{At: cgWinStart.Add(time.Duration(i+1) * time.Minute), Value: v}
	}
	return points
}

func shown[T any](p *T) any {
	if p == nil {
		return nil
	}
	return *p
}
