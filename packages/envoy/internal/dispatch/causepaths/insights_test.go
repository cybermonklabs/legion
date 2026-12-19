package causepaths

import (
	"encoding/json"
	"io"
	"math"
	"strconv"
	"strings"
	"testing"
	"time"
)

// insightsBounds are the explicit bucket bounds Query Insights' per-query latencies carry, in
// microseconds with no unit named: powers of 4 from 1 after a bound at 0. Bucket i holds
// [bounds[i-1], bounds[i]), so bucket 12 is 1.05 s to 4.19 s, the bucket that spans 4 s, bucket 13
// from 4.19 s to 16.8 s, and bucket 17 everything from 1,073.7 s.
var insightsBounds = []float64{0, 1, 4, 16, 64, 256, 1024, 4096, 16384, 65536, 262144, 1048576, 4194304, 16777216, 67108864, 268435456, 1073741824}

// series is one time series of Query Insights' per-query latencies as projects.timeSeries.list
// answers it with aggregation.perSeriesAligner=ALIGN_DELTA: a DELTA distribution with no unit,
// its count and bucket counts as strings and its bucket counts cut after the last bucket that
// holds a call, the metric's labels and its Cloud SQL database's. Each element of counts is one
// point of span long, one after another from start.
func series(hash, query string, start time.Time, span time.Duration, counts ...map[int]int64) map[string]any {
	var points []any
	for i, buckets := range counts {
		var total int64
		width := 0
		for bucket, n := range buckets {
			total += n
			width = max(width, bucket+1)
		}
		bucketCounts := make([]string, width)
		for j := range bucketCounts {
			bucketCounts[j] = strconv.FormatInt(buckets[j], 10)
		}
		at := start.Add(time.Duration(i) * span)
		points = append(points, map[string]any{
			"interval": map[string]any{"startTime": rfc(at), "endTime": rfc(at.Add(span))},
			"value": map[string]any{"distributionValue": map[string]any{
				"count":         strconv.FormatInt(total, 10),
				"mean":          1000,
				"bucketOptions": map[string]any{"explicitBuckets": map[string]any{"bounds": insightsBounds}},
				"bucketCounts":  bucketCounts,
			}},
		})
	}
	return map[string]any{
		"metric":     map[string]any{"type": InsightsMetric, "labels": map[string]any{"query_hash": hash, "querystring": query, "user": "dispatch", "client_addr": "192.0.2.1"}},
		"resource":   map[string]any{"type": "cloudsql_instance_database", "labels": map[string]any{"database": "dispatch", "resource_id": "example-project:example-instance", "location": "example-region", "project_id": "example-project"}},
		"metricKind": "DELTA",
		"valueType":  "DISTRIBUTION",
		"points":     points,
	}
}

func page(t *testing.T, all ...map[string]any) io.Reader {
	t.Helper()
	data, err := json.Marshal(map[string]any{"timeSeries": all, "unit": ""})
	if err != nil {
		t.Fatal(err)
	}
	return strings.NewReader(string(data))
}

// A family whose calls lie in the bucket from 1.05 s to 4.19 s may have calls over 4 s: it stays
// in the census as unresolved, however many of its calls lie below 4 s, and no call in the bucket
// of 4.19 s or more is no proof of none over 4 s.
func TestABucketSpanning4sLeavesItsFamilyUnresolvedEvenWithNoCallFrom4Point19s(t *testing.T) {
	t.Parallel()
	from, to := hourStart, hourStart.Add(time.Hour)
	insights, err := ReadInsights([]io.Reader{page(t, series("h1", "select $1", from, time.Hour, map[int]int64{6: 500, 12: 3}))}, from, to)
	if err != nil {
		t.Fatal(err)
	}
	if len(insights.Families) != 1 {
		t.Fatalf("the census reads %+v, want the one family", insights.Families)
	}
	family := insights.Families[0]
	if family.Status != FamilyUnresolved || family.Over != 0 || family.Spanning != 3 || family.Calls != 503 {
		t.Errorf("the family reads %+v, want unresolved: 503 calls, 3 in the bucket that spans 4 s, none from 4.19 s", family)
	}
	if len(family.Buckets) != 1 || family.Buckets[0].Lower != 1.048576 || family.Buckets[0].Upper != 4.194304 || family.Buckets[0].Calls != 3 {
		t.Errorf("the family's buckets read %+v, want the one from 1.048576 s to 4.194304 s, with 3 calls", family.Buckets)
	}
}

// Calls in the bucket from 4.19 s are over 4 s, the overflow bucket's among them; a family whose
// every call lies below 1.05 s is no part of the census; one query_hash's series, of several
// clients, are one family.
func TestCallsFrom4Point19sAreOver4sAndShortFamiliesAreLeftOut(t *testing.T) {
	t.Parallel()
	from, to := hourStart, hourStart.Add(time.Hour)
	other := series("long", "update embeddings", from, time.Hour, map[int]int64{17: 1})
	other["metric"].(map[string]any)["labels"].(map[string]any)["client_addr"] = "192.0.2.2"
	insights, err := ReadInsights([]io.Reader{page(t,
		series("short", "select 1", from, time.Hour, map[int]int64{5: 100, 11: 7}),
		series("long", "update embeddings", from, time.Hour, map[int]int64{13: 2, 12: 1}),
		other,
	)}, from, to)
	if err != nil {
		t.Fatal(err)
	}
	if len(insights.Families) != 1 || insights.Families[0].QueryHash != "long" {
		t.Fatalf("the census reads %+v, want the long family alone", insights.Families)
	}
	family := insights.Families[0]
	if family.Status != FamilyOver || family.Over != 3 || family.Spanning != 1 || family.Calls != 4 {
		t.Errorf("the family reads %+v, want over 4 s: 3 calls from 4.19 s (one in the overflow bucket), 1 spanning", family)
	}
	encoded, err := json.Marshal(family)
	if err != nil || !strings.Contains(string(encoded), `"upper_s":null`) {
		t.Errorf("the overflow bucket encodes as %s (%v), want its upper bound null", encoded, err)
	}
	if insights.Series != 3 || insights.Points != 3 || len(insights.Units) != 1 || insights.Units[0] != "us" {
		t.Errorf("the reading counts %d series, %d points in %v; want 3, 3 in us", insights.Series, insights.Points, insights.Units)
	}
}

// A family's calls are summed over pages and points, by query_hash; a point wholly outside the
// span is left out; explicit bounds in a unit of ms read as their own bounds.
func TestInsightsSumsAFamilyOverPagesAndPointsInsideTheSpan(t *testing.T) {
	t.Parallel()
	from, to := hourStart, hourStart.Add(time.Hour)
	outside := series("h", "select 2", to, time.Minute, map[int]int64{13: 50})
	inside := series("h", "select 2", from.Add(59*time.Minute), time.Minute, map[int]int64{13: 1})
	explicit := series("x", "select 3", from, time.Hour, map[int]int64{2: 4})
	point := explicit["points"].([]any)[0].(map[string]any)["value"].(map[string]any)["distributionValue"].(map[string]any)
	point["bucketOptions"] = map[string]any{"explicitBuckets": map[string]any{"bounds": []float64{1000, 3000, 6000}}}
	explicit["unit"] = "ms"
	insights, err := ReadInsights([]io.Reader{page(t, outside, explicit), page(t, inside)}, from, to)
	if err != nil {
		t.Fatal(err)
	}
	byHash := map[string]Family{}
	for _, family := range insights.Families {
		byHash[family.QueryHash] = family
	}
	if got := byHash["h"]; got.Over != 1 || got.Calls != 1 {
		t.Errorf("family h reads %+v, want the one call of the point in the span", got)
	}
	if got := byHash["x"]; got.Status != FamilyUnresolved || got.Spanning != 4 || got.Buckets[0].Lower != 3 || got.Buckets[0].Upper != 6 {
		t.Errorf("family x reads %+v, want its 4 calls from 3 s to 6 s unresolved", got)
	}
}

// Query Insights writes the metric CUMULATIVE, whose points count every call since the series
// began, and a point that crosses the span's edge counts calls outside it: both are refused, never
// summed into the hour. So is a series of another metric or of a unit the reading does not know.
func TestInsightsRefusesCallsItCannotPlaceInTheSpan(t *testing.T) {
	t.Parallel()
	from, to := hourStart, hourStart.Add(time.Hour)
	cumulative := series("h", "select 1", from.Add(-48*time.Hour), 49*time.Hour, map[int]int64{13: 1})
	cumulative["metricKind"] = "CUMULATIVE"
	crossing := series("h", "select 1", from.Add(-30*time.Minute), time.Hour, map[int]int64{13: 1})
	other := series("h", "select 1", from, time.Hour, map[int]int64{13: 1})
	other["metric"].(map[string]any)["type"] = "cloudsql.googleapis.com/database/postgresql/insights/perquery/execution_time"
	unit := series("h", "select 1", from, time.Hour, map[int]int64{13: 1})
	unit["unit"] = "min"
	for what, s := range map[string]map[string]any{"a cumulative series": cumulative, "a point across the span's start": crossing, "another metric": other, "an unknown unit": unit} {
		if _, err := ReadInsights([]io.Reader{page(t, s)}, from, to); err == nil {
			t.Errorf("%s reads", what)
		}
	}
	if _, err := ReadInsights([]io.Reader{strings.NewReader("[")}, from, to); err == nil {
		t.Error("a page that is not JSON reads")
	}
}

// Each form of bucketOptions bounds every bucket as Cloud Monitoring's Distribution does: the
// underflow bucket from minus infinity to the first bound, each finite bucket between two
// consecutive bounds, and the overflow bucket from the last bound on, so every bound of the form
// bounds two buckets; a bucket past the overflow one is refused.
func TestEachBucketFormBoundsEveryBucketWithEveryBound(t *testing.T) {
	t.Parallel()
	inf := math.Inf(1)
	for _, row := range []struct {
		options string
		bounds  [][2]float64
	}{
		{`{"linearBuckets": {"numFiniteBuckets": 2, "width": 10, "offset": 5}}`, [][2]float64{{-inf, 5}, {5, 15}, {15, 25}, {25, inf}}},
		{`{"exponentialBuckets": {"numFiniteBuckets": 2, "growthFactor": 2, "scale": 3}}`, [][2]float64{{-inf, 3}, {3, 6}, {6, 12}, {12, inf}}},
		{`{"explicitBuckets": {"bounds": [1, 4, 16]}}`, [][2]float64{{-inf, 1}, {1, 4}, {4, 16}, {16, inf}}},
	} {
		var shape bucketShape
		if err := json.Unmarshal([]byte(row.options), &shape); err != nil {
			t.Fatal(err)
		}
		for i, want := range row.bounds {
			if lower, upper, err := shape.bounds(i); err != nil || lower != want[0] || upper != want[1] {
				t.Errorf("%s: bucket %d is [%v, %v), %v; want [%v, %v)", row.options, i, lower, upper, err, want[0], want[1])
			}
		}
		if _, _, err := shape.bounds(len(row.bounds)); err == nil {
			t.Errorf("%s: bucket %d, past the overflow bucket, has bounds", row.options, len(row.bounds))
		}
	}
}
