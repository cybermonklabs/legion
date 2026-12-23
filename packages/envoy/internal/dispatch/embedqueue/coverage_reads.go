package embedqueue

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const coverageReadRuns = 3

type coverageReadBuffers struct {
	hit, read           int64
	planning, execution float64
}

func (b coverageReadBuffers) buffers() int64 { return b.hit + b.read }

func (b coverageReadBuffers) String() string {
	return fmt.Sprintf("shared hit %d read %d, %d buffers; planning %.3f ms, execution %.3f ms", b.hit, b.read, b.buffers(), b.planning, b.execution)
}

type coverageReadSide struct {
	name      string
	statement string
	plan      func(context.Context, pgx.Tx) error
}

// MeasureCoverageReads fills or recounts the kept counts, then compares the route's read to
// main's frozen statement on one connection, each with its own planning settings. Each of the
// three head readings must touch fewer buffers than its matching main reading.
func MeasureCoverageReads(ctx context.Context, databaseURL, identity string) error {
	config, err := store.ConnConfig(databaseURL)
	if err != nil {
		return err
	}
	// Describe every run so pgx cannot reuse a generic plan, and match production's JIT setting.
	config.DefaultQueryExecMode = pgx.QueryExecModeDescribeExec
	config.RuntimeParams["jit"] = "off"
	conn, err := pgx.ConnectConfig(ctx, config)
	if err != nil {
		return fmt.Errorf("connect to the measurement database: %w", err)
	}
	defer func() { _ = conn.Close(context.Background()) }()
	if err := logCoverageReadSettings(ctx, conn); err != nil {
		return err
	}
	if identity == "" {
		// Pick the same issue as the statement benchmark: the most heavily linked issue in the
		// project with the most issues. The vector on that exact issue determines the model.
		err := conn.QueryRow(ctx, `
			with project as (
				select i.project_key from issues i group by i.project_key order by count(*) desc, i.project_key limit 1
			), subject as (
				select i.key from issues i where i.project_key = (select project_key from project)
				order by (select count(*) from issues c where c.parent_key = i.key)
				       + (select count(*) from issue_links l where l.issue_key = i.key) desc, i.key
				limit 1
			)
			select e.model from embeddings e where e.kind = 'issue' and e.id = (select key from subject)
			and e.embedding is not null and e.model is not null`).Scan(&identity)
		if errors.Is(err, pgx.ErrNoRows) || (err == nil && identity == "") {
			return errors.New("the measurement database has no embedding identity on the most heavily linked issue of its largest project; seed it with cmd/dispatch-seed, or pass --identity for another corpus")
		}
		if err != nil {
			return fmt.Errorf("read the seeded issue's embedding identity: %w", err)
		}
	}
	database, err := store.Open(ctx, databaseURL)
	if err != nil {
		return fmt.Errorf("open the measurement database: %w", err)
	}
	defer database.Pool.Close()
	started := time.Now()
	if err := FillCoverage(ctx, database); err != nil {
		return fmt.Errorf("fill the coverage counts: %w", err)
	}
	fmt.Printf("coverage-reads: the fill took %s; both sides read for the identity %q\n", inMilliseconds(time.Since(started)), identity)

	sides := [...]coverageReadSide{
		{"mainRouteCoverageStatement", mainRouteCoverageStatement, func(ctx context.Context, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, mainRouteCoverageSettings)
			return err
		}},
		{"coverageReadStatement", coverageReadStatement, planCoverage},
	}
	var failures []string
	var runs [len(sides)][coverageReadRuns]coverageReadBuffers
	for run := range coverageReadRuns {
		for i, side := range sides {
			read, err := explainCoverageBuffers(ctx, conn, side, identity)
			if err != nil {
				return fmt.Errorf("%s: %w", side.name, err)
			}
			runs[i][run] = read
			fmt.Printf("coverage-reads: run %d of %d, %s: %s\n", run+1, coverageReadRuns, side.name, read)
		}
		if main, head := runs[0][run], runs[1][run]; head.buffers() >= main.buffers() {
			failures = append(failures, fmt.Sprintf("in run %d the head's read read %d buffers, main's statement %d", run+1, head.buffers(), main.buffers()))
		}
	}
	verdict := "pass"
	if len(failures) > 0 {
		verdict = "FAIL: " + strings.Join(failures, "; ")
	}
	var summary [len(sides)]string
	for i, side := range sides {
		var buffers [coverageReadRuns]string
		for j, read := range runs[i] {
			buffers[j] = fmt.Sprint(read.buffers())
		}
		summary[i] = side.name + " " + strings.Join(buffers[:], ", ")
	}
	fmt.Printf("coverage-reads: %s: shared buffers hit and read in runs 1 to %d: %s\n", verdict, coverageReadRuns, strings.Join(summary[:], "; "))
	if len(failures) > 0 {
		return errors.New(strings.Join(failures, "; "))
	}
	return nil
}

func explainCoverageBuffers(ctx context.Context, conn *pgx.Conn, side coverageReadSide, identity string) (coverageReadBuffers, error) {
	tx, err := conn.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		return coverageReadBuffers{}, fmt.Errorf("begin the explain: %w", err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if err := side.plan(ctx, tx); err != nil {
		return coverageReadBuffers{}, fmt.Errorf("set the statement's settings: %w", err)
	}
	var raw []byte
	if err := tx.QueryRow(ctx, "explain (analyze, buffers, format json) "+side.statement, identity).Scan(&raw); err != nil {
		return coverageReadBuffers{}, fmt.Errorf("explain the statement: %w", err)
	}
	var plans []struct {
		Plan struct {
			SharedHitBlocks  int64 `json:"Shared Hit Blocks"`
			SharedReadBlocks int64 `json:"Shared Read Blocks"`
		} `json:"Plan"`
		PlanningTime  float64 `json:"Planning Time"`
		ExecutionTime float64 `json:"Execution Time"`
	}
	if err := json.Unmarshal(raw, &plans); err != nil || len(plans) != 1 {
		return coverageReadBuffers{}, fmt.Errorf("read the explain's answer as one plan (%v):\n%s", err, raw)
	}
	plan := plans[0]
	return coverageReadBuffers{
		hit: plan.Plan.SharedHitBlocks, read: plan.Plan.SharedReadBlocks,
		planning: plan.PlanningTime, execution: plan.ExecutionTime,
	}, nil
}

func logCoverageReadSettings(ctx context.Context, conn *pgx.Conn) error {
	rows, err := conn.Query(ctx, `select name, setting, coalesce(unit, '') from pg_settings where name = any($1) order by name`, []string{
		"server_version", "shared_buffers", "work_mem", "maintenance_work_mem", "effective_cache_size",
		"fsync", "synchronous_commit", "full_page_writes", "random_page_cost", "jit", "max_parallel_workers_per_gather",
	})
	if err != nil {
		return fmt.Errorf("read the server settings: %w", err)
	}
	settings, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (string, error) {
		var name, setting, unit string
		if err := row.Scan(&name, &setting, &unit); err != nil {
			return "", err
		}
		return name + "=" + setting + unit, nil
	})
	if err != nil {
		return fmt.Errorf("read the server settings: %w", err)
	}
	fmt.Printf("measurement cluster: %s\n", strings.Join(settings, " "))
	return nil
}
