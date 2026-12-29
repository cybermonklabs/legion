package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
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
	if err := copySearchCountDifference("live search sources differ from source times multiple", expected, live); err != nil {
		return invalidateCopySearchFill(ctx, progress, out, err)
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
		fillContext, err := copySearchFillContext(ctx, fill)
		if err == nil {
			_, err = fill.FillSearchItems(fillContext)
		}
		fill.Pool.Close()
		if err != nil {
			return fmt.Errorf("fill search_items: %w", err)
		}
	}
	actual, err := copySearchActualCounts(ctx, db.Pool)
	if err != nil {
		return err
	}
	if err := copySearchCountDifference("search_items counts differ", expected, actual); err != nil {
		return invalidateCopySearchFill(ctx, progress, out, err)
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

func copySearchCountDifference(label string, expected, actual map[string]int64) error {
	var differences []string
	for _, kind := range []string{"ask", "comment", "document", "issue", "message"} {
		if expected[kind] != actual[kind] {
			differences = append(differences, fmt.Sprintf("%s: expected %d, actual %d", kind, expected[kind], actual[kind]))
		}
	}
	if len(differences) != 0 {
		return fmt.Errorf("%s: %s", label, strings.Join(differences, "; "))
	}
	return nil
}

func invalidateCopySearchFill(ctx context.Context, progress copyProgress, out string, cause error) error {
	_, err := progress.pool.Exec(ctx, `delete from public.loadtest_copy_progress
		where copy_id=$1 and step=$2 and table_name='' and replica=0`, progress.copyID, copyStepSearchFill)
	removeErr := os.Remove(filepath.Join(out, "copy-fills.json"))
	if errors.Is(removeErr, os.ErrNotExist) {
		removeErr = nil
	}
	return errors.Join(cause, err, removeErr)
}

func copySearchFillContext(ctx context.Context, fill *store.Store) (context.Context, error) {
	form, err := versions.ReadForm(ctx, fill.Pool)
	if err != nil {
		return nil, err
	}
	sources := copySearchSources(form)
	var previousKind, previousID string
	if err := fill.Pool.QueryRow(ctx, `select kind,id from loadtest_fills.search_items_fill`).Scan(&previousKind, &previousID); err != nil {
		return nil, err
	}
	return store.WithBeforeCommit(ctx, func(ctx context.Context, tx pgx.Tx) error {
		var nextKind, nextID string
		if err := tx.QueryRow(ctx, `select kind,id from loadtest_fills.search_items_fill`).Scan(&nextKind, &nextID); err != nil {
			return err
		}
		kind := previousKind
		if kind == "" {
			kind = "issue"
		}
		for _, source := range sources {
			if source.kind != kind {
				continue
			}
			predicate := "true"
			args := []any{kind}
			if previousID != "" {
				args = append(args, previousID)
				predicate += fmt.Sprintf(" and %s > $%d::%s", source.key, len(args), source.keyType)
			}
			if nextKind == kind && nextID != "" {
				args = append(args, nextID)
				predicate += fmt.Sprintf(" and %s <= $%d::%s", source.key, len(args), source.keyType)
			}
			query := fmt.Sprintf(`delete from public.search_items_queue q using (
				select %s::text as id from %s where %s order by %s limit %d
			) filled where q.kind=$1 and q.item_id=filled.id`,
				source.key, source.from, predicate, source.key, store.SearchItemsFillBatch)
			if _, err := tx.Exec(ctx, query, args...); err != nil {
				return fmt.Errorf("clear the filled %s items from the search queue: %w", kind, err)
			}
			break
		}
		previousKind, previousID = nextKind, nextID
		return nil
	}), nil
}

func copySearchActualCounts(ctx context.Context, pool *store.Pool) (map[string]int64, error) {
	rows, err := pool.Query(ctx, `select kind,count(*) from public.search_items group by kind`)
	if err != nil {
		return nil, err
	}
	return collectCopySearchCounts(rows)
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
