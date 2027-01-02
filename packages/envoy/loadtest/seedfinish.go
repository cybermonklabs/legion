package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"math"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const seedFinishPoll = 2 * time.Second

const (
	seedEmbedTimeout  = 8 * time.Hour
	seedEmbedPoll     = 15 * time.Second
	seedEmbedLogEvery = 15 * time.Minute
)

const searchCoveragePath = "/api/v2/search-coverage"

const (
	sqlUnpublishedEvents = "select count(*) from public.event_delivery where published_at is null and not " + model.EventParkedSQL
	sqlBlockIndexTables  = "select to_regclass('public.document_block_versions') is not null and to_regclass('public.block_grammar_owed') is not null"
	sqlBlockIndexOwed    = "select (select count(*) from public.document_block_versions where version is null) + (select count(*) from public.block_grammar_owed)"
	sqlWindowsTables     = "select coalesce(array_agg(attrelid::regclass::text order by attrelid), '{}') from pg_attribute where attrelid in (to_regclass('public.document_block_versions'), to_regclass('public.comment_block_state'), to_regclass('public.message_block_state'), to_regclass('public.ask_block_state')) and attname = 'windows_owed_at' and not attisdropped"
	sqlVacuumAnalyze     = "vacuum analyze"
	sqlRequestKeysTable  = "select to_regclass('public.request_keys') is not null"
	sqlRequestKeysDel    = "delete from public.request_keys"
	sqlRequestKeysCount  = "select count(*) from public.request_keys"
)

type pgSession interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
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
	coverage                coverageReader
	embedProgress           string
	lg                      *log.Logger
}

type seedFinishFlags struct {
	pg, pgFile            string
	url, token, tokenFile string
	pgGiven               argvFlag
	tokenGiven            removedFlag
	timeout, embedTimeout time.Duration
	embedProgress         string
}

func (f *seedFinishFlags) register(fs *flag.FlagSet) {
	f.pgGiven.register(fs, "pg", &f.pg, pgValueRefusal, "direct Postgres URL of the seeded dispatch database, with no password in it (required, or -pg-file)")
	fs.StringVar(&f.pgFile, "pg-file", "", "file holding the -pg value, so no password reaches the command line")
	fs.DurationVar(&f.timeout, "timeout", 15*time.Minute, "how long a Postgres count that seed-finish waits on may go without a new lowest value before the wait fails, and how long one read may take")
	fs.StringVar(&f.url, "url", "", "Dispatch base URL; with it, seed-finish also waits for meaning search to embed the seed")
	fs.StringVar(&f.tokenFile, "token-file", "", "file holding the Dispatch agent bearer, required with -url")
	f.tokenGiven.register(fs, "token", "-token-file")
	fs.DurationVar(&f.embedTimeout, "embed-timeout", seedEmbedTimeout, "how long the wait for meaning search may take before it fails")
	fs.StringVar(&f.embedProgress, "embed-progress", "", "where that wait's poll record is written (default $LOADTEST_ROOT/seedfinish.embed.json)")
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
	fs := newCommandFlagSet("seed-finish", flag.ExitOnError)
	var f seedFinishFlags
	f.register(fs)
	if err := parseArgs(fs, args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	if err := f.resolve(); err != nil {
		return err
	}
	ctx := context.Background()
	conn, err := connectWithoutStatementTimeout(ctx, f.pg)
	if err != nil {
		return fmt.Errorf("connect to -pg: %w", err)
	}
	defer conn.Close(context.Background())
	fin := seedFinisher{
		timeout: f.timeout, poll: seedFinishPoll,
		embedTimeout: f.embedTimeout, embedPoll: seedEmbedPoll, embedProgress: f.embedProgress,
		lg: log.New(os.Stderr, "loadgen seed-finish: ", 0),
	}
	if f.url != "" {
		fin.coverage = dispatchCoverage{a: newAPI(f.url, f.token, 2)}
	}
	return fin.finish(ctx, conn)
}

func (f seedFinisher) finish(ctx context.Context, db pgSession) error {
	f.lg.Print("waiting for the outbox to publish every seed event but the controller feeds it parked until a controller role is claimed")
	if err := f.waitZero(ctx, db, sqlUnpublishedEvents, "the outbox still holds %d unpublished events"); err != nil {
		return err
	}
	var indexed bool
	if err := f.read(ctx, db, time.Now().Add(f.timeout), sqlBlockIndexTables, "", &indexed); err != nil {
		return err
	}
	if indexed {
		f.lg.Print("waiting for Dispatch's block-index backfill to finish")
		if err := f.waitZero(ctx, db, sqlBlockIndexOwed, "Dispatch still owes %d block-index entries"); err != nil {
			return err
		}
	} else {
		f.lg.Print("no block-index tables (a build older than migration 0121): no backfill to wait for")
	}
	if err := f.waitWindows(ctx, db); err != nil {
		return err
	}
	if err := f.waitEmbedded(ctx); err != nil {
		return err
	}
	var keyed bool
	if err := f.read(ctx, db, time.Now().Add(f.timeout), sqlRequestKeysTable, "", &keyed); err != nil {
		return err
	}
	if keyed {
		f.lg.Print("deleting the seed's idempotency keys (request_keys)")
		if _, err := db.Exec(ctx, sqlRequestKeysDel); err != nil {
			return fmt.Errorf("%s: %w", sqlRequestKeysDel, err)
		}
		var left int64
		if err := f.read(ctx, db, time.Now().Add(f.timeout), sqlRequestKeysCount, "", &left); err != nil {
			return err
		}
		if left != 0 {
			return fmt.Errorf("request_keys still holds %d rows after the delete; the template would carry them", left)
		}
	} else {
		f.lg.Print("no request_keys table (a build older than migration 0137): no idempotency keys to delete")
	}
	f.lg.Print("vacuum analyze")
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

func (f seedFinisher) waitWindows(ctx context.Context, db pgSession) error {
	var tables []string
	if err := f.read(ctx, db, time.Now().Add(f.timeout), sqlWindowsTables, "", &tables); err != nil {
		return err
	}
	if len(tables) == 0 {
		f.lg.Print("no table has windows_owed_at (an older build): no search windows to wait for")
		return nil
	}
	f.lg.Print("waiting for Dispatch to write the search windows it owes")
	return f.waitZero(ctx, db, sqlWindowsOwed(tables), "Dispatch still owes the search windows of %d documents, comments, messages and asks")
}

func sqlWindowsOwed(tables []string) string {
	counts := make([]string, len(tables))
	for i, table := range tables {
		counts[i] = "(select count(*) from " + table + " where windows_owed_at is not null)"
	}
	return "select " + strings.Join(counts, " + ")
}

func (f seedFinisher) waitZero(ctx context.Context, db pgSession, query, pending string) error {
	deadline, least, last := time.Now().Add(f.timeout), int64(math.MaxInt64), ""
	for {
		var n int64
		if err := f.read(ctx, db, deadline, query, last, &n); err != nil {
			return err
		}
		if n == 0 {
			return nil
		}
		if n < least {
			least, deadline = n, time.Now().Add(f.timeout)
		}
		last = fmt.Sprintf(" (at the last answer, "+pending+")", n)
		next := time.Now().Add(f.poll)
		if next.After(deadline) {
			next = deadline
		}
		if !sleepUntil(ctx, next) {
			return ctx.Err()
		}
		if !time.Now().Before(deadline) {
			return fmt.Errorf(pending+", and that number has not fallen below %d for %s", n, least, seconds(f.timeout))
		}
	}
}

func (f seedFinisher) read(ctx context.Context, db pgSession, deadline time.Time, query, last string, dest any) error {
	bounded, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	err := db.QueryRow(bounded, query).Scan(dest)
	if query == sqlUnpublishedEvents {
		var refusal *pgconn.PgError
		if errors.As(err, &refusal) && refusal.Code == pgerrcode.UndefinedTable {
			err = db.QueryRow(bounded, "select count(*) from public.events where published_at is null and not "+model.EventParkedSQL).Scan(dest)
		}
	}
	switch {
	case err == nil:
		return nil
	case errors.Is(bounded.Err(), context.DeadlineExceeded):
		return fmt.Errorf("%s: no answer before the wait's %s ended%s: %w", query, seconds(f.timeout), last, err)
	default:
		return fmt.Errorf("%s: %w", query, err)
	}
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
	start := time.Now()
	record := &coverageRecord{TimeoutSeconds: int64(f.embedTimeout.Seconds()), PollSeconds: int64(f.embedPoll.Seconds())}
	defer func() {
		if err != nil {
			record.Error = err.Error()
		}
		record.WaitedSeconds = int64(time.Since(start).Seconds())
		if f.embedProgress != "" {
			writeJSONFile(f.embedProgress, record, 0o644, f.lg)
		}
	}()
	deadline := start.Add(f.embedTimeout)
	var lastLog time.Time
	for {
		lacking := ""
		coverage, readErr := f.coverage.readCoverage(ctx)
		at := time.Now()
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
		if !sleepUntil(ctx, time.Now().Add(f.embedPoll)) {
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
