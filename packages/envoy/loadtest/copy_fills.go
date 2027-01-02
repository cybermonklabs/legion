package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

const (
	copyStepSearchFill       = "search-fill"
	copyStepSearchServing    = "search-fill-serving"
	copyStepSearchFillFailed = "search-fill-failed"
	copyStepSearchFillPause  = copyStepSearchFill + " pause word triggers"
	copyStepSearchFillCounts = copyStepSearchFill + " word counts"
	copyStepSearchFillStored = copyStepSearchFill + " stored words"
)

var copyStateSteps = []string{copyStepSearchServing, copyStepSearchFillFailed, copyStepFileLeftOut, copyStepCoverageAt, copyStepIndexWorkers}

const copySearchFillDDL = `create schema if not exists loadtest_fills;
create table if not exists loadtest_fills.search_items_fill (
 singleton boolean primary key default true check (singleton),
 done boolean not null default false, completed_at timestamptz,
 copy_id text not null,
 started_at timestamptz not null default clock_timestamp()
);
create table if not exists loadtest_fills.search_items_kinds (
 kind text primary key,
 place integer not null,
 total bigint not null,
 taken bigint not null default 0,
 id text not null default '',
 done boolean not null default false,
 rows bigint not null default 0,
 seconds double precision not null default 0
)`

var copySearchFillPauses = []string{"search_items.search_items_word_counts_insert", "search_items.search_items_bm25_terms_insert"}

// The server counts the workers of every session against the asking session's limit, and two walk graphs beside the
// fill take the eight that PostgreSQL allows by default.
var copySearchOwnWorkers = fmt.Sprintf("set local max_parallel_workers = %d", copySearchServerWorkers)

var copySearchFillWordSteps = []struct {
	name       string
	statements []string
}{
	{copyStepSearchFillCounts, []string{
		`set local work_mem = '1GB'`,
		copySearchOwnWorkers,
		`create unlogged table loadtest_fills.search_words as select s.project_key, w.word, count(*)::integer as items
			from public.search_items s cross join lateral unnest(tsvector_to_array(s.search)) as w (word) where s.project_key is not null group by 1, 2`,
		`insert into public.search_word_counts (project_key, word, items) select project_key, word, items from loadtest_fills.search_words order by 1, 2`,
		`insert into public.search_word_projects (project_key, items) select s.project_key, count(*)::integer
			from public.search_items s where s.project_key is not null and length(s.search) > 0 group by 1 order by 1`,
		`drop table loadtest_fills.search_words`,
	}},
	{copyStepSearchFillStored, []string{
		copySearchOwnWorkers,
		`create unlogged table loadtest_fills.search_terms as select s.kind, s.id, c.lexemes, c.counts, c.length
			from public.search_items s cross join lateral public.search_items_bm25_terms_of(s.text) c where octet_length(s.text) > public.search_items_bm25_min_bytes()`,
		`insert into public.search_items_bm25_terms (kind, id, lexemes, counts, length, stamp) select t.kind, t.id, t.lexemes, t.counts, t.length, f.stamp
			from loadtest_fills.search_terms t cross join (select public.search_items_bm25_fingerprint(public.search_items_bm25_config()) as stamp) f order by 1, 2`,
		`drop table loadtest_fills.search_terms`,
		copySearchNotesEmptySQL,
		`alter table public.search_items enable trigger search_items_word_counts_insert, enable trigger search_items_bm25_terms_insert`,
	}},
}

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
	// FilesLeftOut counts the text files that PostgreSQL refused to index. Expected counts none of them.
	FilesLeftOut int64 `json:"files_left_out,omitempty"`
	// Projects is absent where the fill was given no list of public projects, as on a made-up seed.
	Projects     *copySearchProjects `json:"projects,omitempty"`
	RowsInPlace  *copyRowsInPlace    `json:"rows_in_place,omitempty"`
	IndexWorkers []copyIndexWorkers  `json:"index_workers,omitempty"`
}

func runCopyFills(args []string) error {
	var cfg copyCLIConfig
	var copyID, out, plan string
	var imageMigrated, markServing, beforeMultiply, checkScores bool
	var fillWorkers int
	var fillGraphs bool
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
	fs.BoolVar(&checkScores, "check-word-scores", false, "after the fill, look in the keyword indexes for a row whose score lacks one of its words")
	fs.IntVar(&cfg.tupleIndexMemory, "index-memory-gib", copyDefaultTupleIndexMemoryGiB, "maintenance_work_mem, in GiB, of the session that builds the indexes of search_items after the fill, which a build's workers share; 1 to 2047")
	fs.IntVar(&cfg.tupleIndexWorkers, "index-workers", copyDefaultTupleIndexWorkers, "max_parallel_maintenance_workers of that session, 0 to 1024; the server starts no more than its max_worker_processes and max_parallel_workers leave")
	fs.IntVar(&fillWorkers, "fill-workers", 1, fmt.Sprintf("how many sessions write the rows of search_items at once, each of them another range of keys; 1 to %d", copyWriteWorkers))
	fs.BoolVar(&fillGraphs, "build-graphs", false, "build the walk graphs of meaning_vectors beside the fill, as the server's own pass does")
	fs.StringVar(&cfg.publicProjects, "public-projects", "", "the list that the multiply was given, of any age by now: the fill ends with an error if a row of search_items belongs to a project that is neither on it, nor accepted, nor under a key that the scrub made up")
	acceptPrivateFlags(fs)
	if err := parseCommandFlags(fs, args); err != nil {
		return err
	}
	accepted, err := acceptedPrivateOf(fs)
	if err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return errors.New("copy-fills takes no positional arguments")
	}
	if beforeMultiply && (markServing || copyID != "" || out != "") {
		return errors.New("-before-multiply reads the database alone: it takes no -mark-serving, -copy-id or -out")
	}
	if checkScores && (beforeMultiply || markServing) {
		return errors.New("-check-word-scores goes with a fill alone")
	}
	if !beforeMultiply && (!imageMigrated || plan != "search_items") {
		return errors.New("copy-fills requires -image-migrated -after-copy-fill search_items")
	}
	if cfg.dsnFile == "" || (!markServing && !beforeMultiply && (strings.TrimSpace(copyID) == "" || strings.TrimSpace(out) == "")) {
		return errors.New("-dsn-file is required; a fill also requires -copy-id and -out")
	}
	if cfg.tupleIndexMemory < 1 || cfg.tupleIndexMemory > 2047 || cfg.tupleIndexWorkers < 0 || cfg.tupleIndexWorkers > 1024 {
		return fmt.Errorf("-index-memory-gib must be 1 to 2047 and -index-workers 0 to 1024, got %d and %d", cfg.tupleIndexMemory, cfg.tupleIndexWorkers)
	}
	if fillWorkers < 1 || fillWorkers > copyWriteWorkers {
		return fmt.Errorf("-fill-workers must be 1 to %d, got %d", copyWriteWorkers, fillWorkers)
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
	db, err := openCopyFills(ctx, target)
	if err != nil {
		return err
	}
	defer db.Pool.Close()
	if beforeMultiply {
		return checkCopySearchBefore(ctx, db.Pool, os.Stdout)
	}
	if markServing {
		return markCopySearchServing(ctx, db.Pool)
	}
	paused, err := (copyProgress{pool: db.Pool, copyID: copyID}).pausedSearchFillTriggers(ctx)
	if err != nil {
		return err
	}
	if err := checkCopySchemaWithPauses(ctx, db.Pool, []string{plan}, paused); err != nil {
		return err
	}
	if err := runCopySearchFill(ctx, db, copyOptions{CopyID: copyID, FillWorkers: fillWorkers, FillGraphs: fillGraphs, TupleIndexMemoryGiB: cfg.tupleIndexMemory, TupleIndexWorkers: cfg.tupleIndexWorkers, PublicProjects: cfg.publicProjects, AcceptPrivate: accepted}, out); err != nil {
		return err
	}
	if checkScores {
		return checkCopyWordScores(ctx, db.Pool, newLogger("copy-fills"), copyWordScores)
	}
	return nil
}

func openCopyFills(ctx context.Context, target copyTarget) (*store.Store, error) {
	db, err := openCopyStore(ctx, target.targetDSN())
	if err != nil {
		return nil, err
	}
	_, err = target.guard(ctx, pgCopyProbe{pool: db.Pool})
	if err == nil {
		err = requireEveryRow(ctx, db.Pool)
	}
	if err != nil {
		db.Pool.Close()
		return nil, err
	}
	return db, nil
}

func (p copyProgress) pausedSearchFillTriggers(ctx context.Context) ([]string, error) {
	paused, err := p.done(ctx, copyStepSearchFillPause, "", 0)
	if err != nil || !paused {
		return nil, err
	}
	resumed, err := p.done(ctx, copyStepSearchFillStored, "", 0)
	if err != nil || resumed {
		return nil, err
	}
	return copySearchFillPauses, nil
}

func runCopySearchFill(ctx context.Context, db *store.Store, opts copyOptions, out string) error {
	copyID := opts.CopyID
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
	rec, err := progress.savedRecord(ctx)
	if err != nil {
		return err
	}
	files := rec.FileSearch == copyFileSearchAll
	live, err := copySearchExpectedCounts(ctx, db.Pool, files)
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
	logger := newLogger("copy-fills")
	mp := &copyMultiplier{db: db, progress: progress, rec: rec}
	indexes := copySearchIndexSet(opts)
	indexes.kept = "loadtest_fills.search_items_indexes"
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
		if !rec.carriesKeys() {
			if err := setKeyTriggers(ctx, db.Pool, false); err != nil {
				return err
			}
		}
		fill := func() error { return mp.fillSearchItems(ctx, logger, files, opts.FillWorkers, indexes) }
		if opts.FillGraphs {
			fill = besideWalkGraphs(ctx, db, logger, fill)
		}
		if err := fill(); err != nil {
			return fmt.Errorf("fill search_items: %w", err)
		}
	}
	leftOut, err := copyFilesLeftOut(ctx, db.Pool, copyID)
	if err != nil {
		return err
	}
	expected["document"] -= int64(len(leftOut))
	actual, err := copySearchActualCounts(ctx, db.Pool)
	if err != nil {
		return err
	}
	if err := copySearchCountDifference("search_items counts differ", expected, actual); err != nil {
		return invalidateCopySearchFill(ctx, progress, out, err)
	}
	record := copySearchFillRecord{CopyID: copyID, Fill: "search_items", Source: source, Multiple: multiple, Live: live, Expected: expected, Actual: actual, FilesLeftOut: int64(len(leftOut))}
	if finished {
		var saved []byte
		if err := db.Pool.QueryRow(ctx, `select record from public.loadtest_copy_progress where copy_id=$1 and step=$2 and table_name='' and replica=0`, copyID, copyStepSearchFill).Scan(&saved); err != nil {
			return err
		}
		if err := json.Unmarshal(saved, &record); err != nil {
			return err
		}
	} else {
		if opts.PublicProjects != "" {
			reading, err := parsePublicProjects(opts.PublicProjects)
			if err != nil {
				return err
			}
			public := reading.Keys
			if opts.AcceptPrivate != nil {
				public = append(public, opts.AcceptPrivate.keys...)
			}
			projects, err := countCopySearchProjects(ctx, db.Pool, public, append([]string{probeProjectA, probeProjectB}, rec.PrivateProjects...))
			if err != nil {
				return err
			}
			if projects.Outside > 0 {
				return invalidateCopySearchFill(ctx, progress, out, fmt.Errorf("rows of search_items whose project is not public in production: %d", projects.Outside))
			}
			record.Projects = &projects
			logger.Printf("no row of search_items belongs to a project that is not public in production; %d belong to projects whose keys the scrub made up, and %d to none", projects.Replaced, projects.Without)
		}
		inPlace, err := requireNoRowInPlace(ctx, db.Pool)
		if err != nil {
			return err
		}
		record.RowsInPlace = &inPlace
		logger.Printf("no row of search_items was updated in place, of %d rows, read in %.0f s", inPlace.Rows, inPlace.Seconds)
		if err := mp.buildLargeWordIndexes(ctx, logger, indexes); err != nil {
			return err
		}
		if err := mp.buildIndexesLeft(ctx, logger, time.Time{}, indexes); err != nil {
			return err
		}
		if record.IndexWorkers, err = progress.indexWorkers(ctx); err != nil {
			return err
		}
		if err := db.Pool.QueryRow(ctx, `select started_at from loadtest_fills.search_items_fill`).Scan(&record.StartedAt); err != nil {
			return err
		}
		record.EndedAt = time.Now().UTC()
		record.RowsPerSecondByKind = make(map[string]float64, 5)
		rows, err := db.Pool.Query(ctx, `select kind,rows,seconds from loadtest_fills.search_items_kinds order by kind`)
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
		if err := setKeyTriggers(ctx, tx, true); err != nil {
			return err
		}
		if !finished {
			if err := mp.checkIndexesBuilt(ctx, tx, indexes); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(ctx, `insert into public.loadtest_copy_progress (copy_id,step,table_name,replica,record)
		 values ($1,$2,'',0,$3::jsonb) on conflict (copy_id,step,table_name,replica) do update set record=excluded.record,done_at=now()`, copyID, copyStepSearchFill, raw); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `drop table if exists loadtest_fills.search_items_indexes; drop table if exists loadtest_fills.search_items_kinds; drop table if exists loadtest_fills.search_items_fill; drop schema if exists loadtest_fills`, pgx.QueryExecModeSimpleProtocol); err != nil {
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
		raw, err := json.Marshal(withoutRowText(refusal).Error())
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

// A batch's size is what the server's own fill of search_items used, so that a fill's rate compares
// with the records of the copies that fill made.
const (
	copySearchFillBatch       = 200
	copySearchFillBatchTarget = 250 * time.Millisecond
)

const copySearchUnqueueSQL = `delete from public.search_items_queue where kind=$1 and item_id=any($2::text[])`

type copySearchFillStep struct {
	kind, id   string
	size, rows int
	finished   bool
	held       time.Duration
	leftOut    map[string]string
}

func (mp *copyMultiplier) fillSearchItems(ctx context.Context, logger *log.Logger, files bool, workers int, indexes copyIndexSet) error {
	if err := mp.dropIndexes(ctx, indexes); err != nil {
		return err
	}
	if _, err := mp.runStep(ctx, copyStepSearchFillPause, "", 0, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `alter table public.search_items disable trigger search_items_word_counts_insert, disable trigger search_items_bm25_terms_insert`)
		return err
	}); err != nil {
		return fmt.Errorf("turn off the triggers that write the words of search_items: %w", err)
	}
	if err := mp.fillSearchRows(ctx, logger, files, workers); err != nil {
		return err
	}
	for _, step := range copySearchFillWordSteps {
		began := time.Now()
		wrote, err := mp.runStep(ctx, step.name, "", 0, func(tx pgx.Tx) error {
			if err := allowScanWorkers(ctx, tx); err != nil {
				return err
			}
			for _, statement := range step.statements {
				if _, err := tx.Exec(ctx, statement); err != nil {
					return fmt.Errorf("%s: %w", firstLine(statement), err)
				}
			}
			return nil
		})
		if err != nil {
			return fmt.Errorf("%s: %w", step.name, err)
		}
		if wrote {
			logger.Printf("%s: wrote them in %s", step.name, time.Since(began).Round(time.Millisecond))
		}
	}
	return nil
}

func fillCopySearchItems(ctx context.Context, db *store.Store, progress copyProgress, logger *log.Logger, files bool) error {
	form, err := versions.ReadForm(ctx, db.Pool)
	if err != nil {
		return err
	}
	sources := copySearchSources(form, files)
	if err := pgx.BeginFunc(ctx, db.Pool, func(tx pgx.Tx) error { return listCopySearchKinds(ctx, tx, sources) }); err != nil {
		return fmt.Errorf("list the kinds of search_items: %w", err)
	}
	sizes := make(map[string]int, len(sources))
	for {
		var step copySearchFillStep
		if err := pgx.BeginFunc(ctx, db.Pool, func(tx pgx.Tx) (err error) {
			step, err = fillCopySearchBatch(ctx, tx, form, sources, files, sizes)
			if err != nil {
				return err
			}
			return progress.markFilesLeftOut(ctx, tx, step.leftOut)
		}); err != nil {
			return err
		}
		logger.Printf("batch committed kind=%s cursor=%s rows=%d seconds=%.6f", step.kind, step.id, step.rows, step.held.Seconds())
		logFilesLeftOut(logger, step.leftOut)
		if step.finished {
			return nil
		}
		sizes[step.kind] = store.NextTimedBatch(step.size, copySearchFillBatch, step.held, copySearchFillBatchTarget, false)
	}
}

func listCopySearchKinds(ctx context.Context, tx pgx.Tx, sources []copySearchSource) error {
	var begun, ordered bool
	if err := tx.QueryRow(ctx, `select exists (select from loadtest_fills.search_items_kinds), exists (select from information_schema.columns
		where table_schema='loadtest_fills' and table_name='search_items_fill' and column_name='kind')`).Scan(&begun, &ordered); err != nil {
		return err
	}
	if ordered {
		return errors.New("an older loadgen began this fill and writes one kind after the other; create a fresh copy")
	}
	if begun {
		return nil
	}
	for place, source := range sources {
		if _, err := tx.Exec(ctx, fmt.Sprintf(`insert into loadtest_fills.search_items_kinds (kind,place,total) select $1::text,$2::integer,count(*) from %s`, source.from), source.label(), place); err != nil {
			return fmt.Errorf("count the %s items: %w", source.label(), err)
		}
	}
	return nil
}

// fillCopySearchBatch hands the next keys to the server's queue worker code, which is what writes a
// search item. The worker takes the lowest ids first, so the keys go in below every row that already
// waits: the batch takes its own keys and leaves the others queued. Whatever their ids, it takes text
// files after every other row unless the ask puts them first.
func fillCopySearchBatch(ctx context.Context, tx pgx.Tx, form versions.Form, sources []copySearchSource, files bool, sizes map[string]int) (copySearchFillStep, error) {
	started := time.Now()
	var step copySearchFillStep
	if err := tx.QueryRow(ctx, `select done from loadtest_fills.search_items_fill for update`).Scan(&step.finished); err != nil {
		return step, err
	}
	if step.finished {
		return step, nil
	}
	if err := tx.QueryRow(ctx, `select kind,id from loadtest_fills.search_items_kinds
		where not done order by taken::float8/greatest(total,1),place limit 1`).Scan(&step.kind, &step.id); err != nil {
		return step, err
	}
	at := slices.IndexFunc(sources, func(s copySearchSource) bool { return s.label() == step.kind })
	if at < 0 {
		return step, fmt.Errorf("the fill lists the kind %q, which this copy does not fill", step.kind)
	}
	source := sources[at]
	step.size = max(1, sizes[step.kind])
	predicate, args := "true", []any{step.size}
	if step.id != "" {
		predicate, args = fmt.Sprintf("%s > $2::%s", source.key, source.keyType), append(args, step.id)
	}
	rows, err := tx.Query(ctx, fmt.Sprintf(`select %s::text from %s where %s order by %s limit $1`, source.key, source.from, predicate, source.key), args...)
	if err != nil {
		return step, fmt.Errorf("read the next %s keys: %w", step.kind, err)
	}
	keys, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return step, fmt.Errorf("read the next %s keys: %w", step.kind, err)
	}
	if len(keys) > 0 {
		if _, err := tx.Exec(ctx, copySearchUnqueueSQL, source.kind, keys); err != nil {
			return step, fmt.Errorf("clear the filled %s items from the search queue: %w", step.kind, err)
		}
		write := func(ctx context.Context, tx pgx.Tx, keys []string) error {
			if _, err := tx.Exec(ctx, `insert into public.search_items_queue (id,kind,item_id)
				select (select coalesce(min(id),0) from public.search_items_queue)-k.n,$1,k.id from unnest($2::text[]) with ordinality as k(id,n)`,
				source.kind, keys); err != nil {
				return fmt.Errorf("queue the next %s items: %w", step.kind, err)
			}
			ask := store.SearchItemsAsk{Rows: len(keys), Files: len(keys), FilesFirst: source.files}
			_, err := store.DrainSearchItemsQueueIn(ctx, tx, form, files, ask)
			return err
		}
		if source.files {
			step.leftOut, err = writeTextFiles(ctx, tx, keys, write)
		} else {
			err = write(ctx, tx, keys)
		}
		if err != nil {
			return step, err
		}
		step.rows, step.id = len(keys)-len(step.leftOut), keys[len(keys)-1]
	}
	step.held = time.Since(started)
	if _, err := tx.Exec(ctx, `update loadtest_fills.search_items_kinds
		set id=$2,taken=taken+$3,done=$4,rows=rows+$5,seconds=seconds+$6 where kind=$1`,
		step.kind, step.id, len(keys), len(keys) < step.size, step.rows, step.held.Seconds()); err != nil {
		return step, err
	}
	err = tx.QueryRow(ctx, `update loadtest_fills.search_items_fill f set done=every.done,completed_at=case when every.done then now() end
		from (select bool_and(done) as done from loadtest_fills.search_items_kinds) every returning f.done`).Scan(&step.finished)
	return step, err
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
