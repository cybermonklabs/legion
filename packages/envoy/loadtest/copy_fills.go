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
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

const (
	copyStepSearchFill       = "search-fill"
	copyStepSearchServing    = "search-fill-serving"
	copyStepSearchFillFailed = "search-fill-failed"
)

var copyStateSteps = []string{copyStepSearchServing, copyStepSearchFillFailed}

const copySearchFillDDL = `create schema if not exists loadtest_fills;
create table if not exists loadtest_fills.search_items_fill (
 singleton boolean primary key default true check (singleton),
 kind text not null default '', id text not null default '',
 done boolean not null default false, completed_at timestamptz,
 copy_id text not null,
 started_at timestamptz not null default clock_timestamp()
);
create table if not exists loadtest_fills.search_items_rates (
 kind text primary key,
 rows bigint not null,
 seconds double precision not null
)`

type copySearchFillRecord struct {
	CopyID              string             `json:"copy_id"`
	Fill                string             `json:"fill"`
	Source              map[string]int64   `json:"source"`
	Multiple            int                `json:"multiple"`
	Live                map[string]int64   `json:"live"`
	Expected            map[string]int64   `json:"expected"`
	Actual              map[string]int64   `json:"actual"`
	StartedAt           time.Time          `json:"started_at"`
	EndedAt             time.Time          `json:"ended_at"`
	RowsPerSecond       float64            `json:"rows_per_second"`
	RowsPerSecondByKind map[string]float64 `json:"rows_per_second_by_kind"`
}

func runCopyFills(args []string) error {
	var cfg copyCLIConfig
	var copyID, out, plan string
	var imageMigrated, markServing, beforeMultiply bool
	fs := newCommandFlagSet("copy-fills", "-dsn-file FILE -target cloudsql|incluster -image-migrated -after-copy-fill search_items {-copy-id ID -out DIR | -mark-serving} [target flags], or -dsn-file FILE -target cloudsql|incluster -before-multiply [target flags]",
		"Rebuild search_items with the harness's compiled fill after the copy completes. Keep the target server stopped until the fill succeeds, then use -mark-serving before any server starts. A count mismatch requires a fresh copy; repeat calls return the same refusal. After serving starts, a recorded success is accepted without recounting. This command runs no migrations and changes no server-owned progress row. Before the multiply, -before-multiply writes nothing: it prints the rows of search_items by kind, the live items that ought to have one and those still queued, and refuses only a database whose search_items holds a kind that the copy does not fill.")
	copyTargetFlags(fs, &cfg, "cloudsql")
	fs.StringVar(&cfg.dsnFile, "dsn-file", "", "file holding the target Postgres DSN (required)")
	fs.StringVar(&copyID, "copy-id", "", "completed copy's identity (required)")
	fs.StringVar(&out, "out", "", "directory for copy-fills.json (required)")
	fs.BoolVar(&imageMigrated, "image-migrated", false, "require the target image's completed migrations (required)")
	fs.StringVar(&plan, "after-copy-fill", "", "planned fill: search_items (required)")
	fs.BoolVar(&markServing, "mark-serving", false, "record the database's completed image copy before its first server starts")
	fs.BoolVar(&beforeMultiply, "before-multiply", false, "count search_items and the database's live items by kind, before the multiply")
	if err := parseCommandFlags(fs, args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return errors.New("copy-fills takes no positional arguments")
	}
	if beforeMultiply && (markServing || copyID != "" || out != "") {
		return errors.New("-before-multiply reads the database alone: it takes no -mark-serving, -copy-id or -out")
	}
	if !beforeMultiply && (!imageMigrated || plan != "search_items") {
		return errors.New("copy-fills requires -image-migrated -after-copy-fill search_items")
	}
	if cfg.dsnFile == "" || (!markServing && !beforeMultiply && (strings.TrimSpace(copyID) == "" || strings.TrimSpace(out) == "")) {
		return errors.New("-dsn-file is required; a fill also requires -copy-id and -out")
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
	if beforeMultiply {
		return checkCopySearchBefore(ctx, db.Pool, os.Stdout)
	}
	if markServing {
		return markCopySearchServing(ctx, db.Pool)
	}
	if err := checkImageMigratedCopySchema(ctx, db.Pool, []string{plan}); err != nil {
		return err
	}
	return runCopySearchFill(ctx, db, copyID, out)
}

func runCopySearchFill(ctx context.Context, db *store.Store, copyID, out string) error {
	progress := copyProgress{pool: db.Pool, copyID: copyID}
	served, err := progress.done(ctx, copyStepSearchServing, "", 0)
	if err != nil {
		return err
	}
	if served {
		if err := requireCopySearchFill(ctx, db.Pool, copyID); err != nil {
			return fmt.Errorf("served copy %q has no recorded search fill success; create a fresh copy: %w", copyID, err)
		}
		var raw []byte
		if err := db.Pool.QueryRow(ctx, `select record from public.loadtest_copy_progress
			where copy_id=$1 and step=$2 and table_name='' and replica=0`, copyID, copyStepSearchFill).Scan(&raw); err != nil {
			return err
		}
		if err := os.MkdirAll(out, 0755); err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(out, "copy-fills.json"), append(raw, '\n'), 0644)
	}
	var failed []byte
	err = db.Pool.QueryRow(ctx, `select record from public.loadtest_copy_progress
		where copy_id=$1 and step=$2 and table_name='' and replica=0`, copyID, copyStepSearchFillFailed).Scan(&failed)
	if err == nil {
		var refusal string
		if err := json.Unmarshal(failed, &refusal); err != nil {
			return err
		}
		return errors.New(refusal)
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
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
	if finished {
		var saved []byte
		if err := db.Pool.QueryRow(ctx, `select record from public.loadtest_copy_progress where copy_id=$1 and step=$2 and table_name='' and replica=0`, copyID, copyStepSearchFill).Scan(&saved); err != nil {
			return err
		}
		if err := json.Unmarshal(saved, &record); err != nil {
			return err
		}
	} else {
		if err := db.Pool.QueryRow(ctx, `select started_at from loadtest_fills.search_items_fill`).Scan(&record.StartedAt); err != nil {
			return err
		}
		record.EndedAt = time.Now().UTC()
		record.RowsPerSecondByKind = make(map[string]float64, 5)
		rows, err := db.Pool.Query(ctx, `select kind,rows,seconds from loadtest_fills.search_items_rates order by kind`)
		if err != nil {
			return err
		}
		var kind string
		var count int64
		var seconds, totalSeconds float64
		var totalRows int64
		if _, err := pgx.ForEachRow(rows, []any{&kind, &count, &seconds}, func() error {
			if seconds > 0 {
				record.RowsPerSecondByKind[kind] = float64(count) / seconds
			}
			totalRows, totalSeconds = totalRows+count, totalSeconds+seconds
			return nil
		}); err != nil {
			return err
		}
		if totalSeconds > 0 {
			record.RowsPerSecond = float64(totalRows) / totalSeconds
		}
	}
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
		if _, err := tx.Exec(ctx, `drop table if exists loadtest_fills.search_items_rates; drop table if exists loadtest_fills.search_items_fill; drop schema if exists loadtest_fills`, pgx.QueryExecModeSimpleProtocol); err != nil {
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
	refusal := fmt.Errorf("copy %q: %w; create a fresh copy before running copy-fills again", progress.copyID, cause)
	err := pgx.BeginFunc(ctx, progress.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `delete from public.loadtest_copy_progress
			where copy_id=$1 and step=$2 and table_name='' and replica=0`, progress.copyID, copyStepSearchFill); err != nil {
			return err
		}
		raw, err := json.Marshal(refusal.Error())
		if err != nil {
			return err
		}
		return progress.markRaw(ctx, tx, copyStepSearchFillFailed, "", 0, raw)
	})
	removeErr := os.Remove(filepath.Join(out, "copy-fills.json"))
	if errors.Is(removeErr, os.ErrNotExist) {
		removeErr = nil
	}
	return errors.Join(refusal, err, removeErr)
}

func markCopySearchServing(ctx context.Context, pool *store.Pool) error {
	var present bool
	if err := pool.QueryRow(ctx, `select to_regclass('public.loadtest_copy_progress') is not null`).Scan(&present); err != nil {
		return err
	}
	if !present {
		return nil
	}
	var copyID string
	var imageMigrated bool
	err := pool.QueryRow(ctx, `select copy_id,coalesce((record->>'image_migrated')::boolean,false)
		from public.loadtest_copy_progress where step='census' and table_name='' and replica=0
		order by done_at desc,copy_id desc limit 1`).Scan(&copyID, &imageMigrated)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil || !imageMigrated {
		return err
	}
	if err := requireCopySearchFill(ctx, pool, copyID); err != nil {
		return fmt.Errorf("copy %q cannot start a server before its search fill succeeds: %w", copyID, err)
	}
	return (copyProgress{pool: pool, copyID: copyID}).mark(ctx, pool, copyStepSearchServing, "", 0, nil)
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
	batchStarted := time.Now()
	logger := newLogger("copy-fills")
	type committedBatch struct {
		kind, id string
		rows     int64
	}
	completed := store.NewCommitHook("loadtest search fill batch", func(_ context.Context, _ *pgx.Conn, batches []committedBatch) error {
		for _, batch := range batches {
			logger.Printf("batch committed kind=%s cursor=%s rows=%d seconds=%.6f", batch.kind, batch.id, batch.rows, time.Since(batchStarted).Seconds())
			batchStarted = time.Now()
		}
		return nil
	})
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
			query := fmt.Sprintf(`with filled as materialized (
				select %s::text as id from %s where %s order by %s limit %d
			), cleared as (
				delete from public.search_items_queue q using filled where q.kind=$1 and q.item_id=filled.id
			) select count(*) from filled`,
				source.key, source.from, predicate, source.key, store.SearchItemsFillBatch)
			var count int64
			if err := tx.QueryRow(ctx, query, args...).Scan(&count); err != nil {
				return fmt.Errorf("clear the filled %s items from the search queue: %w", kind, err)
			}
			if _, err := tx.Exec(ctx, `insert into loadtest_fills.search_items_rates(kind,rows,seconds) values ($1,$2,$3)
				on conflict(kind) do update set rows=search_items_rates.rows+excluded.rows,seconds=search_items_rates.seconds+excluded.seconds`,
				kind, count, time.Since(batchStarted).Seconds()); err != nil {
				return err
			}
			completed.Add(tx.Conn(), committedBatch{kind: kind, id: nextID, rows: count})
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
