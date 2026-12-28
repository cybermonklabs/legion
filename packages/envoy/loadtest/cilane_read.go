package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"

	"github.com/jackc/pgx/v5"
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
	target, err := parseGuardedTarget(fs, args)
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
	database, closeDatabase, err := openGuardedTarget(ctx, target)
	if err != nil {
		return ciLaneReading{}, err
	}
	defer closeDatabase()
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
