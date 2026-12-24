package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type ciLaneReading struct {
	View       bool    `json:"view"`
	Serving    *bool   `json:"serving,omitempty"`
	Generation *int64  `json:"generation,omitempty"`
	Op         *string `json:"op,omitempty"`
	CheckRuns  *int64  `json:"check_runs,omitempty"`
}

func runCILaneRead(args []string, out io.Writer) error {
	fs := newCommandFlagSet("ci-lane", "-dsn-file <file> -target cloudsql|incluster [flags]",
		`Reads the copy's CI lane through the copy target guard, the one loadgen copy runs, and writes
nothing: whether the database holds the view ci_lane_serving, what that view reads, the generation and
op of the latest row of ci_lane_controls (0 and none where it holds no row) and how many rows
ci_check_runs holds. It prints them as one JSON line, {"view", "serving", "generation", "op",
"check_runs"}; a database that holds no ci_lane_serving prints {"view": false} alone. A target the
guard refuses, production's instance among them, is read no further.`)
	var cfg copyCLIConfig
	fs.StringVar(&cfg.dsnFile, "dsn-file", "", "file holding the copy's Postgres DSN (required)")
	fs.StringVar(&cfg.target, "target", "", "guarded copy target: cloudsql or incluster (required)")
	fs.StringVar(&cfg.instance, "instance", "", "Cloud SQL instance name (required for -target cloudsql)")
	fs.StringVar(&cfg.prodAddress, "prod-address", "", "production Cloud SQL IP address the guard must refuse as the DSN host (required for -target cloudsql)")
	fs.StringVar(&cfg.instancePrefix, "instance-prefix", "", "required Cloud SQL instance name prefix (required for -target cloudsql)")
	fs.StringVar(&cfg.namespace, "namespace", "", "Kubernetes namespace of the copy's Postgres Service (required for -target incluster)")
	fs.StringVar(&cfg.pgService, "pg-service", copyDefaultPGService, "Postgres Service name in -namespace (for -target incluster)")
	fs.StringVar(&cfg.serviceRun, "service-run", "", "the dispatch-loadtest/run label of -pg-service, as the caller read it from Kubernetes, with -lock-run (for -target incluster from a pod that mounts no ServiceAccount token)")
	fs.StringVar(&cfg.lockRun, "lock-run", "", "the run id of ConfigMap dispatch-loadtest-lock in -namespace, as the caller read it from Kubernetes, with -service-run")
	if err := parseCommandFlags(fs, args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return errors.New("ci-lane takes flags only")
	}
	if strings.TrimSpace(cfg.dsnFile) == "" {
		return errors.New("-dsn-file is required")
	}
	var dsn string
	if err := readCredentials(credentialFile{"-dsn", "-dsn-file", cfg.dsnFile, &dsn}); err != nil {
		return err
	}
	target, err := buildCopyTargetFromConfig(cfg, strings.TrimSpace(dsn))
	if err != nil {
		return err
	}
	reading, err := readCILane(context.Background(), target)
	if err != nil {
		return err
	}
	return json.NewEncoder(out).Encode(reading)
}

func readCILane(ctx context.Context, target copyTarget) (ciLaneReading, error) {
	database := target.existingStore()
	if database == nil {
		opened, err := store.Open(ctx, target.targetDSN())
		if err != nil {
			return ciLaneReading{}, fmt.Errorf("open the copy's database: %w", err)
		}
		database = opened
		defer opened.Pool.Close()
	}
	if _, err := target.guard(ctx, pgCopyProbe{pool: database.Pool}); err != nil {
		return ciLaneReading{}, err
	}
	var reading ciLaneReading
	if err := database.Pool.QueryRow(ctx, `select to_regclass('public.ci_lane_serving') is not null`).Scan(&reading.View); err != nil {
		return ciLaneReading{}, fmt.Errorf("read whether the copy holds ci_lane_serving: %w", err)
	}
	if !reading.View {
		return reading, nil
	}
	var serving bool
	var generation, checkRuns int64
	var op string
	if err := database.Pool.QueryRow(ctx, `select s.serving, coalesce(c.generation, 0), coalesce(c.op, 'none'), (select count(*) from ci_check_runs)
		from ci_lane_serving s left join lateral (select generation, op from ci_lane_controls order by generation desc limit 1) c on true`).
		Scan(&serving, &generation, &op, &checkRuns); err != nil {
		return ciLaneReading{}, fmt.Errorf("read ci_lane_serving, the latest row of ci_lane_controls and ci_check_runs' rows: %w", err)
	}
	reading.Serving, reading.Generation, reading.Op, reading.CheckRuns = &serving, &generation, &op, &checkRuns
	return reading, nil
}
