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
	derivedRowsStatementTimeout = 30 * time.Minute
	derivedRowsCountsAtOnce     = 4
	derivedRowsPointsAllowed    = 1.0
	derivedRowsFilledByTheCopy  = "meaning_vectors"
)

type derivedRowCount struct {
	SourceRows int64   `json:"source_rows"`
	Lacking    int64   `json:"lacking"`
	Seconds    float64 `json:"seconds,omitempty"`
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
		"Count, for each table that the server derives from another one and that a search or a list reads, the source rows that lack their derived row, and print the counts as JSON. Refuse a copy where a table lacks a larger share of them than production's data of derived-rows-production.json, by more than one percentage point, or lacks more than one percent of meaning_vectors, which a copy fills whole.")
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
	var production map[string]derivedRowCount
	if !countOnly {
		if err := json.Unmarshal(derivedRowsProduction, &production); err != nil {
			return fmt.Errorf("read production's derived rows: %w", err)
		}
	}
	return checkDerivedRows(ctx, db.Pool, production, os.Stdout)
}

func checkDerivedRows(ctx context.Context, pool *store.Pool, production map[string]derivedRowCount, out io.Writer) error {
	held, err := countDerivedRows(ctx, pool)
	if err != nil {
		return err
	}
	if err := json.NewEncoder(out).Encode(held); err != nil {
		return err
	}
	if production == nil {
		return nil
	}
	var short []string
	for _, name := range slices.Sorted(maps.Keys(held)) {
		want, known := production[name]
		if name == derivedRowsFilledByTheCopy {
			want.Lacking = 0
		}
		switch {
		case !known:
			short = append(short, name+": production's share is not recorded")
		case held[name].percent() > 100+want.percent()+derivedRowsPointsAllowed:
			short = append(short, fmt.Sprintf("%s: %.1f%% of the source rows lack their row here (%d of %d), and %.1f%% in production's data", name, held[name].percent(), held[name].Lacking, held[name].SourceRows, want.percent()))
		}
	}
	if len(short) != 0 {
		return fmt.Errorf("the copy lacks derived rows that production's data holds, so a search or a list costs or answers otherwise on it: %s", strings.Join(short, "; "))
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
			var name string
			var rows derivedRowCount
			if err := pgx.BeginTxFunc(ctx, pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
				if _, err := tx.Exec(ctx, fmt.Sprintf("set local statement_timeout = %d", derivedRowsStatementTimeout.Milliseconds())); err != nil {
					return err
				}
				return tx.QueryRow(ctx, statement).Scan(&name, &rows.SourceRows, &rows.Lacking)
			}); err != nil {
				return fmt.Errorf("count derived rows by %.80q: %w", strings.TrimSpace(statement), err)
			}
			rows.Seconds = time.Since(started).Seconds()
			held.Lock()
			defer held.Unlock()
			out[name] = rows
			return nil
		})
	}
	return out, counts.Wait()
}
