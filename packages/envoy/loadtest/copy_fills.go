package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"reflect"
	"strings"
	"syscall"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const copyStepSearchFill = "search-fill"

const copySearchFillDDL = `create schema if not exists loadtest_fills;
create table if not exists loadtest_fills.search_items_fill (
 singleton boolean primary key default true check (singleton),
 kind text not null default '', id text not null default '',
 done boolean not null default false, completed_at timestamptz,
 copy_id text not null
)`

type copySearchFillRecord struct {
	CopyID   string           `json:"copy_id"`
	Fill     string           `json:"fill"`
	Source   map[string]int64 `json:"source"`
	Multiple int              `json:"multiple"`
	Live     map[string]int64 `json:"live"`
	Expected map[string]int64 `json:"expected"`
	Actual   map[string]int64 `json:"actual"`
}

func runCopyFills(args []string) error {
	var cfg copyCLIConfig
	var copyID, out, plan string
	var imageMigrated bool
	fs := newCommandFlagSet("copy-fills", "-dsn-file FILE -target cloudsql|incluster -copy-id ID -out DIR -image-migrated -after-copy-fill search_items [target flags]",
		"Rebuild search_items with the harness's compiled fill after the copy completes. The target server must remain stopped. This command runs no migrations and changes no server-owned progress row.")
	copyTargetFlags(fs, &cfg, "cloudsql")
	fs.StringVar(&cfg.dsnFile, "dsn-file", "", "file holding the target Postgres DSN (required)")
	fs.StringVar(&copyID, "copy-id", "", "completed copy's identity (required)")
	fs.StringVar(&out, "out", "", "directory for copy-fills.json (required)")
	fs.BoolVar(&imageMigrated, "image-migrated", false, "require the target image's completed migrations (required)")
	fs.StringVar(&plan, "after-copy-fill", "", "planned fill: search_items (required)")
	if err := parseCommandFlags(fs, args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return errors.New("copy-fills takes no positional arguments")
	}
	if !imageMigrated || plan != "search_items" {
		return errors.New("copy-fills requires -image-migrated -after-copy-fill search_items")
	}
	if strings.TrimSpace(copyID) == "" || strings.TrimSpace(out) == "" || cfg.dsnFile == "" {
		return errors.New("-dsn-file, -copy-id and -out are required")
	}
	raw, err := os.ReadFile(cfg.dsnFile)
	if err != nil {
		return fmt.Errorf("read -dsn-file: %w", err)
	}
	dsn := strings.TrimSpace(string(raw))
	if dsn == "" {
		return errors.New("-dsn-file is empty")
	}
	target, err := buildCopyTargetFromConfig(cfg, dsn)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	db, err := store.Open(ctx, dsn)
	if err != nil {
		return err
	}
	defer db.Pool.Close()
	if _, err := target.guard(ctx, pgCopyProbe{pool: db.Pool}); err != nil {
		return err
	}
	if err := checkImageMigratedCopySchema(ctx, db.Pool, []string{plan}); err != nil {
		return err
	}
	return runCopySearchFill(ctx, db, copyID, out)
}

func runCopySearchFill(ctx context.Context, db *store.Store, copyID, out string) error {
	progress := copyProgress{pool: db.Pool, copyID: copyID}
	ready, err := progress.done(ctx, copyStepRebuild, "", 0)
	if err != nil {
		return err
	}
	if !ready {
		return fmt.Errorf("copy %q has not completed its rebuild step", copyID)
	}
	source, expected, multiple, err := copySearchBaseline(ctx, db.Pool, copyID)
	if err != nil {
		return err
	}
	live, err := copySearchExpectedCounts(ctx, db.Pool)
	if err != nil {
		return err
	}
	if !reflect.DeepEqual(expected, live) {
		return fmt.Errorf("live search sources differ from source times multiple: expected %v, live %v", expected, live)
	}
	finished, err := progress.done(ctx, copyStepSearchFill, "", 0)
	if err != nil {
		return err
	}
	if !finished {
		if _, err := db.Pool.Exec(ctx, copySearchFillDDL, pgx.QueryExecModeSimpleProtocol); err != nil {
			return fmt.Errorf("create harness fill cursor: %w", err)
		}
		if _, err := db.Pool.Exec(ctx, `insert into loadtest_fills.search_items_fill (copy_id) values ($1) on conflict (singleton) do nothing`, copyID); err != nil {
			return err
		}
		var owner string
		if err := db.Pool.QueryRow(ctx, `select copy_id from loadtest_fills.search_items_fill`).Scan(&owner); err != nil {
			return err
		}
		if owner != copyID {
			return fmt.Errorf("harness fill cursor belongs to copy %q, not %q", owner, copyID)
		}
		cfg := db.Pool.Config()
		cfg.ConnConfig.RuntimeParams["search_path"] = "loadtest_fills,public"
		pool, err := pgxpool.NewWithConfig(ctx, cfg)
		if err != nil {
			return err
		}
		fill := &store.Store{Pool: store.NewPool(pool)}
		_, err = fill.FillSearchItems(ctx)
		fill.Pool.Close()
		if err != nil {
			return fmt.Errorf("fill search_items: %w", err)
		}
	}
	actual, err := copySearchActualCounts(ctx, db.Pool)
	if err != nil {
		return err
	}
	if !reflect.DeepEqual(expected, actual) {
		return fmt.Errorf("search_items counts differ: expected %v, actual %v", expected, actual)
	}
	record := copySearchFillRecord{CopyID: copyID, Fill: "search_items", Source: source, Multiple: multiple, Live: live, Expected: expected, Actual: actual}
	raw, err := json.MarshalIndent(record, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(out, 0755); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(out, "copy-fills.json"), append(raw, '\n'), 0644); err != nil {
		return err
	}
	return pgx.BeginFunc(ctx, db.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `insert into public.loadtest_copy_progress (copy_id,step,table_name,replica,record)
		 values ($1,$2,'',0,$3::jsonb) on conflict (copy_id,step,table_name,replica) do update set record=excluded.record,done_at=now()`, copyID, copyStepSearchFill, raw); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `drop table if exists loadtest_fills.search_items_fill; drop schema if exists loadtest_fills`, pgx.QueryExecModeSimpleProtocol); err != nil {
			return err
		}
		return nil
	})
}

func copySearchExpectedCounts(ctx context.Context, pool *store.Pool) (map[string]int64, error) {
	rows, err := pool.Query(ctx, `select 'issue',count(*) from public.issues
	 union all select 'document',count(*) from public.artifacts a join public.projects p on p.key=a.project_key
	 join public.document_search d on d.artifact_id=a.id join public.artifact_versions v on v.artifact_id=a.id and v.number=d.number where a.kind='doc'
	 union all select 'comment',count(*) from public.comments
	 union all select 'ask',count(*) from public.asks
	 union all select 'message',count(*) from public.messages m join public.issues i on i.key=m.issue_key`)
	if err != nil {
		return nil, err
	}
	return collectCopySearchCounts(rows)
}

func copySearchActualCounts(ctx context.Context, pool *store.Pool) (map[string]int64, error) {
	rows, err := pool.Query(ctx, `select kind,count(*) from public.search_items group by kind`)
	if err != nil {
		return nil, err
	}
	return collectCopySearchCounts(rows)
}

func collectCopySearchCounts(rows pgx.Rows) (map[string]int64, error) {
	defer rows.Close()
	counts := map[string]int64{"issue": 0, "document": 0, "comment": 0, "ask": 0, "message": 0}
	for rows.Next() {
		var kind string
		var count int64
		if err := rows.Scan(&kind, &count); err != nil {
			return nil, err
		}
		counts[kind] = count
	}
	return counts, rows.Err()
}

func copySearchBaseline(ctx context.Context, pool *store.Pool, copyID string) (map[string]int64, map[string]int64, int, error) {
	var raw []byte
	if err := pool.QueryRow(ctx, `select record from public.loadtest_copy_progress
		where copy_id=$1 and step='census' and table_name='' and replica=0`, copyID).Scan(&raw); err != nil {
		return nil, nil, 0, fmt.Errorf("read copy search source snapshot: %w", err)
	}
	var baseline struct {
		Source   map[string]int64 `json:"search_sources"`
		Multiple int              `json:"multiple"`
	}
	if err := json.Unmarshal(raw, &baseline); err != nil {
		return nil, nil, 0, fmt.Errorf("decode copy search source snapshot: %w", err)
	}
	if len(baseline.Source) != 5 || baseline.Multiple < 1 {
		return nil, nil, 0, errors.New("copy census has no complete five-kind search source snapshot and positive multiple")
	}
	expected := make(map[string]int64, 5)
	for _, kind := range []string{"issue", "document", "comment", "ask", "message"} {
		n, held := baseline.Source[kind]
		if !held || n < 0 || n > (1<<63-1)/int64(baseline.Multiple) {
			return nil, nil, 0, fmt.Errorf("invalid search source count for %s", kind)
		}
		expected[kind] = n * int64(baseline.Multiple)
	}
	return baseline.Source, expected, baseline.Multiple, nil
}
