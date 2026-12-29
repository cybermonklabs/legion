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

	"github.com/sjawhar/envoy/clock"
	"golang.org/x/oauth2"
)

const neighbourCPUFileName = "neighbour-cpu.json"

const (
	neighbourCPUUsageMetric   = "cloudsql.googleapis.com/database/cpu/usage_time"
	neighbourVCPUsMetric      = "cloudsql.googleapis.com/database/cpu/reserved_cores"
	neighbourBlocksReadMetric = "cloudsql.googleapis.com/database/postgresql/blocks_read_count"
	insightsMetricPrefix      = "cloudsql.googleapis.com/database/postgresql/insights/"
)

const (
	neighbourShareInsights   = "query insights: execution − I/O − lock time of every database"
	neighbourShareStatements = "pg_stat_statements of the neighbour databases alone, from neighbour.json (Query Insights held no series of the run's instance), so the share holds no other database's time"
)

type neighbourCPUFile struct {
	ProfileSHA256       string                 `json:"profile_sha256"`
	Hour                time.Time              `json:"hour"`
	Multiple            float64                `json:"multiple"`
	Setting             *neighbourSetting      `json:"setting,omitempty"`
	WindowStart         time.Time              `json:"window_start"`
	WindowEnd           time.Time              `json:"window_end"`
	StartMinute         int                    `json:"start_minute"`
	Only                []string               `json:"only,omitempty"`
	Minutes             int                    `json:"minutes"`
	CPUSecondsPerSecond neighbourMinutes       `json:"cpu_s_per_s"`
	VCPUs               int                    `json:"vcpus"`
	SentShare           neighbourMinutes       `json:"sent_share"`
	SentBytes           *neighbourMinutes      `json:"sent_bytes_per_s,omitempty"`
	MeasuredCPU         neighbourMinutes       `json:"measured_cpu_s_per_s"`
	ShareSource         string                 `json:"share_source"`
	Load                neighbourCPUGroup      `json:"load"`
	Groups              []neighbourCPUGroup    `json:"groups"`
	Databases           []neighbourCPUDatabase `json:"databases"`
	Sources             []neighbourSourceShare `json:"sources"`
	Meets               bool                   `json:"meets"`
	Misses              []string               `json:"misses,omitempty"`
	NeedsRuling         []string               `json:"needs_ruling,omitempty"`
	Tier                *neighbourTier         `json:"tier,omitempty"`
	OwnWorkTier         *neighbourTier         `json:"own_work_tier,omitempty"`
	SQLProxies          []sqlProxyReading      `json:"sql_proxies,omitempty"`
	Void                bool                   `json:"void"`
	VoidReasons         []string               `json:"void_reasons,omitempty"`
}

type neighbourCPUDatabase struct {
	Name              string                   `json:"name"`
	TestDatabase      string                   `json:"test_database"`
	Group             string                   `json:"group"`
	WorkUs            neighbourMinutes         `json:"work_us"`
	WorkTarget        neighbourMinutes         `json:"work_target_s_per_s"`
	Statements        []neighbourStatementCost `json:"statements,omitempty"`
	CPU               neighbourMinutes         `json:"cpu_s_per_s"`
	CPUTarget         neighbourMinutes         `json:"cpu_target_s_per_s"`
	Disk              neighbourMinutes         `json:"disk_per_s"`
	BufferCache       neighbourMinutes         `json:"buffer_cache_per_s"`
	DiskTarget        neighbourMinutes         `json:"disk_target_per_s"`
	BufferCacheTarget neighbourMinutes         `json:"buffer_cache_target_per_s"`
	CallBlocks        *neighbourCallBlocks     `json:"call_blocks,omitempty"`
	neighbourWorkCost
}

// neighbourStatementCost is what the server took for a statement's calls, by its own figures, in the
// minutes in which the tables were in memory. MeanMs is of the calls whose rows are sent and AddedMeanMs of
// those whose are not, their planning included; a statement with no call in those minutes takes its time in
// the warm-up.
type neighbourStatementCost struct {
	Hash        string            `json:"hash"`
	Writes      bool              `json:"writes,omitempty"`
	Unnamed     bool              `json:"unnamed,omitempty"`
	Calls       neighbourMinutes  `json:"calls"`
	MeanMs      float64           `json:"mean_ms"`
	AddedCalls  *neighbourMinutes `json:"added_calls,omitempty"`
	AddedMeanMs float64           `json:"added_mean_ms,omitempty"`
	// Blocks is what a call whose rows are sent touched, AddedBlocks what one of the others did, and
	// ProductionBlocks what a call touches in production.
	Blocks           float64 `json:"blocks,omitempty"`
	AddedBlocks      float64 `json:"added_blocks,omitempty"`
	ProductionBlocks float64 `json:"production_blocks,omitempty"`
	ListValues       int     `json:"list_values,omitempty"`
}

func neighbourStatementCostOf(s neighbourStatementRun, first, n int) (neighbourStatementCost, bool) {
	c := neighbourStatementCost{Hash: s.Hash, ListValues: s.ListValues, ProductionBlocks: s.ProductionBlocks, Writes: s.Origin == neighbourOriginWrites, Unnamed: s.Origin == neighbourOriginUnnamed}
	var ms, addedMs float64
	var added neighbourMinutes
	for m := first; m < first+n; m++ {
		if s.ServerCalls != nil && s.ServerMeanMs != nil {
			c.Calls[m] = s.ServerCalls[m]
			ms += s.ServerCalls[m] * s.ServerMeanMs[m]
		}
		added[m] = s.AddedCalls[m]
		addedMs += s.AddedCalls[m] * (s.AddedMeanMs[m] + s.AddedPlanMeanMs[m])
	}
	c.MeanMs = ratio(ms, c.Calls.sum())
	if added.sum() > 0 {
		c.AddedCalls, c.AddedMeanMs = &added, addedMs/added.sum()
	}
	if c.MeanMs == 0 && c.AddedMeanMs == 0 {
		c.MeanMs, c.AddedMeanMs = s.WarmupMeanMs, s.WarmupAddedMeanMs+s.WarmupAddedPlanMeanMs
	}
	c.Blocks, c.AddedBlocks = s.ServerMeanBlocks, s.AddedMeanBlocks
	return c, c.MeanMs > 0 || c.AddedMeanMs > 0
}

// neighbourWorkCost is what the work over the window cost: production's CPU for each second of its
// statements' work is known for the whole instance alone, so the target gives each database the same.
type neighbourWorkCost struct {
	Work          float64 `json:"work_s_per_s"`
	WorkOfTarget  float64 `json:"work_of_target"`
	CPUPerWork    float64 `json:"cpu_s_per_work_s"`
	TargetPerWork float64 `json:"target_cpu_s_per_work_s"`
}

func neighbourWorkCostOf(work, workTarget, cpu, cpuTarget neighbourMinutes, first, n int) neighbourWorkCost {
	part := func(of neighbourMinutes) float64 {
		var sum float64
		for _, v := range of[first : first+n] {
			sum += v / float64(n)
		}
		return sum
	}
	c := neighbourWorkCost{Work: part(work)}
	c.WorkOfTarget, c.CPUPerWork, c.TargetPerWork = ratio(c.Work, part(workTarget)), ratio(part(cpu), c.Work), ratio(part(cpuTarget), part(workTarget))
	return c
}

func (c neighbourWorkCost) String() string {
	return fmt.Sprintf("%.3f CPU seconds for each second of its work, %.3f by the target; its work %.3f s/s, %.3f of its target", c.CPUPerWork, c.TargetPerWork, c.Work, c.WorkOfTarget)
}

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
	neighbourWorkCost
}

func runNeighbourCPU(args []string) error { return neighbourCPUCommand(args, googleTokenSource) }

func neighbourCPUCommand(args []string, tokenSource func(context.Context) (oauth2.TokenSource, error)) error {
	fs := newCommandFlagSet("neighbour-cpu", "-neighbour <neighbour.json> -project <project> -instance <name> [-tier-runs <file>,...] [-out <file>]",
		`Reads from Cloud Monitoring, as this process's Google identity (Application Default Credentials, so in
the issue pod), the run's instance in each selected minute of neighbour.json's measured window: its CPU seconds
(cpu/usage_time), its vCPUs (cpu/reserved_cores), its Query Insights work per database (execution −
I/O − lock, the profile's measure) and each database's blocks read by source (blocks_read_count).
It writes each database's work in each minute (µs at the run's multiple: databases, work_us) and,
from neighbour.json's own server figures, the calls of each of its statements in each minute and the mean
time of one, those whose rows are sent apart from those whose are not (statements), and,
for each group and each database, its test databases' CPU in each minute (their share of the work
times the instance's CPU) and block accesses by source beside the targets neighbour.json carries
from the profile (cpu_s_per_s, disk_per_s and buffer_cache_per_s beside cpu_target_s_per_s,
disk_target_per_s and buffer_cache_target_per_s), every group's CPU together
(measured_cpu_s_per_s), each source's share of every neighbour database's work at the multiple
(sources: source, work_share, databases), the bytes that the instance sent a second (sent_bytes_per_s,
network/sent_bytes_count), posted and not judged, and the calibration's verdict: the CPU of every neighbour
database together (load) at least its target and at most 10% above it over the measured window (cpu_hour_of_target), in the minute its
target is at its p95 (the nearest rank of the selected target minutes; cpu_p95_minute, its start in the
measured window cpu_p95_minute_at and in the replayed hour cpu_p95_replayed_at, cpu_p95_of_target)
and in the minute its selected target is highest (cpu_peak_minute, cpu_peak_minute_at,
cpu_peak_replayed_at, cpu_peak_of_target), each beside the target in that minute; and each database's
blocks for each call within 25% of production's (call_blocks). A database's blocks for each call are
those of its read statements that ran, ours (run_per_call: server_mean_blocks, and added_mean_blocks of
the calls run inside an explain, weighted by each form's calls) and production's
(production_per_call: production_mean_blocks), each statement weighted in both by the calls the run
sent of it (calls), so that the two differ by what a call reads and never by the mix. A statement
whose blocks production's series or the run's server do not give stays out of both, and
left_out_work_share is the share of the work of the statements that ran which that leaves out; a
database whose every statement stays out is a miss, its blocks not known. Each group's block accesses
beside their target (blocks_hour_of_target), and each group's own CPU, are posted and not judged.
meets is true only where the load and every database hold, and each miss is named. needs_ruling names, for the whole hour, what INFRA-7170's architect rules on before a run uses the
load: broker, or a database of `+fmt.Sprint(neighbourRuledWorkShare)+` or more of the work, over `+fmt.Sprintf("%.0f%%", 100*neighbourOwnTargetApart)+` from its own target over the hour, and a
minute of all together over `+fmt.Sprintf("%.0f%%", 100*neighbourMinuteShortMost)+` below its target. A miss is reported and the command
ends 0. Where Query Insights holds no series of the run's instance, the work and shares come from
neighbour.json's own server figures of the neighbour databases alone, and the file says so.
Beside the JSON it writes the comparison with production's figures, to post: -out's name with .md
in place of .json. It gives the calibration's verdict with both judged minutes and their starts,
each source's share of the work, each database's blocks for each call, how the profile's reads were set
from trials, and for
each database its mix's source and why and the share of its work its own statements cover, its
relations' sizes beside their measured sizes, its mix's statements' calls and mean time in each
minute beside the profile's calls and production's mean time, and in each minute its mix's factor, each write
operation's statements and tuples beside production's at the multiple, and its CPU and block
accesses beside its targets.
A run of part of the hour on a profile whose reads no trial set is judged against no target, and meets is
false. So is a run of some databases alone. neighbour-profile -trials sets the reads from this file of
a run of part of the hour.
A run of the whole hour posts the neighbours' instance tier (tier: tier, vcpus, memory_mib, why,
next_run_vcpus where no run decides it yet, and the runs it read), `+neighbourTierRule+`; this
run and each of -tier-runs must measure the whole hour on an instance of that many vCPUs.
own_work_tier is the tier the profile's own work target gives by the same rule, beside it.
start_minute and minutes record the measured span; arrays retain hour-minute indices. Missing
minutes means the rest of the hour. Partial windows post no tier and cannot serve as -tier-runs.
shape-price prices the neighbours' own instance at tier.`)
	neighbourPath := fs.String("neighbour", "", "the run's "+neighbourFileName+", from loadgen neighbour-drive (required)")
	project := fs.String("project", "", "the Google project of the run's instance (required)")
	instance := fs.String("instance", "", "the run's Cloud SQL instance (required)")
	tierRuns := fs.String("tier-runs", "", "comma-separated "+neighbourCPUFileName+" files of the calibration's earlier hours of the load alone of the same profile, each on an instance of another tier")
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
	if err := checkNeighbourWindow(run.StartMinute, run.Minutes); err != nil {
		return fmt.Errorf("-neighbour %s: %w", *neighbourPath, err)
	}
	var earlier []neighbourTierRun
	for _, path := range splitList(*tierRuns) {
		prior, _, err := readStepFile[neighbourCPUFile](path, "tier run", "a "+neighbourCPUFileName, false)
		switch {
		case err != nil:
			return err
		case prior.Void:
			return fmt.Errorf("-tier-runs %s is void: %s", path, strings.Join(prior.VoidReasons, "; "))
		case prior.ProfileSHA256 != run.ProfileSHA256:
			return fmt.Errorf("-tier-runs %s ran profile %s, not this run's %s", path, prior.ProfileSHA256, run.ProfileSHA256)
		}
		if err := checkNeighbourWindow(prior.StartMinute, prior.Minutes); err != nil {
			return fmt.Errorf("-tier-runs %s: %w", path, err)
		}
		if prior.StartMinute != 0 || neighbourWindowMinutes(prior.StartMinute, prior.Minutes) != 60 {
			return fmt.Errorf("-tier-runs %s measured %s, not the whole hour", path, neighbourWindowSpan(prior.StartMinute, prior.Minutes))
		}
		earlier = append(earlier, neighbourTierRun{VCPUs: prior.VCPUs, WindowStart: prior.WindowStart, MeasuredCPU: prior.MeasuredCPU})
	}
	if len(earlier) > 0 && (run.StartMinute != 0 || neighbourWindowMinutes(run.StartMinute, run.Minutes) != 60) {
		return fmt.Errorf("-tier-runs requires a whole-hour current run, not %s", neighbourWindowSpan(run.StartMinute, run.Minutes))
	}
	if *out == "" {
		*out = filepath.Join(filepath.Dir(*neighbourPath), neighbourCPUFileName)
	}
	ctx := context.Background()
	tokens, err := tokenSource(ctx)
	if err != nil {
		return err
	}
	if !sleepUntil(ctx, run.WindowEnd.Add(campaignMonitoringSettle)) {
		return ctx.Err()
	}
	var f neighbourCPUFile
	if err := readMonitoring(ctx, clock.Real(), run.WindowEnd, func() (err error) {
		f, err = readNeighbourCPU(ctx, *api, tokens, *project, *instance, run, earlier)
		return err
	}); err != nil {
		return err
	}
	if run.SQLProxy {
		samples := strings.TrimSuffix(*neighbourPath, ".json") + "-cgroup.jsonl"
		f.SQLProxies, err = readSQLProxySamples(samples, nil, run.WindowStart, run.WindowEnd, true)
		if err != nil {
			return fmt.Errorf("Auth Proxy samples: %w", err)
		}
		for _, line := range sqlProxyVoidMeasures(f.SQLProxies) {
			if line.State != measurePass {
				f.VoidReasons = append(f.VoidReasons, line.ID+": "+line.Reason)
			}
		}
		f.Void = len(f.VoidReasons) > 0
		if f.Void {
			f.Meets, f.Tier, f.OwnWorkTier = false, nil, nil
			f.Misses = append(f.Misses, f.VoidReasons...)
		}
	}
	if err := writeIndentedJSON(*out, f); err != nil {
		return err
	}
	logger := newLogger("neighbour-cpu")
	post := strings.TrimSuffix(*out, ".json") + ".md"
	if err := os.WriteFile(post, []byte(renderNeighbourComparison(run, f)), 0o644); err != nil {
		return err
	}
	for _, g := range append([]neighbourCPUGroup{f.Load}, f.Groups...) {
		logger.Printf("%s: CPU %.2f of its target over %s, %.2f in its target's p95 minute (%d) and %.2f in its highest (%d); blocks %.2f of their target, not judged",
			g.Name, g.CPUHourOfTarget, neighbourWindowSpan(f.StartMinute, f.Minutes), g.CPUP95OfTarget, g.CPUP95Minute, g.CPUPeakOfTarget, g.CPUPeakMinute, g.BlocksHourOfTarget)
	}
	for _, d := range f.Databases {
		if d.Work > 0 {
			logger.Printf("%s: %s", d.Name, d.neighbourWorkCost)
		}
		if d.CallBlocks != nil {
			logger.Printf("%s: %s", d.Name, d.CallBlocks)
		}
	}
	for _, miss := range f.Misses {
		logger.Printf("miss: %s", miss)
	}
	for _, r := range f.NeedsRuling {
		logger.Printf("for INFRA-7170's architect to rule on before a run uses this load: %s", r)
	}
	if f.Tier != nil {
		logger.Printf("tier: %s; by own work: %s", f.Tier.Why, f.OwnWorkTier.Why)
	}
	logger.Printf("meets %t; wrote %s and %s", f.Meets, *out, post)
	return nil
}

func neighbourLateError(end time.Time, metric string) error {
	return fmt.Errorf("%w: the window ends at %s, and no sample of %s ends after it", errMonitoringLate, end.UTC().Format(time.RFC3339), metric)
}

func neighbourWholeWindow(metric string, first, n int, held func(m int) bool) error {
	var missing []string
	for m := first; m < first+n; m++ {
		if !held(m) {
			missing = append(missing, fmt.Sprintf("minute %d", m))
		}
	}
	if len(missing) == 0 {
		return nil
	}
	return fmt.Errorf("%w: %s holds nothing of %s", errMonitoringLate, metric, strings.Join(missing, ", "))
}

func minuteIndex(start, end time.Time) (int, bool) {
	at := end.Add(-cloudsqlAlignment / 2)
	return int(at.Sub(start) / time.Minute), !at.Before(start)
}

func readNeighbourCPU(ctx context.Context, api string, tokens oauth2.TokenSource, project, instance string, run neighbourFile, earlier []neighbourTierRun) (neighbourCPUFile, error) {
	if err := checkNeighbourWindow(run.StartMinute, run.Minutes); err != nil {
		return neighbourCPUFile{}, err
	}
	first, n := run.StartMinute, neighbourWindowMinutes(run.StartMinute, run.Minutes)
	ws, we := run.WindowStart, run.WindowEnd
	if ws.Truncate(time.Minute) != ws {
		return neighbourCPUFile{}, fmt.Errorf("the measured window starts at %s, not on a full clock minute, and Cloud Monitoring reads the CPU of full clock minutes: give neighbour-drive -full-minute", ws.Format(time.RFC3339Nano))
	}
	databaseID := cloudsqlDatabaseID(project, instance)
	f := neighbourCPUFile{ProfileSHA256: run.ProfileSHA256, Hour: run.Hour, Multiple: run.Multiple, Setting: run.Setting,
		WindowStart: ws, WindowEnd: we, StartMinute: first, Minutes: n, Only: run.Only}
	index := func(at time.Time) (int, bool) {
		m, ok := minuteIndex(ws, at)
		return first + m, ok && m < n
	}
	cpu, err := readCloudSQLSeries(ctx, shortClient, api, tokens, project, neighbourCPUUsageMetric, cloudsqlAlignSum, databaseID, ws, we)
	if err != nil {
		return f, err
	}
	if len(cpu) == 0 {
		return f, errNoCloudSQLSample(neighbourCPUUsageMetric, databaseID, ws, we)
	}
	var held [60]bool
	for _, p := range cpu {
		if m, ok := index(p.At); ok {
			held[m] = true
			f.CPUSecondsPerSecond[m] += p.Value / cloudsqlAlignment.Seconds()
		}
	}
	if err := neighbourWholeWindow(neighbourCPUUsageMetric, first, n, func(m int) bool { return held[m] }); err != nil {
		return f, err
	}
	past, err := readCloudSQLSeries(ctx, shortClient, api, tokens, project, neighbourCPUUsageMetric, cloudsqlAlignSum, databaseID, we, we.Add(cloudsqlAlignment))
	if err != nil {
		return f, err
	}
	if len(past) == 0 {
		return f, neighbourLateError(we, neighbourCPUUsageMetric)
	}
	cores, err := readCloudSQLSeries(ctx, shortClient, api, tokens, project, neighbourVCPUsMetric, cloudsqlAlignMean, databaseID, ws, we)
	if err != nil {
		return f, err
	}
	if len(cores) == 0 {
		return f, errNoCloudSQLSample(neighbourVCPUsMetric, databaseID, ws, we)
	}
	for _, p := range cores {
		if _, ok := index(p.At); ok {
			f.VCPUs = max(f.VCPUs, int(math.Round(p.Value)))
		}
	}
	sent, err := readCloudSQLSeriesBy(ctx, shortClient, api, tokens, project, cloudsqlSentBytesMetric, cloudsqlAlignSum, databaseID, cloudsqlSentBytesLabel, ws, we)
	if err != nil {
		return f, err
	}
	for _, p := range sumCloudSQLSeries(sent) {
		if m, ok := index(p.At); ok {
			if f.SentBytes == nil {
				f.SentBytes = &neighbourMinutes{}
			}
			f.SentBytes[m] += p.Value / cloudsqlAlignment.Seconds()
		}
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
				if m, ok := index(p.At); ok {
					statement[db][m] += sign * p.Value
				}
			}
		}
	}
	for _, v := range statement {
		for m := first; m < first+n; m++ {
			v[m] = max(0, v[m])
			total[m] += v[m]
		}
	}
	f.ShareSource = neighbourShareInsights
	if total.sum() == 0 {
		f.ShareSource = neighbourShareStatements
		statement, total = neighbourServerExec(run)
	} else {
		metric := insightsMetricPrefix + "aggregate/execution_time"
		if err := neighbourWholeWindow(metric, first, n, func(m int) bool { return total[m] > 0 }); err != nil {
			return f, err
		}
		past, err := readGroupedSeries(ctx, shortClient, api, tokens, project, metric, insightsFilter(metric, project, instance),
			"ALIGN_DELTA", []string{"resource.label.database"}, cloudsqlAlignment, we, we.Add(cloudsqlAlignment))
		if err != nil {
			return f, err
		}
		if !slices.ContainsFunc(past, func(s groupedSeriesRead) bool { return len(s.points) > 0 }) {
			return f, neighbourLateError(we, metric)
		}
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
			if m, ok := index(p.At); ok {
				into[db][m] += p.Value / cloudsqlAlignment.Seconds()
			}
		}
	}

	readingOf := func(test string) (cpu, fromDisk, fromBuffer neighbourMinutes) {
		if s := statement[test]; s != nil {
			for m := first; m < first+n; m++ {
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
			WorkTarget: d.WorkTarget, CPUTarget: d.CPUTarget, DiskTarget: d.DiskTarget, BufferCacheTarget: d.BufferCacheTarget, CallBlocks: neighbourCallBlocksOf(d)}
		if s := statement[d.TestDatabase]; s != nil {
			w.WorkUs = *s
		}
		w.CPU, w.Disk, w.BufferCache = readingOf(d.TestDatabase)
		w.neighbourWorkCost = neighbourWorkCostOf(w.WorkUs.scaled(1.0/60e6), w.WorkTarget, w.CPU, w.CPUTarget, first, n)
		f.Databases = append(f.Databases, w)
	}
	from, minutes := first, n
	if shares, err := f.diskShares(); err == nil {
		if at, held := neighbourInMemory(first, shares); held > 0 {
			from, minutes = at, held
		}
	}
	for i, d := range run.Databases {
		for _, s := range d.Statements {
			if c, ok := neighbourStatementCostOf(s, from, minutes); ok {
				f.Databases[i].Statements = append(f.Databases[i].Statements, c)
			}
		}
	}
	f.spareBorrowers(run)
	f.Sources = run.Sources
	f.Load.Name = neighbourLoadName
	var allWork, allWorkTarget neighbourMinutes
	for _, target := range run.Groups {
		g := neighbourCPUGroup{Name: target.Name, CPUTarget: target.CPUTarget, DiskTarget: target.DiskTarget, BufferCacheTarget: target.BufferCacheTarget}
		var work, workTarget neighbourMinutes
		for _, db := range target.Databases {
			test := neighbourTestDatabase(db)
			g.TestDatabases = append(g.TestDatabases, test)
			cpu, fromDisk, fromBuffer := readingOf(test)
			for m := first; m < first+n; m++ {
				g.CPU[m] += cpu[m]
				g.Disk[m] += fromDisk[m]
				g.BufferCache[m] += fromBuffer[m]
			}
			for _, d := range f.Databases {
				for m := range work {
					if d.TestDatabase == test {
						work[m] += d.WorkUs[m] / 60e6
						workTarget[m] += d.WorkTarget[m]
					}
				}
			}
		}
		g.neighbourWorkCost = neighbourWorkCostOf(work, workTarget, g.CPU, g.CPUTarget, first, n)
		for m := range f.MeasuredCPU {
			f.MeasuredCPU[m] += g.CPU[m]
			f.Load.CPUTarget[m] += g.CPUTarget[m]
			f.Load.Disk[m] += g.Disk[m]
			f.Load.BufferCache[m] += g.BufferCache[m]
			f.Load.DiskTarget[m] += g.DiskTarget[m]
			f.Load.BufferCacheTarget[m] += g.BufferCacheTarget[m]
			allWork[m] += work[m]
			allWorkTarget[m] += workTarget[m]
		}
		f.Load.TestDatabases = append(f.Load.TestDatabases, g.TestDatabases...)
		judgeNeighbourCPUGroup(&g, ws, run.Hour, first, n)
		f.Groups = append(f.Groups, g)
	}
	f.Load.CPU = f.MeasuredCPU
	f.Load.neighbourWorkCost = neighbourWorkCostOf(allWork, allWorkTarget, f.Load.CPU, f.Load.CPUTarget, first, n)
	f.Misses = append(f.Misses, judgeNeighbourCPUGroup(&f.Load, ws, run.Hour, first, n)...)
	least := first
	for _, row := range run.ScheduleMinutes {
		if row.Minute >= first && row.Minute < first+n {
			f.SentShare[row.Minute] = row.SentShare
		}
	}
	for m := first; m < first+n; m++ {
		if f.SentShare[m] < f.SentShare[least] {
			least = m
		}
	}
	if f.SentShare[least] < neighbourMinuteSentFloor {
		f.Misses = append(f.Misses, fmt.Sprintf("the load sent %.3f of its calls in minute %d, under %g of them, so its CPU is not the load's", f.SentShare[least], least, neighbourMinuteSentFloor))
	}
	for _, d := range f.Databases {
		if d.CallBlocks != nil && d.CallBlocks.outside() {
			f.Misses = append(f.Misses, fmt.Sprintf("%s: %s", d.Name, d.CallBlocks))
		}
	}
	switch {
	case len(f.Only) > 0:
		f.Misses = []string{fmt.Sprintf("%s ran alone, which shows what a second of its work costs and is judged against no target", strings.Join(f.Only, ", "))}
	case f.isTrial():
		f.Misses = []string{neighbourTrialRunNote}
	}
	f.Meets = len(f.Misses) == 0
	if first != 0 || n != 60 {
		return f, nil
	}
	if len(f.Only) == 0 {
		f.NeedsRuling = f.forRuling()
	}
	runs := append(slices.Clone(earlier), neighbourTierRun{VCPUs: f.VCPUs, WindowStart: ws, MeasuredCPU: f.MeasuredCPU})
	cpuTarget, ownTarget := neighbourGroupsTotal(run.Groups)
	tier, ownTier := neighbourTierOf(cpuTarget, runs), neighbourTierOf(ownTarget, runs)
	f.Tier, f.OwnWorkTier = &tier, &ownTier
	return f, nil
}

const (
	neighbourLoadName        = "every neighbour database"
	neighbourOwnTargetApart  = 0.25
	neighbourMinuteShortMost = 0.1
)

// forRuling names what the spec has INFRA-7170's architect rule on before a run uses the load of a
// calibration's hour, whether or not the load meets its limits.
func (f neighbourCPUFile) forRuling() []string {
	var out []string
	var work float64
	for _, d := range f.Databases {
		work += d.WorkTarget.sum()
	}
	for _, s := range f.Sources {
		if s.Source == neighbourSourceBorrowed && s.WorkShare > neighbourBorrowedMost {
			out = append(out, fmt.Sprintf("databases that run another's statements hold %s of the work, above %s", neighbourPercent(s.WorkShare), neighbourPercent(neighbourBorrowedMost)))
		}
	}
	for _, d := range f.Databases {
		target := d.CPUTarget.sum()
		if d.Group != neighbourGroupBroker && ratio(d.WorkTarget.sum(), work) < neighbourRuledWorkShare || target == 0 {
			continue
		}
		if of := d.CPU.sum() / target; math.Abs(of-1) > neighbourOwnTargetApart {
			out = append(out, fmt.Sprintf("%s's CPU over the hour is %.3f of its own target, over %.0f%% from it", d.Name, of, 100*neighbourOwnTargetApart))
		}
	}
	var short []string
	for m, target := range f.Load.CPUTarget {
		if of := ratio(f.Load.CPU[m], target); target > 0 && of < 1-neighbourMinuteShortMost {
			short = append(short, fmt.Sprintf("%d (%.3f)", m, of))
		}
	}
	if len(short) > 0 {
		out = append(out, fmt.Sprintf("the CPU of every neighbour database together is over %.0f%% below its target in minutes %s", 100*neighbourMinuteShortMost, strings.Join(short, ", ")))
	}
	return out
}

func judgeNeighbourCPUGroup(g *neighbourCPUGroup, windowStart, hour time.Time, first, n int) []string {
	n = neighbourWindowMinutes(first, n)
	var sorted [60]float64
	copy(sorted[:n], g.CPUTarget[first:first+n])
	slices.Sort(sorted[:n])
	targetP95 := nearestRank(sorted[:n], 0.95)
	g.CPUP95Minute = first + slices.Index(g.CPUTarget[first:first+n], targetP95)
	g.CPUPeakMinute = first
	var cpu, target, blocks, blockTarget float64
	for m := first; m < first+n; m++ {
		if g.CPUTarget[m] > g.CPUTarget[g.CPUPeakMinute] {
			g.CPUPeakMinute = m
		}
		cpu += g.CPU[m]
		target += g.CPUTarget[m]
		blocks += g.Disk[m] + g.BufferCache[m]
		blockTarget += g.DiskTarget[m] + g.BufferCacheTarget[m]
	}
	at := func(m int) time.Duration { return time.Duration(m) * time.Minute }
	g.CPUP95MinuteAt, g.CPUP95ReplayedAt = windowStart.Add(at(g.CPUP95Minute-first)), hour.Add(at(g.CPUP95Minute))
	g.CPUPeakMinuteAt, g.CPUPeakReplayedAt = windowStart.Add(at(g.CPUPeakMinute-first)), hour.Add(at(g.CPUPeakMinute))
	g.CPUHourOfTarget = ratio(cpu, target)
	g.CPUP95OfTarget = ratio(g.CPU[g.CPUP95Minute], g.CPUTarget[g.CPUP95Minute])
	g.CPUPeakOfTarget = ratio(g.CPU[g.CPUPeakMinute], g.CPUTarget[g.CPUPeakMinute])
	g.BlocksHourOfTarget = ratio(blocks, blockTarget)
	reaches := func(of float64) bool { return of >= 1 && of <= 1+neighbourCPUTolerance }
	g.CPUHourWithin, g.CPUP95Within, g.CPUPeakWithin = reaches(g.CPUHourOfTarget), reaches(g.CPUP95OfTarget), reaches(g.CPUPeakOfTarget)
	var misses []string
	for _, c := range []struct {
		ok   bool
		what string
		of   float64
	}{{g.CPUHourWithin, "CPU over " + neighbourWindowSpan(first, n), g.CPUHourOfTarget},
		{g.CPUP95Within, fmt.Sprintf("CPU in its target's p95 minute (minute %d, %s)", g.CPUP95Minute, g.CPUP95MinuteAt.Format(time.RFC3339)), g.CPUP95OfTarget},
		{g.CPUPeakWithin, fmt.Sprintf("CPU in its target's highest minute (minute %d, %s)", g.CPUPeakMinute, g.CPUPeakMinuteAt.Format(time.RFC3339)), g.CPUPeakOfTarget}} {
		if !c.ok {
			misses = append(misses, fmt.Sprintf("%s's %s is %.3f of its target, short of it or over %.0f%% above it", g.Name, c.what, c.of, 100*neighbourCPUTolerance))
		}
	}
	return misses
}

func neighbourServerMs(d neighbourDatabaseRun, first, n int) (reads, writes neighbourMinutes) {
	for _, s := range d.Statements {
		if s.ServerCalls == nil || s.ServerMeanMs == nil {
			continue
		}
		into := &reads
		if s.Origin == neighbourOriginWrites || s.Origin == neighbourOriginUnnamed {
			into = &writes
		}
		calls, mean := s.answered()
		for m := first; m < first+n; m++ {
			into[m] += calls[m] * mean[m]
		}
	}
	return reads, writes
}

func neighbourServerExec(run neighbourFile) (map[string]*neighbourMinutes, neighbourMinutes) {
	out := map[string]*neighbourMinutes{}
	var total neighbourMinutes
	first, n := run.StartMinute, neighbourWindowMinutes(run.StartMinute, run.Minutes)
	for _, d := range run.Databases {
		v := &neighbourMinutes{}
		reads, writes := neighbourServerMs(d, first, n)
		for m := first; m < first+n; m++ {
			v[m] = (reads[m] + writes[m]) * 1e3
			total[m] += v[m]
		}
		out[d.TestDatabase] = v
	}
	return out, total
}

type groupedSeriesRead struct {
	labels map[string]string
	points []cloudsqlPoint
}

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

func insightsFilter(metric, project, instance string) string {
	return fmt.Sprintf(`metric.type=%q AND resource.type="cloudsql_instance_database" AND resource.labels.resource_id=%q`,
		metric, cloudsqlDatabaseID(project, instance))
}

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
			return nil, fmt.Errorf("%w: the read of %s failed: %w", errMonitoringDown, metric, err)
		}
		b, readErr := io.ReadAll(io.LimitReader(resp.Body, 1<<24))
		resp.Body.Close()
		if readErr != nil {
			return nil, fmt.Errorf("%w: the read of %s failed: %w", errMonitoringDown, metric, readErr)
		}
		if resp.StatusCode != http.StatusOK {
			return nil, monitoringStatus(resp.StatusCode, fmt.Errorf("the read of %s for project %s was answered %d by Cloud Monitoring: %s", metric, project, resp.StatusCode, trunc(b)))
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
