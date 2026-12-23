package main

import (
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
	"slices"
	"strings"
	"time"

	"golang.org/x/oauth2"
)

// neighbourCPUFileName is the file loadgen neighbour-cpu writes beside neighbour.json.
const neighbourCPUFileName = "neighbour-cpu.json"

// The series neighbour-cpu reads of the run's instance: its CPU seconds (a DELTA), its vCPUs (a
// GAUGE), each database's blocks read by source (a DELTA), and Query Insights' aggregate times per
// database.
const (
	neighbourCPUUsageMetric   = "cloudsql.googleapis.com/database/cpu/usage_time"
	neighbourVCPUsMetric      = "cloudsql.googleapis.com/database/cpu/reserved_cores"
	neighbourBlocksReadMetric = "cloudsql.googleapis.com/database/postgresql/blocks_read_count"
	insightsMetricPrefix      = "cloudsql.googleapis.com/database/postgresql/insights/"
)

// The sources of a run's shares of the instance's statement time.
const (
	neighbourShareInsights   = "query insights: execution − I/O − lock time of every database"
	neighbourShareStatements = "pg_stat_statements of the neighbour databases alone, from neighbour.json (Query Insights held no series of the run's instance), so the share holds no other database's time"
)

// neighbourCPUFile is neighbour-cpu.json: the run's instance's CPU in each minute of
// neighbour.json's measured hour, each group's and each database's CPU and block accesses by
// source beside its targets, each database's work, every neighbour database's work by its mix's
// source, and the verdict a calibration is judged by: each group's CPU at least its target and at
// most 10% above it over the hour, in the minute the target is at its p95 and in the minute it is
// highest, and its block accesses within 25% over the hour. A miss is reported and the command
// still ends 0. A run of the writes alone is judged against no target: its databases' work is the
// W10 the profile's factor takes. A run of the whole load posts the neighbours' instance tier.
type neighbourCPUFile struct {
	ProfileSHA256       string           `json:"profile_sha256"`
	Hour                time.Time        `json:"hour"`
	Multiple            float64          `json:"multiple"`
	WritesOnly          bool             `json:"writes_only"`
	WindowStart         time.Time        `json:"window_start"`
	WindowEnd           time.Time        `json:"window_end"`
	CPUSecondsPerSecond neighbourMinutes `json:"cpu_s_per_s"`
	// VCPUs is the run's instance's vCPUs (cpu/reserved_cores), and MeasuredCPU every group's CPU
	// together in each minute, which a tier run holds against its vCPUs.
	VCPUs       int                    `json:"vcpus"`
	MeasuredCPU neighbourMinutes       `json:"measured_cpu_s_per_s"`
	ShareSource string                 `json:"share_source"`
	Groups      []neighbourCPUGroup    `json:"groups"`
	Databases   []neighbourCPUDatabase `json:"databases"`
	// Sources is each source's share of every neighbour database's work, at the multiple, as the
	// profile took it.
	Sources []neighbourSourceShare `json:"sources"`
	Meets   bool                   `json:"meets"`
	Misses  []string               `json:"misses,omitempty"`
	// Tier is the neighbours' instance tier the CPU target gives, and OwnWorkTier the one the
	// own work target gives beside it, each from the CPU of every tier run.
	Tier        *neighbourTier `json:"tier,omitempty"`
	OwnWorkTier *neighbourTier `json:"own_work_tier,omitempty"`
}

// neighbourCPUDatabase is one database's work in each minute of the run, µs at the run's
// multiple: its test database's execution − I/O − lock time from Query Insights, or without
// Query Insights its statements' execution time from neighbour.json's pg_stat_statements minutes;
// and its CPU (its share of that work times the instance's CPU) and blocks read a second by
// source beside its targets.
type neighbourCPUDatabase struct {
	Name              string           `json:"name"`
	TestDatabase      string           `json:"test_database"`
	Group             string           `json:"group"`
	WorkUs            neighbourMinutes `json:"work_us"`
	CPU               neighbourMinutes `json:"cpu_s_per_s"`
	CPUTarget         neighbourMinutes `json:"cpu_target_s_per_s"`
	Disk              neighbourMinutes `json:"disk_per_s"`
	BufferCache       neighbourMinutes `json:"buffer_cache_per_s"`
	DiskTarget        neighbourMinutes `json:"disk_target_per_s"`
	BufferCacheTarget neighbourMinutes `json:"buffer_cache_target_per_s"`
}

// neighbourCPUGroup is one group's test databases in each minute beside its targets. Its CPU is
// judged over the hour and in two minutes of the target's: the one the target is at its p95 in
// (nearest rank over the hour) and the one it is highest in, each named by its index in the hour,
// its start in the measured hour (…_at) and its start in the replayed hour (…_replayed_at).
type neighbourCPUGroup struct {
	Name               string           `json:"name"`
	TestDatabases      []string         `json:"test_databases"`
	CPU                neighbourMinutes `json:"cpu_s_per_s"`
	CPUTarget          neighbourMinutes `json:"cpu_target_s_per_s"`
	CPUHourOfTarget    float64          `json:"cpu_hour_of_target"`
	CPUP95Minute       int              `json:"cpu_p95_minute"`
	CPUP95MinuteAt     time.Time        `json:"cpu_p95_minute_at"`
	CPUP95ReplayedAt   time.Time        `json:"cpu_p95_replayed_at"`
	CPUP95OfTarget     float64          `json:"cpu_p95_of_target"`
	CPUPeakMinute      int              `json:"cpu_peak_minute"`
	CPUPeakMinuteAt    time.Time        `json:"cpu_peak_minute_at"`
	CPUPeakReplayedAt  time.Time        `json:"cpu_peak_replayed_at"`
	CPUPeakOfTarget    float64          `json:"cpu_peak_of_target"`
	CPUHourWithin      bool             `json:"cpu_hour_within"`
	CPUP95Within       bool             `json:"cpu_p95_within"`
	CPUPeakWithin      bool             `json:"cpu_peak_within"`
	Disk               neighbourMinutes `json:"disk_per_s"`
	BufferCache        neighbourMinutes `json:"buffer_cache_per_s"`
	DiskTarget         neighbourMinutes `json:"disk_target_per_s"`
	BufferCacheTarget  neighbourMinutes `json:"buffer_cache_target_per_s"`
	BlocksHourOfTarget float64          `json:"blocks_hour_of_target"`
	BlocksHourWithin   bool             `json:"blocks_hour_within"`
}

func runNeighbourCPU(args []string) error { return neighbourCPUCommand(args, googleTokenSource) }

// neighbourCPUCommand is loadgen neighbour-cpu with where its access tokens come from.
func neighbourCPUCommand(args []string, tokenSource func(context.Context) (oauth2.TokenSource, error)) error {
	fs := newCommandFlagSet("neighbour-cpu", "-neighbour <neighbour.json> -project <project> -instance <name> [-tier-runs <file>,...] [-out <file>]",
		`Reads from Cloud Monitoring, as this process's Google identity (Application Default Credentials, so in
the issue pod), the run's instance in each minute of neighbour.json's measured hour: its CPU seconds
(cpu/usage_time), its vCPUs (cpu/reserved_cores), its Query Insights work per database (execution −
I/O − lock, the profile's measure) and each database's blocks read by source (blocks_read_count).
It writes each database's work in each minute (µs at the run's multiple: databases, work_us), and,
for each group and each database, its test databases' CPU in each minute (their share of the work
times the instance's CPU) and block accesses by source beside the targets neighbour.json carries
from the profile (cpu_s_per_s, disk_per_s and buffer_cache_per_s beside cpu_target_s_per_s,
disk_target_per_s and buffer_cache_target_per_s), every group's CPU together
(measured_cpu_s_per_s), each source's share of every neighbour database's work at the multiple
(sources: source, work_share, databases), and the calibration's verdict: each group's CPU at
least its target and at most 10% above it over the hour (cpu_hour_of_target), in the minute its
target is at its p95 (the nearest rank of the target's minutes; cpu_p95_minute, its start in the
measured hour cpu_p95_minute_at and in the replayed hour cpu_p95_replayed_at, cpu_p95_of_target)
and in the minute its target is highest (cpu_peak_minute, cpu_peak_minute_at,
cpu_peak_replayed_at, cpu_peak_of_target), each beside the target in that minute, and its block
accesses within 25% of their target over the hour (blocks_hour_of_target); meets is true only
where every group holds all four, and each miss is named. A miss is reported and the command
ends 0. Where Query Insights holds no series of the run's instance, the work and shares come from
neighbour.json's pg_stat_statements minutes of the neighbour databases alone, and the file says so.
Beside the JSON it writes the comparison with production's figures, to post: -out's name with .md
in place of .json. It gives the calibration's verdict with both judged minutes and their starts,
each source's share of the work, and for
each database its mix's source and why and the share of its work its own statements cover, its
relations' sizes beside their measured sizes, its mix's statements' calls and mean time in each
minute beside production's at the multiple, and in each minute its factor, each write
operation's statements and tuples beside production's at the multiple, and its CPU and block
accesses beside its targets.
A run of the writes alone (neighbour-drive -writes-only), the calibration's first, is judged
against no target: its databases' work is the W10 neighbour-profile -writes-work takes.
A run of the whole load posts the neighbours' instance tier (tier: tier, vcpus, memory_mib, why,
next_run_vcpus where no run decides it yet, and the runs it read), `+neighbourTierRule+`; this
run and each of -tier-runs is a tier run, the CPU measured on an instance of that many vCPUs.
own_work_tier is the tier the profile's own work target gives by the same rule, beside it.
shape-price prices the neighbours' own instance at tier.`)
	neighbourPath := fs.String("neighbour", "", "the run's "+neighbourFileName+", from loadgen neighbour-drive (required)")
	project := fs.String("project", "", "the Google project of the run's instance (required)")
	instance := fs.String("instance", "", "the run's Cloud SQL instance (required)")
	tierRuns := fs.String("tier-runs", "", "comma-separated "+neighbourCPUFileName+" files of the calibration's earlier runs of the whole load alone of the same profile, each on an instance of another tier")
	out := fs.String("out", "", "where the file is written, a name ending in .json, the comparison's Markdown going beside it with .md (default "+neighbourCPUFileName+" beside -neighbour)")
	api := fs.String("api", cloudsqlMonitoringBase, "Cloud Monitoring's base URL, for a test server")
	if err := parseCommandFlags(fs, args); err != nil {
		return err
	}
	switch {
	case fs.NArg() > 0:
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	case *project == "":
		return errors.New("-project is required: the Google project of the run's instance")
	case *instance == "":
		return errors.New("-instance is required: the run's Cloud SQL instance")
	case *neighbourPath == "":
		return errors.New("-neighbour is required: the run's " + neighbourFileName)
	case *out != "" && !strings.HasSuffix(*out, ".json"):
		return fmt.Errorf("-out %q does not end in .json: the comparison's Markdown is written beside it with .md", *out)
	}
	run, _, err := readStepFile[neighbourFile](*neighbourPath, "neighbour file", "a "+neighbourFileName, false)
	if err != nil {
		return err
	}
	if !run.WindowEnd.After(run.WindowStart) || len(run.Groups) == 0 {
		return fmt.Errorf("-neighbour %s holds no measured hour or no group", *neighbourPath)
	}
	var earlier []neighbourTierRun
	for _, path := range splitList(*tierRuns) {
		prior, _, err := readStepFile[neighbourCPUFile](path, "tier run", "a "+neighbourCPUFileName, false)
		switch {
		case err != nil:
			return err
		case prior.WritesOnly:
			return fmt.Errorf("-tier-runs %s is of a run of the writes alone, not of the whole load", path)
		case prior.ProfileSHA256 != run.ProfileSHA256:
			return fmt.Errorf("-tier-runs %s ran profile %s, not this run's %s", path, prior.ProfileSHA256, run.ProfileSHA256)
		}
		earlier = append(earlier, neighbourTierRun{VCPUs: prior.VCPUs, WindowStart: prior.WindowStart, MeasuredCPU: prior.MeasuredCPU})
	}
	if run.WritesOnly && len(earlier) > 0 {
		return errors.New("-tier-runs goes with a run of the whole load, not of the writes alone")
	}
	if *out == "" {
		*out = filepath.Join(filepath.Dir(*neighbourPath), neighbourCPUFileName)
	}
	ctx := context.Background()
	tokens, err := tokenSource(ctx)
	if err != nil {
		return err
	}
	f, err := readNeighbourCPU(ctx, *api, tokens, *project, *instance, run, earlier)
	if err != nil {
		return err
	}
	if err := writeIndentedJSON(*out, f); err != nil {
		return err
	}
	post := strings.TrimSuffix(*out, ".json") + ".md"
	if err := os.WriteFile(post, []byte(renderNeighbourComparison(run, f)), 0o644); err != nil {
		return err
	}
	logger := newLogger("neighbour-cpu")
	for _, g := range f.Groups {
		logger.Printf("%s: CPU %.2f of its target over the hour, %.2f in its target's p95 minute (%d) and %.2f in its highest (%d); blocks %.2f of their target",
			g.Name, g.CPUHourOfTarget, g.CPUP95OfTarget, g.CPUP95Minute, g.CPUPeakOfTarget, g.CPUPeakMinute, g.BlocksHourOfTarget)
	}
	for _, miss := range f.Misses {
		logger.Printf("miss: %s", miss)
	}
	if f.Tier != nil {
		logger.Printf("tier: %s; by own work: %s", f.Tier.Why, f.OwnWorkTier.Why)
	}
	logger.Printf("meets %t; wrote %s and %s", f.Meets, *out, post)
	return nil
}

// minuteIndex is the minute of the hour from start an aligned point ending at end belongs to.
func minuteIndex(start, end time.Time) (int, bool) {
	return minuteOf(start, end.Add(-cloudsqlAlignment), end)
}

// readNeighbourCPU reads the run's instance in each minute of the measured hour and judges it, a
// run of the whole load with earlier, the calibration's tier runs before it, to a tier.
func readNeighbourCPU(ctx context.Context, api string, tokens oauth2.TokenSource, project, instance string, run neighbourFile, earlier []neighbourTierRun) (neighbourCPUFile, error) {
	ws, we := run.WindowStart, run.WindowEnd
	databaseID := cloudsqlDatabaseID(project, instance)
	f := neighbourCPUFile{ProfileSHA256: run.ProfileSHA256, Hour: run.Hour, Multiple: run.Multiple, WritesOnly: run.WritesOnly, WindowStart: ws, WindowEnd: we}
	cpu, err := readCloudSQLSeries(ctx, shortClient, api, tokens, project, neighbourCPUUsageMetric, cloudsqlAlignSum, databaseID, ws, we)
	if err != nil {
		return f, err
	}
	if len(cpu) == 0 {
		return f, errNoCloudSQLSample(neighbourCPUUsageMetric, databaseID, ws, we)
	}
	for _, p := range cpu {
		if m, ok := minuteIndex(ws, p.At); ok {
			f.CPUSecondsPerSecond[m] += p.Value / cloudsqlAlignment.Seconds()
		}
	}
	cores, err := readCloudSQLSeries(ctx, shortClient, api, tokens, project, neighbourVCPUsMetric, cloudsqlAlignMean, databaseID, ws, we)
	if err != nil {
		return f, err
	}
	if len(cores) == 0 {
		return f, errNoCloudSQLSample(neighbourVCPUsMetric, databaseID, ws, we)
	}
	for _, p := range cores {
		f.VCPUs = max(f.VCPUs, int(math.Round(p.Value)))
	}

	statement := map[string]*neighbourMinutes{}
	var total neighbourMinutes
	for metric, sign := range map[string]float64{"aggregate/execution_time": 1, "aggregate/io_time": -1, "aggregate/lock_time": -1} {
		metric = insightsMetricPrefix + metric
		series, err := readGroupedSeries(ctx, shortClient, api, tokens, project, metric, insightsFilter(metric, project, instance),
			"ALIGN_DELTA", []string{"resource.label.database"}, cloudsqlAlignment, ws, we)
		if err != nil {
			return f, err
		}
		for _, s := range series {
			db := s.labels["database"]
			if statement[db] == nil {
				statement[db] = &neighbourMinutes{}
			}
			for _, p := range s.points {
				if m, ok := minuteIndex(ws, p.At); ok {
					statement[db][m] += sign * p.Value
				}
			}
		}
	}
	for _, v := range statement {
		for m := range v {
			v[m] = max(0, v[m])
			total[m] += v[m]
		}
	}
	f.ShareSource = neighbourShareInsights
	if total.sum() == 0 {
		f.ShareSource = neighbourShareStatements
		statement, total = neighbourServerExec(run)
	}

	blocks, err := readGroupedSeries(ctx, shortClient, api, tokens, project, neighbourBlocksReadMetric, cloudsqlFilter(neighbourBlocksReadMetric, databaseID),
		"ALIGN_DELTA", []string{"metric.label.database", "metric.label.source"}, cloudsqlAlignment, ws, we)
	if err != nil {
		return f, err
	}
	disk, bufferCache := map[string]*neighbourMinutes{}, map[string]*neighbourMinutes{}
	for _, s := range blocks {
		into := disk
		if s.labels["source"] == "buffer_cache" {
			into = bufferCache
		}
		db := s.labels["database"]
		if into[db] == nil {
			into[db] = &neighbourMinutes{}
		}
		for _, p := range s.points {
			if m, ok := minuteIndex(ws, p.At); ok {
				into[db][m] += p.Value / cloudsqlAlignment.Seconds()
			}
		}
	}

	// readingOf is a test database's CPU in each minute, its share of the instance's work times
	// the instance's CPU, and its blocks read a second from disk and from the buffer cache.
	readingOf := func(test string) (cpu, fromDisk, fromBuffer neighbourMinutes) {
		if s := statement[test]; s != nil {
			for m := range cpu {
				if total[m] > 0 {
					cpu[m] = s[m] / total[m] * f.CPUSecondsPerSecond[m]
				}
			}
		}
		if d := disk[test]; d != nil {
			fromDisk = *d
		}
		if b := bufferCache[test]; b != nil {
			fromBuffer = *b
		}
		return cpu, fromDisk, fromBuffer
	}
	for _, d := range run.Databases {
		w := neighbourCPUDatabase{Name: d.Name, TestDatabase: d.TestDatabase, Group: d.Group,
			CPUTarget: d.CPUTarget, DiskTarget: d.DiskTarget, BufferCacheTarget: d.BufferCacheTarget}
		if s := statement[d.TestDatabase]; s != nil {
			w.WorkUs = *s
		}
		w.CPU, w.Disk, w.BufferCache = readingOf(d.TestDatabase)
		f.Databases = append(f.Databases, w)
	}
	f.Sources = run.Sources
	f.Meets = true
	for _, target := range run.Groups {
		g := neighbourCPUGroup{Name: target.Name, CPUTarget: target.CPUTarget, DiskTarget: target.DiskTarget, BufferCacheTarget: target.BufferCacheTarget}
		for _, db := range target.Databases {
			test := neighbourTestDatabase(db)
			g.TestDatabases = append(g.TestDatabases, test)
			cpu, fromDisk, fromBuffer := readingOf(test)
			for m := range g.CPU {
				g.CPU[m] += cpu[m]
				g.Disk[m] += fromDisk[m]
				g.BufferCache[m] += fromBuffer[m]
			}
		}
		for m := range f.MeasuredCPU {
			f.MeasuredCPU[m] += g.CPU[m]
		}
		if misses := judgeNeighbourCPUGroup(&g, ws, run.Hour); len(misses) > 0 && !run.WritesOnly {
			f.Meets = false
			f.Misses = append(f.Misses, misses...)
		}
		f.Groups = append(f.Groups, g)
	}
	if run.WritesOnly {
		f.Meets = false
		f.Misses = []string{"a run of the writes alone is judged against no target: its databases' work is the W10 neighbour-profile -writes-work takes"}
		return f, nil
	}
	runs := append(slices.Clone(earlier), neighbourTierRun{VCPUs: f.VCPUs, WindowStart: ws, MeasuredCPU: f.MeasuredCPU})
	cpuTarget, ownTarget := neighbourGroupsTotal(run.Groups)
	tier, ownTier := neighbourTierOf(cpuTarget, runs), neighbourTierOf(ownTarget, runs)
	f.Tier, f.OwnWorkTier = &tier, &ownTier
	return f, nil
}

// judgeNeighbourCPUGroup sets g's shares of its targets and whether each holds, and names each
// miss: its CPU must reach at least its target and at most neighbourCPUTolerance above it over the
// hour, in the minute its target is at its p95 (nearest rank; of minutes of that value, the first)
// and in the minute its target is highest, each beside the target in that minute, and its block
// accesses must come within neighbourBlockTolerance of theirs over the hour. A minute is named by
// its start in the measured hour from windowStart and in the replayed hour from hour.
func judgeNeighbourCPUGroup(g *neighbourCPUGroup, windowStart, hour time.Time) []string {
	targetP95, _ := neighbourP95Peak(g.CPUTarget)
	g.CPUP95Minute = slices.Index(g.CPUTarget[:], targetP95)
	_, g.CPUPeakMinute = g.CPUTarget.peak()
	at := func(m int) time.Duration { return time.Duration(m) * time.Minute }
	g.CPUP95MinuteAt, g.CPUP95ReplayedAt = windowStart.Add(at(g.CPUP95Minute)), hour.Add(at(g.CPUP95Minute))
	g.CPUPeakMinuteAt, g.CPUPeakReplayedAt = windowStart.Add(at(g.CPUPeakMinute)), hour.Add(at(g.CPUPeakMinute))
	g.CPUHourOfTarget = ratio(g.CPU.sum(), g.CPUTarget.sum())
	g.CPUP95OfTarget = ratio(g.CPU[g.CPUP95Minute], g.CPUTarget[g.CPUP95Minute])
	g.CPUPeakOfTarget = ratio(g.CPU[g.CPUPeakMinute], g.CPUTarget[g.CPUPeakMinute])
	g.BlocksHourOfTarget = ratio(g.Disk.sum()+g.BufferCache.sum(), g.DiskTarget.sum()+g.BufferCacheTarget.sum())
	reaches := func(of float64) bool { return of >= 1 && of <= 1+neighbourCPUTolerance }
	g.CPUHourWithin, g.CPUP95Within, g.CPUPeakWithin = reaches(g.CPUHourOfTarget), reaches(g.CPUP95OfTarget), reaches(g.CPUPeakOfTarget)
	g.BlocksHourWithin = math.Abs(g.BlocksHourOfTarget-1) <= neighbourBlockTolerance
	cpuBand := fmt.Sprintf("short of it or over %.0f%% above it", 100*neighbourCPUTolerance)
	var misses []string
	for _, c := range []struct {
		ok   bool
		what string
		of   float64
		band string
	}{{g.CPUHourWithin, "CPU over the hour", g.CPUHourOfTarget, cpuBand},
		{g.CPUP95Within, fmt.Sprintf("CPU in its target's p95 minute (minute %d, %s)", g.CPUP95Minute, g.CPUP95MinuteAt.Format(time.RFC3339)), g.CPUP95OfTarget, cpuBand},
		{g.CPUPeakWithin, fmt.Sprintf("CPU in its target's highest minute (minute %d, %s)", g.CPUPeakMinute, g.CPUPeakMinuteAt.Format(time.RFC3339)), g.CPUPeakOfTarget, cpuBand},
		{g.BlocksHourWithin, "block accesses over the hour", g.BlocksHourOfTarget, fmt.Sprintf("outside %.0f%% of it", 100*neighbourBlockTolerance)}} {
		if !c.ok {
			misses = append(misses, fmt.Sprintf("%s's %s is %.3f of its target, %s", g.Name, c.what, c.of, c.band))
		}
	}
	return misses
}

// neighbourServerExec is each neighbour database's execution time in each minute from
// neighbour.json's pg_stat_statements minutes, in µs as Query Insights counts it, and their sum.
func neighbourServerExec(run neighbourFile) (map[string]*neighbourMinutes, neighbourMinutes) {
	out := map[string]*neighbourMinutes{}
	var total neighbourMinutes
	for _, d := range run.Databases {
		v := &neighbourMinutes{}
		for _, s := range d.Statements {
			if s.ServerCalls == nil || s.ServerMeanMs == nil {
				continue
			}
			for m := range v {
				v[m] += s.ServerCalls[m] * s.ServerMeanMs[m] * 1e3
			}
		}
		for m := range v {
			total[m] += v[m]
		}
		out[d.TestDatabase] = v
	}
	return out, total
}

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
			slices.SortFunc(read.points, func(a, b cloudsqlPoint) int { return a.At.Compare(b.At) })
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
