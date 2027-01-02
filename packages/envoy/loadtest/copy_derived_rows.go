package main

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/signal"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5"
	"golang.org/x/sync/errgroup"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

//go:embed derived-rows.sql
var derivedRowsSQL string

//go:embed derived-rows-production.json
var derivedRowsProduction []byte

const (
	derivedRowsStatementTimeout = 60 * time.Minute
	derivedRowsCountsAtOnce     = 4
	derivedRowsPointsAllowed    = 2.0
	derivedRowsFilledByTheCopy  = "meaning_vectors "
)

type derivedRowCount struct {
	SourceRows int64   `json:"source_rows"`
	Lacking    int64   `json:"lacking"`
	Seconds    float64 `json:"seconds,omitempty"`
}

type derivedRowShares struct {
	Dump   time.Time                  `json:"dump"`
	Tables map[string]derivedRowCount `json:"tables"`
}

func (d derivedRowCount) percent() float64 {
	if d.SourceRows == 0 {
		return 0
	}
	return 100 * float64(d.Lacking) / float64(d.SourceRows)
}

func runCopyDerivedRows(args []string) error {
	var cfg copyCLIConfig
	var countOnly bool
	fs := newCommandFlagSet("copy-derived-rows", "-dsn-file FILE -target cloudsql|incluster [-count-only] [target flags]",
		"Count, for each table that the server derives from another one and that a search or a list reads, the source rows that lack their derived row, and print the counts as JSON. Refuse a copy where a table lacks a larger share of them than production's data of derived-rows-production.json, by more than two percentage points, or lacks more than two percent of a kind of meaning_vectors, which a copy fills whole, or holds no source row of a table whose source holds rows in production. A seed may lack a source: the output names each such table.")
	copyTargetFlags(fs, &cfg, "cloudsql")
	fs.StringVar(&cfg.dsnFile, "dsn-file", "", "file holding the target Postgres DSN (required)")
	fs.BoolVar(&countOnly, "count-only", false, "print the counts and refuse nothing")
	if err := parseCommandFlags(fs, args); err != nil {
		return err
	}
	if fs.NArg() != 0 || cfg.dsnFile == "" {
		return errors.New("copy-derived-rows requires -dsn-file and takes no positional arguments")
	}
	raw, err := os.ReadFile(cfg.dsnFile)
	if err != nil {
		return fmt.Errorf("read -dsn-file: %w", err)
	}
	target, err := buildCopyTargetFromConfig(cfg, strings.TrimSpace(string(raw)))
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	db, err := openCopyFills(ctx, target)
	if err != nil {
		return err
	}
	defer db.Pool.Close()
	var production *derivedRowShares
	if !countOnly {
		production = &derivedRowShares{}
		if err := json.Unmarshal(derivedRowsProduction, production); err != nil {
			return fmt.Errorf("read production's derived rows: %w", err)
		}
	}
	return checkDerivedRows(ctx, db.Pool, production, os.Stdout)
}

func checkDerivedRows(ctx context.Context, pool *store.Pool, production *derivedRowShares, out io.Writer) error {
	held, err := countDerivedRows(ctx, pool)
	if err != nil {
		return err
	}
	if err := json.NewEncoder(out).Encode(held); err != nil {
		return err
	}
	if _, err := fmt.Fprintf(out, "issue_facts and issue_filings count the %d issues of the projects that Legion works in, since the server writes them for no other project\n", held["issue_facts"].SourceRows); err != nil {
		return err
	}
	if production == nil {
		return nil
	}
	source, _, err := readRestoreSource(ctx, pool)
	if err != nil {
		return err
	}
	var short, without []string
	for _, name := range slices.Sorted(maps.Keys(held)) {
		want, known := production.Tables[name]
		if strings.HasPrefix(name, derivedRowsFilledByTheCopy) {
			want, known = derivedRowCount{}, true
		}
		switch {
		case !known:
			short = append(short, name+": production's share is not recorded")
		case held[name].SourceRows == 0 && want.SourceRows > 0 && source.Kind == copySourceSeed:
			without = append(without, name)
		case held[name].SourceRows == 0 && want.SourceRows > 0:
			short = append(short, fmt.Sprintf("%s: no source row here, and %d in production's data", name, want.SourceRows))
		case held[name].percent() > want.percent()+derivedRowsPointsAllowed:
			short = append(short, fmt.Sprintf("%s: %.1f%% of the source rows lack their row here (%d of %d), and %.1f%% in production's data", name, held[name].percent(), held[name].Lacking, held[name].SourceRows, want.percent()))
		}
	}
	if len(without) != 0 {
		if _, err := fmt.Fprintf(out, "not compared, since this seed holds no source row of them: %s\n", strings.Join(without, ", ")); err != nil {
			return err
		}
	}
	otherDump := ""
	if source.Kind == copySourceDump && !source.SnapshotTime.Equal(production.Dump) {
		otherDump = fmt.Sprintf("the shares of production are those of its dump of %s, and this copy's source is the dump of %s", production.Dump.Format(time.RFC3339), source.SnapshotTime.UTC().Format(time.RFC3339))
		if _, err := fmt.Fprintln(out, otherDump); err != nil {
			return err
		}
		otherDump = " (" + otherDump + ")"
	}
	if len(short) != 0 {
		return fmt.Errorf("the copy lacks derived rows that production's data holds, so a search or a list costs or answers otherwise on it%s: %s", otherDump, strings.Join(short, "; "))
	}
	return nil
}

func countDerivedRows(ctx context.Context, pool *store.Pool) (map[string]derivedRowCount, error) {
	out := map[string]derivedRowCount{}
	var held sync.Mutex
	counts, ctx := errgroup.WithContext(ctx)
	counts.SetLimit(derivedRowsCountsAtOnce)
	for statement := range strings.SplitSeq(derivedRowsSQL, ";\n") {
		if strings.TrimSpace(statement) == "" {
			continue
		}
		counts.Go(func() error {
			started := time.Now()
			counted := map[string]derivedRowCount{}
			if err := pgx.BeginTxFunc(ctx, pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
				if _, err := tx.Exec(ctx, fmt.Sprintf("set local statement_timeout = %d; set local work_mem = '256MB'; set local max_parallel_workers_per_gather = 4", derivedRowsStatementTimeout.Milliseconds()), pgx.QueryExecModeSimpleProtocol); err != nil {
					return err
				}
				rows, err := tx.Query(ctx, statement)
				if err != nil {
					return err
				}
				var name string
				var count derivedRowCount
				_, err = pgx.ForEachRow(rows, []any{&name, &count.SourceRows, &count.Lacking}, func() error {
					count.Seconds = time.Since(started).Seconds()
					counted[name] = count
					return nil
				})
				return err
			}); err != nil {
				return fmt.Errorf("count derived rows by %.80q: %w", strings.TrimSpace(statement), err)
			}
			held.Lock()
			defer held.Unlock()
			maps.Copy(out, counted)
			return nil
		})
	}
	return out, counts.Wait()
}
