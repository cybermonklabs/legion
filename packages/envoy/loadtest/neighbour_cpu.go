package main

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"time"

	"golang.org/x/oauth2"
)

// neighbourCPUFileName is the file loadgen neighbour-cpu writes beside neighbour.json.
const neighbourCPUFileName = "neighbour-cpu.json"

// The sources of a run's shares of the instance's statement time.
const (
	neighbourShareInsights   = "query insights: execution − I/O − lock time"
	neighbourShareStatements = "pg_stat_statements: execution − block I/O time (Query Insights held no series of the run's instance)"
)

// neighbourCPUFile is neighbour-cpu.json: the run's instance's CPU over neighbour.json's window,
// and each group's share of it and its database's block accesses by source, beside the profile's
// targets.
type neighbourCPUFile struct {
	WindowStart      time.Time              `json:"window_start"`
	WindowEnd        time.Time              `json:"window_end"`
	Utilization      float64                `json:"utilization"`
	ReservedCores    float64                `json:"reserved_cores"`
	CPUSecondsPerSec float64                `json:"cpu_s_per_s"`
	ShareSource      string                 `json:"share_source"`
	Groups           []neighbourCPUAchieved `json:"groups"`
}

// neighbourCPUAchieved is one group's database over the window beside its targets.
type neighbourCPUAchieved struct {
	Name             string             `json:"name"`
	TestDatabase     string             `json:"test_database"`
	Share            float64            `json:"share"`
	AchievedCPUSPerS float64            `json:"achieved_cpu_s_per_s"`
	Target           neighbourCPUTarget `json:"target"`
	Busiest          neighbourCPUTarget `json:"busiest"`
	// OfTarget and OfBusiest are the achieved CPU over each target, 0 where a target is 0.
	OfTarget  float64 `json:"of_target"`
	OfBusiest float64 `json:"of_busiest"`
	// Blocks is the block target beside the blocks the database read over the window, by source,
	// as blocks_read_count gives them: the target's own measure.
	Blocks neighbourBlocksRun `json:"blocks"`
}

func runNeighbourCPU(args []string) error { return neighbourCPUCommand(args, googleTokenSource) }

// neighbourCPUCommand is loadgen neighbour-cpu with where its access tokens come from.
func neighbourCPUCommand(args []string, tokenSource func(context.Context) (oauth2.TokenSource, error)) error {
	fs := newCommandFlagSet("neighbour-cpu", "-neighbour <neighbour.json> -project <project> -instance <name> [-out <file>]",
		`Reads from Cloud Monitoring, as this process's Google identity (Application Default Credentials, so in
the issue pod), the run's instance over neighbour.json's window: its CPU (cpu/utilization times
reserved_cores), its Query Insights statement time per database (execution − I/O − lock, the
profile's measure) and each database's blocks read by source (blocks_read_count, disk and buffer
cache). It writes, for each group's test-owned database, its achieved CPU, its share of that time
times the instance's CPU, beside the profile's target in the replay's hour and its busiest hour's,
each times the multiple; and its block accesses by source beside its block target, with whether
they lie within the target's 25%. Where Query Insights holds no series of the run's instance, the
CPU share is neighbour.json's, of execution less block I/O from pg_stat_statements, and the file
says so.`)
	neighbourPath := fs.String("neighbour", "", "the run's "+neighbourFileName+", from loadgen neighbour-drive (required)")
	project := fs.String("project", "", "the Google project of the run's instance (required)")
	instance := fs.String("instance", "", "the run's Cloud SQL instance (required)")
	out := fs.String("out", "", "where the file is written (default "+neighbourCPUFileName+" beside -neighbour)")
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
	}
	run, _, err := readStepFile[neighbourFile](*neighbourPath, "neighbour file", "a "+neighbourFileName, false)
	if err != nil {
		return err
	}
	if !run.WindowEnd.After(run.WindowStart) {
		return fmt.Errorf("-neighbour %s holds no window", *neighbourPath)
	}
	if *out == "" {
		*out = filepath.Join(filepath.Dir(*neighbourPath), neighbourCPUFileName)
	}
	ctx := context.Background()
	tokens, err := tokenSource(ctx)
	if err != nil {
		return err
	}
	f, err := readNeighbourCPU(ctx, *api, tokens, *project, *instance, run)
	if err != nil {
		return err
	}
	if err := writeIndentedJSON(*out, f); err != nil {
		return err
	}
	logger := newLogger("neighbour-cpu")
	for _, g := range f.Groups {
		logger.Printf("%s: %.3f CPU-s/s, %.2f of its target %.3f and %.2f of its busiest hour's %.3f; %.0f blocks/s, %.2f of its target %.0f",
			g.Name, g.AchievedCPUSPerS, g.OfTarget, g.Target.TargetCPUSPerS, g.OfBusiest, g.Busiest.TargetCPUSPerS,
			g.Blocks.AchievedTotalPerS, g.Blocks.OfTarget, g.Blocks.TargetTotalPerS)
	}
	logger.Printf("wrote %s", *out)
	return nil
}

// readNeighbourCPU reads the run's instance over the window and computes the file.
func readNeighbourCPU(ctx context.Context, api string, tokens oauth2.TokenSource, project, instance string, run neighbourFile) (neighbourCPUFile, error) {
	ws, we := run.WindowStart, run.WindowEnd
	databaseID := cloudsqlDatabaseID(project, instance)
	mean := func(metric string) (float64, error) {
		points, err := readCloudSQLSeries(ctx, shortClient, api, tokens, project, metric, cloudsqlAlignMean, databaseID, ws, we)
		if err != nil {
			return 0, err
		}
		if len(points) == 0 {
			return 0, errNoCloudSQLSample(metric, databaseID, ws, we)
		}
		sum := 0.0
		for _, p := range points {
			sum += p.Value
		}
		return sum / float64(len(points)), nil
	}
	f := neighbourCPUFile{WindowStart: ws, WindowEnd: we}
	var err error
	if f.Utilization, err = mean(cloudsqlCPUMetric); err != nil {
		return f, err
	}
	if f.ReservedCores, err = mean(neighbourReservedCoresMetric); err != nil {
		return f, err
	}
	f.CPUSecondsPerSec = f.Utilization * f.ReservedCores

	statement := map[string]float64{}
	seen := false
	for metric, sign := range map[string]float64{"aggregate/execution_time": 1, "aggregate/io_time": -1, "aggregate/lock_time": -1} {
		metric = insightsMetricPrefix + metric
		series, err := readGroupedSeries(ctx, shortClient, api, tokens, project, metric, insightsFilter(metric, project, instance),
			"ALIGN_DELTA", []string{"resource.label.database"}, cloudsqlAlignment, ws, we)
		if err != nil {
			return f, err
		}
		for _, s := range series {
			for _, p := range s.points {
				statement[s.labels["database"]] += sign * p.Value
				seen = true
			}
		}
	}
	total := 0.0
	for db, v := range statement {
		statement[db] = max(0, v)
		total += statement[db]
	}
	f.ShareSource = neighbourShareInsights
	if !seen || total == 0 {
		f.ShareSource = neighbourShareStatements
	}
	blocks, err := readGroupedSeries(ctx, shortClient, api, tokens, project, neighbourBlocksReadMetric, cloudsqlFilter(neighbourBlocksReadMetric, databaseID),
		"ALIGN_DELTA", []string{"metric.label.database", "metric.label.source"}, cloudsqlAlignment, ws, we)
	if err != nil {
		return f, err
	}
	seconds := we.Sub(ws).Seconds()
	disk, bufferCache := map[string]float64{}, map[string]float64{}
	for _, s := range blocks {
		into := disk
		if s.labels["source"] == "buffer_cache" {
			into = bufferCache
		}
		for _, p := range s.points {
			into[s.labels["database"]] += p.Value / seconds
		}
	}
	for _, g := range run.Groups {
		a := neighbourCPUAchieved{Name: g.Name, TestDatabase: g.TestDatabase, Target: g.CPU.Target, Busiest: g.CPU.Busiest,
			Blocks: blocksRun(g.Blocks.neighbourBlockTarget, disk[g.TestDatabase], bufferCache[g.TestDatabase])}
		if f.ShareSource == neighbourShareInsights {
			a.Share = statement[g.TestDatabase] / total
		} else {
			a.Share = g.InstanceStatementShare
		}
		a.AchievedCPUSPerS = a.Share * f.CPUSecondsPerSec
		a.OfTarget = ratio(a.AchievedCPUSPerS, a.Target.TargetCPUSPerS)
		a.OfBusiest = ratio(a.AchievedCPUSPerS, a.Busiest.TargetCPUSPerS)
		f.Groups = append(f.Groups, a)
	}
	return f, nil
}
