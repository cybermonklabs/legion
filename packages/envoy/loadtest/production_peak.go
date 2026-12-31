package main

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"strings"
	"time"

	"golang.org/x/oauth2"
)

const (
	productionPeakFile         = "production-peak.json"
	productionPeakSchema       = 1
	productionSourcePrometheus = "prometheus"
	productionSourceAccessLog  = "access log"
	productionRequestCounter   = httpDurationMetric + "_count"
	listenerSessionsDefinition = "the listener's gauge of connected sessions, which counts sessions that only poll"
	productionHourLayout       = "2006-01-02T15:04Z"
)

type productionPeak struct {
	Schema         int                        `json:"schema"`
	Snapshot       time.Time                  `json:"snapshot"`
	From           time.Time                  `json:"from"`
	To             time.Time                  `json:"to"`
	Source         string                     `json:"source"`
	Selector       string                     `json:"selector"`
	CoverageQuery  string                     `json:"coverage_query"`
	CountQuery     string                     `json:"count_query,omitempty"`
	LogEntryFilter string                     `json:"log_entry_filter,omitempty"`
	View           string                     `json:"view,omitempty"`
	RequestFilter  string                     `json:"request_filter,omitempty"`
	Hours          []productionPeakHour       `json:"hours"`
	Busiest        productionBusiestHour      `json:"busiest"`
	Fallback       string                     `json:"fallback,omitempty"`
	Sessions       productionListenerSessions `json:"sessions"`
}

type productionPeakHour struct {
	Hour           time.Time `json:"hour"`
	CoveredMinutes int       `json:"covered_minutes"`
	Requests       *int64    `json:"requests,omitempty"`
	LogEntries     *int64    `json:"log_entries,omitempty"`
}

type productionBusiestHour struct {
	Hour      time.Time `json:"hour"`
	Requests  int64     `json:"requests"`
	PerSecond float64   `json:"per_second"`
	PickedBy  string    `json:"picked_by"`
}

type productionListenerSessions struct {
	Query      string    `json:"query"`
	Definition string    `json:"definition"`
	Points     int       `json:"points"`
	Peak       float64   `json:"peak"`
	PeakAt     time.Time `json:"peak_at"`
	Mean       float64   `json:"mean"`
}

func runProductionPeak(args []string) error {
	return productionPeakCommand(context.Background(), args, googleTokenSource, loggingQuota)
}

func productionPeakCommand(ctx context.Context, args []string, tokenSource func(context.Context) (oauth2.TokenSource, error), pacing loggingPacing) error {
	fs := newCommandFlagSet("production-peak", "", "")
	snapshotFlag := fs.String("snapshot", "", "the dump's snapshot, RFC3339; the command reads the 24 whole UTC hours before the snapshot's hour (required)")
	out := fs.String("out", "", "the JSON file written (required)")
	selector := fs.String("requests-selector", "", "the series selector of Dispatch's request counter, "+productionRequestCounter+
		", in production's Managed Prometheus, for example "+productionRequestCounter+`{namespace="dispatch"}`+" (required)")
	sessionsQuery := fs.String("sessions-query", "", "the PromQL query answering one series, the listener's live sessions ("+mixSessionsMetric+"), for example sum(envoy_active_sessions{job=\"<listener's job>\"}) (required)")
	prometheusAPI := fs.String("prometheus-api", "", "the Managed Prometheus query base, down to .../location/global/prometheus of the project (required)")
	view := fs.String("view", "", "the request-log view's resource name, projects/<p>/locations/<l>/buckets/<b>/views/<v>, where the access log counts the busiest hour when the scrape misses a minute (with -project)")
	project := fs.String("project", "", "the Google project whose Cloud Monitoring holds the container's log_entry_count, which picks that hour (with -view)")
	loggingAPI := fs.String("logging-api", loggingBase, "Cloud Logging's base URL, for a test server")
	monitoringAPI := fs.String("monitoring-api", cloudsqlMonitoringBase, "Cloud Monitoring's base URL, for a test server")
	fs.Usage = func() {
		_, _ = fmt.Fprintln(fs.Output(), "usage: loadgen production-peak -snapshot <t> -out <file> -requests-selector <selector> -sessions-query <PromQL> -prometheus-api <url> [-view <view> -project <project>]")
		_, _ = fmt.Fprintln(fs.Output(), "Reads production's numbers over the 24 whole UTC hours before the snapshot's hour, as this process's Google")
		_, _ = fmt.Fprintln(fs.Output(), "identity, and writes them to one JSON file of numbers, which cluster.sh --production-peak gives the judge:")
		_, _ = fmt.Fprintln(fs.Output(), "the requests of each hour, sum(increase(<selector>[1h])), once a 1-minute read of sum(<selector>) has a")
		_, _ = fmt.Fprintln(fs.Output(), "point in each minute of each hour; and the listener's peak and mean live sessions ("+listenerSessionsDefinition+").")
		_, _ = fmt.Fprintln(fs.Output(), "Where the scrape misses a minute, -view and -project count the busiest hour from the access log instead:")
		_, _ = fmt.Fprintln(fs.Output(), "the hour of the container's most log entries, its request lines counted exactly; without them it refuses,")
		_, _ = fmt.Fprintln(fs.Output(), "naming each hour the scrape misses, and writes nothing.")
		fs.PrintDefaults()
	}
	if err := parseCommandFlags(fs, args); err != nil {
		return err
	}
	switch {
	case fs.NArg() > 0:
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	case *snapshotFlag == "":
		return errors.New("-snapshot is required: the dump's snapshot, RFC3339")
	case *out == "":
		return errors.New("-out is required: the JSON file written")
	case *selector == "":
		return errors.New("-requests-selector is required: the series selector of " + productionRequestCounter)
	case *sessionsQuery == "":
		return errors.New("-sessions-query is required: the PromQL query of the listener's live sessions")
	case *prometheusAPI == "":
		return errors.New("-prometheus-api is required: the Managed Prometheus query base")
	case (*view == "") != (*project == ""):
		return errors.New("-view and -project go together: the access log's view and the project whose log entries pick its hour")
	}
	snapshot, err := time.Parse(time.RFC3339, *snapshotFlag)
	if err != nil {
		return fmt.Errorf("-snapshot: %w", err)
	}
	snapshot = snapshot.UTC()
	to := snapshot.Truncate(time.Hour)
	from := to.Add(-24 * time.Hour)
	tokens, err := tokenSource(ctx)
	if err != nil {
		return err
	}
	client := &http.Client{Timeout: 2 * time.Minute}
	peak := productionPeak{Schema: productionPeakSchema, Snapshot: snapshot, From: from, To: to, Selector: *selector,
		CoverageQuery: "sum(" + *selector + ")", Hours: make([]productionPeakHour, 24)}
	for i := range peak.Hours {
		peak.Hours[i].Hour = from.Add(time.Duration(i) * time.Hour)
	}
	covered, err := readPromRange(ctx, client, *prometheusAPI, tokens, peak.CoverageQuery, from, to, time.Minute)
	var noSeries promNoSeriesError
	if err != nil && !errors.As(err, &noSeries) {
		return err
	}
	for _, p := range covered {
		if i := int(p.At.Sub(from) / time.Hour); i >= 0 && i < len(peak.Hours) {
			peak.Hours[i].CoveredMinutes++
		}
	}
	var uncovered []string
	for _, h := range peak.Hours {
		if h.CoveredMinutes < 60 {
			uncovered = append(uncovered, fmt.Sprintf("%s (%d of 60 minutes)", h.Hour.Format(productionHourLayout), h.CoveredMinutes))
		}
	}
	if len(uncovered) == 0 {
		if err := countProductionHoursByCounter(ctx, client, *prometheusAPI, tokens, &peak); err != nil {
			return err
		}
	} else {
		peak.Fallback = fmt.Sprintf("the scrape of %s has no point in some minute of %d of the 24 hours: %s", peak.CoverageQuery, len(uncovered), strings.Join(uncovered, ", "))
		if *view == "" {
			return errors.New(peak.Fallback + "; give -view and -project to count the busiest hour from the access log, so nothing was written")
		}
		lr := &loggingReader{client: client, base: *loggingAPI, tokens: tokens, views: []string{*view}, pacing: pacing}
		if err := countProductionBusiestHourByAccessLog(ctx, client, *monitoringAPI, tokens, *project, lr, *view, &peak); err != nil {
			return err
		}
	}
	if peak.Sessions, err = readListenerPeak(ctx, client, *prometheusAPI, tokens, *sessionsQuery, from, to); err != nil {
		return err
	}
	if err := writeIndentedJSON(*out, peak); err != nil {
		return err
	}
	newLogger("production-peak").Printf("wrote %s: from %s, the busiest hour %s, %d requests (%.1f a second); the listener's peak %g live sessions, mean %.1f",
		*out, peak.Source, peak.Busiest.Hour.Format(productionHourLayout), peak.Busiest.Requests, peak.Busiest.PerSecond, peak.Sessions.Peak, peak.Sessions.Mean)
	return nil
}

func countProductionHoursByCounter(ctx context.Context, client *http.Client, api string, tokens oauth2.TokenSource, peak *productionPeak) error {
	peak.Source, peak.CountQuery = productionSourcePrometheus, "sum(increase("+peak.Selector+"[1h]))"
	counts, err := readPromRange(ctx, client, api, tokens, peak.CountQuery, peak.From.Add(time.Hour), peak.To.Add(time.Hour), time.Hour)
	if err != nil {
		return err
	}
	for _, p := range counts {
		if i := int(p.At.Sub(peak.From)/time.Hour) - 1; i >= 0 && i < len(peak.Hours) {
			n := int64(math.Round(p.Value))
			peak.Hours[i].Requests = &n
		}
	}
	busiest := 0
	for i, h := range peak.Hours {
		if h.Requests == nil {
			return fmt.Errorf("%s gives no count of the hour from %s, which the scrape covers", peak.CountQuery, h.Hour.Format(productionHourLayout))
		}
		if *h.Requests > *peak.Hours[busiest].Requests {
			busiest = i
		}
	}
	n := *peak.Hours[busiest].Requests
	peak.Busiest = productionBusiestHour{Hour: peak.Hours[busiest].Hour, Requests: n, PerSecond: float64(n) / time.Hour.Seconds(),
		PickedBy: "the requests of each hour by Dispatch's request counter"}
	return nil
}

func countProductionBusiestHourByAccessLog(ctx context.Context, client *http.Client, monitoringAPI string, tokens oauth2.TokenSource, project string, lr *loggingReader, view string, peak *productionPeak) error {
	entries, err := readLogEntryHours(ctx, client, monitoringAPI, tokens, project, peak.From, peak.To)
	if err != nil {
		return err
	}
	busiest := 0
	for i := range peak.Hours {
		n := entries[peak.Hours[i].Hour]
		peak.Hours[i].LogEntries = &n
		if n > *peak.Hours[busiest].LogEntries {
			busiest = i
		}
	}
	hour := peak.Hours[busiest].Hour
	sched, err := captureMixSchedule(ctx, lr, view, hour, nil, nil)
	if err != nil {
		return fmt.Errorf("the count of the request lines of %s, the hour of the most log entries: %w", hour.Format(productionHourLayout), err)
	}
	peak.Source, peak.LogEntryFilter, peak.View, peak.RequestFilter = productionSourceAccessLog, logEntryFilter, view, sched.Source.Filter
	peak.Busiest = productionBusiestHour{Hour: hour, Requests: sched.Total, PerSecond: float64(sched.Total) / time.Hour.Seconds(),
		PickedBy: "the container's log entries of each hour (" + logEntryMetric + "), not its request lines alone; the hour's request lines counted exactly"}
	return nil
}

func readListenerPeak(ctx context.Context, client *http.Client, api string, tokens oauth2.TokenSource, query string, from, to time.Time) (productionListenerSessions, error) {
	points, err := readPromRange(ctx, client, api, tokens, query, from, to, mixSessionsStep)
	if err != nil {
		return productionListenerSessions{}, err
	}
	if len(points) == 0 {
		return productionListenerSessions{}, fmt.Errorf("%s answered a series with no point from %s to %s", query, from.Format(time.RFC3339), to.Format(time.RFC3339))
	}
	s := productionListenerSessions{Query: query, Definition: listenerSessionsDefinition, Points: len(points), Peak: points[0].Value, PeakAt: points[0].At}
	var sum float64
	for _, p := range points {
		sum += p.Value
		if p.Value > s.Peak {
			s.Peak, s.PeakAt = p.Value, p.At
		}
	}
	s.Mean = sum / float64(len(points))
	return s, nil
}
