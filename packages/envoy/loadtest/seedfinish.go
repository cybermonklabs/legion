package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"maps"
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

// seedFinishPoll is how often seed-finish reads a count it waits on.
const seedFinishPoll = 2 * time.Second

// The embedding gate's own numbers. It waits on Dispatch's embed queue rather than on a count
// Postgres settles by itself, which is work of another order: the loop seed writes every issue,
// document, comment and ask in minutes, and the queue embeds them a batch of up to 96 texts at a
// time, paced by two thirds of the deployment's token quota
// (internal/dispatch/embed/azure.go:NewAzure).
const (
	// seedEmbedTimeout is the gate's default bound: eight hours, which is the loop seed's own
	// shape, not a round number. Its 334,536 comment rows and 891 proposals' documents are more
	// text than any step writes, and a deployment that embeds them at a thousand texts a minute
	// needs about six hours; the bound leaves room above that rather than failing a seed that is
	// still making progress.
	seedEmbedTimeout = 8 * time.Hour
	// seedEmbedPoll is how often the gate reads the coverage report. The report is one statement
	// over the searchable rows, so a read a few times a minute costs the deployment nothing
	// measurable, and a seed that finishes embedding is noticed within it.
	seedEmbedPoll = 15 * time.Second
	// seedEmbedLogEvery is how often the gate writes a progress line. Every poll of an
	// eight-hour wait would be 1,920 lines; the record file (-embed-progress) holds every poll,
	// so the log holds the first and one a quarter hour.
	seedEmbedLogEvery = 15 * time.Minute
)

// searchCoveragePath is Dispatch's report of what meaning search covers
// (internal/dispatch/api/route_api_v1_search_coverage+get.go). It takes a person, a cookie or a
// bearer, so the gate reads it with the deployment's agent bearer like every other call the
// harness makes.
const searchCoveragePath = "/api/v1/search/coverage"

// The queries seed-finish runs of its own; the boot work's reads are bootwork's. Each names the
// schema of every table it reads, for the reason loopIDsDDL gives (loopseed_write.go): a schema
// named as the database's login is shadows public for every unqualified name
// (dispatch://INFRA-988). Postgres resolves every table a statement names before it runs, so the
// existence check of a table a build older than its migration lacks is its own query.
const (
	sqlUnpublishedEvents = "select count(*) from public.events where published_at is null"
	sqlVacuumAnalyze     = "vacuum analyze"
	// seed-refs writes under idempotency keys, so Dispatch keeps one request_keys row per write.
	// They protect retries during the seed only. Left in the template, Dispatch's sweep of keys
	// older than a day would delete them inside the window of every step on a seed older than
	// that, and not on a younger one. A build older than migration 0137 has no such table.
	sqlRequestKeysTable = "select to_regclass('public.request_keys') is not null"
	sqlRequestKeysDel   = "delete from public.request_keys"
	sqlRequestKeysCount = "select count(*) from public.request_keys"
	// search_term_totals (migration 0139) holds each project's item count beside its term
	// statistics. The copy empties it as a cache, and the server's leased refresh
	// (api.RunSearchTermStatsRefresh) writes a row for every project at its first tick, at boot.
	// A related-item check that finds a project with no row rebuilds that project's statistics
	// itself and deletes the project's queue (ensureSearchTermStats, api/related_terms.go), which
	// production, holding every row, does not do. A build older than 0139 has no such table.
	sqlSearchTermTotalsTable = "select to_regclass('public.search_term_totals') is not null"
	sqlSearchTermTotalsOwed  = "select count(*) from public.projects p where not exists (select 1 from public.search_term_totals t where t.project_key = p.key)"
	// The boot work reads a paused meaning vector fill as settled (store.MeaningVectorWorkSettledIn),
	// since only an operator ends a pause, and the server builds no partition's graph while it
	// lasts.
	sqlMeaningVectorFillPaused = "select paused from public.meaning_vectors_fill where singleton"
)

// pgSession is what seed-finish uses of a Postgres connection; *pgx.Conn is one.
type pgSession interface {
	store.Queryer
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

// coverageReader is what the embedding gate reads meaning-search coverage through, as pgSession
// is what the waits above read Postgres through: a test fakes the reader rather than serving the
// report over HTTP.
type coverageReader interface {
	readCoverage(ctx context.Context) (model.SearchCoverage, error)
}

// dispatchCoverage reads the report over Dispatch's API with the harness's own client (api.go),
// so the gate sends the agent bearer and times a call out exactly as every other call does. A
// non-200 answer and a body that does not decode are both returned as errors: to the gate they
// are the same transient condition, a deployment that is not answering for now.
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

// seedFinisher runs the steps after `loadgen seed`, while Dispatch still runs: each wait polls its
// count every poll and fails once it has waited timeout; now and sleep are the clock it waits on.
// The embedding gate (waitEmbedded) keeps a bound of its own, embedTimeout, since it waits on
// hours of the embed queue's work rather than on a count Postgres settles in minutes; it reads
// coverage every embedPoll and writes one entry per poll to embedProgress. A nil coverage leaves
// that gate out, which is what a run given no deployment URL does. A non-empty only waits on that
// boot work entry alone (waitOnly) and on nothing else.
type seedFinisher struct {
	timeout, poll           time.Duration
	embedTimeout, embedPoll time.Duration
	coverage                coverageReader
	embedProgress           string
	only                    string
	now                     func() time.Time
	sleep                   func(context.Context, time.Duration) bool
	lg                      *log.Logger
}

// seedFinishFlags are seed-finish's own flags. Two of them carry a secret -- the Postgres URL
// with its password and the Dispatch agent bearer -- so each is read from a file, the way every
// credential of this package is, for the reason readCredentials gives (guard.go): the bearer from
// -token-file alone (tokenGiven stands where -token was), the URL from -pg-file or, with no
// password in it, from -pg.
type seedFinishFlags struct {
	pg, pgFile            string
	url, token, tokenFile string
	pgGiven               argvFlag
	tokenGiven            removedFlag
	timeout, embedTimeout time.Duration
	embedProgress         string
	only                  string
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
	fs.StringVar(&f.only, "only", "", "wait, bounded by -timeout, for this one boot work entry alone and do nothing else: meaning_vectors, the meaning-vector fill, partitions and graphs")
}

// resolve reads the credential files, judges every value and fills -embed-progress's default,
// before the first connection; fs is the flag set f is registered on and has parsed.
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
	// pgx.Connect's own refusal of a value it cannot parse can quote it, password included, so
	// such a value is refused here, as every other command of this package refuses it (parsePG).
	_, pgOK := parsePG(f.pg)
	_, onlyKnown := seedFinishOnly[f.only]
	switch {
	case f.pg == "":
		return fmt.Errorf("-pg or -pg-file is required")
	case !pgOK:
		return fmt.Errorf("-pg %s is not a Postgres URL", redactPG(f.pg))
	case f.only != "" && !onlyKnown:
		return fmt.Errorf("-only %q names no boot work seed-finish waits on alone; it takes %s",
			f.only, strings.Join(slices.Sorted(maps.Keys(seedFinishOnly)), ", "))
	case len(besideOnly) > 0:
		return fmt.Errorf("%s with -only: -only waits on no deployment, so it takes neither -url nor -embed-*", strings.Join(besideOnly, " and "))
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
	fs := newCommandFlagSet("seed-finish", "", "")
	var f seedFinishFlags
	f.register(fs)
	fs.Usage = func() {
		_, _ = fmt.Fprintln(fs.Output(), "usage: loadgen seed-finish (-pg <postgres url> | -pg-file <path>) [-timeout <duration>] [-url <dispatch url> -token-file <path> [-embed-timeout <duration>] [-embed-progress <path>] | -only meaning_vectors]")
		_, _ = fmt.Fprintln(fs.Output(), "In order, each wait bounded by -timeout: waits for the outbox to publish every seed event; for each boot fill,")
		_, _ = fmt.Fprintln(fs.Output(), "queue and debt the server owes on its own (its boot work: each fill of the records a migration left, the")
		_, _ = fmt.Fprintln(fs.Output(), "display tree and keyword fills, the search and meaning-vector indexes, and the queues and block-index debts")
		_, _ = fmt.Fprintln(fs.Output(), "its loops drain), in turn and then all of them at once (a meaning-vector fill paused for a backup, which only")
		_, _ = fmt.Fprintln(fs.Output(), "an operator resumes, owes nothing); and for every project's term statistics totals (search_term_totals). A")
		_, _ = fmt.Fprintln(fs.Output(), "build without a wait's tables skips that wait. With -url, it then waits for embeddings, bounded by")
		_, _ = fmt.Fprintln(fs.Output(), "-embed-timeout. It deletes the seed's idempotency keys (request_keys) when the build has them, vacuums the")
		_, _ = fmt.Fprintln(fs.Output(), "seeded database and installs the commit-time trigger.")
		_, _ = fmt.Fprintln(fs.Output(), "Use -embed-progress to write a progress record.")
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
	conn, err := pgx.Connect(ctx, f.pg)
	if err != nil {
		return fmt.Errorf("connect to -pg: %w", err)
	}
	defer conn.Close(context.Background())
	fin := seedFinisher{
		timeout: f.timeout, poll: seedFinishPoll,
		embedTimeout: f.embedTimeout, embedPoll: seedEmbedPoll, embedProgress: f.embedProgress,
		only:  f.only,
		now:   time.Now,
		sleep: func(ctx context.Context, d time.Duration) bool { return sleepUntil(ctx, time.Now().Add(d)) },
		lg:    newLogger("seed-finish"),
	}
	if f.url != "" {
		fin.coverage = dispatchCoverage{a: newAPI(f.url, f.token, 2)}
	}
	return fin.finish(ctx, conn)
}

// finish waits until the outbox has published every seed event, then until the server owes no boot
// work (waitBootWork): a seed that still owed a fill or a block-index debt would hand every step that
// work inside its window, and production in steady state owes none. Then it waits for every
// project's term statistics totals (waitSearchTermTotals). Then, with a deployment to read (-url),
// it waits until meaning search has embedded the seed (waitEmbedded). Then, when the build has
// request_keys, it deletes the seed's idempotency keys and checks that none is left; then it runs
// vacuum analyze and installs the commit-time trigger (commitTriggerSQL). The vacuum comes last so
// it reads the table the embed queue has finished writing, not one it is still filling. With
// f.only, it waits on that one boot work entry instead (waitOnly).
func (f seedFinisher) finish(ctx context.Context, db pgSession) error {
	if f.only != "" {
		return f.waitOnly(ctx, db)
	}
	f.lg.Print("waiting for the outbox to publish every seed event")
	if err := f.waitZero(ctx, db, sqlUnpublishedEvents, "the outbox still holds %d unpublished events"); err != nil {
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

// waitZero reads the count query until it is 0. Once it has waited f.timeout and the count is
// still above 0, it fails with pending (a format of that count) and how long it waited.
func (f seedFinisher) waitZero(ctx context.Context, db pgSession, query, pending string) error {
	return f.waitOwed(ctx, func(ctx context.Context) (int64, error) {
		var n int64
		if err := db.QueryRow(ctx, query).Scan(&n); err != nil {
			return 0, fmt.Errorf("%s: %w", query, err)
		}
		return n, nil
	}, func(n int64) string { return fmt.Sprintf(pending, n) })
}

// waitOwed reads owed every f.poll until it reads 0. Once it has waited f.timeout and owed still
// reads more, it fails with refusal of that count and how long it waited.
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

// waitBootWork waits until the server owes none of its boot work (bootwork.Works): each Work in
// turn, each bounded by f.timeout as every wait on a Postgres count is, refusing with the Work and
// how much of it is owed; then all of them at one read, since a Work that read settled in its turn
// can be owed again by the work of one after it. A build older than a Work's migration owes none
// of it.
func (f seedFinisher) waitBootWork(ctx context.Context, db pgSession) error {
	for _, work := range bootwork.Works {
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
	return f.waitOwed(ctx, func(ctx context.Context) (int64, error) {
		var err error
		owed, err = bootwork.Owed(ctx, db)
		return int64(len(owed)), err
	}, func(int64) string {
		return fmt.Sprintf("Dispatch owes its boot work again after each part of it settled: %v", owed)
	})
}

// waitWork waits until the database owes none of work, bounded by f.timeout, refusing with the Work
// and how much of it is owed.
func (f seedFinisher) waitWork(ctx context.Context, db pgSession, work bootwork.Work) error {
	return f.waitOwed(ctx, func(ctx context.Context) (int64, error) { return work.Owed(ctx, db) }, func(n int64) string {
		return fmt.Sprintf("Dispatch still owes %s, %s", bootwork.Debt{Name: work.Name, Count: n}, work.What)
	})
}

// seedFinishOnly is each boot work entry -only takes, by its bootwork.Works name, with the
// refusal of a database on which that entry reads settled while the server makes none of it: a
// wait on the entry alone there would end at once with nothing made.
var seedFinishOnly = map[string]func(context.Context, pgSession) error{
	"meaning_vectors": refusePausedMeaningVectorFill,
}

// waitOnly waits on the boot work entry f.only names, alone. A server run only so that its loops
// do that work, as one with NATS disabled is, never publishes its outbox, so the outbox wait would
// never end, and the other waits and steps of finish are no part of that work. A build without the
// entry's tables reads as owing none of it, so it is refused rather than passed, as is the state
// the entry's own refusal names (seedFinishOnly).
func (f seedFinisher) waitOnly(ctx context.Context, db pgSession) error {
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

// waitSearchTermTotals waits until every project holds its term statistics totals row
// (sqlSearchTermTotalsOwed), which the running server's leased refresh writes. A build older than
// migration 0139 has no such table and nothing to wait for.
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

// seconds is d as whole seconds, "900 s".
func seconds(d time.Duration) string { return fmt.Sprintf("%.0f s", d.Seconds()) }

// coverageRecord is what the embedding gate writes beside the seed's other outputs
// (-embed-progress): the embedder it waited on, one entry per poll, and how the wait ended, so a
// seed that waited hours can be read afterwards without the log. WaitedSeconds is the whole wait,
// TimeoutSeconds the bound it was given and PollSeconds how often it read.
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

// coveragePoll is one read of the coverage report: when it was read and the body's total counts
// (model.SearchCoverageCounts: items, current, lacking, failed and how long the oldest lacking
// item has waited). A poll Dispatch did not answer, or answered with a body that does not
// decode, carries Error and no counts at all, since it saw none.
type coveragePoll struct {
	At    time.Time                   `json:"at"`
	Total *model.SearchCoverageCounts `json:"total"`
	Error string                      `json:"error,omitempty"`
}

// waitEmbedded waits until meaning search covers the seed: every kind the coverage report counts
// (issue, document, comment, ask, message) lacks no vector. The seed writes rows far faster than
// the embed queue embeds them, so a step started the moment the seed ends would measure a
// deployment still embedding its own fixture, and a meaning search over it would rank a fraction
// of the records; the gate makes the end of the seed the point where the database is what a step
// is meant to run against.
//
// It refuses rather than waits wherever waiting cannot help. A deployment with no embedder
// answers identity, place and model as null and never embeds anything
// (internal/dispatch/model/model.go:397-407), so that is refused at the first poll rather than
// eight hours later. A kind with rows the queue gave up on (failed) is refused as soon as it is
// read, since those rows do not clear by themselves. A poll Dispatch does not answer, or answers
// with a body that does not decode, is neither: a deployment restarting under the seed is
// expected, so the gate logs it and reads again until the bound.
//
// What it demands of the database before it reports coverage at all is one issue. "Every kind
// lacks no vector" is true of a database that holds nothing, so over an empty one the gate used
// to log "meaning search covers the seed: 0 items current" and let the seed finish 0: coverage
// of nothing read as coverage of the seed (dispatch://INFRA-988). The gate is the only step of
// seed-finish that reads the deployment -url names rather than the database -pg names, so it is
// the only check that can catch a seed written to one database while -url reads another, and a
// judge that passes when it read nothing catches nothing. One issue is the demand because every
// seed this gate runs after writes issues and because the gate runs after the seed, so the rows
// are already written when the first poll reads: a report that counts none is reading another
// database, not an earlier moment of this one, and waiting cannot turn it into the seeded one.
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
		// The first poll is always logged, and one more every seedEmbedLogEvery after it.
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

// coverageKind is one kind the coverage report counts, under the name the report gives it, so a
// refusal names what the operator reads in the body.
type coverageKind struct {
	name   string
	counts model.SearchCoverageCounts
}

// coverageKinds is every kind of a coverage body, in the order model.SearchCoverageKinds declares
// them. Since INFRA-370 (migration 20261102233625_block_embedding_windows) a vector covers a
// window of neighbouring blocks rather than an item's whole text, so what the gate waits on are
// the window kinds: an issue, and a window of a document's, a comment's or a message's blocks,
// or of an ask's parts.
func coverageKinds(kinds model.SearchCoverageKinds) []coverageKind {
	return []coverageKind{
		{"issue", kinds.Issue}, {"document_block", kinds.DocumentBlock},
		{"comment_block", kinds.CommentBlock}, {"message_block", kinds.MessageBlock},
		{"ask_part", kinds.AskPart},
	}
}

// coverageFailed names each kind holding rows the queue gave up on, with how many, "issue 4,
// comment 1"; empty when no kind holds any.
func coverageFailed(kinds model.SearchCoverageKinds) string {
	var named []string
	for _, kind := range coverageKinds(kinds) {
		if kind.counts.Failed > 0 {
			named = append(named, fmt.Sprintf("%s %d", kind.name, kind.counts.Failed))
		}
	}
	return strings.Join(named, ", ")
}

// coverageLacking names each kind still waiting for vectors, with how many and how long its
// oldest has waited, "issue 12 (oldest 900 s)"; empty when every kind is covered, which is what
// the gate waits for.
func coverageLacking(kinds model.SearchCoverageKinds) string {
	var named []string
	for _, kind := range coverageKinds(kinds) {
		if kind.counts.Lacking > 0 {
			named = append(named, fmt.Sprintf("%s %d (oldest %s)", kind.name, kind.counts.Lacking, oldestLacking(kind.counts.OldestLackingSeconds)))
		}
	}
	return strings.Join(named, ", ")
}

// oldestLacking is how long the longest-waiting lacking item has waited, as a line of the gate's
// says it; the report answers null when nothing lacks, which reads "unknown" here.
func oldestLacking(waited *int64) string {
	if waited == nil {
		return "unknown"
	}
	return fmt.Sprintf("%d s", *waited)
}
