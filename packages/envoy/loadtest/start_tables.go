package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
)

const (
	startTablesFile      = "start-tables.json"
	searchUnwrittenTable = "search_items_unwritten"
	scopeQuestionsTable  = "document_scope_questions"
	searchMemtableFlag   = "pg_textsearch.memtable_pages_threshold"
	settingNotSet        = "not set"
	startUnwrittenMost   = 500

	searchUnwrittenMigration   = 20261230080000
	searchUnwrittenFirstSHA256 = "1af389aec8c233972fba23dc157218eba0856b0cb5f36d4164937b49ddf2d45a"
	searchUnwrittenSHA256      = "d09c8fc9e38e845740e94e42fba4bf1f6d2899560142e735950fa1f8601f25c1"

	startTablesPoll      = 5 * time.Second
	startTablesReadLimit = 5 * time.Minute
)

var (
	errSearchUnwritten  = errors.New("the keyword indexes' rows are not written out")
	errUnwrittenText    = errors.New("the database ran another text of the migration that makes " + searchUnwrittenTable)
	errUnwrittenForeign = errors.New(searchUnwrittenTable + " holds another server's rows")
	errKeywordListLacks = errors.New("no search would read the one keyword list")
)

type startTables struct {
	At             time.Time           `json:"at"`
	Settings       *startSettings      `json:"settings,omitempty"`
	Unwritten      unwrittenRows       `json:"search_items_unwritten"`
	WorkerStart    *unwrittenRows      `json:"worker_start,omitempty"`
	DecisionsStep  *decisionsStep      `json:"decisions_step,omitempty"`
	SearchRead     *searchRead         `json:"search_read,omitempty"`
	ObjectPass     *objectPass         `json:"object_pass,omitempty"`
	ScopeQuestions *scopeQuestionsRows `json:"document_scope_questions,omitempty"`
}

type startSettings struct {
	Deployments []startDeployment `json:"deployments"`
	Listener    *startDeployment  `json:"listener,omitempty"`
	Database    map[string]string `json:"database"`
}

type startDeployment struct {
	Name     string            `json:"name"`
	Settings map[string]string `json:"settings"`
}

type decisionsStep struct {
	LimitS  float64               `json:"limit_s"`
	Servers []decisionsStepServer `json:"servers"`
}

type decisionsStepServer struct {
	Pod         string     `json:"pod"`
	Deployment  string     `json:"deployment"`
	StartedAt   *time.Time `json:"started_at"`
	RunsStep    bool       `json:"runs_step"`
	FinishedAt  *time.Time `json:"finished_at"`
	SinceStartS *float64   `json:"since_start_s,omitempty"`
	FailedTicks int        `json:"failed_ticks"`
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

func checkUnwrittenText(ctx context.Context, conn *pgx.Conn, u *unwrittenRows) error {
	var moved bool
	err := conn.QueryRow(ctx, `select coalesce((select applied_checksum from public.schema_migrations where version = $1), ''), (select is_called from public.search_items_moved)`,
		searchUnwrittenMigration).Scan(&u.MigrationSHA256, &moved)
	switch {
	case err != nil:
		return fmt.Errorf("read which text of migration %d the database ran: %w", searchUnwrittenMigration, err)
	case u.MigrationSHA256 != searchUnwrittenFirstSHA256 && u.MigrationSHA256 != searchUnwrittenSHA256:
		return fmt.Errorf("%w: migration %d is recorded with sha256 %q, which no release holds", errUnwrittenText, searchUnwrittenMigration, u.MigrationSHA256)
	case !moved:
		return fmt.Errorf("%w: search_items_moved stands where migration %d made it, so the text of legion-envoy-v79.2.0 to v79.5.0 ran and not that of v79.6.0, sha256 %s",
			errUnwrittenText, searchUnwrittenMigration, searchUnwrittenSHA256)
	}
	return nil
}

func countUnwritten(ctx context.Context, conn *pgx.Conn, u *unwrittenRows) error {
	if err := conn.QueryRow(ctx, `select count(*), count(*) filter (where written >= pg_snapshot_xmax(pg_current_snapshot())) from public.`+searchUnwrittenTable).Scan(&u.Rows, &u.ForeignRows); err != nil {
		return fmt.Errorf("count the rows of %s: %w", searchUnwrittenTable, err)
	}
	return nil
}

func readUnwrittenBeforeWorker(ctx context.Context, conn *pgx.Conn, u *unwrittenRows) error {
	present, err := tablePresent(ctx, conn, searchUnwrittenTable)
	if err != nil || !present {
		return err
	}
	u.Table = true
	if err := countUnwritten(ctx, conn, u); err != nil {
		return err
	}
	u.FirstRows = u.Rows
	if err := checkUnwrittenText(ctx, conn, u); err != nil {
		return err
	}
	if u.ForeignRows > 0 {
		return fmt.Errorf("%w: %d of its %d rows carry a transaction number that this server has not reached, so the search worker would never clear them; loadgen restore empties the table of the rows that came with a dump",
			errUnwrittenForeign, u.ForeignRows, u.Rows)
	}
	return nil
}

func checkKeywordList(ctx context.Context, conn *pgx.Conn) error {
	var filled, built bool
	if err := conn.QueryRow(ctx, `select not owes or coalesce((select done from public.search_items_bm25_terms_fill), false),
		not owes or coalesce((select indisvalid and indisready from pg_catalog.pg_index where indexrelid = to_regclass('public.search_items_bm25')), false)
		from (select exists (select from public.search_items) as owes) items`).Scan(&filled, &built); err != nil {
		return fmt.Errorf("read what the one keyword list reads: %w", err)
	}
	var lacks []string
	if !filled {
		lacks = append(lacks, "the fill of search_items_bm25_terms, the stored words of long texts, is not done (search_items_bm25_terms_fill)")
	}
	if !built {
		lacks = append(lacks, "search_items_bm25, the index over every kind, is absent or not valid")
	}
	if len(lacks) > 0 {
		return fmt.Errorf("%w: %s", errKeywordListLacks, strings.Join(lacks, "; "))
	}
	return nil
}

func emptyRestoredUnwritten(ctx context.Context, conn *pgx.Conn, logger *log.Logger) error {
	present, err := tablePresent(ctx, conn, searchUnwrittenTable)
	if err != nil || !present {
		return err
	}
	tag, err := conn.Exec(ctx, `delete from public.`+searchUnwrittenTable)
	if err != nil {
		return fmt.Errorf("empty the restored %s: %w", searchUnwrittenTable, err)
	}
	logger.Printf("emptied %s of the %d rows that came with the dump: the restore built the keyword indexes after their rows", searchUnwrittenTable, tag.RowsAffected())
	return nil
}

func waitUnwritten(ctx context.Context, clk clock.Clock, conn *pgx.Conn, u *unwrittenRows, limit time.Duration) error {
	present, err := tablePresent(ctx, conn, searchUnwrittenTable)
	if err != nil || !present {
		return err
	}
	u.Table, u.Most, u.LimitS = true, startUnwrittenMost, limit.Seconds()
	end := clk.Now().Add(limit)
	for first := true; ; first = false {
		if err := countUnwritten(ctx, conn, u); err != nil {
			return err
		}
		if first {
			u.FirstRows = u.Rows
			if u.NotWaited == "" {
				if err := checkUnwrittenText(ctx, conn, u); err != nil {
					return err
				}
				if err := checkKeywordList(ctx, conn); err != nil {
					return err
				}
			}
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

func (s *startSettings) readDatabase(ctx context.Context, conn *pgx.Conn) {
	var value string
	if err := conn.QueryRow(ctx, `select coalesce(current_setting($1, true), $2)`, searchMemtableFlag, settingNotSet).Scan(&value); err != nil {
		value = "not read: " + err.Error()
	}
	s.Database = map[string]string{searchMemtableFlag: value}
}

func runStartTables(args []string) error { return startTablesCommand(args, clock.Real()) }

func startTablesCommand(args []string, clk clock.Clock) error {
	fs := newCommandFlagSet("start-tables", "-dsn-file <file> -out <file> (-before-worker | -limit <duration> | -no-wait <why>) [-read-before-worker <file>] [-worker-started-at <time>] [-worker-start <file>] [-server-settings <file>] [-decisions-step <file>] [-search-read <file>] [-object-pass <file>] [-object-pass-lines <json>] [-scope-questions] | -dsn-file <file> -database-start | -dsn-file <file> -out <file> -object-pass-since <time> -build-commit <sha> -limit <duration>",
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
	settings := fs.String("server-settings", "", "the settings of each Dispatch Deployment that replay-mix reads from the cluster, which the JSON carries with the value that the database answers for "+searchMemtableFlag)
	decisions := fs.String("decisions-step", "", "the servers and when each finished a tick of its decisions step, as replay-mix writes them, which the JSON carries with each one's seconds since its start")
	read := fs.String("search-read", "", "when a server had read search_items into the database machine's memory, as replay-mix writes it, which the JSON carries with the seconds since the database's start")
	databaseStart := fs.Bool("database-start", false, "print when the run's database server last started, RFC 3339, and do nothing else")
	check := fs.String("search-read-check", "", "replay-mix's record of a server's read of search_items: write it to -out with expected_bytes and bytes and, in refused, why that read does not count, and do nothing else")
	passSince := fs.String("object-pass-since", "", "when the run's worker was started, RFC 3339: wait until "+objectPassColumn+" of -build-commit is later than that or less than ten minutes old, write what was read to -out, and do nothing else; a database without the column is not waited for")
	build := fs.String("build-commit", "", "with -object-pass-since, the commit that the run's servers were built from")
	pass := fs.String("object-pass", "", "what -object-pass-since wrote, which the JSON carries as object_pass")
	passLines := fs.String("object-pass-lines", "null", "how many lines of their object passes the run's workers logged and the sums of what those wrote, as JSON, which object_pass carries as lines; null where a log was not read")
	scope := fs.Bool("scope-questions", false, "count the documents and their rows in "+scopeQuestionsTable+" too")
	if err := parseCommandFlags(fs, args); err != nil {
		return err
	}
	if *databaseStart {
		if fs.NArg() > 0 || fs.NFlag() != 2 || *dsnFile == "" {
			return errors.New("-database-start goes with -dsn-file alone")
		}
		return printDatabaseStart(context.Background(), os.Stdout, *dsnFile)
	}
	if *check != "" {
		if fs.NArg() > 0 || fs.NFlag() != 3 || *dsnFile == "" || *out == "" {
			return errors.New("-search-read-check goes with -dsn-file and -out alone")
		}
		return checkSearchRead(context.Background(), *dsnFile, *check, *out)
	}
	if *passSince != "" {
		if fs.NArg() > 0 || fs.NFlag() != 5 || *dsnFile == "" || *out == "" || *build == "" || *limit <= 0 {
			return errors.New("-object-pass-since goes with -dsn-file, -out, -build-commit and -limit, above 0, alone")
		}
		return objectPassCommand(context.Background(), clk, *dsnFile, *passSince, *build, *limit, *out)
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
	if *settings != "" {
		held, _, err := readStepFile[startSettings](*settings, "servers' settings", "replay-mix's record of them", false)
		if err != nil {
			return err
		}
		rec.Settings = &held
	}
	if *decisions != "" {
		step, _, err := readStepFile[decisionsStep](*decisions, "servers' decisions step", "replay-mix's record of it", false)
		if err != nil {
			return err
		}
		for i, s := range step.Servers {
			if s.StartedAt != nil && s.FinishedAt != nil {
				step.Servers[i].SinceStartS = new(s.FinishedAt.Sub(*s.StartedAt).Seconds())
			}
		}
		rec.DecisionsStep = &step
	}
	if *read != "" {
		seen, _, err := readStepFile[searchRead](*read, "servers' read of search_items", "replay-mix's record of it", false)
		if err != nil {
			return err
		}
		seen.sinceStart()
		rec.SearchRead = &seen
	}
	if *pass != "" {
		ended, err := readObjectPass(*pass, *passLines)
		if err != nil {
			return err
		}
		rec.ObjectPass = ended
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
	if rec.Settings != nil {
		rec.Settings.readDatabase(ctx, conn)
	}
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

func (s *startSettings) text() string {
	var parts []string
	ran := s.Deployments
	if s.Listener != nil {
		ran = append(slices.Clone(ran), *s.Listener)
	}
	for _, d := range ran {
		held := make([]string, 0, len(d.Settings))
		for _, name := range slices.Sorted(maps.Keys(d.Settings)) {
			held = append(held, name+": "+d.Settings[name])
		}
		parts = append(parts, fmt.Sprintf("Deployment %s ran with %s", d.Name, cmp.Or(strings.Join(held, ", "), "settings that were not read from the cluster")))
	}
	return strings.Join(append(parts, fmt.Sprintf("the database answered %s: %s", searchMemtableFlag, cmp.Or(s.Database[searchMemtableFlag], "not read"))), "; ")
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
	if u.RowsBeforeWorker != nil {
		s += fmt.Sprintf(", before which it held %d", *u.RowsBeforeWorker)
	}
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

func (d *decisionsStep) ran() bool {
	return d != nil && slices.ContainsFunc(d.Servers, func(s decisionsStepServer) bool { return s.RunsStep })
}

func (d *decisionsStep) text() string {
	if !d.ran() {
		return "no server ran the decisions step, by its own line of its jobs, so nothing was waited for"
	}
	var servers []string
	for _, s := range d.Servers {
		if s.RunsStep {
			text := s.Pod + " " + secondsOf(s.SinceStartS)
			if s.FailedTicks > 0 {
				text += fmt.Sprintf(" (%d ticks failed before)", s.FailedTicks)
			}
			servers = append(servers, text)
		}
	}
	return fmt.Sprintf("each of the %d servers that run the decisions step had finished a tick of it, from its start: %s", len(servers), strings.Join(servers, ", "))
}

const decisionsStepRestart = "; these servers run the decisions step, which main no longer has, so their start time and their processor time just after are not those of main"

func decisionsStepRestartText(dir string) string {
	rec, _, err := readStepFile[startTables](filepath.Join(dir, startTablesFile), "tables before the load", "a start-tables output", true)
	if err != nil || !rec.DecisionsStep.ran() {
		return ""
	}
	return decisionsStepRestart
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
	if rec.Settings != nil {
		lines = append(lines, "before the load "+rec.Settings.text())
	}
	if rec.WorkerStart != nil {
		lines = append(lines, "at the search worker's start "+rec.WorkerStart.text())
	}
	if rec.DecisionsStep != nil {
		lines = append(lines, "before the load "+rec.DecisionsStep.text())
	}
	if rec.SearchRead != nil {
		lines = append(lines, "before the load "+rec.SearchRead.text())
	}
	if rec.ObjectPass != nil {
		lines = append(lines, "before the load "+rec.ObjectPass.text())
	}
	lines = append(lines, "before the load "+rec.Unwritten.text(), "before the load "+rec.ScopeQuestions.text())
	return append(lines, searchReadRestartsText(dir)...)
}

func searchReadLeftOut(dir string) string {
	rec, _, err := readStepFile[startTables](filepath.Join(dir, startTablesFile), "tables before the load", "a start-tables output", true)
	if err != nil || rec.SearchRead == nil {
		return ""
	}
	return rec.SearchRead.LeftOut
}

func writeShapeStartTables(b *strings.Builder, sum shapesSummary) {
	fmt.Fprintf(b, "\n## Tables that a run's server starts from\n\nWhere a run's server clears %s, its load starts once the table holds at most %d rows. "+
		"Where its servers run the decisions step, its load starts once each has finished a tick of it. "+
		"Where the run expects a server to read search_items into the database machine's memory after each start of the database, its load starts once one has; no load waits for that after a restart inside its step. "+
		"Where the servers record the end of their object pass, its load starts once one has ended since the worker's start or within the last ten minutes. "+
		"Documents without a row in %s hold no run back: the server settles their questions beside the load. Neither changes a verdict. "+
		"The settings are those that the cluster held for each Dispatch Deployment and that the database answered, not those that the run was given; they change no verdict either. "+
		"A search that reads the lists of each kind without a reason is no pass.\n\n"+
		"| Shape | Run | Reading |\n| --- | --- | --- |\n", searchUnwrittenTable, startUnwrittenMost, scopeQuestionsTable)
	for _, r := range sum.everyRun() {
		for _, line := range r.run.StartTables {
			fmt.Fprintf(b, "| %s | %s | %s |\n", r.name, r.run.Dir, strings.ReplaceAll(line, "|", "\\|"))
		}
	}
}
