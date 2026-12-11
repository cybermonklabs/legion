package causepaths

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"slices"
	"strconv"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/longtx"
)

// InsightsMetric is the Cloud Monitoring metric of Query Insights' per-statement latencies: one
// distribution of each normalized statement's calls in each interval.
const InsightsMetric = "cloudsql.googleapis.com/database/postgresql/insights/perquery/latencies"

// InsightsThreshold is the length past which a statement family's calls go in the census.
const InsightsThreshold = 4 * time.Second

// The values of Family.Status.
const (
	// FamilyOver is a family with calls in a bucket whose least value is 4 s or more.
	FamilyOver = "over 4 s"
	// FamilyUnresolved is a family with no such call but calls in a bucket that spans 4 s: some
	// may lie above 4 s, which only finer evidence (R3's records, the statement's own timing)
	// settles. No call in the bucket of 4.19 s or more is no proof of none over 4 s.
	FamilyUnresolved = "unresolved"
)

// Bucket is one bucket of a family's latencies with calls in it, its bounds in seconds; Upper is
// +Inf for the overflow bucket.
type Bucket struct {
	Lower float64 `json:"lower_s"`
	Upper float64 `json:"upper_s"`
	Calls int64   `json:"calls"`
}

// MarshalJSON writes the overflow bucket's Upper, which JSON has no number for, as null.
func (b Bucket) MarshalJSON() ([]byte, error) {
	var upper any = b.Upper
	if math.IsInf(b.Upper, 1) {
		upper = nil
	}
	return json.Marshal(struct {
		Lower float64 `json:"lower_s"`
		Upper any     `json:"upper_s"`
		Calls int64   `json:"calls"`
	}{b.Lower, upper, b.Calls})
}

// Family is one statement family of Query Insights with calls over 4 s, or that may have some.
type Family struct {
	QueryHash string `json:"query_hash"`
	Query     string `json:"query"`
	Database  string `json:"database,omitempty"`
	User      string `json:"user,omitempty"`
	// Calls is every call of the family in the span.
	Calls int64 `json:"calls"`
	// Over is the calls in buckets whose least value is 4 s or more, and Spanning those in
	// buckets whose bounds lie on both sides of 4 s.
	Over     int64  `json:"over"`
	Spanning int64  `json:"spanning"`
	Status   string `json:"status"`
	// Buckets are the buckets of 4 s or more and those that span it, with the calls in each.
	Buckets []Bucket `json:"buckets"`
}

// Insights is Query Insights' reading of a span: every family with calls over 4 s or that may have
// some, and how much was read.
type Insights struct {
	From   time.Time `json:"from"`
	To     time.Time `json:"to"`
	Series int       `json:"series"`
	Points int       `json:"points"`
	// Units are the units the series give their values in, each converted to seconds.
	Units    []string `json:"units"`
	Families []Family `json:"families"`
}

// int64Text is an int64 written as Cloud Monitoring's JSON writes one, a string, or as a number.
type int64Text int64

func (n *int64Text) UnmarshalJSON(data []byte) error {
	text := string(bytes.Trim(data, `"`))
	if text == "" || text == "null" {
		*n = 0
		return nil
	}
	parsed, err := strconv.ParseInt(text, 10, 64)
	*n = int64Text(parsed)
	return err
}

// timeSeriesPage is one answer of Cloud Monitoring's projects.timeSeries.list.
type timeSeriesPage struct {
	TimeSeries []timeSeries `json:"timeSeries"`
}

type timeSeries struct {
	Metric struct {
		Type   string            `json:"type"`
		Labels map[string]string `json:"labels"`
	} `json:"metric"`
	Resource struct {
		Labels map[string]string `json:"labels"`
	} `json:"resource"`
	MetricKind string `json:"metricKind"`
	ValueType  string `json:"valueType"`
	Unit       string `json:"unit"`
	Points     []struct {
		Interval struct {
			StartTime string `json:"startTime"`
			EndTime   string `json:"endTime"`
		} `json:"interval"`
		Value struct {
			DistributionValue *struct {
				Count         int64Text   `json:"count"`
				BucketOptions bucketShape `json:"bucketOptions"`
				BucketCounts  []int64Text `json:"bucketCounts"`
			} `json:"distributionValue"`
		} `json:"value"`
	} `json:"points"`
}

// bucketShape is a distribution's bucketOptions: one of its three forms.
type bucketShape struct {
	Linear *struct {
		NumFiniteBuckets int     `json:"numFiniteBuckets"`
		Width            float64 `json:"width"`
		Offset           float64 `json:"offset"`
	} `json:"linearBuckets"`
	Exponential *struct {
		NumFiniteBuckets int     `json:"numFiniteBuckets"`
		GrowthFactor     float64 `json:"growthFactor"`
		Scale            float64 `json:"scale"`
	} `json:"exponentialBuckets"`
	Explicit *struct {
		Bounds []float64 `json:"bounds"`
	} `json:"explicitBuckets"`
}

// bounds answers bucket i's bounds, as Cloud Monitoring's Distribution defines them: bucket 0
// holds what lies below the first bound, bucket i the values from bound i-1 up to bound i, and
// the last bucket what lies at or above the last bound.
func (s bucketShape) bounds(i int) (lower, upper float64, err error) {
	var finite int
	bound := func(int) float64 { return 0 }
	switch {
	case s.Exponential != nil:
		e := s.Exponential
		if e.Scale <= 0 || e.GrowthFactor <= 1 {
			return 0, 0, fmt.Errorf("exponential buckets of scale %v and growth factor %v", e.Scale, e.GrowthFactor)
		}
		finite, bound = e.NumFiniteBuckets, func(k int) float64 { return e.Scale * math.Pow(e.GrowthFactor, float64(k)) }
	case s.Linear != nil:
		l := s.Linear
		if l.Width <= 0 {
			return 0, 0, fmt.Errorf("linear buckets of width %v", l.Width)
		}
		finite, bound = l.NumFiniteBuckets, func(k int) float64 { return l.Offset + l.Width*float64(k) }
	case s.Explicit != nil:
		b := s.Explicit.Bounds
		if len(b) == 0 {
			return 0, 0, fmt.Errorf("explicit buckets with no bound")
		}
		finite, bound = len(b)-1, func(k int) float64 { return b[k] }
	default:
		return 0, 0, fmt.Errorf("a distribution with no bucket options")
	}
	if i < 0 || i > finite+1 {
		return 0, 0, fmt.Errorf("bucket %d of a distribution of %d finite buckets", i, finite)
	}
	lower, upper = math.Inf(-1), math.Inf(1)
	if i > 0 {
		lower = bound(i - 1)
	}
	if i <= finite {
		upper = bound(i)
	}
	return lower, upper, nil
}

// unitsPerSecond is how many of each unit Query Insights' series may give make a second. A bound is
// divided by it, which rounds once, so 4194304 us reads as exactly 4.194304 s.
var unitsPerSecond = map[string]float64{"us": 1e6, "ms": 1e3, "s": 1}

// ReadInsights reads one or more answers of Cloud Monitoring's projects.timeSeries.list for
// InsightsMetric (each page its own reader) and answers every statement family with calls in
// [from, to] over 4 s, or that may have some: its calls summed by query_hash (or, where a series
// names none, by its statement, database and user), each series' values read in its own unit.
//
// Query Insights writes the metric CUMULATIVE: each point counts every call since the series
// started. Only DELTA points count calls of their own interval, which the read asks for with
// aggregation.perSeriesAligner=ALIGN_DELTA and an alignment period of the span, so each series
// answers one point from from to to. A CUMULATIVE series is refused, as is a point that crosses
// the span's edge: its calls cannot be apportioned to the span. A point wholly outside the span
// is left out. A series of another metric or value type is an error, as is a unit other than us,
// ms or s; a series that names no unit, as Query Insights' do, is read in microseconds, in which
// its bounds of powers of 4 put one at 4,194,304 (4.19 s).
func ReadInsights(pages []io.Reader, from, to time.Time) (Insights, error) {
	insights := Insights{From: from, To: to, Families: []Family{}}
	byKey := map[string]*Family{}
	var order []string
	threshold := InsightsThreshold.Seconds()
	for n, page := range pages {
		var read timeSeriesPage
		if err := json.NewDecoder(page).Decode(&read); err != nil {
			return Insights{}, fmt.Errorf("page %d: not an answer of projects.timeSeries.list: %w", n+1, err)
		}
		for _, series := range read.TimeSeries {
			if series.Metric.Type != InsightsMetric || series.ValueType != "DISTRIBUTION" {
				return Insights{}, fmt.Errorf("page %d: a series of %s (%s), not of %s", n+1, series.Metric.Type, series.ValueType, InsightsMetric)
			}
			if series.MetricKind != "DELTA" {
				return Insights{}, fmt.Errorf("page %d: a %s series, whose points count calls outside their own interval: read it with aggregation.perSeriesAligner=ALIGN_DELTA and an alignment period of the span", n+1, cmp.Or(series.MetricKind, "unnamed kind of"))
			}
			unit := cmp.Or(series.Unit, "us")
			perSecond, ok := unitsPerSecond[unit]
			if !ok {
				return Insights{}, fmt.Errorf("page %d: a series in %q, not us, ms or s", n+1, unit)
			}
			if !slices.Contains(insights.Units, unit) {
				insights.Units = append(insights.Units, unit)
				slices.Sort(insights.Units)
			}
			insights.Series++
			labels, resource := series.Metric.Labels, series.Resource.Labels
			key := labels["query_hash"]
			if key == "" {
				key = labels["querystring"] + "\x00" + resource["database"] + "\x00" + labels["user"]
			}
			family, ok := byKey[key]
			if !ok {
				family = &Family{QueryHash: labels["query_hash"], Query: labels["querystring"], Database: resource["database"], User: labels["user"]}
				byKey[key] = family
				order = append(order, key)
			}
			for _, point := range series.Points {
				start, startErr := time.Parse(time.RFC3339Nano, point.Interval.StartTime)
				end, endErr := time.Parse(time.RFC3339Nano, point.Interval.EndTime)
				if endErr != nil {
					return Insights{}, fmt.Errorf("page %d: a point's end %q does not read", n+1, point.Interval.EndTime)
				}
				if startErr != nil {
					start = end
				}
				if inside := !start.Before(from) && !end.After(to); !inside {
					if start.Before(to) && end.After(from) {
						return Insights{}, fmt.Errorf("page %d: a point from %s to %s crosses the edge of the span %s to %s: read it aligned to the span", n+1, longtx.Stamp(start), longtx.Stamp(end), longtx.Stamp(from), longtx.Stamp(to))
					}
					continue
				}
				distribution := point.Value.DistributionValue
				if distribution == nil {
					return Insights{}, fmt.Errorf("page %d: a point with no distribution", n+1)
				}
				insights.Points++
				family.Calls += int64(distribution.Count)
				for i, count := range distribution.BucketCounts {
					if count == 0 {
						continue
					}
					lower, upper, err := distribution.BucketOptions.bounds(i)
					if err != nil {
						return Insights{}, fmt.Errorf("page %d: %w", n+1, err)
					}
					lower, upper = lower/perSecond, upper/perSecond
					switch {
					case lower >= threshold:
						family.Over += int64(count)
					case upper > threshold:
						family.Spanning += int64(count)
					default:
						continue
					}
					family.addBucket(Bucket{Lower: lower, Upper: upper, Calls: int64(count)})
				}
			}
		}
	}
	for _, key := range order {
		family := byKey[key]
		switch {
		case family.Over > 0:
			family.Status = FamilyOver
		case family.Spanning > 0:
			family.Status = FamilyUnresolved
		default:
			continue
		}
		slices.SortFunc(family.Buckets, func(a, b Bucket) int { return cmp.Compare(a.Lower, b.Lower) })
		insights.Families = append(insights.Families, *family)
	}
	slices.SortStableFunc(insights.Families, func(a, b Family) int {
		return cmp.Or(cmp.Compare(b.Over, a.Over), cmp.Compare(b.Spanning, a.Spanning))
	})
	if insights.Units == nil {
		insights.Units = []string{}
	}
	return insights, nil
}

// addBucket adds bucket's calls to the family's bucket of the same bounds, or adds it.
func (f *Family) addBucket(bucket Bucket) {
	for i := range f.Buckets {
		if f.Buckets[i].Lower == bucket.Lower && f.Buckets[i].Upper == bucket.Upper {
			f.Buckets[i].Calls += bucket.Calls
			return
		}
	}
	f.Buckets = append(f.Buckets, bucket)
}
