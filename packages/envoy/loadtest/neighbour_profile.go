package main

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"golang.org/x/oauth2"
)

// insightsMetricPrefix is the family of Query Insights' metrics on Cloud Monitoring, each on the
// resource type cloudsql_instance_database, one series per database and user (aggregate/*), all
// CUMULATIVE (https://cloud.google.com/monitoring/api/metrics_gcp_c, cloudsql).
const insightsMetricPrefix = "cloudsql.googleapis.com/database/postgresql/insights/"

// The instance-level series the profile and neighbour-cpu read beside Query Insights, on the
// instance's cloudsql_database resource: its vCPUs, the cores cpu/utilization is a share of, and
// each database's blocks read by source (disk, buffer_cache), a DELTA series.
const (
	neighbourReservedCoresMetric = "cloudsql.googleapis.com/database/cpu/reserved_cores"
	neighbourBlocksReadMetric    = "cloudsql.googleapis.com/database/postgresql/blocks_read_count"
)

// groupedSeriesRead is one series of a grouped read: the labels it was grouped by, resource and
// metric labels in one map, and its aligned points.
type groupedSeriesRead struct {
	labels map[string]string
	points []cloudsqlPoint
}

// groupedAnswerJSON is the part of projects.timeSeries.list's answer a grouped read needs.
type groupedAnswerJSON struct {
	TimeSeries []struct {
		Metric struct {
			Labels map[string]string `json:"labels"`
		} `json:"metric"`
		Resource struct {
			Labels map[string]string `json:"labels"`
		} `json:"resource"`
		Points []struct {
			Interval struct {
				EndTime time.Time `json:"endTime"`
			} `json:"interval"`
			Value cloudsqlValue `json:"value"`
		} `json:"points"`
	} `json:"timeSeries"`
	NextPageToken string `json:"nextPageToken"`
}

// insightsFilter selects one Query Insights metric of the instance's databases.
func insightsFilter(metric, project, instance string) string {
	return fmt.Sprintf(`metric.type=%q AND resource.type="cloudsql_instance_database" AND resource.labels.resource_id=%q`,
		metric, cloudsqlDatabaseID(project, instance))
}

// readGroupedSeries reads the series filter selects from ws to we, each aligned over period by
// aligner and summed over every label but groupBy (REDUCE_SUM). readCloudSQLSeries reads one
// instance-level series and refuses a second; these metrics are one series per database, source or
// data type, which only a grouped read can sum. Every failure is refused by name, as that read's
// are, never written as a zero.
func readGroupedSeries(ctx context.Context, client *http.Client, base string, tokens oauth2.TokenSource, project, metric, filter, aligner string, groupBy []string, period time.Duration, ws, we time.Time) ([]groupedSeriesRead, error) {
	endpoint := strings.TrimSuffix(base, "/") + "/v3/projects/" + url.PathEscape(project) + "/timeSeries"
	var out []groupedSeriesRead
	pageToken := ""
	for page := 1; ; page++ {
		q := url.Values{}
		q.Set("filter", filter)
		q.Set("interval.startTime", ws.UTC().Format(time.RFC3339))
		q.Set("interval.endTime", we.UTC().Format(time.RFC3339))
		q.Set("aggregation.alignmentPeriod", promDuration(period))
		q.Set("aggregation.perSeriesAligner", aligner)
		q.Set("aggregation.crossSeriesReducer", "REDUCE_SUM")
		for _, field := range groupBy {
			q.Add("aggregation.groupByFields", field)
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
			return nil, fmt.Errorf("the read of %s: %w", metric, err)
		}
		req.Header.Set("Authorization", bearer)
		resp, err := client.Do(req)
		if err != nil {
			return nil, fmt.Errorf("the read of %s failed: %w", metric, err)
		}
		b, readErr := io.ReadAll(io.LimitReader(resp.Body, 1<<24))
		resp.Body.Close()
		if readErr != nil {
			return nil, fmt.Errorf("the read of %s failed: %w", metric, readErr)
		}
		if resp.StatusCode != http.StatusOK {
			return nil, fmt.Errorf("the read of %s for project %s was answered %d by Cloud Monitoring: %s", metric, project, resp.StatusCode, trunc(b))
		}
		var answer groupedAnswerJSON
		if err := json.Unmarshal(b, &answer); err != nil {
			return nil, fmt.Errorf("Cloud Monitoring's answer for %s did not decode as a timeSeries list: %w: %s", metric, err, trunc(b))
		}
		for _, s := range answer.TimeSeries {
			read := groupedSeriesRead{labels: map[string]string{}}
			for k, v := range s.Resource.Labels {
				read.labels[k] = v
			}
			for k, v := range s.Metric.Labels {
				read.labels[k] = v
			}
			for i, p := range s.Points {
				v, ok := p.Value.number()
				if !ok {
					return nil, fmt.Errorf("point %d of Cloud Monitoring's %s series %v carries no value", i, metric, read.labels)
				}
				read.points = append(read.points, cloudsqlPoint{At: p.Interval.EndTime, Value: v})
			}
			out = append(out, read)
		}
		if answer.NextPageToken == "" {
			return out, nil
		}
		if page == cloudsqlPageMax {
			return nil, fmt.Errorf("Cloud Monitoring is still paging %s after %d pages", metric, cloudsqlPageMax)
		}
		pageToken = answer.NextPageToken
	}
}

// neighbourHourIndex is the hour of day a point whose aligned period ended at end belongs to,
// and false outside the day.
func neighbourHourIndex(dayStart, end time.Time, period time.Duration) (int, bool) {
	start := end.Add(-period)
	h := int(start.Sub(dayStart) / time.Hour)
	return h, !start.Before(dayStart) && h < 24
}

// neighbourHourMeans is the mean of each hour's minute points, null for an hour with none.
func neighbourHourMeans(points []cloudsqlPoint, dayStart time.Time) [24]*float64 {
	var sum [24]float64
	var n [24]int
	for _, p := range points {
		if h, ok := neighbourHourIndex(dayStart, p.At, cloudsqlAlignment); ok {
			sum[h] += p.Value
			n[h]++
		}
	}
	var out [24]*float64
	for h := range out {
		if n[h] > 0 {
			out[h] = new(sum[h] / float64(n[h]))
		}
	}
	return out
}

// neighbourProfileReads are the grouped reads one profile takes: each database's hourly
// execution, I/O and lock time and blocks read by source over the day.
type neighbourProfileReads struct {
	exec, io, lock    map[string]*[24]float64
	disk, bufferCache map[string]*[24]float64
}

// neighbourDatabaseSizes is -database-sizes: every database's pg_database_size on production, as
// psql --csv prints INFRA's controller's one read, and when and where it was read.
type neighbourDatabaseSizes struct {
	readAt time.Time
	source string
	bytes  map[string]int64
}

// neighbourSizesMaxAge is how old the read may be: the profile is made just before the campaign,
// and an older read may miss what the databases have grown or shrunk by since.
const neighbourSizesMaxAge = 7 * 24 * time.Hour

// neighbourSizesHeader is psql --csv's header for the controller's statement:
// select now() as read_at, datname, pg_database_size(datname) as bytes from pg_database order by datname;
var neighbourSizesHeader = []string{"read_at", "datname", "bytes"}

// neighbourReadAtLayouts are the forms read_at takes: RFC 3339, and psql's timestamptz, whose
// offset is hours alone or hours and minutes. Each takes fractional seconds when parsing.
var neighbourReadAtLayouts = []string{time.RFC3339, "2006-01-02 15:04:05-07", "2006-01-02 15:04:05-07:00"}

// readNeighbourDatabaseSizes reads -database-sizes, refusing, naming why, another header, a file
// with no row, a malformed row, a database twice, two read_at values and a read more than
// neighbourSizesMaxAge before now.
func readNeighbourDatabaseSizes(path string, now time.Time) (neighbourDatabaseSizes, error) {
	out := neighbourDatabaseSizes{source: "pg_database_size per database (psql --csv), from " + path, bytes: map[string]int64{}}
	f, err := os.Open(path)
	if err != nil {
		return out, fmt.Errorf("-database-sizes: %w", err)
	}
	defer f.Close()
	r := csv.NewReader(f)
	r.FieldsPerRecord = -1
	header, err := r.Read()
	if err != nil && !errors.Is(err, io.EOF) {
		return out, fmt.Errorf("-database-sizes %s: %w", path, err)
	}
	if !slices.Equal(header, neighbourSizesHeader) {
		return out, fmt.Errorf("-database-sizes %s has header %q, want %q, psql --csv's for the controller's read", path, strings.Join(header, ","), strings.Join(neighbourSizesHeader, ","))
	}
	for {
		rec, err := r.Read()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return out, fmt.Errorf("-database-sizes %s: %w", path, err)
		}
		line, _ := r.FieldPos(0)
		if len(rec) != len(neighbourSizesHeader) {
			return out, fmt.Errorf("-database-sizes %s line %d holds %d fields, want read_at,datname,bytes", path, line, len(rec))
		}
		at, err := parseNeighbourReadAt(rec[0])
		if err != nil {
			return out, fmt.Errorf("-database-sizes %s line %d: %w", path, line, err)
		}
		name := rec[1]
		bytes, err := strconv.ParseInt(rec[2], 10, 64)
		switch {
		case name == "":
			return out, fmt.Errorf("-database-sizes %s line %d holds no datname", path, line)
		case err != nil || bytes < 0:
			return out, fmt.Errorf("-database-sizes %s line %d: bytes %q is not a count of bytes", path, line, rec[2])
		}
		if _, ok := out.bytes[name]; ok {
			return out, fmt.Errorf("-database-sizes %s line %d names %s twice", path, line, name)
		}
		if len(out.bytes) == 0 {
			out.readAt = at
		} else if !at.Equal(out.readAt) {
			return out, fmt.Errorf("-database-sizes %s line %d: read_at %s beside %s, two read_at values, so the file is not one read",
				path, line, at.Format(time.RFC3339Nano), out.readAt.Format(time.RFC3339Nano))
		}
		out.bytes[name] = bytes
	}
	if len(out.bytes) == 0 {
		return out, fmt.Errorf("-database-sizes %s holds no row: want one a database, as the controller's read prints them", path)
	}
	if age := now.Sub(out.readAt); age > neighbourSizesMaxAge {
		return out, fmt.Errorf("-database-sizes %s was read at %s, %s before now, more than 7 days: read the sizes again just before the campaign",
			path, out.readAt.Format(time.RFC3339), age.Round(time.Minute))
	}
	return out, nil
}

// parseNeighbourReadAt is read_at in any of neighbourReadAtLayouts.
func parseNeighbourReadAt(text string) (time.Time, error) {
	for _, layout := range neighbourReadAtLayouts {
		if at, err := time.Parse(layout, text); err == nil {
			return at.UTC(), nil
		}
	}
	return time.Time{}, fmt.Errorf("read_at %q is neither RFC 3339 nor psql's timestamptz (2026-12-22 13:58:19.123+00)", text)
}

func runNeighbourProfile(args []string) error {
	return neighbourProfileCommand(args, googleTokenSource)
}

// neighbourProfileCommand is loadgen neighbour-profile with where its access tokens come from.
func neighbourProfileCommand(args []string, tokenSource func(context.Context) (oauth2.TokenSource, error)) error {
	fs := newCommandFlagSet("neighbour-profile", "-project <project> -instance <name> -day <YYYY-MM-DD> -hour <0-23> -database-sizes <file> -out <file> [flags]",
		`Reads from Cloud Monitoring, as this process's Google identity (Application Default Credentials, so
in the issue pod and never in a run's Job), and from no database, one UTC day of production's
instance, and writes the profile of the neighbour load's two groups: broker, the broker's database,
and daemons, every other database but -dispatch-database and the system databases (postgres,
template0, template1, cloudsqladmin, which every instance carries already). For each group:
  - its CPU estimate in each hour, its databases' share of the instance's execution − I/O − lock time
    (Query Insights' aggregate series) times the instance's CPU (cpu/utilization times
    reserved_cores), and its CPU target, the estimate in the replay's hour (-hour) times -multiple,
    beside its own busiest hour of the day times -multiple;
  - its block target: its databases' blocks read in the replay's hour from disk and from the buffer
    cache (blocks_read_count), each times -multiple, within 25%;
  - its size: `+neighbourSizeRule+`;
  - each of its databases with its share, CPU estimate, blocks and bytes.
-database-sizes is psql --csv's output of INFRA's controller's one read of production:
  select now() as read_at, datname, pg_database_size(datname) as bytes from pg_database order by datname;
Its read_at, RFC 3339 or psql's 2026-12-22 13:58:19.123+00, is one for every row, and at most 7
days before now. It is refused, naming why, with no row, a malformed row, two read_at values, an
older read, or without a database the day's Query Insights names. The profile records its read_at
and the file it came from. The file names neither the instance nor its project. loadgen
neighbour-seed and neighbour-drive read it in the run.`)
	project := fs.String("project", "", "the Google project of production's instance (required)")
	instance := fs.String("instance", "", "production's Cloud SQL instance, whose resource_id is <project>:<instance> (required)")
	day := fs.String("day", "", "the replayed mix's UTC day, YYYY-MM-DD (required)")
	hour := fs.String("hour", "", "the replay's hour of -day, 0-23, as loadgen replay-plan prints it in tenfold.hour (required)")
	databaseSizes := fs.String("database-sizes", "", "psql --csv's output of the controller's read of production's pg_database_size per database (required)")
	multiple := fs.Float64("multiple", 10, "the multiple of each group's measured load the run carries")
	dispatchDB := fs.String("dispatch-database", "dispatch", "the database the replay carries, which no group holds")
	out := fs.String("out", "", "where the profile is written (required)")
	api := fs.String("api", cloudsqlMonitoringBase, "Cloud Monitoring's base URL, for a test server")
	if err := parseCommandFlags(fs, args); err != nil {
		return err
	}
	dayStart, err := time.Parse(time.DateOnly, *day)
	h, hourErr := strconv.Atoi(*hour)
	switch {
	case fs.NArg() > 0:
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	case *project == "":
		return errors.New("-project is required: the Google project of production's instance")
	case *instance == "":
		return errors.New("-instance is required: production's Cloud SQL instance")
	case err != nil:
		return fmt.Errorf("-day %q is not a date YYYY-MM-DD", *day)
	case *hour == "":
		return errors.New("-hour is required: the replay's hour of -day, 0-23")
	case hourErr != nil || h < 0 || h > 23:
		return fmt.Errorf("-hour must be 0 to 23, not %q", *hour)
	case *databaseSizes == "":
		return errors.New("-database-sizes is required: psql --csv's output of the controller's read of production's database sizes")
	case *multiple <= 0:
		return fmt.Errorf("-multiple must be above 0, not %g", *multiple)
	case *out == "":
		return errors.New("-out is required: where the profile is written")
	}
	sizes, err := readNeighbourDatabaseSizes(*databaseSizes, time.Now())
	if err != nil {
		return err
	}
	ctx := context.Background()
	tokens, err := tokenSource(ctx)
	if err != nil {
		return err
	}
	p, err := readNeighbourProfileFrom(ctx, neighbourProfileInputs{api: *api, tokens: tokens, project: *project, instance: *instance,
		dayStart: dayStart, hour: h, sizes: sizes, multiple: *multiple, dispatchDB: *dispatchDB})
	if err != nil {
		return err
	}
	if err := writeIndentedJSON(*out, p); err != nil {
		return err
	}
	logger := newLogger("neighbour-profile")
	for _, g := range p.Groups {
		logger.Printf("%s: CPU target %.3f s/s (hour %d), busiest %.3f (hour %d); blocks target %.0f/s; %d bytes over %d databases",
			g.Name, g.Target.TargetCPUSPerS, g.Target.Hour, g.Busiest.TargetCPUSPerS, g.Busiest.Hour, g.Blocks.TargetTotalPerS, g.Bytes, len(g.Databases))
	}
	logger.Printf("wrote %s", *out)
	return nil
}

// neighbourProfileInputs are one profile's flags.
type neighbourProfileInputs struct {
	api               string
	tokens            oauth2.TokenSource
	project, instance string
	dayStart          time.Time
	hour              int
	sizes             neighbourDatabaseSizes
	multiple          float64
	dispatchDB        string
}

// readNeighbourProfileFrom takes the profile's reads and computes it.
func readNeighbourProfileFrom(ctx context.Context, in neighbourProfileInputs) (neighbourProfile, error) {
	dayEnd := in.dayStart.Add(24 * time.Hour)
	hourStart := in.dayStart.Add(time.Duration(in.hour) * time.Hour)
	hourEnd := hourStart.Add(time.Hour)
	databaseID := cloudsqlDatabaseID(in.project, in.instance)
	instanceSeries := func(metric string) ([]cloudsqlPoint, error) {
		return readCloudSQLSeries(ctx, shortClient, in.api, in.tokens, in.project, metric, cloudsqlAlignMean, databaseID, in.dayStart, dayEnd)
	}
	cpu, err := instanceSeries(cloudsqlCPUMetric)
	if err != nil {
		return neighbourProfile{}, err
	}
	cores, err := instanceSeries(neighbourReservedCoresMetric)
	if err != nil {
		return neighbourProfile{}, err
	}
	p := neighbourProfile{
		Day: in.dayStart.Format(time.DateOnly), Hour: in.hour, From: hourStart, To: hourEnd, Multiple: in.multiple,
		Source: "Cloud Monitoring alone for the load: the instance's " + cloudsqlCPUMetric + " and " + neighbourReservedCoresMetric +
			" (60 s means, averaged per hour), " + neighbourBlocksReadMetric + " per database and source and Query Insights' " +
			insightsMetricPrefix + "aggregate/{execution,io,lock}_time per database (each hour's increase); the sizes from -database-sizes",
	}
	p.Instance.DispatchDatabase = in.dispatchDB
	p.Instance.Utilization = neighbourHourMeans(cpu, in.dayStart)
	p.Instance.ReservedCores = neighbourHourMeans(cores, in.dayStart)
	for h := range 24 {
		if u, c := p.Instance.Utilization[h], p.Instance.ReservedCores[h]; u != nil && c != nil {
			p.Instance.CPUSecondsPerSecond[h] = new(*u * *c)
		}
	}
	if p.Instance.Utilization[in.hour] == nil {
		return neighbourProfile{}, errNoCloudSQLSample(cloudsqlCPUMetric, databaseID, hourStart, hourEnd)
	}
	if p.Instance.ReservedCores[in.hour] == nil {
		return neighbourProfile{}, errNoCloudSQLSample(neighbourReservedCoresMetric, databaseID, hourStart, hourEnd)
	}
	reads, err := readNeighbourGrouped(ctx, in)
	if err != nil {
		return neighbourProfile{}, err
	}
	p.Size = neighbourSize{ReadAt: in.sizes.readAt, Source: in.sizes.source, Rule: neighbourSizeRule}

	at := func(m map[string]*[24]float64, db string, h int) float64 {
		if v := m[db]; v != nil {
			return v[h]
		}
		return 0
	}
	statementS := func(db string, h int) float64 {
		return max(0, at(reads.exec, db, h)-at(reads.io, db, h)-at(reads.lock, db, h)) / 1e6 / time.Hour.Seconds()
	}
	for h := range 24 {
		for db := range reads.exec {
			p.Instance.StatementSPerS[h] += statementS(db, h)
		}
	}
	shareOf := func(s float64, h int) float64 {
		if total := p.Instance.StatementSPerS[h]; total > 0 {
			return s / total
		}
		return 0
	}

	names := map[string]bool{}
	for _, m := range []map[string]*[24]float64{reads.exec, reads.disk, reads.bufferCache} {
		for db := range m {
			names[db] = true
		}
	}
	var unsized []string
	for db := range names {
		if _, ok := in.sizes.bytes[db]; !ok {
			unsized = append(unsized, db)
		}
	}
	if len(unsized) > 0 {
		slices.Sort(unsized)
		return neighbourProfile{}, fmt.Errorf("-database-sizes holds no size for %s, which the day's Query Insights names, so its size is unknown: read the sizes again on production",
			strings.Join(unsized, ", "))
	}
	for db := range in.sizes.bytes {
		names[db] = true
	}
	perHour := time.Hour.Seconds()
	groups := map[string]*neighbourGroup{}
	for _, name := range neighbourGroups {
		groups[name] = &neighbourGroup{Name: name}
	}
	for _, db := range slices.Sorted(func(yield func(string) bool) {
		for db := range names {
			if !yield(db) {
				return
			}
		}
	}) {
		name := neighbourGroupOf(db, in.dispatchDB)
		if name == "" {
			if db != in.dispatchDB {
				p.Excluded = append(p.Excluded, neighbourExcluded{Name: db, InstanceShare: shareOf(statementS(db, in.hour), in.hour),
					Reason: "a system database, which every Cloud SQL instance, the run's included, holds and loads already"})
			}
			continue
		}
		g := groups[name]
		member := neighbourMember{Name: db, InstanceShare: shareOf(statementS(db, in.hour), in.hour),
			BlocksPerSecond: (at(reads.disk, db, in.hour) + at(reads.bufferCache, db, in.hour)) / perHour, Bytes: in.sizes.bytes[db]}
		if cpuH := p.Instance.CPUSecondsPerSecond[in.hour]; cpuH != nil {
			member.CPUSecondsPerSecond = member.InstanceShare * *cpuH
		}
		g.Databases = append(g.Databases, member)
		g.ExecMsPerSecond += at(reads.exec, db, in.hour) / 1e3 / perHour
		g.IOMsPerSecond += at(reads.io, db, in.hour) / 1e3 / perHour
		g.LockMsPerSecond += at(reads.lock, db, in.hour) / 1e3 / perHour
		g.Blocks.DiskPerS += at(reads.disk, db, in.hour) / perHour
		g.Blocks.BufferCachePerS += at(reads.bufferCache, db, in.hour) / perHour
		g.Bytes += member.Bytes
	}
	for _, name := range neighbourGroups {
		g := groups[name]
		busiest := -1
		for h := range 24 {
			cpuH := p.Instance.CPUSecondsPerSecond[h]
			if cpuH == nil {
				continue
			}
			s := 0.0
			for _, m := range g.Databases {
				s += statementS(m.Name, h)
			}
			g.CPUSecondsPerSecond[h] = new(shareOf(s, h) * *cpuH)
			if busiest < 0 || *g.CPUSecondsPerSecond[h] > *g.CPUSecondsPerSecond[busiest] {
				busiest = h
			}
		}
		target := *g.CPUSecondsPerSecond[in.hour]
		g.Target = neighbourCPUTarget{Hour: in.hour, CPUSecondsPerSecond: target, TargetCPUSPerS: target * in.multiple}
		top := *g.CPUSecondsPerSecond[busiest]
		g.Busiest = neighbourCPUTarget{Hour: busiest, CPUSecondsPerSecond: top, TargetCPUSPerS: top * in.multiple}
		g.InstanceShare = target / *p.Instance.CPUSecondsPerSecond[in.hour]
		g.Blocks.TargetDiskPerS, g.Blocks.TargetBufferCachePerS = g.Blocks.DiskPerS*in.multiple, g.Blocks.BufferCachePerS*in.multiple
		g.Blocks.TargetTotalPerS = g.Blocks.TargetDiskPerS + g.Blocks.TargetBufferCachePerS
		g.Blocks.Tolerance = neighbourBlockTolerance
		p.Groups = append(p.Groups, *g)
	}
	return p, nil
}

// readNeighbourGrouped takes the grouped reads of one profile over the day's hours.
func readNeighbourGrouped(ctx context.Context, in neighbourProfileInputs) (neighbourProfileReads, error) {
	reads := neighbourProfileReads{
		exec: map[string]*[24]float64{}, io: map[string]*[24]float64{}, lock: map[string]*[24]float64{},
		disk: map[string]*[24]float64{}, bufferCache: map[string]*[24]float64{},
	}
	dayEnd := in.dayStart.Add(24 * time.Hour)
	databaseID := cloudsqlDatabaseID(in.project, in.instance)
	hourly := func(into map[string]*[24]float64, db string, s groupedSeriesRead) {
		if into[db] == nil {
			into[db] = &[24]float64{}
		}
		for _, pt := range s.points {
			if h, ok := neighbourHourIndex(in.dayStart, pt.At, time.Hour); ok {
				into[db][h] += pt.Value
			}
		}
	}
	for _, m := range []struct {
		metric string
		into   map[string]*[24]float64
	}{{"aggregate/execution_time", reads.exec}, {"aggregate/io_time", reads.io}, {"aggregate/lock_time", reads.lock}} {
		metric := insightsMetricPrefix + m.metric
		series, err := readGroupedSeries(ctx, shortClient, in.api, in.tokens, in.project, metric, insightsFilter(metric, in.project, in.instance),
			"ALIGN_DELTA", []string{"resource.label.database"}, time.Hour, in.dayStart, dayEnd)
		if err != nil {
			return reads, err
		}
		for _, s := range series {
			hourly(m.into, s.labels["database"], s)
		}
	}
	series, err := readGroupedSeries(ctx, shortClient, in.api, in.tokens, in.project, neighbourBlocksReadMetric, cloudsqlFilter(neighbourBlocksReadMetric, databaseID),
		"ALIGN_DELTA", []string{"metric.label.database", "metric.label.source"}, time.Hour, in.dayStart, dayEnd)
	if err != nil {
		return reads, err
	}
	for _, s := range series {
		switch s.labels["source"] {
		case "disk":
			hourly(reads.disk, s.labels["database"], s)
		case "buffer_cache":
			hourly(reads.bufferCache, s.labels["database"], s)
		default:
			return reads, fmt.Errorf("%s answered a series of source %q, neither disk nor buffer_cache", neighbourBlocksReadMetric, s.labels["source"])
		}
	}
	return reads, nil
}
