package main

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
)

const (
	startTablesFile      = "start-tables.json"
	searchUnwrittenTable = "search_items_unwritten"
	scopeQuestionsTable  = "document_scope_questions"
	startUnwrittenMost   = 500
	startTablesPoll      = 5 * time.Second
	startTablesReadLimit = 5 * time.Minute
)

var errSearchUnwritten = errors.New("the keyword indexes' rows are not written out")

type startTables struct {
	At             time.Time           `json:"at"`
	Unwritten      unwrittenRows       `json:"search_items_unwritten"`
	WorkerStart    *unwrittenRows      `json:"worker_start,omitempty"`
	ScopeQuestions *scopeQuestionsRows `json:"document_scope_questions,omitempty"`
}

type unwrittenRows struct {
	Table             bool       `json:"table"`
	NotWaited         string     `json:"not_waited,omitempty"`
	Most              int64      `json:"most"`
	LimitS            float64    `json:"limit_s,omitempty"`
	FirstRows         int64      `json:"first_rows"`
	Rows              int64      `json:"rows"`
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

func waitUnwritten(ctx context.Context, clk clock.Clock, conn *pgx.Conn, u *unwrittenRows, limit time.Duration) error {
	present, err := tablePresent(ctx, conn, searchUnwrittenTable)
	if err != nil || !present {
		return err
	}
	u.Table, u.Most, u.LimitS = true, startUnwrittenMost, limit.Seconds()
	end := clk.Now().Add(limit)
	for first := true; ; first = false {
		if err := conn.QueryRow(ctx, `select count(*) from public.`+searchUnwrittenTable).Scan(&u.Rows); err != nil {
			return fmt.Errorf("count the rows of %s: %w", searchUnwrittenTable, err)
		}
		if first {
			u.FirstRows = u.Rows
		}
		now := clk.Now().UTC()
		switch {
		case u.NotWaited != "":
			return nil
		case u.Rows <= startUnwrittenMost:
			u.ReachedAt = &now
			if u.WorkerStartedAt != nil {
				u.SinceWorkerStartS = new(now.Sub(*u.WorkerStartedAt).Seconds())
			}
			return nil
		case !now.Before(end):
			return fmt.Errorf("%w: %s holds %d rows after %s, above the %d at which a load may start, so the search worker has not cleared them",
				errSearchUnwritten, searchUnwrittenTable, u.Rows, limit, startUnwrittenMost)
		}
		if err := clk.Sleep(ctx, min(startTablesPoll, end.Sub(now))); err != nil {
			return err
		}
	}
}

func readScopeQuestions(ctx context.Context, conn *pgx.Conn) scopeQuestionsRows {
	ctx, cancel := context.WithTimeout(ctx, startTablesReadLimit)
	defer cancel()
	var q scopeQuestionsRows
	var err error
	if q.Table, err = tablePresent(ctx, conn, scopeQuestionsTable); err == nil && q.Table {
		err = conn.QueryRow(ctx, `select count(*), count(q.artifact_id) from public.artifacts a
			left join public.`+scopeQuestionsTable+` q on q.artifact_id = a.id where a.kind = 'doc'`).Scan(&q.Documents, &q.WithRow)
	}
	if err != nil {
		q.Unread = err.Error()
	}
	return q
}

func runStartTables(args []string) error { return startTablesCommand(args, clock.Real()) }

func startTablesCommand(args []string, clk clock.Clock) error {
	fs := newCommandFlagSet("start-tables", "-dsn-file <file> -out <file> (-limit <duration> | -no-wait <why>) [-worker-started-at <time>] [-worker-start <file>] [-scope-questions]",
		fmt.Sprintf("Waits until %s, the rows that the keyword indexes owe, holds at most %d, and ends with a\n"+
			"failure once -limit has passed. Writes what it read as JSON ("+startTablesFile+"), which says so where the database\n"+
			"has no such table: then nothing waits. With -scope-questions it also counts the documents and those with a row in\n"+
			"%s, which holds no load.", searchUnwrittenTable, startUnwrittenMost, scopeQuestionsTable))
	dsnFile := fs.String("dsn-file", "", "file holding the run instance's login as a Postgres DSN (required)")
	out := fs.String("out", "", "where the JSON is written (required)")
	limit := fs.Duration("limit", 0, "the most that it waits; this or -no-wait is required")
	noWait := fs.String("no-wait", "", "why the run's server cannot clear the table: one count is taken and recorded with these words, and nothing waits")
	startedAt := fs.String("worker-started-at", "", "when the search worker was started, RFC 3339: the JSON holds the time from then until the count was reached")
	workerStart := fs.String("worker-start", "", "what this command wrote at the worker's start, which the JSON carries as worker_start")
	scope := fs.Bool("scope-questions", false, "count the documents and their rows in "+scopeQuestionsTable+" too")
	if err := parseCommandFlags(fs, args); err != nil {
		return err
	}
	rec := startTables{}
	switch {
	case fs.NArg() > 0:
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	case *out == "":
		return errors.New("-out is required: where the JSON is written")
	case (*limit > 0) == (*noWait != ""):
		return errors.New("give -limit, above 0, or -no-wait with its reason, and not both")
	}
	rec.Unwritten.NotWaited = *noWait
	if *startedAt != "" {
		at, err := time.Parse(time.RFC3339, *startedAt)
		if err != nil {
			return fmt.Errorf("-worker-started-at: %w", err)
		}
		rec.Unwritten.WorkerStartedAt = &at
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
	held := waitUnwritten(ctx, clk, conn, &rec.Unwritten, *limit)
	if *scope {
		rec.ScopeQuestions = new(readScopeQuestions(ctx, conn))
	}
	rec.At = clk.Now().UTC()
	return errors.Join(held, writeIndentedJSON(*out, rec))
}

func (u unwrittenRows) text() string {
	switch {
	case !u.Table:
		return "the database has no " + searchUnwrittenTable + ", so nothing was waited for"
	case u.NotWaited != "":
		return fmt.Sprintf("%s held %d rows and nothing was waited for: %s", searchUnwrittenTable, u.Rows, u.NotWaited)
	case u.ReachedAt == nil:
		return fmt.Sprintf("%s still held %d rows after %.0f s, above %d", searchUnwrittenTable, u.Rows, u.LimitS, u.Most)
	}
	s := fmt.Sprintf("%s held %d rows, of %d at most, at %s", searchUnwrittenTable, u.Rows, u.Most, stampUTC(*u.ReachedAt))
	if u.SinceWorkerStartS == nil {
		return s
	}
	s += fmt.Sprintf(", %.0f s after the search worker's start", *u.SinceWorkerStartS)
	if u.FirstRows <= u.Most {
		return s + " (so at the first read: the worker may have needed less)"
	}
	return s + fmt.Sprintf(" (%d at the first read)", u.FirstRows)
}

func (q *scopeQuestionsRows) text() string {
	switch {
	case q == nil:
		return scopeQuestionsTable + " was not read"
	case q.Unread != "":
		return scopeQuestionsTable + " was not read: " + q.Unread
	case !q.Table:
		return "the database has no " + scopeQuestionsTable
	case q.WithRow < q.Documents:
		return fmt.Sprintf("%s is NOT FILLED: %d of %d documents have a row, so the server settles the other %d during the run", scopeQuestionsTable, q.WithRow, q.Documents, q.Documents-q.WithRow)
	}
	return fmt.Sprintf("%s is filled: each of the %d documents has a row", scopeQuestionsTable, q.Documents)
}

func startTablesText(dir string) []string {
	rec, found, err := readStepFile[startTables](filepath.Join(dir, startTablesFile), "tables before the load", "a start-tables output", true)
	switch {
	case err != nil:
		return []string{"tables before the load lost: " + err.Error()}
	case !found:
		return []string{"tables before the load lost: the run shipped no " + startTablesFile}
	case rec.At.IsZero():
		return []string{"tables before the load lost: the run's " + startTablesFile + " holds no reading"}
	}
	var lines []string
	if rec.WorkerStart != nil {
		lines = append(lines, "at the search worker's start "+rec.WorkerStart.text())
	}
	return append(lines, "before the load "+rec.Unwritten.text(), "before the load "+rec.ScopeQuestions.text())
}

func writeShapeStartTables(b *strings.Builder, sum shapesSummary) {
	fmt.Fprintf(b, "\n## Tables that a run's server starts from\n\nWhere a run's server clears %s, its load starts once the table holds at most %d rows. "+
		"Documents without a row in %s hold no run back: the server settles their questions beside the load. Neither changes a verdict.\n\n"+
		"| Shape | Run | Reading |\n| --- | --- | --- |\n", searchUnwrittenTable, startUnwrittenMost, scopeQuestionsTable)
	for _, r := range sum.everyRun() {
		for _, line := range r.run.StartTables {
			fmt.Fprintf(b, "| %s | %s | %s |\n", r.name, r.run.Dir, strings.ReplaceAll(line, "|", "\\|"))
		}
	}
}
