package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type ciLaneReading struct {
	View       bool    `json:"view"`
	Serving    *bool   `json:"serving,omitempty"`
	Generation *int64  `json:"generation,omitempty"`
	Op         *string `json:"op,omitempty"`
	ID         *string `json:"id,omitempty"`
	CheckRuns  *int64  `json:"check_runs,omitempty"`
}

func runCILaneRead(args []string, out io.Writer) error {
	fs := newCommandFlagSet("ci-lane", "-dsn-file <file> -target cloudsql|incluster [flags]",
		`Reads the copy's CI lane through the copy target guard, the one loadgen copy runs, and writes
nothing: whether the database holds the view ci_lane_serving, what that view reads, the generation,
op and id of the latest row of ci_lane_controls (0, none and "" where it holds no row) and how many
rows ci_check_runs holds. It prints them as one JSON line, {"view", "serving", "generation", "op",
"id", "check_runs"}; a database that holds no ci_lane_serving prints {"view": false} alone. A target
the guard refuses, production's instance among them, is read no further.`)
	var cfg copyCLIConfig
	fs.StringVar(&cfg.dsnFile, "dsn-file", "", "file holding the copy's Postgres DSN (required)")
	copyTargetFlags(fs, &cfg, "")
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
	return queryCILane(ctx, database.Pool)
}

func queryCILane(ctx context.Context, q interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}) (ciLaneReading, error) {
	var reading ciLaneReading
	if err := q.QueryRow(ctx, `select to_regclass('public.ci_lane_serving') is not null`).Scan(&reading.View); err != nil {
		return ciLaneReading{}, fmt.Errorf("read whether the copy holds ci_lane_serving: %w", err)
	}
	if !reading.View {
		return reading, nil
	}
	var serving bool
	var generation, checkRuns int64
	var op, id string
	if err := q.QueryRow(ctx, `select s.serving, coalesce(c.generation, 0), coalesce(c.op, 'none'), coalesce(c.id, ''), (select count(*) from ci_check_runs)
		from ci_lane_serving s left join lateral (select generation, op, id from ci_lane_controls order by generation desc limit 1) c on true`).
		Scan(&serving, &generation, &op, &id, &checkRuns); err != nil {
		return ciLaneReading{}, fmt.Errorf("read ci_lane_serving, the latest row of ci_lane_controls and ci_check_runs' rows: %w", err)
	}
	reading.Serving, reading.Generation, reading.Op, reading.ID, reading.CheckRuns = &serving, &generation, &op, &id, &checkRuns
	return reading, nil
}

var errCILaneEmpty = errors.New("the copy serves the CI lane (ci_lane_serving true) and ci_check_runs holds no row, so its results routes would read an empty CI record")

func (r ciLaneReading) serves() (bool, error) {
	if !r.View || !*r.Serving {
		return false, nil
	}
	if *r.CheckRuns == 0 {
		return false, errCILaneEmpty
	}
	return true, nil
}
