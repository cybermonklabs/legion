package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/bootwork"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const seedFinishPoll = 2 * time.Second

const treeFillWork = "text_tree_rebuild"

const (
	seedEmbedTimeout  = 8 * time.Hour
	seedEmbedPoll     = 15 * time.Second
	seedEmbedLogEvery = 15 * time.Minute
)

const searchCoveragePath = "/api/v1/search/coverage"

const (
	sqlUnpublishedEvents     = "select count(*) from public.events where published_at is null"
	sqlVacuumAnalyze         = "vacuum analyze"
	sqlNoStatementTimeout    = "set statement_timeout = 0"
	sqlRequestKeysTable      = "select to_regclass('public.request_keys') is not null"
	sqlRequestKeysDel        = "delete from public.request_keys"
	sqlRequestKeysCount      = "select count(*) from public.request_keys"
	sqlSearchTermTotalsTable = "select to_regclass('public.search_term_totals') is not null"
	sqlSearchTermTotalsOwed  = "select count(*) from public.projects p where not exists (select 1 from public.search_term_totals t where t.project_key = p.key)"
)

type pgSession interface {
	store.Queryer
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

type coverageReader interface {
	readCoverage(ctx context.Context) (model.SearchCoverage, error)
}

type dispatchCoverage struct{ a *api }

func (c dispatchCoverage) readCoverage(ctx context.Context) (model.SearchCoverage, error) {
	var coverage model.SearchCoverage
	res := c.a.call(ctx, http.MethodGet, searchCoveragePath, who{}, nil)
	switch {
	case res.err != nil:
		return coverage, fmt.Errorf("GET %s: %w", searchCoveragePath, res.err)
	case res.status != http.StatusOK:
		return coverage, fmt.Errorf("GET %s: HTTP %d %s", searchCoveragePath, res.status, trunc(res.body))
	}
	if err := json.Unmarshal(res.body, &coverage); err != nil {
		return coverage, fmt.Errorf("GET %s: %w", searchCoveragePath, err)
	}
	return coverage, nil
}

type seedFinisher struct {
	timeout, poll           time.Duration
	embedTimeout, embedPoll time.Duration
	skipTreeFill            bool
	newDatabase             bool
	embedDrain              time.Duration
	coverage                coverageReader
	embedProgress           string
	now                     func() time.Time
	sleep                   func(context.Context, time.Duration) bool
	lg                      *log.Logger
}

type seedFinishFlags struct {
	pg, pgFile            string
	url, token, tokenFile string
	pgGiven               argvFlag
	tokenGiven            removedFlag
	timeout, embedTimeout time.Duration
	embedDrain            time.Duration
	embedProgress         string
	skipTreeFill          bool
	newDatabase           bool
}

func (f *seedFinishFlags) register(fs *flag.FlagSet) {
	f.pgGiven.register(fs, "pg", &f.pg, pgValueRefusal, "direct Postgres URL of the seeded dispatch database, with no password in it (required, or -pg-file)")
	fs.StringVar(&f.pgFile, "pg-file", "", "file holding the -pg value, so no password reaches the command line")
	fs.DurationVar(&f.timeout, "timeout", 15*time.Minute, "how long each wait on a Postgres count may take before it fails")
	fs.StringVar(&f.url, "url", "", "Dispatch base URL; with it, seed-finish also waits for meaning search to embed the seed")
	fs.StringVar(&f.tokenFile, "token-file", "", "file holding the Dispatch agent bearer, required with -url")
	f.tokenGiven.register(fs, "token", "-token-file")
	fs.DurationVar(&f.embedTimeout, "embed-timeout", seedEmbedTimeout, "how long the wait for meaning search may take before it fails")
	fs.StringVar(&f.embedProgress, "embed-progress", "", "where that wait's poll record is written (default $LOADTEST_ROOT/seedfinish.embed.json)")
	fs.BoolVar(&f.skipTreeFill, "skip-tree-fill", false, "do not wait for the display tree fill (boot work "+treeFillWork+"): the run waits for it before its window (cluster.sh --tree-fill-wait)")
	fs.BoolVar(&f.newDatabase, "new-database", false, "the database held no row before its schema was complete: mark each fill of the rows stored before a trigger done instead of waiting for it, since a server that no longer runs the fill never does")
	fs.DurationVar(&f.embedDrain, "embed-drain", 0, "with it, seed-finish then waits, bounded by it, until the embedding queue holds no pending row, so a template taken next holds the seed's vectors")
}

func (f *seedFinishFlags) resolve() error {
	if err := readCredentials(
		credentialFile{"-pg", "-pg-file", f.pgFile, &f.pg},
		credentialFile{"-token", "-token-file", f.tokenFile, &f.token},
	); err != nil {
		return err
	}
	_, pgOK := parsePG(f.pg)
	switch {
	case f.pg == "":
		return fmt.Errorf("-pg or -pg-file is required")
	case !pgOK:
		return fmt.Errorf("-pg %s is not a Postgres URL", redactPG(f.pg))
	case f.timeout <= 0:
		return fmt.Errorf("-timeout must be more than 0, not %s", f.timeout)
	case f.embedTimeout <= 0:
		return fmt.Errorf("-embed-timeout must be more than 0, not %s", f.embedTimeout)
	case f.embedDrain < 0:
		return fmt.Errorf("-embed-drain must be 0, for no wait, or more, not %s", f.embedDrain)
	case f.url == "" && f.token != "":
		return fmt.Errorf("-token-file names no deployment to read: it needs -url")
	case f.url != "" && f.token == "":
		return fmt.Errorf("-token-file is required with -url: the coverage report takes the deployment's agent bearer")
	}
	if f.url != "" {
		u, err := url.Parse(f.url)
		if err != nil || !u.IsAbs() || u.Host == "" {
			return fmt.Errorf("-url %q is not an absolute URL with a host", f.url)
		}
	}
	if f.embedProgress == "" {
		f.embedProgress = filepath.Join(loadtestRoot(), "seedfinish.embed.json")
	}
	return nil
}

func runSeedFinish(args []string) error {
	fs := newCommandFlagSet("seed-finish", "", "")
	var f seedFinishFlags
	f.register(fs)
	fs.Usage = func() {
		_, _ = fmt.Fprintln(fs.Output(), "usage: loadgen seed-finish (-pg <postgres url> | -pg-file <path>) [-timeout <duration>] [-skip-tree-fill] [-new-database] [-url <dispatch url> -token-file <path> [-embed-timeout <duration>] [-embed-progress <path>]] [-embed-drain <duration>]")
		_, _ = fmt.Fprintln(fs.Output(), "In order, each wait bounded by -timeout: waits for the outbox to publish every seed event; counts the search")
		_, _ = fmt.Fprintln(fs.Output(), "words of each project the server's walk still owes; for each boot fill,")
		_, _ = fmt.Fprintln(fs.Output(), "queue and debt the server owes on its own (its boot work: each fill of the records a migration left, the")
		_, _ = fmt.Fprintln(fs.Output(), "display tree and keyword fills, the search and meaning-vector indexes, and the queues and block-index debts")
		_, _ = fmt.Fprintln(fs.Output(), "its loops drain), in turn and then all of them at once (a meaning-vector fill paused for a backup, which only")
		_, _ = fmt.Fprintln(fs.Output(), "an operator resumes, owes nothing); and for every project's term statistics totals (search_term_totals). A")
		_, _ = fmt.Fprintln(fs.Output(), "build without a wait's tables skips that wait, and -skip-tree-fill skips the display tree fill's. With -url, it then waits for embeddings, bounded by")
		_, _ = fmt.Fprintln(fs.Output(), "-embed-timeout. With -embed-drain, it then waits, bounded by it, until the embedding queue holds no pending")
		_, _ = fmt.Fprintln(fs.Output(), "row (each text the embedder owes it, every kind), logging each minute the queue's pending and embedded")
		_, _ = fmt.Fprintln(fs.Output(), "counts and the rate since the wait began. It deletes the seed's idempotency keys (request_keys) when the")
		_, _ = fmt.Fprintln(fs.Output(), "build has them, vacuums the seeded database and installs the commit-time trigger.")
		_, _ = fmt.Fprintln(fs.Output(), "Use -embed-progress to write a progress record.")
		fs.PrintDefaults()
	}
	if err := parseCommandFlags(fs, args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	if err := f.resolve(); err != nil {
		return err
	}
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, f.pg)
	if err != nil {
		return fmt.Errorf("connect to -pg: %w", err)
	}
	defer conn.Close(context.Background())
	fin := seedFinisher{
		timeout: f.timeout, poll: seedFinishPoll, skipTreeFill: f.skipTreeFill, newDatabase: f.newDatabase,
		embedTimeout: f.embedTimeout, embedPoll: seedEmbedPoll, embedProgress: f.embedProgress, embedDrain: f.embedDrain,
		now:   time.Now,
		sleep: func(ctx context.Context, d time.Duration) bool { return sleepUntil(ctx, time.Now().Add(d)) },
		lg:    newLogger("seed-finish"),
	}
	if f.url != "" {
		fin.coverage = dispatchCoverage{a: newAPI(f.url, f.token, 2)}
	}
	return fin.finish(ctx, conn)
}

func (f seedFinisher) finish(ctx context.Context, db pgSession) error {
	f.lg.Print("waiting for the outbox to publish every seed event")
	if err := f.waitZero(ctx, db, sqlUnpublishedEvents, "the outbox still holds %d unpublished events"); err != nil {
		return err
	}
	if err := f.fillSearchWords(ctx, db); err != nil {
		return err
	}
	if err := f.waitBootWork(ctx, db); err != nil {
		return err
	}
	if err := f.waitSearchTermTotals(ctx, db); err != nil {
		return err
	}
	if err := f.waitEmbedded(ctx); err != nil {
		return err
	}
	if err := f.waitEmbeddingDrained(ctx, db); err != nil {
		return err
	}
	return f.settle(ctx, db)
}

func (f seedFinisher) waitEmbeddingDrained(ctx context.Context, db pgSession) error {
	if f.embedDrain == 0 {
		f.lg.Print("no -embed-drain: not waiting for the embedding queue to drain")
		return nil
	}
	_, err := waitEmbeddingPending(ctx, db, 0, 0, f.embedDrain, f.now, f.sleep, f.lg)
	return err
}

func (f seedFinisher) settle(ctx context.Context, db pgSession) error {
	var keyed bool
	if err := db.QueryRow(ctx, sqlRequestKeysTable).Scan(&keyed); err != nil {
		return fmt.Errorf("%s: %w", sqlRequestKeysTable, err)
	}
	if keyed {
		f.lg.Print("deleting the seed's idempotency keys (request_keys)")
		if _, err := db.Exec(ctx, sqlRequestKeysDel); err != nil {
			return fmt.Errorf("%s: %w", sqlRequestKeysDel, err)
		}
		var left int64
		if err := db.QueryRow(ctx, sqlRequestKeysCount).Scan(&left); err != nil {
			return fmt.Errorf("%s: %w", sqlRequestKeysCount, err)
		}
		if left != 0 {
			return fmt.Errorf("request_keys still holds %d rows after the delete; the template would carry them", left)
		}
	} else {
		f.lg.Print("no request_keys table (a build older than migration 0137): no idempotency keys to delete")
	}
	f.lg.Print("vacuum analyze")
	if _, err := db.Exec(ctx, sqlNoStatementTimeout); err != nil {
		return fmt.Errorf("%s: %w", sqlNoStatementTimeout, err)
	}
	if _, err := db.Exec(ctx, sqlVacuumAnalyze); err != nil {
		return fmt.Errorf("%s: %w", sqlVacuumAnalyze, err)
	}
	f.lg.Print("installing the commit-time trigger (public.loadtest_event_commits)")
	if _, err := db.Exec(ctx, commitTriggerSQL); err != nil {
		return fmt.Errorf("install the commit-time trigger (commit-trigger.sql): %w", err)
	}
	f.lg.Print("done")
	return nil
}

func (f seedFinisher) waitZero(ctx context.Context, db pgSession, query, pending string) error {
	return f.waitOwed(ctx, func(ctx context.Context) (int64, error) {
		var n int64
		if err := db.QueryRow(ctx, query).Scan(&n); err != nil {
			return 0, fmt.Errorf("%s: %w", query, err)
		}
		return n, nil
	}, func(n int64) string { return fmt.Sprintf(pending, n) })
}

func (f seedFinisher) waitOwed(ctx context.Context, owed func(context.Context) (int64, error), refusal func(int64) string) error {
	deadline := f.now().Add(f.timeout)
	for {
		n, err := owed(ctx)
		if err != nil {
			return err
		}
		if n == 0 {
			return nil
		}
		if !f.now().Before(deadline) {
			return fmt.Errorf("%s after %s", refusal(n), seconds(f.timeout))
		}
		if !f.sleep(ctx, f.poll) {
			return ctx.Err()
		}
	}
}

var newDatabaseFills = map[string]string{
	"document_search_backfill":        "update public.document_search_backfill set done = true",
	"session_titles_backfill":         "delete from public.session_titles_backfill",
	"embeddings_project_key_backfill": "update public.embeddings_project_key_backfill set done = true",
	"priority_members_fill":           "update public.priority_members_fill set done = true, completed_at = now()",
	"issue_resolved_fill":             "update public.issue_resolved_fill set done = true, completed_at = now()",
	"priority_members_fields_fill":    "update public.priority_members_fields_fill set done = true, completed_at = now()",
	"priority_members_order_fill":     "update public.priority_members_order_fill set done = true, completed_at = now()",
	"search_coverage_filled":          "insert into public.search_coverage_filled (id, done_at) values (true, now()) on conflict do nothing",
}

func (f seedFinisher) waitBootWork(ctx context.Context, db pgSession) error {
	for _, work := range bootwork.Works {
		if f.skipTreeFill && work.Name == treeFillWork {
			f.lg.Printf("-skip-tree-fill: not waiting for Dispatch's %s (%s); the run waits for it before its window", work.Name, work.What)
			continue
		}
		present, err := work.Present(ctx, db)
		if err != nil {
			return err
		}
		if !present {
			f.lg.Printf("no %s (a build older than its migration): nothing of it to wait for", work.Name)
			continue
		}
		if mark, fill := newDatabaseFills[work.Name]; fill && f.newDatabase {
			f.lg.Printf("-new-database: marking %s done: every row was written after its trigger", work.Name)
			if _, err := db.Exec(ctx, mark); err != nil {
				return fmt.Errorf("mark %s done: %w", work.Name, err)
			}
			continue
		}
		f.lg.Printf("waiting for Dispatch's %s: %s", work.Name, work.What)
		if err := f.waitOwed(ctx, func(ctx context.Context) (int64, error) { return work.Owed(ctx, db) }, func(n int64) string {
			return fmt.Sprintf("Dispatch still owes %s, %s", bootwork.Debt{Name: work.Name, Count: n}, work.What)
		}); err != nil {
			return err
		}
	}
	var owed []bootwork.Debt
	return f.waitOwed(ctx, func(ctx context.Context) (int64, error) {
		var err error
		owed, err = bootwork.Owed(ctx, db)
		owed = slices.DeleteFunc(owed, func(d bootwork.Debt) bool { return f.skipTreeFill && d.Name == treeFillWork })
		return int64(len(owed)), err
	}, func(int64) string {
		return fmt.Sprintf("Dispatch owes its boot work again after each part of it settled: %v", owed)
	})
}

func (f seedFinisher) waitSearchTermTotals(ctx context.Context, db pgSession) error {
	var present bool
	if err := db.QueryRow(ctx, sqlSearchTermTotalsTable).Scan(&present); err != nil {
		return fmt.Errorf("%s: %w", sqlSearchTermTotalsTable, err)
	}
	if !present {
		f.lg.Print("no search_term_totals table (a build older than migration 0139): no term statistics to wait for")
		return nil
	}
	f.lg.Print("waiting for Dispatch's term statistics refresh to write every project's totals (search_term_totals)")
	return f.waitZero(ctx, db, sqlSearchTermTotalsOwed, "the term statistics totals (search_term_totals) still miss %d of the projects")
}

func seconds(d time.Duration) string { return fmt.Sprintf("%.0f s", d.Seconds()) }

type coverageRecord struct {
	Identity       *string        `json:"identity"`
	Place          *string        `json:"place"`
	Model          *string        `json:"model"`
	TimeoutSeconds int64          `json:"timeout_seconds"`
	PollSeconds    int64          `json:"poll_seconds"`
	WaitedSeconds  int64          `json:"waited_seconds"`
	Polls          []coveragePoll `json:"polls"`
	Error          string         `json:"error,omitempty"`
}

type coveragePoll struct {
	At    time.Time                   `json:"at"`
	Total *model.SearchCoverageCounts `json:"total"`
	Error string                      `json:"error,omitempty"`
}

func (f seedFinisher) waitEmbedded(ctx context.Context) (err error) {
	if f.coverage == nil {
		f.lg.Print("no -url: not waiting for meaning search to embed the seed")
		return nil
	}
	f.lg.Printf("waiting up to %s for meaning search to embed the seed", seconds(f.embedTimeout))
	start := f.now()
	record := &coverageRecord{TimeoutSeconds: int64(f.embedTimeout.Seconds()), PollSeconds: int64(f.embedPoll.Seconds())}
	defer func() {
		if err != nil {
			record.Error = err.Error()
		}
		record.WaitedSeconds = int64(f.now().Sub(start).Seconds())
		if f.embedProgress != "" {
			writeJSONFile(f.embedProgress, record, 0o644, f.lg)
		}
	}()
	deadline := start.Add(f.embedTimeout)
	var lastLog time.Time
	for {
		lacking := ""
		coverage, readErr := f.coverage.readCoverage(ctx)
		at := f.now()
		loud := lastLog.IsZero() || !at.Before(lastLog.Add(seedEmbedLogEvery))
		if loud {
			lastLog = at
		}
		if readErr != nil {
			record.Polls = append(record.Polls, coveragePoll{At: at, Error: readErr.Error()})
			if loud {
				f.lg.Printf("meaning search's coverage is unreadable for now (%v); reading again until %s have passed", readErr, seconds(f.embedTimeout))
			}
		} else {
			total := coverage.Total
			record.Polls = append(record.Polls, coveragePoll{At: at, Total: &total})
			record.Identity, record.Place, record.Model = coverage.Identity, coverage.Place, coverage.Model
			if coverage.Identity == nil {
				return fmt.Errorf("the deployment has no embedder: the coverage report answers identity, place and model as null, so nothing it holds is ever embedded (DISPATCH_EMBEDDER and the DISPATCH_AZURE_* settings; `loadgen stub-embed` stands in for Azure)")
			}
			if coverage.Kinds.Issue.Items == 0 {
				return fmt.Errorf("the deployment at -url holds none of the seed: its coverage report counts no issue at all, and %d searchable items over every kind. Every seed this gate runs after writes issues -- 1,000 of them (seed.go) or one per proposal (loopseed_write.go) -- so -url reads another database than the one -pg was seeded, or the seed did not land", total.Items)
			}
			if failed := coverageFailed(coverage.Kinds); failed != "" {
				return fmt.Errorf("Dispatch gave up embedding rows meaning search ranks: %s", failed)
			}
			lacking = coverageLacking(coverage.Kinds)
			if lacking == "" {
				f.lg.Printf("meaning search covers the seed: %d items current, after %s", total.Current, seconds(at.Sub(start)))
				return nil
			}
			if loud {
				f.lg.Printf("%d items current, %d lacking (oldest %s), after %s of %s", total.Current, total.Lacking, oldestLacking(total.OldestLackingSeconds), seconds(at.Sub(start)), seconds(f.embedTimeout))
			}
		}
		if !at.Before(deadline) {
			if readErr != nil {
				return fmt.Errorf("meaning search's coverage was unreadable for %s: %w", seconds(f.embedTimeout), readErr)
			}
			return fmt.Errorf("meaning search still lacks vectors after %s: %s", seconds(f.embedTimeout), lacking)
		}
		if !f.sleep(ctx, f.embedPoll) {
			return ctx.Err()
		}
	}
}

type coverageKind struct {
	name   string
	counts model.SearchCoverageCounts
}

func coverageKinds(kinds model.SearchCoverageKinds) []coverageKind {
	return []coverageKind{
		{"issue", kinds.Issue}, {"document_block", kinds.DocumentBlock},
		{"comment_block", kinds.CommentBlock}, {"message_block", kinds.MessageBlock},
		{"ask_part", kinds.AskPart},
	}
}

func coverageFailed(kinds model.SearchCoverageKinds) string {
	var named []string
	for _, kind := range coverageKinds(kinds) {
		if kind.counts.Failed > 0 {
			named = append(named, fmt.Sprintf("%s %d", kind.name, kind.counts.Failed))
		}
	}
	return strings.Join(named, ", ")
}

func coverageLacking(kinds model.SearchCoverageKinds) string {
	var named []string
	for _, kind := range coverageKinds(kinds) {
		if kind.counts.Lacking > 0 {
			named = append(named, fmt.Sprintf("%s %d (oldest %s)", kind.name, kind.counts.Lacking, oldestLacking(kind.counts.OldestLackingSeconds)))
		}
	}
	return strings.Join(named, ", ")
}

func oldestLacking(waited *int64) string {
	if waited == nil {
		return "unknown"
	}
	return fmt.Sprintf("%d s", *waited)
}
