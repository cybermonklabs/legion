package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"maps"
	"math"
	"net/http"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgerrcode"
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

const searchCoveragePath = "/api/v2/search-coverage"

const (
	sqlUnpublishedEvents       = "select count(*) from public.events where published_at is null and (payload ->> 'pending') is distinct from 'true'"
	sqlUnpublishedInState      = "select count(*) from public.event_delivery_outstanding"
	sqlVacuumAnalyze           = "vacuum analyze"
	sqlNoStatementTimeout      = "set statement_timeout = 0"
	sqlRequestKeysTable        = "select to_regclass('public.request_keys') is not null"
	sqlRequestKeysDel          = "delete from public.request_keys"
	sqlRequestKeysCount        = "select count(*) from public.request_keys"
	sqlSearchTermTotalsTable   = "select to_regclass('public.search_term_totals') is not null"
	sqlSearchTermTotalsOwed    = "select count(*) from public.projects p where not exists (select 1 from public.search_term_totals t where t.project_key = p.key)"
	sqlMeaningVectorFillPaused = "select paused from public.meaning_vectors_fill where singleton"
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
	coverage                coverageReader
	embedProgress           string
	skipTreeFill            bool
	embedDrain              time.Duration
	only                    string
	unindexed               int64
	imageMigrated           bool
	now                     func() time.Time
	sleep                   func(context.Context, time.Duration) bool
	schemaDigest            func(context.Context) (string, error)
	lg                      *log.Logger
}

type seedFinishFlags struct {
	pg, pgFile            string
	url, token, tokenFile string
	pgGiven               argvFlag
	tokenGiven            removedFlag
	timeout, embedTimeout time.Duration
	embedProgress         string
	skipTreeFill          bool
	embedDrain            time.Duration
	only                  string
	unindexed             int64
	imageMigrated         bool
}

func (f *seedFinishFlags) register(fs *flag.FlagSet) {
	f.pgGiven.register(fs, "pg", &f.pg, pgValueRefusal, "direct Postgres URL of the seeded dispatch database, with no password in it (required, or -pg-file)")
	fs.StringVar(&f.pgFile, "pg-file", "", "file holding the -pg value, so no password reaches the command line")
	fs.DurationVar(&f.timeout, "timeout", 15*time.Minute, "how long a Postgres count that seed-finish waits on may go without a new lowest value, or a fill without passing a row, before the wait fails, and how long one read may take")
	fs.StringVar(&f.url, "url", "", "Dispatch base URL; with it, seed-finish also waits for meaning search to embed the seed")
	fs.StringVar(&f.tokenFile, "token-file", "", "file holding the Dispatch agent bearer, required with -url")
	f.tokenGiven.register(fs, "token", "-token-file")
	fs.DurationVar(&f.embedTimeout, "embed-timeout", seedEmbedTimeout, "how long the wait for meaning search may take before it fails")
	fs.StringVar(&f.embedProgress, "embed-progress", "", "where that wait's poll record is written (default $LOADTEST_ROOT/seedfinish.embed.json)")
	fs.BoolVar(&f.skipTreeFill, "skip-tree-fill", false, "do not wait for the display tree fill (boot work "+treeFillWork+"): the run waits for it before its window (cluster.sh --tree-fill-wait)")
	fs.DurationVar(&f.embedDrain, "embed-drain", 0, "with it, seed-finish then waits, bounded by it, until the embedding queue holds no pending row, so a template taken next holds the seed's vectors")
	fs.Int64Var(&f.unindexed, "unindexed-documents", 0, "how many documents of the database the server can never index, since what it renders of their stored state is not their latest version's text: the waits for the block index and for the reference forms, which settle together, end at that count (cluster.sh --unindexed-documents)")
	fs.StringVar(&f.only, "only", "", "wait without other seed work: search_upkeep (the search upkeep's first count), meaning_vectors (fill, partitions and graphs), vectors (that first count, block indexes, windows and vectors), or, with -image-migrated, server_work (that first count and live-schema work including residency and both counts)")
	fs.BoolVar(&f.imageMigrated, "image-migrated", false, "the image migrated this dump: use live-schema vector, search-index, count and retirement waits; full seed-finish leaves residency to graph-walkable")
}

func (f *seedFinishFlags) resolve(fs *flag.FlagSet) error {
	if err := readCredentials(
		credentialFile{"-pg", "-pg-file", f.pgFile, &f.pg},
		credentialFile{"-token", "-token-file", f.tokenFile, &f.token},
	); err != nil {
		return err
	}
	var besideOnly []string
	if f.only != "" {
		fs.Visit(func(fl *flag.Flag) {
			if fl.Name == "url" || strings.HasPrefix(fl.Name, "embed-") {
				besideOnly = append(besideOnly, "-"+fl.Name)
			}
		})
	}
	_, pgOK := parsePG(f.pg)
	_, onlyKnown := seedFinishOnly[f.only]
	onlyKnown = onlyKnown || f.only == "server_work" && f.imageMigrated
	switch {
	case f.pg == "":
		return fmt.Errorf("-pg or -pg-file is required")
	case !pgOK:
		return fmt.Errorf("-pg %s is not a Postgres URL", redactPG(f.pg))
	case f.only != "" && !onlyKnown:
		return fmt.Errorf("-only %q names no boot work seed-finish waits on alone; it takes %s",
			f.only, strings.Join(slices.Sorted(maps.Keys(seedFinishOnly)), ", "))
	case f.unindexed < 0:
		return fmt.Errorf("-unindexed-documents must be 0 or more, not %d", f.unindexed)
	case f.unindexed > 0 && f.only != "" && f.only != seedFinishVectors:
		return fmt.Errorf("-unindexed-documents goes with no -only %s, which waits for no block index", f.only)
	case len(besideOnly) > 0:
		return fmt.Errorf("%s with -only: -only waits on no deployment, so it takes neither -url nor -embed-*", strings.Join(besideOnly, " and "))
	case f.skipTreeFill && (f.only != "" || f.imageMigrated):
		return fmt.Errorf("-skip-tree-fill goes with neither -only nor -image-migrated: -only waits for its own work alone, and an image's display trees are checked")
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
		_, _ = fmt.Fprintln(fs.Output(), "usage: loadgen seed-finish (-pg <postgres url> | -pg-file <path>) [-timeout <duration>] [-skip-tree-fill] [-url <dispatch url> -token-file <path> [-embed-timeout <duration>] [-embed-progress <path>]] [-embed-drain <duration>] [-only meaning_vectors | -only search_upkeep]")
		_, _ = fmt.Fprintln(fs.Output(), "With -image-migrated, live-schema waits replace this binary's meaning-vector, search-index and index-retirement rules.")
		_, _ = fmt.Fprintln(fs.Output(), "The full seed-finish leaves residency to graph-walkable. -only meaning_vectors includes current-start residency;")
		_, _ = fmt.Fprintln(fs.Output(), "-only server_work includes it, search indexes, retirement and both counts. Missing tables are reported absent, not measured as zero.")
		_, _ = fmt.Fprintln(fs.Output(), "A paused image-mode fill remains owed until resumed. cluster.sh resumes it after migration using the restored backup reference.")
		_, _ = fmt.Fprintln(fs.Output(), "In order, each wait bounded by -timeout: waits for the search upkeep's first count, which a server makes once")
		_, _ = fmt.Fprintln(fs.Output(), "before it embeds, and stops after the second start of it that has no end; for the outbox to publish every seed")
		_, _ = fmt.Fprintln(fs.Output(), "event; counts the search words of each project the server's walk still owes; for each boot fill,")
		_, _ = fmt.Fprintln(fs.Output(), "queue and debt the server owes on its own (its boot work: each fill of the records a migration left, the")
		_, _ = fmt.Fprintln(fs.Output(), "display tree and keyword fills, the search and meaning-vector indexes, and the queues and block-index debts")
		_, _ = fmt.Fprintln(fs.Output(), "its loops drain), in turn and then all of them at once (a meaning-vector fill paused for a backup, which only")
		_, _ = fmt.Fprintln(fs.Output(), "an operator resumes, owes nothing); and for every project's term statistics totals (search_term_totals). A")
		_, _ = fmt.Fprintln(fs.Output(), "build without a wait's tables skips that wait, and -skip-tree-fill skips the display tree fill's. With -url, it")
		_, _ = fmt.Fprintln(fs.Output(), "then waits for embeddings, bounded by -embed-timeout. With -embed-drain, it then waits, bounded by it, until the")
		_, _ = fmt.Fprintln(fs.Output(), "embedding queue holds no pending row (each text the embedder owes it, every kind), logging each minute the")
		_, _ = fmt.Fprintln(fs.Output(), "queue's pending and embedded counts and the rate since the wait began. It deletes the seed's idempotency keys")
		_, _ = fmt.Fprintln(fs.Output(), "(request_keys) when the build has them, vacuums the seeded database and installs the commit-time trigger.")
		_, _ = fmt.Fprintln(fs.Output(), "Before the meaning-vector graphs, also with -only meaning_vectors, it waits for each index that a release")
		_, _ = fmt.Fprintln(fs.Output(), "declared in index_build_declarations and left to a server's job, whose builds hold the graphs' build back.")
		_, _ = fmt.Fprintln(fs.Output(), "While it waits for the key fill (key_fills), it gives the fill the highest duty and a high write-ahead log rate")
		_, _ = fmt.Fprintln(fs.Output(), "(key_fill_control), unless the fill is paused, and puts the columns' defaults back after that wait, also a failed one.")
		_, _ = fmt.Fprintln(fs.Output(), "Use -embed-progress to write a progress record.")
		_, _ = fmt.Fprintln(fs.Output(), "With -only search_upkeep, it waits for that first count alone. Each wait for it logs a line, search_upkeep count:,")
		_, _ = fmt.Fprintln(fs.Output(), "with the times of the starts it saw and of the end.")
		_, _ = fmt.Fprintln(fs.Output(), "With -only meaning_vectors, it waits, bounded by -timeout, for the meaning-vector boot work alone (each")
		_, _ = fmt.Fprintln(fs.Output(), "project's partition and graph, which a server run with NATS disabled builds while its outbox publishes")
		_, _ = fmt.Fprintln(fs.Output(), "nothing) and does nothing else above. It refuses at once (exit 1) a meaning-vector fill that is paused, which")
		_, _ = fmt.Fprintln(fs.Output(), "reads as settled while nothing is built, and a build without meaning_vectors_fill. -url and -embed-* are")
		_, _ = fmt.Fprintln(fs.Output(), "refused with -only.")
		fs.PrintDefaults()
	}
	if err := parseCommandFlags(fs, args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	if err := f.resolve(fs); err != nil {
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
		skipTreeFill: f.skipTreeFill, embedDrain: f.embedDrain,
		only: f.only, unindexed: f.unindexed,
		imageMigrated: f.imageMigrated,
		now:           time.Now,
		sleep:         func(ctx context.Context, d time.Duration) bool { return sleepUntil(ctx, time.Now().Add(d)) },
		schemaDigest:  func(ctx context.Context) (string, error) { return storedSchemaDigest(ctx, connSnapshots{conn}) },
		lg:            newLogger("seed-finish"),
	}
	if f.url != "" {
		fin.coverage = dispatchCoverage{a: newAPI(f.url, f.token, 2)}
	}
	return fin.finish(ctx, conn)
}

func (f seedFinisher) finish(ctx context.Context, db pgSession) error {
	if f.only != "" {
		return f.waitOnly(ctx, db)
	}
	if err := f.waitUpkeep(ctx, db); err != nil {
		return err
	}
	if err := f.waitPublished(ctx, db); err != nil {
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
	if err := f.bounded(ctx, "", func(ctx context.Context) error { return scanOn(ctx, db, sqlRequestKeysTable, &keyed) }); err != nil {
		return err
	}
	if keyed {
		f.lg.Print("deleting the seed's idempotency keys (request_keys)")
		if _, err := db.Exec(ctx, sqlRequestKeysDel); err != nil {
			return fmt.Errorf("%s: %w", sqlRequestKeysDel, err)
		}
		var left int64
		if err := f.bounded(ctx, "", func(ctx context.Context) error { return scanOn(ctx, db, sqlRequestKeysCount, &left) }); err != nil {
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

func (f seedFinisher) waitPublished(ctx context.Context, db pgSession) error {
	f.lg.Print("waiting for the outbox to publish every seed event")
	var unpublished string
	if err := f.bounded(ctx, "", func(ctx context.Context) (err error) {
		unpublished, err = byEventDelivery(ctx, db, sqlUnpublishedEvents, sqlUnpublishedInState)
		return err
	}); err != nil {
		return err
	}
	return f.waitZero(ctx, db, unpublished, "the outbox still holds %d unpublished events")
}

func (f seedFinisher) waitZero(ctx context.Context, db pgSession, query, pending string) error {
	return f.waitOwed(ctx, func(ctx context.Context) (n int64, err error) { err = scanOn(ctx, db, query, &n); return n, err },
		func(n int64) string { return fmt.Sprintf(pending, n) })
}

func scanOn(ctx context.Context, db pgSession, query string, dest any) error {
	err := db.QueryRow(ctx, query).Scan(dest)
	if query == sqlUnpublishedEvents {
		var refusal *pgconn.PgError
		if errors.As(err, &refusal) && refusal.Code == pgerrcode.UndefinedTable {
			err = db.QueryRow(ctx, "select count(*) from public.events where published_at is null").Scan(dest)
		}
	}
	if err != nil {
		return fmt.Errorf("%s: %w", query, err)
	}
	return nil
}

func (f seedFinisher) waitOwed(ctx context.Context, owed func(context.Context) (int64, error), refusal func(int64) string) error {
	return f.waitMoving(ctx, owed, func(context.Context) (string, error) { return "", nil }, refusal)
}

// waitMoving waits until owed answers 0. The timeout counts from the last time the answer was lower
// than each one before it, or position changed, so a large seed that settles for longer than the
// timeout is not refused, nor a fill whose debt reads 1 until its cursor has passed every row.
func (f seedFinisher) waitMoving(ctx context.Context, owed func(context.Context) (int64, error), position func(context.Context) (string, error), refusal func(int64) string) error {
	deadline, least, last, stood := f.now().Add(f.timeout), int64(math.MaxInt64), "", ""
	for {
		var n int64
		var stands string
		if err := f.bounded(ctx, last, func(ctx context.Context) (err error) {
			if n, err = owed(ctx); err == nil && n > 0 {
				stands, err = position(ctx)
			}
			return err
		}); err != nil {
			return err
		}
		moved := stands != stood
		stood = stands
		switch {
		case n == 0:
			return nil
		case n < least || moved:
			least, deadline = min(n, least), f.now().Add(f.timeout)
		case f.now().Before(deadline):
		case n > least:
			return stoodStill{fmt.Errorf("%s after %s, and %d at the least", refusal(n), seconds(f.timeout), least)}
		default:
			return stoodStill{fmt.Errorf("%s after %s", refusal(n), seconds(f.timeout))}
		}
		last = " (at the last answer, " + refusal(n) + ")"
		if !f.sleep(ctx, min(f.poll, deadline.Sub(f.now()))) {
			return ctx.Err()
		}
	}
}

func (f seedFinisher) bounded(ctx context.Context, last string, read func(context.Context) error) error {
	bounded, cancel := context.WithTimeout(ctx, f.timeout)
	defer cancel()
	err := read(bounded)
	if err != nil && errors.Is(bounded.Err(), context.DeadlineExceeded) {
		return fmt.Errorf("no answer before the wait's %s ended%s: %w", seconds(f.timeout), last, err)
	}
	return err
}

func (f seedFinisher) waitBootWork(ctx context.Context, db pgSession) error {
	if f.imageMigrated {
		return f.waitImageBootWork(ctx, db)
	}
	for _, work := range []imageSeedWork{owedIndexesWork, tableCopiesWork} {
		if err := f.waitImageWork(ctx, db, work); err != nil {
			return err
		}
	}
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
		f.lg.Printf("waiting for Dispatch's %s: %s", work.Name, work.What)
		if err := f.waitWork(ctx, db, work); err != nil {
			return err
		}
	}
	var owed []bootwork.Debt
	err := f.waitOwed(ctx, func(ctx context.Context) (int64, error) {
		var err error
		owed, err = bootwork.Owed(ctx, db)
		owed = slices.DeleteFunc(owed, func(d bootwork.Debt) bool {
			return d.Count <= f.never(d.Name) || f.skipTreeFill && d.Name == treeFillWork
		})
		return int64(len(owed)), err
	}, func(int64) string {
		return fmt.Sprintf("Dispatch owes its boot work again after each part of it settled: %v", owed)
	})
	if slices.ContainsFunc(owed, func(d bootwork.Debt) bool { return neverSettles(d.Name) }) {
		return f.nameUnindexed(ctx, db, err)
	}
	return err
}

func neverSettles(work string) bool {
	return work == seedFinishDocuments || slices.Contains(seedFinishRefForms, work)
}

// never is how much of a work the server owes for good.
func (f seedFinisher) never(work string) int64 {
	if neverSettles(work) {
		return f.unindexed
	}
	return 0
}

type stoodStill struct{ error }

func (f seedFinisher) nameUnindexed(ctx context.Context, db pgSession, stood error) error {
	if !errors.As(stood, new(stoodStill)) {
		return stood
	}
	var most int64
	if err := f.bounded(ctx, "", func(ctx context.Context) error {
		for _, work := range bootwork.Works {
			if !neverSettles(work.Name) {
				continue
			}
			n, err := f.countOwed(ctx, db, work, 0)
			if err != nil {
				return err
			}
			most = max(most, n)
		}
		return nil
	}); err != nil {
		return errors.Join(stood, err)
	}
	return fmt.Errorf("%w; if no server can ever index the documents behind this, give their number, %d, as -unindexed-documents (cluster.sh --unindexed-documents)", stood, most)
}

func (f seedFinisher) countOwed(ctx context.Context, db pgSession, work bootwork.Work, enough int64) (int64, error) {
	n, err := work.Owed(ctx, db)
	if query, queued := seedFinishRows(work); queued && err == nil && n > enough {
		var rows int64
		err = scanOn(ctx, db, query, &rows)
		n = max(n, rows)
	}
	return n, err
}

const seedFinishKeyFill = "key_fills"

const (
	seedFinishHurried = "duty = 1 and wal_bytes_per_second = 1073741824"
	sqlKeyFillHurry   = "update public.key_fill_control set duty = 1, wal_bytes_per_second = 1073741824 " +
		"where not paused and exists (select from public.key_fills where done_at is null)"
	sqlKeyFillDefaults = "update public.key_fill_control set duty = default, wal_bytes_per_second = default where " + seedFinishHurried
)

func (f seedFinisher) keyFillDefaults(ctx context.Context, db pgSession) error {
	if _, err := db.Exec(context.WithoutCancel(ctx), sqlKeyFillDefaults); err != nil {
		return fmt.Errorf("key_fill_control may keep the seed's pace (%s), which no measured run may have: %s: %w", seedFinishHurried, sqlKeyFillDefaults, err)
	}
	return nil
}

func (f seedFinisher) waitWork(ctx context.Context, db pgSession, work bootwork.Work) (err error) {
	if work.Name == seedFinishKeyFill {
		defer func() { err = errors.Join(err, f.keyFillDefaults(ctx, db)) }()
		if _, err := db.Exec(ctx, sqlKeyFillHurry); err != nil {
			return fmt.Errorf("%s: %w", sqlKeyFillHurry, err)
		}
	}
	past := f.never(work.Name)
	if past > 0 {
		f.lg.Printf("%s: %d documents are never settled (-unindexed-documents), so the wait ends at %d", work.Name, past, past)
	}
	err = f.waitMoving(ctx, func(ctx context.Context) (int64, error) {
		n, err := f.countOwed(ctx, db, work, past)
		return max(0, n-past), err
	}, func(ctx context.Context) (at string, err error) {
		if query, walks := seedFinishCursors[work.Name]; walks {
			err = scanOn(ctx, db, query, &at)
		}
		return at, err
	}, func(n int64) string {
		return fmt.Sprintf("Dispatch still owes %s, %s", bootwork.Debt{Name: work.Name, Count: n + past}, work.What)
	})
	if neverSettles(work.Name) {
		return f.nameUnindexed(ctx, db, err)
	}
	return err
}

// seedFinishCursors read how far a fill has come whose debt does not say it: 1 until the fill is
// done, the tables it has not finished, or rows up to a cap. Each names only what its walk moves.
var seedFinishCursors = map[string]string{
	"meaning_vectors":               "select coalesce(max(concat_ws(' ', kind, id)), '') from public.meaning_vectors_fill",
	"search_items_bm25_terms_fill":  "select coalesce(max(concat_ws(' ', kind, id)), '') from public.search_items_bm25_terms_fill",
	"anchor_artifact_spelling_fill": "select coalesce(max(concat_ws(' ', comments, asks)), '') from public.anchor_artifact_spelling_fill",
	seedFinishKeyFill:               "select coalesce(string_agg(concat_ws(' ', table_name, next_block), ',' order by table_name), '') from public.key_fills",
	"search_text_versions_fill":     "select coalesce(max(event_id)::text, '') from public.search_text_versions_fill",
}

// seedFinishRows reads every row a queue still owes: bootwork's own count of it ends at a cap, below
// which a long queue falls only once most of it is settled.
func seedFinishRows(work bootwork.Work) (query string, queued bool) {
	const documents = "select count(*) from public.document_block_versions b where %s and not exists " +
		"(select from public.artifact_retirements r where r.artifact_id = b.artifact_id)"
	if _, walks := seedFinishCursors[work.Name]; walks || len(work.Tables) != 1 {
		return "", false
	}
	table := work.Tables[0]
	switch {
	case work.Name == seedFinishDocuments:
		return fmt.Sprintf(documents, "(b.version is null or b.store_owed_at is not null)"), true
	case work.Name == "document_windows":
		return fmt.Sprintf(documents, "b.windows_owed_at is not null"), true
	case work.Name == "search_word_projects":
		return "select count(*) from public.search_word_projects where listed", true
	case strings.HasSuffix(work.Name, "_block_index"):
		return "select count(*) from public." + table + " where owed_at is not null", true
	case strings.HasSuffix(work.Name, "_windows"):
		return "select count(*) from public." + table + " where windows_owed_at is not null", true
	case work.Name == table:
		return "select count(*) from public." + table, true
	}
	return "", false
}

const seedFinishVectors = "vectors"

var seedFinishOnly = map[string]func(context.Context, pgSession) error{
	"meaning_vectors": refusePausedMeaningVectorFill,
	seedFinishVectors: nil,
	seedFinishUpkeep:  nil,
}

const seedFinishDocuments = "block_index_documents"

// seedFinishRefForms are the queues of texts owed reference forms. The server settles a document of
// each in the statement that writes its block index, so one it never indexes stays in all of them.
var seedFinishRefForms = []string{"refs_forms_owed", "refs_decisions_forms_owed", "refs_decisions_forms_seed_owed", "refs_store_forms_owed",
	"refs_result_forms_owed", "refs_one_source_owed", "refs_one_source_seed_owed"}

var seedFinishVectorWorks = []string{seedFinishDocuments, "comment_block_index", "message_block_index", "ask_block_index",
	"document_windows", "comment_windows", "message_windows", "ask_windows", "search_upkeep_marks"}

const sqlVectorsOwed = `select count(*) from public.embedding_queue where not dead`

func (f seedFinisher) waitVectors(ctx context.Context, db pgSession) error {
	if err := f.waitUpkeep(ctx, db); err != nil {
		return err
	}
	for _, name := range seedFinishVectorWorks {
		work, ok := bootWorkNamed(name)
		if !ok {
			return fmt.Errorf("-only %s: no Work of the boot work has the name %s", seedFinishVectors, name)
		}
		f.lg.Printf("waiting for Dispatch's %s: %s", work.Name, work.What)
		if err := f.waitWork(ctx, db, work); err != nil {
			return err
		}
	}
	f.lg.Print("waiting for the embedder to give every search window its vector")
	if err := f.waitZero(ctx, db, sqlVectorsOwed, "%d search windows still have no vector"); err != nil {
		return err
	}
	f.lg.Print("done")
	return nil
}

func (f seedFinisher) waitOnly(ctx context.Context, db pgSession) error {
	if f.only == seedFinishUpkeep || f.only == "server_work" {
		if err := f.waitUpkeep(ctx, db); err != nil {
			return err
		}
	}
	if f.only == seedFinishUpkeep {
		f.lg.Print("done")
		return nil
	}
	if f.imageMigrated && (f.only == "server_work" || f.only == "meaning_vectors") {
		return f.waitImageServerWork(ctx, db, f.only == "meaning_vectors")
	}
	if f.only == seedFinishVectors {
		return f.waitVectors(ctx, db)
	}
	work, ok := bootWorkNamed(f.only)
	if !ok {
		return fmt.Errorf("-only %s: no Work of the boot work has that name", f.only)
	}
	present, err := work.Present(ctx, db)
	if err != nil {
		return err
	}
	if !present {
		return fmt.Errorf("-only %s: the database lacks %s (a build older than their migration), so there is none of it to wait for",
			work.Name, strings.Join(work.Needs, " or "))
	}
	if err := seedFinishOnly[f.only](ctx, db); err != nil {
		return err
	}
	if work.Name == "meaning_vectors" {
		if err := f.waitImageWork(ctx, db, owedIndexesWork); err != nil {
			return err
		}
	}
	f.lg.Printf("waiting for Dispatch's %s alone (-only): %s", work.Name, work.What)
	if err := f.waitWork(ctx, db, work); err != nil {
		return err
	}
	f.lg.Print("done")
	return nil
}

func bootWorkNamed(name string) (bootwork.Work, bool) {
	for _, work := range bootwork.Works {
		if work.Name == name {
			return work, true
		}
	}
	return bootwork.Work{}, false
}

func refusePausedMeaningVectorFill(ctx context.Context, db pgSession) error {
	var paused bool
	if err := db.QueryRow(ctx, sqlMeaningVectorFillPaused).Scan(&paused); err != nil {
		return fmt.Errorf("%s: %w", sqlMeaningVectorFillPaused, err)
	}
	if paused {
		return errors.New("the meaning vector fill is paused (meaning_vectors_fill.paused): the boot work reads it as settled " +
			"while the server builds no graph until an operator resumes it, so there is nothing to wait for")
	}
	return nil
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
