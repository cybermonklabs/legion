package main

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
)

const (
	startTablesFile      = "start-tables.json"
	searchUnwrittenTable = "search_items_unwritten"
	scopeQuestionsTable  = "document_scope_questions"
	startUnwrittenMost   = 500

	searchUnwrittenMigration = 20261230080000

	startTablesPoll = 5 * time.Second
)

var (
	errSearchUnwritten  = errors.New("the keyword indexes' rows are not written out")
	errUnwrittenText    = errors.New("the database ran another text of the migration that makes " + searchUnwrittenTable)
	errUnwrittenForeign = errors.New(searchUnwrittenTable + " holds another server's rows")
	errKeywordListLacks = errors.New("no search would read the one keyword list")
)

type startTables struct {
	At             time.Time           `json:"at"`
	Unwritten      unwrittenRows       `json:"search_items_unwritten"`
	WorkerStart    *unwrittenRows      `json:"worker_start,omitempty"`
	ScopeQuestions *scopeQuestionsRows `json:"document_scope_questions,omitempty"`
}

type unwrittenRows struct {
	Table             bool       `json:"table"`
	MigrationSHA256   string     `json:"migration_sha256,omitempty"`
	NotWaited         string     `json:"not_waited,omitempty"`
	RowsBeforeWorker  *int64     `json:"rows_before_worker,omitempty"`
	Most              int64      `json:"most"`
	LimitS            float64    `json:"limit_s,omitempty"`
	FirstRows         int64      `json:"first_rows"`
	Rows              int64      `json:"rows"`
	ForeignRows       int64      `json:"rows_of_another_server,omitempty"`
	WorkerStartedAt   *time.Time `json:"worker_started_at,omitempty"`
	ReachedAt         *time.Time `json:"reached_at,omitempty"`
	SinceWorkerStartS *float64   `json:"since_worker_start_s,omitempty"`
}

type scopeQuestionsRows struct {
	Table     bool   `json:"table"`
	Documents int64  `json:"documents"`
	WithRow   int64  `json:"with_row"`
	Unread    string `json:"unread,omitempty"`
}

func tablePresent(ctx context.Context, conn *pgx.Conn, table string) (bool, error) {
	var present bool
	if err := conn.QueryRow(ctx, `select to_regclass('public.' || $1) is not null`, table).Scan(&present); err != nil {
		return false, fmt.Errorf("read whether the database has %s: %w", table, err)
	}
	return present, nil
}

func readUnwrittenBeforeWorker(context.Context, *pgx.Conn, *unwrittenRows) error { return nil }

func waitUnwritten(ctx context.Context, _ clock.Clock, conn *pgx.Conn, u *unwrittenRows, limit time.Duration) error {
	present, err := tablePresent(ctx, conn, searchUnwrittenTable)
	if err != nil || !present {
		return err
	}
	u.Table, u.Most, u.LimitS = true, startUnwrittenMost, limit.Seconds()
	if err := conn.QueryRow(ctx, `select count(*) from public.`+searchUnwrittenTable).Scan(&u.Rows); err != nil {
		return fmt.Errorf("count the rows of %s: %w", searchUnwrittenTable, err)
	}
	u.FirstRows = u.Rows
	return nil
}

func readScopeQuestions(context.Context, *pgx.Conn) scopeQuestionsRows { return scopeQuestionsRows{} }

func runStartTables(args []string) error { return startTablesCommand(args, clock.Real()) }

func startTablesCommand(args []string, clk clock.Clock) error {
	fs := newCommandFlagSet("start-tables", "-dsn-file <file> -out <file> (-before-worker | -limit <duration> | -no-wait <why>) [-read-before-worker <file>] [-worker-started-at <time>] [-worker-start <file>] [-scope-questions]",
		fmt.Sprintf("Waits until %s, the rows that the keyword indexes owe, holds at most %d, and ends with a\n"+
			"failure once -limit has passed. Writes what it read as JSON ("+startTablesFile+"), which says so where the database\n"+
			"has no such table: then nothing waits. With -before-worker it reads once, before the search worker starts, and refuses\n"+
			"rows that came from another server. Both refuse a database that ran another text of the table's migration\n"+
			"than legion-envoy-v79.6.0 holds: the recorded sha256 is the first text's whichever ran, so the sequence that only\n"+
			"the later text moves on tells them apart. With -limit it also refuses a database whose search_items hold rows while the\n"+
			"fill of their stored words is not done or the index over every kind is missing. With -scope-questions it also counts the documents and those with a row in\n"+
			"%s, which holds no load.", searchUnwrittenTable, startUnwrittenMost, scopeQuestionsTable))
	dsnFile := fs.String("dsn-file", "", "file holding the run instance's login as a Postgres DSN (required)")
	out := fs.String("out", "", "where the JSON is written (required)")
	limit := fs.Duration("limit", 0, "the most that it waits; this, -no-wait or -before-worker is required")
	beforeWorker := fs.Bool("before-worker", false, "the search worker starts next: read the table once and refuse rows that it could never clear")
	readBefore := fs.String("read-before-worker", "", "what -before-worker wrote, whose count the JSON carries as rows_before_worker")
	noWait := fs.String("no-wait", "", "why the run's server cannot clear the table: one count is taken and recorded with these words, and nothing waits")
	startedAt := fs.String("worker-started-at", "", "when the search worker was started, RFC 3339: the JSON holds the time from then until the count was reached")
	workerStart := fs.String("worker-start", "", "what this command wrote at the worker's start, which the JSON carries as worker_start")
	scope := fs.Bool("scope-questions", false, "count the documents and their rows in "+scopeQuestionsTable+" too")
	if err := parseCommandFlags(fs, args); err != nil {
		return err
	}
	rec := startTables{}
	modes := 0
	for _, given := range []bool{*limit != 0, *noWait != "", *beforeWorker} {
		if given {
			modes++
		}
	}
	switch {
	case fs.NArg() > 0:
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	case *out == "":
		return errors.New("-out is required: where the JSON is written")
	case *limit < 0 || modes != 1:
		return errors.New("give one of -limit, above 0, -no-wait with its reason, and -before-worker")
	}
	rec.Unwritten.NotWaited = *noWait
	if *startedAt != "" {
		at, err := time.Parse(time.RFC3339, *startedAt)
		if err != nil {
			return fmt.Errorf("-worker-started-at: %w", err)
		}
		rec.Unwritten.WorkerStartedAt = &at
	}
	if *readBefore != "" {
		before, _, err := readStepFile[startTables](*readBefore, "tables before the worker's start", "a start-tables output", false)
		if err != nil {
			return err
		}
		if before.Unwritten.Table {
			rec.Unwritten.RowsBeforeWorker = &before.Unwritten.Rows
		}
	}
	if *workerStart != "" {
		before, _, err := readStepFile[startTables](*workerStart, "tables at the worker's start", "a start-tables output", false)
		if err != nil {
			return err
		}
		rec.WorkerStart = &before.Unwritten
	}
	dsn, err := readNeighbourDSN(*dsnFile)
	if err != nil {
		return err
	}
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		return fmt.Errorf("connect to the run's database: %w", err)
	}
	defer func() { _ = conn.Close(ctx) }()
	var held error
	if *beforeWorker {
		held = readUnwrittenBeforeWorker(ctx, conn, &rec.Unwritten)
	} else {
		held = waitUnwritten(ctx, clk, conn, &rec.Unwritten, *limit)
	}
	if *scope {
		rec.ScopeQuestions = new(readScopeQuestions(ctx, conn))
	}
	rec.At = clk.Now().UTC()
	return errors.Join(held, writeIndentedJSON(*out, rec))
}

func (unwrittenRows) text() string { return "" }

func startTablesText(string) []string { return nil }
