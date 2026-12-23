// Package store owns Dispatch's Postgres connection and schema migrations.
package store

import (
	"cmp"
	"context"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"math"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/retry"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/pgdsn"
	"github.com/sjawhar/envoy/poolguard"
)

// Store is the shared Dispatch database handle.
type Store struct {
	Pool *Pool
	// TextVersionsReachMargin is the margin TextVersionsReach computes the keyword table's reach
	// with (ComputeTextVersionsReach). Zero, as Open leaves it, is 1 s (textVersionsReachMargin);
	// no deployment sets it. A test sets a shorter one, on its store and on the fill it compares
	// that store's reach with, so its waits on the database's clock pass the margin sooner.
	TextVersionsReachMargin time.Duration
	// IssueSessionsFillRows is how many rows of events one batch of FillIssueSessions reads. Zero,
	// as Open leaves it and as production runs, is IssueSessionsFillBatch (5,000). A test sets a
	// smaller value so a small fixture spans several batches.
	IssueSessionsFillRows int
	// CursorFillBatchSize lets a test span several cursor-fill batches with a small fixture.
	// Set it before starting the fills. Zero keeps each fill's production limit.
	CursorFillBatchSize int
	// afterNonTransactionalStatement runs on the connection a marked migration was applied on,
	// once its statement has returned and before its version is recorded, and its error fails
	// that migration. Only a test sets it: the runner closes that connection before Migrate
	// returns, so this is the one place the session that applied the statement can be asked
	// whether it held a transaction around it. A marked build the step records as owed runs no
	// statement, and no hook. The background job runs it too, on its session, once each owed
	// build it built has returned (BuildOwedIndexes), its error a retry of that index. Nil, as
	// Open leaves it, runs nothing.
	afterNonTransactionalStatement func(ctx context.Context, conn *pgx.Conn) error
	// afterRunKey runs once a migration run holds MigrationRunLockKey, before any of its
	// migrations applies, and its error fails the run. Only a test sets it, to hold two runs
	// until each holds the key; nil, as Open leaves it, runs nothing.
	afterRunKey func(ctx context.Context) error
	// beforeBaseline runs once a run's preparation read the version table empty and planned a
	// baseline, before the runner takes the migration key to read the table again and run it
	// (executeBaselineWith), and its error fails the run. Only a test sets it, to hold a boot there
	// while another records a version. Nil, as Open leaves it, runs nothing.
	beforeBaseline func(ctx context.Context) error
	// inBaseline runs inside the baseline's transaction once its statements and records are
	// written, before the commit, while the boot holds the migration key (executeBaselineWith),
	// and its error rolls the baseline back. Only a test sets it, to hold a boot there while
	// another boot waits for the key. Nil, as Open leaves it, runs nothing.
	inBaseline func(ctx context.Context) error
	// retirementHooks are the test hooks RetireIndexes runs (retirementHooks says when). Only a test
	// sets them; the zero value, as Open leaves it, runs nothing.
	retirementHooks retirementHooks
	// locking is the store's lock discipline. A migration run uses its ForRun copy, sharing one
	// retry budget and attempt cut across its steps. Timeout bounds transactional lock waits,
	// closeAndDrop and the search index watch's pool wait; IndexBuildTimeout bounds concurrent
	// index build and drop lock waits. RetryBudget bounds time spent in timed-out attempts and
	// pauses. Deadline bounds holder diagnosis and the restore of build or drop session settings.
	// Clock drives the runner's timers, watch, diagnosis and build settings restore, the
	// advisory-key polling, the search index watch's pool wait, the step's index build budget and
	// its timer, and the fill timers. closeAndDrop
	// instead uses the wall clock. A store returned by Open uses pgmigrate's zero Locking:
	// LockTimeout, IndexBuildLockTimeout, retries within LockTimeoutRetryBudget and the real clock.
	// Only a test changes the bounds or runs the
	// timers on a clocktest.Fake that it moves past the timer it waits out, so how long the machine
	// takes decides nothing.
	locking pgmigrate.Locking
	// largeTableBytes is the bound WithLargeTableBytes gave Open; zero, as Open leaves it without
	// that option and as in a Store literal, reads as LargeTableBytes (Store.LargeTableBytes).
	largeTableBytes int64
	// budget is the one budget of each migration run's marked builds of tables at or below the
	// store's bound: SmallIndexBuildBudget under WithIndexBuildBudget. Zero, as Open leaves it
	// without that option and as in a Store literal, builds each of them in the step with no
	// budget. A store test sets a shorter one.
	budget time.Duration
	// noLongerOwed is the names WithNoLongerOwedIndexes adds to NoLongerOwedIndexes for this store;
	// nil, as Open leaves it without that option and as in a Store literal, adds none.
	noLongerOwed []string
	// markedBuildBytes reads the size the step compares with the bound for a marked build's table
	// (applyMarkedBuild). Nil, as Open leaves it and as in a Store literal, keeps tableSize's. A store
	// test that applies a set to a database of a few rows sets one that answers a size above the
	// bound for the tables it counts as large, so the step records their builds as owed.
	markedBuildBytes func(ctx context.Context, q pgmigrate.Querier, table string) (int64, error)
	// statementCheck judges each top-level statement the runner applies (statementCheck). Nil, as
	// Open leaves it and as in a Store literal, applies each migration's text in one execution.
	statementCheck statementCheck
	// migrations is the set Migrate and MigrateThrough apply (migrationSet): the embedded set joined
	// by WithExtraMigrations' files, which Open loaded once for the store (extendedMigrations). Nil,
	// as Open leaves it without that option and as in a Store literal, is the embedded set
	// (embeddedMigrations). Nothing writes to the slice or to its elements' fields, as
	// embeddedMigrations says of that set.
	migrations []pgmigrate.Migration
	// owable is the store's owable set (OwableIndexes), read from its set once.
	owable struct {
		once    sync.Once
		indexes []OwableIndex
		err     error
	}
	// superseded is the store's list of migrations its runner records without running and its guard
	// never judges. Nil, as Open leaves it and as in a Store literal, is SupersededMigrations(); a
	// store test sets a list of its own, an empty one included.
	superseded []SupersededMigration
	// admitted is the store's list of landed texts its guard admits as written (admittedTexts). Nil,
	// as Open leaves it without WithAdmittedTexts and as in a Store literal, is AdmittedAnySize; a
	// store test, or a tool through WithAdmittedTexts, sets a list of its own, an empty one included.
	admitted pgmigrate.AdmittedTexts
	// owedIndexBuildTimeout is the lock bound of the background job's builds (BuildOwedIndexes).
	// Zero, as Open leaves it and as in a Store literal, is owedIndexBuildLockTimeout. A store test
	// sets a shorter one.
	owedIndexBuildTimeout time.Duration
	// owedIndexDropTimeout is the lock bound of the background job's drops of an owed index's
	// INVALID index. Zero, as Open leaves it and as in a Store literal, is
	// pgmigrate.IndexBuildLockTimeout, as RetireIndexes' drops have. A store test sets a shorter one.
	owedIndexDropTimeout time.Duration
	// afterOwedBuildFailure runs once a build of BuildOwedIndexes has failed for good, before the
	// drop of the INVALID index it left, with the index's schema and name. Only a test sets it, to
	// start another session's build of the table there; nil, as Open leaves it, runs nothing.
	afterOwedBuildFailure func(ctx context.Context, index string)
}

// clk is the clock of lockMigrations' pause between two tries of the migration key, of the search
// index build's lock watch's wait for a connection of the shared pool (searchIndexWatchConn), of
// the held time a search items fill batch answers (fillSearchItemsBatch) and of the issue_sessions
// fill's retry pause after a batch's nowait lock failed (fillIssueSessionsBatch), of the step's
// index build budget, its spending and its timer (buildUnderBudget), and of no other timer of the
// store: the Clock of locking, the clock a test set, or clock.Real where none is set, as in every
// Store Open returns. pgmigrate reads the same field itself for the runner's own timers, a nil
// Clock as clock.Real() too (locking's doc lists them).
func (s *Store) clk() clock.Clock {
	if s.locking.Clock == nil {
		return clock.Real()
	}
	return s.locking.Clock
}

// lockTimeout is the bound the store gives each wait of its own that pgmigrate's lock discipline
// bounds for the runner: the close of a connection whose session state is unknown (closeAndDrop),
// the search index build's wait for a connection of the shared pool for its lock watch
// (searchIndexWatchConn), the read and the close that end an outlived build
// (logOutlivedBuildEnd, buildOutlivingContext), and the unlock and the close of the migration run
// key's connection and the budget's cancel on it (freeRunKey, closeRunKey, armBudgetTimer). It is
// the Timeout of locking, the one a test set, or pgmigrate.LockTimeout where none is set, as in
// every Store Open returns, which is every deployment.
func (s *Store) lockTimeout() time.Duration {
	return cmp.Or(s.locking.Timeout, pgmigrate.LockTimeout)
}

// Every file in migrations, so the store's tests judge each one with pgmigrate.Load
// (TestTheEmbeddedMigrationsPassEveryCheckLoadMakes) and a start reads each one with
// pgmigrate.LoadBuilt; pgmigratetest.CheckEmbedsEveryFile states why the pattern is all:migrations
// and holds the tree to it.
//
//go:embed all:migrations
var migrationFiles embed.FS

// EmbeddedVersions reads this build's forward migrations in version order.
func EmbeddedVersions() ([]pgmigrate.Migration, error) {
	return pgmigrate.LoadBuilt(migrationFiles, "migrations")
}

// poolSizeParam is the connection-string parameter Open refuses. Dispatch chooses the pool
// ceiling from production's sizes or a test budget, not the connection string. Silently
// ignoring a connection string's pool size would leave the operator tuning a number nobody
// reads.
//
// The other pool parameters are not refused because they are not ignored: the shared pool
// keeps whatever minimums the connection string sets, and every separate pool resets both
// minimums to zero (Pool.openSeparateLocked).
const poolSizeParam = "pool_max_conns"

// DSNSetting names the setting Dispatch's DSN comes from, as the store's refusals name it (pgdsn).
const DSNSetting = "DATABASE_URL"

// OpenOption configures the store Open returns: its database pools, and the migrations its runner
// applies and how it builds their indexes.
type OpenOption func(*openOptions)

type openOptions struct {
	budget             int
	hasBudget          bool
	maxConnIdleTime    time.Duration
	hasMaxConnIdleTime bool
	largeTableBytes    int64
	hasLargeTableBytes bool
	extraMigrations    fs.FS
	indexBuildBudget   time.Duration
	noLongerOwed       []string
	admitted           pgmigrate.AdmittedTexts
}

// WithPoolBudget scales the pools Open creates so a test process opens no more than budget
// connections to Postgres in all (ScaledPoolSizes), so the Dispatch processes a test suite starts
// fit a test server too small for production's sizes. cmd/dispatch passes it only under
// DISPATCH_TEST_HOOKS=1 with DISPATCH_TEST_POOL_BUDGET set, which no deployment sets. A budget
// below MinBudget is refused.
func WithPoolBudget(budget int) OpenOption {
	return func(options *openOptions) {
		options.budget = budget
		options.hasBudget = true
	}
}

// WithMaxConnIdleTime retires idle connections in Open's shared pool and every pool copied from
// its configuration (Pool.separate, Pool.healthPool and Pool.Config) after idle, and sets their
// HealthCheckPeriod to max(idle/5, time.Second). cmd/dispatch passes it only under
// DISPATCH_TEST_HOOKS=1 with DISPATCH_TEST_POOL_IDLE set, which no deployment sets. A non-positive
// duration is refused.
func WithMaxConnIdleTime(idle time.Duration) OpenOption {
	return func(options *openOptions) {
		options.maxConnIdleTime = idle
		options.hasMaxConnIdleTime = true
	}
}

// WithAdmittedTexts gives the store's guard texts as its list of landed texts in place of
// AdmittedAnySize: a tool's or a test's own list, such as the crafted sets the baseline command's
// tests replay, whose texts a guard of this release would refuse. A nil list keeps
// AdmittedAnySize; no deployment passes one.
func WithAdmittedTexts(texts pgmigrate.AdmittedTexts) OpenOption {
	return func(options *openOptions) {
		options.admitted = texts
	}
}

// Open connects to databaseURL and verifies the database is reachable. The pool's size is
// sharedPoolSize: how many connections Dispatch may hold is a property of Dispatch, not of the
// string that names its database, unless WithPoolBudget scales a test process's pools. Its pool is
// PoolConfig's, so every connection it opens scans timestamptz in UTC and carries sessionSettings,
// as every connection opened from Pool.Config does; each also adds each statement and each wait
// for a connection a request makes to that request's access-log line (requestTimer), and gives
// back a large statement's encoded arguments when it returns to its pool (argumentReleaser). The
// pools Pool.separate copies from its configuration do all four, and inherit MaxConnIdleTime and
// HealthCheckPeriod when WithMaxConnIdleTime sets them. A URL holding an "@" after its user part,
// where a password holding an "@" or a "/" leaves part of itself, is refused by DSNSetting alone
// before anything connects (pgdsn.Refusal), and every failure to parse, open or reach the database
// is named without the URL's password (pgdsn.ConnectError, which PoolConfig's and ConnConfig's
// parse answers too), since Dispatch logs it. A large-table bound that is not positive
// (WithLargeTableBytes) and extra migrations the store's set cannot hold (WithExtraMigrations) are
// refused before anything connects too.
func Open(ctx context.Context, databaseURL string, opts ...OpenOption) (*Store, error) {
	var options openOptions
	for _, opt := range opts {
		if opt != nil {
			opt(&options)
		}
	}
	sizes := productionPoolSizes
	if options.hasBudget {
		var err error
		sizes, err = ScaledPoolSizes(options.budget)
		if err != nil {
			return nil, err
		}
	}
	if options.hasMaxConnIdleTime && options.maxConnIdleTime <= 0 {
		return nil, fmt.Errorf("max connection idle time %v (expected a positive Go duration)", options.maxConnIdleTime)
	}
	if options.hasLargeTableBytes && options.largeTableBytes <= 0 {
		return nil, fmt.Errorf("store.WithLargeTableBytes(%d): the large-table bound is a positive count of bytes", options.largeTableBytes)
	}
	var migrations []pgmigrate.Migration
	if options.extraMigrations != nil {
		var err error
		if migrations, err = extendedMigrations(options.extraMigrations); err != nil {
			return nil, fmt.Errorf("the extra migrations refused: %w", err)
		}
	}
	s, err := open(ctx, databaseURL, sizes, options.maxConnIdleTime)
	if err != nil {
		return nil, err
	}
	s.largeTableBytes = options.largeTableBytes
	s.budget = options.indexBuildBudget
	s.noLongerOwed = options.noLongerOwed
	s.admitted = options.admitted
	s.migrations = migrations
	return s, nil
}

// open is Open with each pool PoolSizes names at sizes and, when maxConnIdleTime is positive,
// idle retirement applied before the shared pool is created.
func open(ctx context.Context, databaseURL string, sizes PoolSizes, maxConnIdleTime time.Duration) (*Store, error) {
	if err := pgdsn.Refusal(DSNSetting, databaseURL); err != nil {
		return nil, err
	}
	declared, err := declaresPoolSize(databaseURL)
	if err != nil {
		return nil, err
	}
	if declared {
		return nil, fmt.Errorf(
			"DATABASE_URL sets %s, which Dispatch does not honour: the selected pool ceiling is %d. Remove the parameter",
			poolSizeParam, sizes.Shared)
	}
	config, err := PoolConfig(databaseURL)
	if err != nil {
		return nil, err
	}
	config.MaxConns = sizes.Shared
	if maxConnIdleTime > 0 {
		config.MaxConnIdleTime = maxConnIdleTime
		config.HealthCheckPeriod = max(maxConnIdleTime/5, time.Second)
	}
	config.ConnConfig.Tracer = withArgumentRelease(withRequestTime(config.ConnConfig.Tracer))
	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		return nil, pgdsn.ConnectError(DSNSetting, databaseURL, err)
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, pgdsn.ConnectError(DSNSetting, databaseURL, err)
	}
	return &Store{Pool: &Pool{pool: pool, sizes: sizes}}, nil
}

// sessionSettings are the server settings every connection Dispatch opens on its database sends in
// its startup message (applySessionSettings): every pool PoolConfig configures, Open's shared pool
// among them, and so every pool Pool.separate copies from its configuration and every connection
// opened from Pool.Config (the server process registry's pool, the migration runner's lock watch,
// the test helpers' pools), and every connection opened from ConnConfig (CheckVersions,
// the measurements of benchtime, the reads of horizontest.Dialed). Sent at startup, a setting is
// the session's default rather than a SET: `discard all` (pgmigrate.ResetSession) and `reset all`
// keep it, and it replaces whatever the connection string sets for the same name.
//
// jit = off. A server built with LLVM JIT (pg_jit_available(); the official postgres image and the
// pgdg packages are) compiles a statement, again at each execution, when the planner's estimate of
// its cost passes jit_above_cost (100,000 by default), and inlines and optimizes the code as well
// past jit_inline_above_cost and jit_optimize_above_cost (500,000). That pays off for a long
// analytic scan. Dispatch's statements read a few rows through indexes, but the planner prices
// some of them far above what they read: a recursive walk is estimated at many times its rows, and
// each arm of a union adds its estimate. Such a statement passes the thresholds and spends every
// execution compiling a plan that then runs in milliseconds. On a test server with JIT, the pull
// request attribution pass's statement (delivery's attribution.go) compiled about 380 functions at
// each execution and took 0.13 to 0.28 s with its expressions compiled, 2.8 to 5 s inlined and
// optimized as well; the thread read in api/messages.go spent 780 ms compiling and 3 ms running on
// production's own data. A statement that does read widely sets its own plan settings in its
// transaction (embedqueue's coverageSettings).
var sessionSettings = map[string]string{"jit": "off"}

func applySessionSettings(config *pgx.ConnConfig) {
	for name, value := range sessionSettings {
		config.RuntimeParams[name] = value
	}
}

// PoolConfig is the configuration of a pool on the Dispatch database databaseURL names, as Open
// builds its own before it sizes it: every connection scans timestamptz in UTC
// (scanTimestampsInUTC) and carries sessionSettings. A pool of a size or shape of its own, such as
// a test's pool of one connection, starts from it, or from Pool.Config, never from the bare URL.
func PoolConfig(databaseURL string) (*pgxpool.Config, error) {
	config, err := pgxpool.ParseConfig(databaseURL)
	if err != nil {
		return nil, pgdsn.ConnectError(DSNSetting, databaseURL, err)
	}
	config.AfterConnect = scanTimestampsInUTC
	applySessionSettings(config.ConnConfig)
	return config, nil
}

// ConnConfig is the configuration of one connection of its own on the Dispatch database
// databaseURL names, carrying sessionSettings as every connection of a PoolConfig pool does: for a
// connection that is not opened from a Store's Pool.Config, as CheckVersions' is.
func ConnConfig(databaseURL string) (*pgx.ConnConfig, error) {
	config, err := pgx.ParseConfig(databaseURL)
	if err != nil {
		return nil, pgdsn.ConnectError(DSNSetting, databaseURL, err)
	}
	applySessionSettings(config)
	return config, nil
}

// scanTimestampsInUTC makes every timestamptz a connection scans come back in UTC, whatever zone
// the host runs in. pgx builds a scanned timestamptz with time.Unix, which carries time.Local,
// and time.Time marshals JSON in the zone it carries - so one instant left Dispatch as
// "2026-10-02T00:00:01.12Z" from a UTC host and "2026-10-01T17:00:01.12-07:00" from a Pacific
// one, and every reader that compares a timestamp as a string (the dashboard's read-through
// mark, a client ordering replies written in the same second) read two different servers. Only
// the zone the value carries changes; the instant does not. The connection's own session
// timezone is Postgres's and is untouched, so what a timestamptz is compared with and stored as
// is unchanged too.
//
// Registered per connection rather than in pgtype's default map, which is shared with every
// other pgx user in the process, and for the array and range types over timestamptz as well:
// each holds the element type as it was registered when the map was built, so re-registering the
// element alone would leave a timestamptz[] scanning in the host's zone.
func scanTimestampsInUTC(_ context.Context, conn *pgx.Conn) error {
	types := conn.TypeMap()
	timestamptz := &pgtype.Type{
		Name: "timestamptz", OID: pgtype.TimestamptzOID,
		Codec: &pgtype.TimestamptzCodec{ScanLocation: time.UTC},
	}
	tstzrange := &pgtype.Type{
		Name: "tstzrange", OID: pgtype.TstzrangeOID, Codec: &pgtype.RangeCodec{ElementType: timestamptz},
	}
	types.RegisterTypes([]*pgtype.Type{
		timestamptz,
		tstzrange,
		{Name: "_timestamptz", OID: pgtype.TimestamptzArrayOID, Codec: &pgtype.ArrayCodec{ElementType: timestamptz}},
		{Name: "_tstzrange", OID: pgtype.TstzrangeArrayOID, Codec: &pgtype.ArrayCodec{ElementType: tstzrange}},
		{Name: "tstzmultirange", OID: pgtype.TstzmultirangeOID, Codec: &pgtype.MultirangeCodec{ElementType: tstzrange}},
	})
	return nil
}

// declaresPoolSize reports whether databaseURL carries poolSizeParam. It asks pgx.ParseConfig
// rather than pgxpool.ParseConfig or the raw string. pgxpool is the layer that consumes the
// parameter - it folds it into MaxConns and deletes it from RuntimeParams - so its parse
// cannot answer the question, while the layer underneath it leaves the parameter there.
// Scanning the string instead would answer a different question: keyword/value values may be
// quoted or backslash-escaped and may contain the parameter's own name, and a keyword may be
// separated from its "=" by whitespace, so a scanner refuses valid passwords and misses
// "pool_max_conns = 4", which pgx honours.
func declaresPoolSize(databaseURL string) (bool, error) {
	config, err := pgx.ParseConfig(databaseURL)
	if err != nil {
		return false, pgdsn.ConnectError(DSNSetting, databaseURL, err)
	}
	_, declared := config.RuntimeParams[poolSizeParam]
	return declared, nil
}

// Migrate applies the store's migrations in version order. Unmarked files commit with their
// version record in one transaction; concurrent builds and drops run outside a transaction
// and keep their advisory key until their version is recorded. The optional covering indexes
// use deferredIndexKey; the other migrations use migrationLockKey. Every wait for a key polls,
// for the reason lockMigrations gives. It refuses a set pgmigrate.LoadBuilt refuses before
// touching the database, refuses a connection whose migrations would be created in a schema other
// than public before creating or changing schema_migrations (refuseAnotherSchema), refuses a
// database whose schema_migrations records a version under another file's identity before applying
// anything (prepareVersionTable). The store's lock discipline (locking) bounds each transactional
// migration's lock waits by pgmigrate.LockTimeout, and concurrent builds, drops and leftover
// drops by pgmigrate.IndexBuildLockTimeout, except the optional CREATE statements, which wait
// without a lock timeout. A marked migration
// whose statement is not one idempotent concurrent index build or drop is refused at its turn,
// after the pending migrations before it have been applied (pgmigrate.LoadBuilt says why the
// start reads the set that way).
//
// It applies the store's set (migrationSet): the embedded set, which it loads and checks once per
// process (embeddedMigrations), joined in a store opened with WithExtraMigrations by that option's
// files, which Open loaded once for the store. Every later call of it, or of MigrateThrough,
// applies the set that load read, or refuses with the error that load gave. The files are fixed in
// the binary, so a second load would read the same set, and a process that runs many database
// subcommands, as cmd/dispatch's tests do, would otherwise read, hash and check every file again
// at each, about 100 ms of each run on a database that owes no migration.
func (s *Store) Migrate(ctx context.Context) error {
	return s.migrateSet(ctx, s.migrationSet, math.MaxInt)
}

// MigrateForServing checks every recorded version but leaves optional indexes
// to MigrateDeferredIndexes once the HTTP server is ready.
func (s *Store) MigrateForServing(ctx context.Context) error {
	migrations, err := s.loadSet(s.migrationSet)
	if err != nil {
		return err
	}
	return s.applyPending(ctx, migrations, func(version int) bool { return !deferredIndexVersion(version) })
}

// MigrateDeferredIndexes applies independent index migrations after startup.
// A failed index stays pending and does not prevent a later index from building.
// It first reads the version table without the migration key and returns when no deferred
// index is pending, so a serving process takes that key only while one is: a process frozen
// while it holds the key would hold every other server's boot behind it.
func (s *Store) MigrateDeferredIndexes(ctx context.Context) error {
	migrations, err := s.loadSet(s.migrationSet)
	if err != nil {
		return err
	}
	rows, err := pgmigrate.ReadRecorded(ctx, s.Pool, versionTable)
	if err != nil {
		return err
	}
	pending := slices.ContainsFunc(migrations, func(m pgmigrate.Migration) bool {
		return deferredIndexVersion(m.Version) && !slices.ContainsFunc(rows, func(r pgmigrate.Recorded) bool { return r.Version == m.Version })
	})
	if !pending {
		return nil
	}
	recorded, err := s.prepareVersionTable(ctx, migrations)
	if err != nil {
		return err
	}
	var failures []error
	for _, migration := range migrations {
		if err := ctx.Err(); err != nil {
			return errors.Join(append(failures, err)...)
		}
		if !deferredIndexVersion(migration.Version) || recorded[migration.Version] {
			continue
		}
		if err := s.applyMigrationWith(ctx, s.locking.ForRun(), migrations, migration); err != nil {
			failures = append(failures, fmt.Errorf("apply migration %d: %w", migration.Version, err))
			if ctx.Err() != nil {
				break
			}
			slog.ErrorContext(ctx, "dispatch: deferred index migration failed", "migration", migration.Name, "error", err)
		}
	}
	return errors.Join(failures...)
}

// deferredIndexVersion is whether version is an optional index migration: one concurrent build no
// read needs to answer, so a step-off boot serves before it (MigrateForServing) and builds it in
// the background (MigrateDeferredIndexes), where a build at boot would hold startup behind every
// older snapshot. Besides the thread and tree-walk indexes, they are the build announcer's indexes
// of unpublished announcements (20261222175303) and of heartbeats (20261222175310) and the task
// progress loop's index of stamps by rule (20261222175305), whose reads answer the same without
// them.
func deferredIndexVersion(version int) bool {
	switch version {
	case 20261221100612, 20261221120305, 20261221211037,
		20261222175303, 20261222175305, 20261222175310:
		return true
	}
	return false
}

// "INBOXIDX" serializes optional builds among runners that defer these versions
// without blocking another server's schema preparation.
const deferredIndexKey int64 = 0x494e424f58494458

// MigrateThrough is Migrate for the migrations of the store's set numbered version or below alone:
// it leaves the schema a release whose newest migration is version leaves, and a later Migrate
// applies the rest, as the next release's boot does over that deployment. It refuses a version no
// migration of the set carries, which names no release. Tests read a store as an earlier release
// left it through it (cmd/dispatch's supertag node tests).
func (s *Store) MigrateThrough(ctx context.Context, version int) error {
	return s.migrateSet(ctx, s.migrationSet, version)
}

// MigrateSet is Migrate over set, a directory laid out as the embedded one (its files under
// migrations/), in place of the embedded set. Tests leave a store as a release whose migrations
// differ from this tree's left it through it, and a later Migrate applies this tree's set over it,
// as the next release's boot does over that deployment (storetest's OpenAtSendRequestKeyColumn,
// OpenAtQuestionMapRevisionsPending and OpenAtQuestionMapRevisionsFirstText).
func (s *Store) MigrateSet(ctx context.Context, set fs.FS) error {
	return s.migrate(ctx, set)
}

// MigrateSetWithAppliedTexts is MigrateSet with the applied-text checksums the source runner
// records, by version. The baseline proof supplies them from that runner's pinned build, rather
// than applying this build's earlier-text policy to historical files. Each checksum must be the
// retained file's own or one it names in a replaces line; a refused map touches no database.
func (s *Store) MigrateSetWithAppliedTexts(ctx context.Context, set fs.FS, applied map[int]string) error {
	return s.migrateSet(ctx, func() ([]pgmigrate.Migration, error) {
		migrations, err := pgmigrate.LoadBuilt(set, "migrations")
		if err != nil {
			return nil, err
		}
		if err := pgmigrate.RecordEarlierTexts(migrations, pgmigrate.EarlierTexts{Versions: applied}); err != nil {
			return nil, err
		}
		return migrations, nil
	}, math.MaxInt)
}

// Migrations is the embedded directory Migrate applies, its files under migrations/, for a test
// that builds such a set from it (MigrateSet).
func Migrations() fs.FS {
	return migrationFiles
}

// embeddedMigrations answers the embedded set as pgmigrate.LoadBuilt reads it, with the earlier
// text each edited file records as applied (earlierTexts), or the refusal of it and no migration,
// and makes that load once per process, at its first call: every later call answers the same
// slice, or the same error. Every Migrate and MigrateThrough of the process shares the slice, so
// nothing that applies it writes to the slice or to its elements' fields: prepareVersionTable,
// applyMigration and the pgmigrate functions they hand it to only read them.
var embeddedMigrations = sync.OnceValues(func() ([]pgmigrate.Migration, error) {
	set, err := pgmigrate.LoadBuilt(migrationFiles, "migrations")
	if err != nil {
		return nil, err
	}
	if err := pgmigrate.RecordEarlierTexts(set, earlierTexts); err != nil {
		return nil, err
	}
	return set, nil
})

// migrationSet is the set Migrate and MigrateThrough apply: the one Open loaded for the store with
// WithExtraMigrations' files, or the embedded set (embeddedMigrations) where the store has none.
func (s *Store) migrationSet() ([]pgmigrate.Migration, error) {
	if s.migrations != nil {
		return s.migrations, nil
	}
	return embeddedMigrations()
}

// extendedMigrations is the embedded set (embeddedMigrations) with the forward migrations and
// rollback scripts at the root of extra joined to it in version order, as pgmigrate.LoadBuilt reads
// extra. It refuses the embedded set's refusal, extra's, and each file of extra whose version an
// embedded file carries, a file of an embedded file's name among them: the runner records a
// migration by its version, so it would apply the first of the two and pass over the other as
// already applied.
func extendedMigrations(extra fs.FS) ([]pgmigrate.Migration, error) {
	embedded, err := embeddedMigrations()
	if err != nil {
		return nil, err
	}
	added, err := pgmigrate.LoadBuilt(extra, ".")
	if err != nil {
		return nil, err
	}
	names := make(map[int]string, len(embedded))
	for _, migration := range embedded {
		names[migration.Version] = migration.Name
	}
	var problems []error
	for _, migration := range added {
		if name, ok := names[migration.Version]; ok {
			problems = append(problems, fmt.Errorf(
				"the extra migration %s carries version %d, as the embedded migration %s does: a runner records a migration by its version, so it would apply one of the two and pass over the other as already applied; give it a version no embedded migration carries",
				migration.Name, migration.Version, name))
		}
	}
	if len(problems) > 0 {
		return nil, errors.Join(problems...)
	}
	set := slices.Concat(embedded, added)
	slices.SortStableFunc(set, func(a, b pgmigrate.Migration) int { return cmp.Compare(a.Version, b.Version) })
	return set, nil
}

// MigrateVersions applies unrecorded migrations in version order. It reads the files at the
// root of fsys, or the store's set, as Migrate does, if fsys is nil. Nil versions selects all
// migrations. An empty, non-nil list selects none. If the set cannot be loaded or lacks a listed
// version, no migration is applied.
// A database copy needs exactly the versions its source recorded because migrations merge out
// of version order. The next boot's Migrate applies every version the copy has not recorded.
func (s *Store) MigrateVersions(ctx context.Context, fsys fs.FS, versions []int) error {
	load := s.migrationSet
	if fsys != nil {
		load = func() ([]pgmigrate.Migration, error) { return pgmigrate.LoadBuilt(fsys, ".") }
	}
	migrations, err := s.loadSet(load)
	if err != nil {
		return err
	}
	if versions == nil {
		return s.applyPending(ctx, migrations, func(int) bool { return true })
	}
	requested := make(map[int]bool, len(versions))
	for _, version := range versions {
		requested[version] = false
	}
	for _, migration := range migrations {
		if _, ok := requested[migration.Version]; ok {
			requested[migration.Version] = true
		}
	}
	var unknown []int
	for version, found := range requested {
		if !found {
			unknown = append(unknown, version)
		}
	}
	if len(unknown) > 0 {
		slices.Sort(unknown)
		if fsys == nil {
			return fmt.Errorf("no embedded migration carries these versions: %v (none applied)", unknown)
		}
		return fmt.Errorf("no migration in the supplied set carries these versions: %v (none applied)", unknown)
	}
	return s.applyPending(ctx, migrations, func(version int) bool { return requested[version] })
}

// EmbeddedMigrations is a copy of the embedded set as Migrate applies it (embeddedMigrations), for
// a test that reads what the runner records of a file (pgmigrate.Migration.AppliedChecksum) and for
// the release-order command, which judges the set's later migrations of a marked build's index.
func EmbeddedMigrations() ([]pgmigrate.Migration, error) {
	set, err := embeddedMigrations()
	return slices.Clone(set), err
}

// MigrationText is the whole text of the embedded forward migration numbered version, comments
// included, as the runner applies it. It refuses a version no embedded forward migration carries,
// and one that two carry. A caller that runs a migration's statement again reads it here rather
// than keeping a second copy of it (api's widening of the delivery rank check after a rollback).
func MigrationText(version int) (string, error) {
	names, err := fs.Glob(migrationFiles, fmt.Sprintf("migrations/%d_*.up.sql", version))
	if err != nil {
		return "", fmt.Errorf("find migration %d: %w", version, err)
	}
	if len(names) != 1 {
		return "", fmt.Errorf("find migration %d: %d embedded forward migrations carry it, want one", version, len(names))
	}
	text, err := migrationFiles.ReadFile(names[0])
	if err != nil {
		return "", fmt.Errorf("read migration %d: %w", version, err)
	}
	return string(text), nil
}

// MigrationCount is how many migrations a cold migration of an empty database applies: the length
// of the run pgmigrate.PlanRun plans for an empty version table over the whole embedded set, read
// as Migrate reads it (embeddedMigrations), which counts the newest baseline as one and each file
// it does not cover, or every file where the set holds no baseline. The command that measures that
// migration (cmd/coldmigration) prints it beside the block count from here rather than from a
// second copy of the set.
func MigrationCount() (int, error) {
	migrations, err := embeddedMigrations()
	if err != nil {
		return 0, fmt.Errorf("migrations refused: %w", err)
	}
	return pgmigrate.PlanRun(migrations, nil, pgmigrate.Through(math.MaxInt)).Len(), nil
}

// MigrationsDigest is the SHA-256, in hex, of every embedded migration file's path, length and
// bytes, in path order: the set Migrate applies digests the same wherever it is built, and any edit
// to a file, or a file added or removed, moves the digest. It covers the files alone, not the
// runner's Go code (prepareVersionTable, pgmigrate): a change to how Migrate applies them that
// leaves every file as it is keeps the digest. storetest names the template it migrates once on a
// server, and clones for each test, by it, so a tree with other migrations never clones a template
// migrated by a different set; a template the earlier runner built is dropped by hand where the
// runner changes (docs/testing/a-database-a-go-test-creates.md, "A database a Go test creates").
func MigrationsDigest() (string, error) {
	h := sha256.New()
	err := fs.WalkDir(migrationFiles, "migrations", func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		data, err := migrationFiles.ReadFile(path)
		if err != nil {
			return err
		}
		fmt.Fprintf(h, "%s\x00%d\x00", path, len(data))
		h.Write(data)
		return nil
	})
	if err != nil {
		return "", fmt.Errorf("digest the embedded migrations: %w", err)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// versionTable is the table this runner records each applied migration in.
const versionTable = "schema_migrations"

// migrationSchema is the schema Dispatch's migrations are written for. The owner-lock migration
// 20261115200014_owner_lock_legacy_gate.up.sql names public explicitly so another schema cannot
// shadow its objects. Unqualified objects must be created there too, or the set can leave another
// schema partially migrated before a public-qualified statement fails.
const migrationSchema = "public"

// refuseAnotherSchema reads current_schema(), the schema the runner creates schema_migrations and
// every migration's unqualified objects in, and refuses one that is not migrationSchema, a null
// one included, so that nothing is applied in a schema where the set cannot be applied whole. It
// also refuses a search_path that resolves to other schemas than pg_catalog and then
// migrationSchema, the session's temporary schema aside: the large-table guard judges each
// unqualified name of a migration as PostgreSQL resolves it in those two alone (searchPath), so
// another schema on the path could hold the relation or the type a name resolves to, which the
// guard does not read.
// tx must be pinned (pgmigrate.Pin) first, so that it reads the schema under the values every
// migration is applied under: the values that RESET gives session_authorization, role and
// search_path. A connection option, the login's default or the database's default can name
// another schema there, and so can a schema named for the login that stands first under "$user";
// a session SET cannot, so a read on an unpinned pooled connection could answer another schema
// than the one the migrations would be created in. It names each function and operator it calls
// with pg_catalog, so no schema of the path it judges can stand in for one.
func refuseAnotherSchema(ctx context.Context, tx pgx.Tx) error {
	var schema *string
	var path string
	var resolved []string
	if err := tx.QueryRow(ctx, `select pg_catalog.current_schema(), pg_catalog.current_setting('search_path'),
		array(select n.nspname::pg_catalog.text from pg_catalog.unnest(pg_catalog.current_schemas(true)) with ordinality p(name, ord)
			join pg_catalog.pg_namespace n on n.nspname operator(pg_catalog.=) p.name
			where n.oid operator(pg_catalog.<>) pg_catalog.pg_my_temp_schema()
			order by p.ord)`).Scan(&schema, &path, &resolved); err != nil {
		return fmt.Errorf("read the schema the migrations would be created in: %w", err)
	}
	const remedy = "give the connection a search_path that resolves to pg_catalog and then public alone, as search_path=public in " + DSNSetting + " does"
	if schema == nil {
		return fmt.Errorf("migrations refused, none applied: the connection's search_path names no schema that exists, so current_schema() is null and no schema was found to create the migrations in, and Dispatch's migrations name schema %s; %s", migrationSchema, remedy)
	}
	if *schema != migrationSchema {
		return fmt.Errorf("migrations refused, none applied: the migrations would be created in schema %q, the connection's current_schema(), and Dispatch's migrations name schema %s; %s", *schema, migrationSchema, remedy)
	}
	if !slices.Equal(resolved, []string{"pg_catalog", migrationSchema}) {
		return fmt.Errorf("migrations refused, none applied: the connection's search_path %q resolves to the schemas %s, the session's temporary schema aside, and the large-table guard judges each unqualified name of a migration as PostgreSQL resolves it in pg_catalog and then %s alone; %s", path, strings.Join(resolved, ", "), migrationSchema, remedy)
	}
	return nil
}

// migrate is Migrate of the migrations in fsys, a set of a test's own, which it loads at each call.
func (s *Store) migrate(ctx context.Context, fsys fs.FS) error {
	return s.migrateThrough(ctx, fsys, math.MaxInt)
}

// migrateThrough is MigrateThrough of the migrations in fsys, which it loads at each call.
func (s *Store) migrateThrough(ctx context.Context, fsys fs.FS, version int) error {
	return s.migrateSet(ctx, func() ([]pgmigrate.Migration, error) {
		return pgmigrate.LoadBuilt(fsys, "migrations")
	}, version)
}

// migrateSet applies the set load answers through version, or the whole set where version is
// math.MaxInt.
func (s *Store) migrateSet(ctx context.Context, load func() ([]pgmigrate.Migration, error), version int) error {
	migrations, err := s.loadSet(load)
	if err != nil {
		return err
	}
	if version != math.MaxInt && !slices.ContainsFunc(migrations, func(m pgmigrate.Migration) bool { return m.Version == version }) {
		return fmt.Errorf("migrate through %d: no embedded migration carries that version, none applied", version)
	}
	return s.applyPending(ctx, migrations, pgmigrate.Through(version))
}

// loadSet answers the set load reads. It refuses a store without a pool before it calls load,
// whatever the set, and a set load refuses before it touches the database.
func (s *Store) loadSet(load func() ([]pgmigrate.Migration, error)) ([]pgmigrate.Migration, error) {
	if s == nil || s.Pool == nil {
		return nil, fmt.Errorf("migrate: store pool required")
	}
	migrations, err := load()
	if err != nil {
		return nil, fmt.Errorf("migrations refused, none applied: %w", err)
	}
	return migrations, nil
}

// applyPending applies, in version order, each migration of the loaded set that selected admits
// and the version table does not record. The table is judged against the whole set, not only the
// versions selected.
//
// What it applies is pgmigrate.PlanRun's plan over the versions the preparation read as recorded.
// Where that plan starts from a baseline, the preparation's read is only a candidate: another boot
// can record a version once the preparation's transaction has ended, so executeBaselineWith reads
// the table again under the migration key before it runs the baseline, and runs it only where the
// table is still empty. Whatever that read answered, the runner then prepares and plans again: a
// table that records a version, the baseline's records or another boot's, plans no baseline, and
// every step after it goes as the steps of a database that ran any migration go. Where the run
// executed the baseline, it first vacuums each table the baseline's transaction rewrote
// (vacuumRewritten). A baseline runs only on an empty database, whose tables hold no row, so the
// guard below does not judge it.
//
// The run's Locking (pgmigrate.Locking.ForRun) gives way to the background index build's session
// (GiveWayTo, IndexBuildApplication): its lock watch cancels that session where a migration of the
// run waits for a relation lock it holds, and a marked build's or drop's deadlock with it is tried
// again. The search build, the retirement and the job itself keep the store's Locking, which gives
// way to nobody. Where the plan holds a step, the run holds MigrationRunLockKey from before its
// first step applies until after its last, or its failure (takeRunKey, freeRunKey). On that key's
// connection the guard reads every step but a baseline's record first and refuses the run,
// applying nothing, where one would build or rebuild an index of a table above the store's bound at
// the step in the release path (guardRun); a statement it judges by size is measured right before
// it, in its migration's transaction, and refused there, the run's earlier migrations staying
// applied (guardPlan). A version of the superseded list is recorded without running
// (recordSupersededMigration). The run's marked builds share the step's budget where the store has
// one (indexBuildStep). A run with nothing pending, as every start of a migrated database, opens no
// connection for the key.
func (s *Store) applyPending(ctx context.Context, migrations []pgmigrate.Migration, selected func(int) bool) (err error) {
	run := s.locking.ForRun()
	run.GiveWayTo = IndexBuildApplication
	recorded, err := s.prepareVersionTableWith(ctx, run, migrations)
	if err != nil {
		return err
	}
	plan := pgmigrate.PlanRun(migrations, recorded, selected)
	for plan.Baseline != nil {
		if s.beforeBaseline != nil {
			if err := s.beforeBaseline(ctx); err != nil {
				return err
			}
		}
		rewritten, err := s.executeBaselineWith(ctx, run, migrations, *plan.Baseline)
		if err != nil {
			return fmt.Errorf("apply migration %d: %w", plan.Baseline.Version, err)
		}
		if err := s.vacuumRewritten(ctx, run, *plan.Baseline, rewritten); err != nil {
			return fmt.Errorf("apply migration %d: %w", plan.Baseline.Version, err)
		}
		if recorded, err = s.prepareVersionTableWith(ctx, run, migrations); err != nil {
			return err
		}
		plan = pgmigrate.PlanRun(migrations, recorded, selected)
	}
	if len(plan.Steps) == 0 {
		return nil
	}
	runKey, err := s.takeRunKey(ctx)
	if err != nil {
		return err
	}
	defer func() {
		if keyErr := s.freeRunKey(ctx, runKey); keyErr != nil {
			err = errors.Join(err, keyErr)
		}
	}()
	if s.afterRunKey != nil {
		if err := s.afterRunKey(ctx); err != nil {
			return err
		}
	}
	judged := make(map[int]bool, len(plan.Steps))
	for _, step := range plan.Steps {
		judged[step.Version] = step.Baseline == nil
	}
	guard, err := s.guardRun(ctx, runKey, run, migrations, recorded, func(version int) bool { return judged[version] })
	if err != nil {
		return err
	}
	superseded := s.supersededByVersion()
	ctx = withIndexBuildStep(withGuardPlan(ctx, guard), &indexBuildStep{runKey: runKey, budget: s.budget})
	// The prepare read every version the plan leaves out as recorded under the key, in the
	// transaction that judged every row of the table against this whole set, so this runner applies
	// them no second time and would otherwise only recheck each one (applyMigrationOnce and
	// applyNonTransactionalMigration, pgmigrate.RecheckRecorded). Each step still goes through
	// applyMigrationWith, which judges the table again under the key before it applies anything, so
	// a version another runner recorded in between is still found there.
	for _, migration := range plan.Steps {
		if entry, ok := superseded[migration.Version]; ok {
			if err := s.recordSupersededMigration(ctx, run, migrations, migration, entry); err != nil {
				return fmt.Errorf("record superseded migration %d: %w", migration.Version, err)
			}
			continue
		}
		if err := s.applyMigrationWith(ctx, run, migrations, migration); err != nil {
			return fmt.Errorf("apply migration %d: %w", migration.Version, err)
		}
	}
	return nil
}

// executeBaselineWith runs baseline, the plan's for a version table the preparation read empty,
// in one transaction under the migration key (inMigrationLockTx), tried again on a lock timeout as
// a migration is (applyMigrationWith): it pins the transaction, reads whether schema_migrations
// records any version, and, where it records none, runs the baseline's statements
// (pgmigrate.Locking.ExecBaseline) and records every file it covers, each older baseline and itself
// (pgmigrate.RecordBaseline), so its statements and every record commit or roll back together. A
// table that records a version, which another boot wrote after this one's preparation, writes
// nothing here: the caller plans again. The read under the key decides, never the preparation's.
//
// It answers the tables the baseline's transaction updated or deleted rows of, read in that
// transaction (rewrittenTables), or none where it ran no baseline, for the caller to vacuum once
// the transaction has committed.
func (s *Store) executeBaselineWith(ctx context.Context, locking pgmigrate.Locking, migrations []pgmigrate.Migration, baseline pgmigrate.Migration) (rewritten []pgx.Identifier, err error) {
	err = locking.RetryLockTimeouts(ctx, baseline.Name, func(ctx context.Context) error {
		rewritten = nil
		return s.inMigrationLockTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
			if err := locking.Pin(ctx, tx); err != nil {
				return fmt.Errorf("pin the runner's settings: %w", err)
			}
			var recordsAny bool
			if err := tx.QueryRow(ctx, "select exists (select from schema_migrations)", pgx.QueryExecModeExec).Scan(&recordsAny); err != nil {
				return fmt.Errorf("check that schema_migrations records no version: %w", err)
			}
			if recordsAny {
				return nil
			}
			if err := locking.ExecBaseline(ctx, tx, baseline, s.Pool.Config().BeforeConnect); err != nil {
				return executeError{err}
			}
			if err := pgmigrate.RecordBaseline(ctx, tx, versionTable, migrations, baseline); err != nil {
				return err
			}
			tables, err := rewrittenTables(ctx, tx)
			if err != nil {
				return err
			}
			rewritten = tables
			if s.inBaseline != nil {
				return s.inBaseline(ctx)
			}
			return nil
		})
	})
	if err != nil {
		return nil, err
	}
	return rewritten, nil
}

// rewrittenTables answers the tables whose rows tx updated or deleted, in name order, as
// pg_stat_xact_user_tables counts them: a baseline's are the tables of its UPDATE statements, which
// compute a varying column again in its load's transaction. The view also holds an earlier
// transaction's counts of the same session until the session flushes them, which can add a table
// the baseline did not rewrite, at the cost of a vacuum. The view counts nothing where track_counts
// is off, so it refuses such a session rather than answer none.
func rewrittenTables(ctx context.Context, tx pgx.Tx) ([]pgx.Identifier, error) {
	var counts string
	if err := tx.QueryRow(ctx, "select current_setting('track_counts')", pgx.QueryExecModeExec).Scan(&counts); err != nil {
		return nil, fmt.Errorf("read the tables the baseline rewrote: %w", err)
	}
	if counts != "on" {
		return nil, fmt.Errorf("read the tables the baseline rewrote: track_counts is %s, so pg_stat_xact_user_tables counts no row the baseline rewrote", counts)
	}
	rows, err := tx.Query(ctx, "select schemaname::text, relname::text from pg_stat_xact_user_tables where n_tup_upd + n_tup_del > 0 order by schemaname, relname", pgx.QueryExecModeExec)
	if err != nil {
		return nil, fmt.Errorf("read the tables the baseline rewrote: %w", err)
	}
	tables, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (pgx.Identifier, error) {
		var schema, table string
		err := row.Scan(&schema, &table)
		return pgx.Identifier{schema, table}, err
	})
	if err != nil {
		return nil, fmt.Errorf("read the tables the baseline rewrote: %w", err)
	}
	return tables, nil
}

// vacuumRewritten vacuums each of tables, the tables baseline's committed transaction rewrote, with
// INDEX_CLEANUP ON and no ANALYZE, before the runner plans again. A row the baseline set anew by
// an update that is not HOT, one that changes an indexed column or finds no room on the row's
// page, leaves a dead version, which pruning makes a dead item that only a vacuum that also
// vacuums the table's indexes frees. Once a table has grown so that those items sit on fewer than
// 2% of its pages, a plain VACUUM (INDEX_CLEANUP AUTO) skips index vacuuming and leaves them, and
// a page that holds one is not set all-visible.
//
// VACUUM cannot run in a transaction, so each runs on a connection outside one, under the
// migration key, taken again after the baseline's transaction (withSessionKey), so no other runner
// applies a step that takes that key while it runs, though an optional index build, which takes
// deferredIndexKey, can. Its lock wait is bounded by the store's Timeout
// (pgmigrate.Locking.PinSession) and tried again within the run's retry budget
// (pgmigrate.Locking.RetryTableLockTimeouts). Its statement and transaction timeouts are cleared
// for the session, which the key's release resets (unlockSessionKey): a role or database default
// shorter than the VACUUM would end it. A table another runner dropped in between is passed by. An
// error names the table and fails the run. A vacuum the run does not complete after the baseline's
// commit, because it or one before it failed, the process stopped or the run was cancelled, or the
// commit's answer was lost, is not done again: the next run finds versions recorded and runs no
// baseline, and the dead items stay until a vacuum of the table with index cleanup frees them.
func (s *Store) vacuumRewritten(ctx context.Context, locking pgmigrate.Locking, baseline pgmigrate.Migration, tables []pgx.Identifier) error {
	for _, table := range tables {
		name := table.Sanitize()
		err := locking.RetryTableLockTimeouts(ctx, "a runner's vacuum of a table a baseline rewrote", name, func(ctx context.Context) error {
			return s.withSessionKey(ctx, migrationLockKey, migrationLockName, func(ctx context.Context, conn *pgxpool.Conn) error {
				if err := locking.PinSession(ctx, conn.Conn()); err != nil {
					return fmt.Errorf("pin the runner's settings: %w", err)
				}
				var exists bool
				if err := conn.QueryRow(ctx, "select to_regclass($1) is not null", pgx.QueryExecModeExec, name).Scan(&exists); err != nil {
					return err
				}
				if !exists {
					return nil
				}
				if _, err := conn.Exec(ctx, `select set_config('statement_timeout', '0', false),
					case when current_setting('transaction_timeout', true) is null then null
					     else set_config('transaction_timeout', '0', false) end`, pgx.QueryExecModeExec); err != nil {
					return fmt.Errorf("clear the session's statement and transaction timeouts: %w", err)
				}
				_, err := conn.Exec(ctx, "vacuum (index_cleanup on) "+name, pgx.QueryExecModeSimpleProtocol)
				return err
			})
		})
		if err != nil {
			return fmt.Errorf("vacuum %s, which baseline %s rewrote: %w", name, baseline.Name, err)
		}
	}
	return nil
}

// migrationLockKey is the advisory key every Dispatch runner takes, session-level, on a connection
// that serves nothing else while it is held: prepareVersionTable and applyMigrationOnce through
// inMigrationLockTx, vacuumRewritten through withSessionKey, applyNonTransactionalMigration on a
// connection of the shared pool it closes rather than give back (freeKeyThenClose). The
// auto-deployer (deploy/scripts/autodeploy.sh, schema_applied) polls the same key before reading
// schema_migrations and reads only once a try of its own is granted, so a migration in flight when
// it starts is waited out only if it ends inside the deployer's 60-second deadline. That read ends
// within those 60 seconds, since each try's own timeout is the smaller of 60 seconds and the time
// the deadline leaves; a migration still holding the key then is not waited out at all - that read
// fails and the deployer refuses to read behind a held key. Keep this key and the script's
// key in sync.
const migrationLockKey int64 = 8150001

// migrationKeyName is how an error names migrationLockKey.
const migrationKeyName = "the migration key"

// KeyPollFirstPause and KeyPollMaxPause are the pause schedule of a poll for a session-level
// advisory key another session holds: lockMigrations' poll for migrationLockKey, and the boot's
// for SearchIndexLockKey (cmd/dispatch's buildSearchIndexesAtBoot), each pause twice the one
// before it up to KeyPollMaxPause (NextKeyPollPause). The first is short enough that a boot queued
// behind a migration of a few hundred milliseconds, or behind another boot's builds of the search
// indexes on a small table, starts within a tick of it, and the backoff keeps a boot queued behind
// a concurrent index build, which runs for minutes, from asking the database twenty times a second
// for all of them.
const (
	KeyPollFirstPause = 50 * time.Millisecond
	KeyPollMaxPause   = time.Second
)

// migrationLockBackoff is the shared schedule for both advisory-key polls.
var migrationLockBackoff = retry.Backoff{Base: KeyPollFirstPause, Cap: KeyPollMaxPause}

// NextKeyPollPause is the pause after pause in a poll for a session-level advisory key: twice
// pause, at most KeyPollMaxPause, or KeyPollFirstPause when pause is not positive.
func NextKeyPollPause(pause time.Duration) time.Duration { return migrationLockBackoff.Next(pause) }

// lockMigrations takes migrationLockKey on conn, session-level, by polling (pollSessionKey).
func (s *Store) lockMigrations(ctx context.Context, conn *pgx.Conn) error {
	return s.pollSessionKey(ctx, conn, migrationLockKey, migrationLockName)
}

// migrationLockName is how the boot's log lines name migrationLockKey.
const migrationLockName = "the migration advisory lock"

// pollSessionKey takes key on conn, session-level, by polling: one pg_try_advisory_lock
// statement, and, while another runner holds the key, a sleep on the store's clock (clk) with
// nothing open on the connection before the next try, the pause doubling from the first to the
// longest (migrationLockBackoff). The wait is unbounded, as a boot's wait for a migration it must
// not run twice has to be; it ends when the key is granted or when ctx does, and a boot that waits
// at all says so in the log, naming the key by name, because a silent unbounded wait tells an
// operator nothing. The span the log gives is read on the wall clock: it is the boot's own, for an
// operator, and no test reads it. lockMigrations and withSessionKey take their keys through it:
// migrationLockKey, and clickHouseMigrationLockKey (WithClickHouseMigrationKey).
//
// The try goes with pgx.QueryExecModeExec, one round trip with no named statement: the reset
// that ends each locked transaction (unlockSessionKey, pgmigrate.ResetSession) empties the pooled
// connection's statement cache, so a cached try would be prepared again for every migration. pgx
// sends the key as text with no type, and Postgres reads it as the bigint of the one form of
// pg_try_advisory_lock that takes one argument.
//
// It cannot be the single blocking pg_advisory_lock call it replaces, inside a transaction or
// outside one. A backend blocked on a lock keeps the snapshot its statement took, and CREATE
// INDEX CONCURRENTLY and DROP INDEX CONCURRENTLY wait for every transaction holding a snapshot
// older than the phase they are in - so a runner blocked on this key while the holder builds a
// concurrent index waits for the holder and the holder waits for it, which PostgreSQL 18.6
// reports as a deadlock (SQLSTATE 40P01) and both boots fail on. Polling from the client is what
// breaks the cycle: between two tries the waiter has no statement and no snapshot open, so the
// holder's build sees it out at once.
func (s *Store) pollSessionKey(ctx context.Context, conn *pgx.Conn, key int64, name string) error {
	started := time.Now()
	pause := migrationLockBackoff.Next(0)
	waited := false
	for {
		var granted bool
		if err := conn.QueryRow(ctx, "select pg_try_advisory_lock($1)", pgx.QueryExecModeExec, key).Scan(&granted); err != nil {
			return fmt.Errorf("take %s: %w", name, err)
		}
		if granted {
			if waited {
				slog.Info("dispatch: "+name+" was granted after a wait",
					"key", key, "waited", time.Since(started).String())
			}
			return nil
		}
		if !waited {
			waited = true
			slog.Info("dispatch: another runner holds "+name+"; waiting for it",
				"key", key)
		}
		if err := s.clk().Sleep(ctx, pause); err != nil {
			return err
		}
		pause = migrationLockBackoff.Next(pause)
	}
}

// inMigrationLockTx runs fn under migrationLockKey (withSessionKey), inside a transaction of its
// own on the connection that holds the key.
//
// fn follows pgx.BeginFunc's rule: nil commits, an error rolls back.
func (s *Store) inMigrationLockTx(ctx context.Context, fn func(context.Context, pgx.Tx) error) error {
	return s.withSessionKey(ctx, migrationLockKey, migrationLockName, func(ctx context.Context, conn *pgxpool.Conn) error {
		return pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error { return fn(ctx, tx) })
	})
}

// withSessionKey runs fn while a connection of the pool holds key, session-level, and owns the
// whole sequence around it in one fixed order: acquire a pooled connection, mark the context as
// holding it, take the key by polling (pollSessionKey), run fn on that connection, release the
// key, reset the connection's session so a migration's leftover setting does not reach the pool's
// next caller (unlockSessionKey, pgmigrate.ResetSession, run after the unlock has answered true and
// before the release), and give the connection back - or, where the connection's lock state is
// unknown, close it out of the pool. name says which key in the log lines and errors. The Postgres
// runner holds migrationLockKey through it (inMigrationLockTx, vacuumRewritten), and the ClickHouse
// runner clickHouseMigrationLockKey (WithClickHouseMigrationKey).
func (s *Store) withSessionKey(ctx context.Context, key int64, name string, fn func(context.Context, *pgxpool.Conn) error) error {
	conn, err := s.Pool.Acquire(ctx)
	if err != nil {
		return err
	}
	// From here the caller holds a connection of this pool, so the pool refuses it a second one
	// exactly as it refuses one asked for inside a transaction (ErrNestedAcquire). The mark goes
	// on after the acquisition, which would otherwise refuse itself.
	ctx, unmark := poolguard.HoldsConnection(ctx)
	defer unmark()
	if err := s.pollSessionKey(ctx, conn.Conn(), key, name); err != nil {
		// This connection may hold the key: a server-side error can arrive after the grant - a
		// pg_cancel_backend caught at the executor's next interrupt check, say - and the statement
		// that failed is then the one that took it. Unlocking instead would not settle that, since
		// pg_advisory_unlock answers false both on the session that never took the key, which is
		// the ordinary failure here, and on the one whose unlock did not land, and the answer a
		// connection must not go back on is the same false. So this closes on every failure, which
		// ends the session and the key with it, and costs one connection on a path whose boot has
		// failed anyway. A key granted here is then free only once Postgres has ended the session's
		// backend, which the close does not wait for, so the next try for it, this boot's or
		// another's, can be refused until then and waits in pollSessionKey. (A cancelled Go
		// context needs none of this - pgx closes the socket - but it cannot be told apart from the
		// rest here either.)
		closeAndDrop(ctx, conn, s.lockTimeout())
		return err
	}
	defer unlockSessionKey(conn, key, name)
	return fn(ctx, conn)
}

// keyUnlock is the statement every session-level advisory key of the store is freed with:
// migrationLockKey and clickHouseMigrationLockKey by unlockSessionKey, and migrationLockKey and
// SearchIndexLockKey by freeKeyThenClose. duty sends it in pgx's cache
// mode, so it is cached on every pooled connection
// the runner held the key on until that connection's reset clears it
// (TestMigrateClearsThePgxStatementCacheItReset). freeKeyThenClose sends it in exec mode, one
// round trip, on a connection it closes next.
const keyUnlock = "select pg_advisory_unlock($1)"

// unlockSessionKey gives key and conn back through duty.FreeSessionLockThenReset, which returns
// conn to the pool only once Postgres answers true, so a connection that may still hold the key
// never serves another caller and holds every later runner behind it. name says which key in its
// log lines.
//
// It passes pgmigrate.ResetSession, which runs between the unlock and the release: a migration's
// own text can run a SET without LOCAL, and its stored code can call set_config(…, false), either
// of which would otherwise stay on this pooled connection for the pool's next caller. The reset
// runs DISCARD ALL, which also releases the session's advisory locks, so it must run after the
// unlock has answered true, not before, or pg_advisory_unlock would have nothing to free.
//
// duty.ErrSessionClosed is logged at INFO: a boot cancelled inside the transaction has already
// closed the connection, over its in-flight statement's failure or over BeginFunc's rollback on
// the cancelled context, and the session's end releases the key. Every other error is an ERROR,
// because the key may still be held by a session the unlock could not reach, or the reset left the
// session's state unknown.
func unlockSessionKey(conn *pgxpool.Conn, key int64, name string) {
	err := duty.FreeSessionLockThenReset(conn, pgmigrate.ResetSession, keyUnlock, key)
	switch {
	case err == nil:
	case errors.Is(err, duty.ErrSessionClosed):
		slog.Info("dispatch: "+name+"'s connection was closed before the unlock; its session ended the key",
			"key", key, "error", err)
	default:
		slog.Error("dispatch: "+name+" was not released; its connection leaves the pool",
			"key", key, "error", err)
	}
}

// closeAndDrop ends pooled, a connection of a pool whose session state is unknown or holds what no
// later caller may meet: it closes the connection, then releases it, which a closed connection
// makes the pool drop rather than hand on. Until the close the connection is one of the pool's,
// which ConnectionsPerProcess counts; pgxpool's Hijack would free its place in the pool for another
// while it was still open, so no caller here hijacks one while its process serves
// (TestALongSearchIndexBuildHoldsNoConnectionOutsideItsPool holds that for the search index build's
// two). The close runs on a context a cancelled ctx does not cancel, bounded by bound: the store's
// lockTimeout for the runner's callers, like each of its lock waits. The bound runs on the wall
// clock, not on the store's clock: it guards a transport that has failed, which no test waits out,
// and on a fake clock that a test never moves it would bound nothing, as pgmigrate's lock watch says
// of the bound on the close of its own connection. Its callers: a failed lock, whose connection may
// hold the key (inMigrationLockTx, applyNonTransactionalMigration, BuildSearchIndexes, and the
// display tree partition key's holdTextTreePartitionKey), and freeKeyThenClose, which ends a
// connection that held a key once it has tried to free it.
func closeAndDrop(ctx context.Context, pooled *pgxpool.Conn, bound time.Duration) {
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), bound)
	defer cancel()
	_ = pooled.Conn().Close(cleanup)
	pooled.Release()
}

// freeKeyThenClose ends pooled, a connection that holds key, session-level, whose session state is
// unknown after the work it held the key for: applyNonTransactionalMigration's, which holds
// migrationLockKey, and BuildSearchIndexes', which holds SearchIndexLockKey. name says which in its
// errors. It frees the key with keyUnlock and reads Postgres's answer, then closes the connection
// and drops it from the pool (closeAndDrop). The unlock is what has the key free when the caller
// returns. A close alone frees it only once Postgres has ended the connection's backend, which
// pgx's Close does not wait for, so the runner's next step, a boot after this one or the next try
// of the search index build could be refused the key and wait for a session whose client is gone.
// The close follows whatever the unlock answers: the session state is unknown after it, and the
// connection never goes back to the pool.
//
// The unlock runs under a duty.LeaseCall of its own, the bound unlockSessionKey's unlock has, and
// never on ctx, so a cancelled caller's key is freed too. It cannot free the key on a connection
// pgx has already closed, as it closes one whose context ended inside a statement, nor on a broken
// transport, nor where it answers false. The key then goes with the session, once Postgres ends
// it, and a caller can meet it held until then; the error says the key was not freed, for the
// caller to join to its own.
func (s *Store) freeKeyThenClose(ctx context.Context, pooled *pgxpool.Conn, key int64, name string) error {
	defer closeAndDrop(ctx, pooled, s.lockTimeout())
	conn := pooled.Conn()
	if conn.IsClosed() {
		return fmt.Errorf("%s %d was not freed: its connection was closed before the unlock, so the key is held until Postgres ends that session", name, key)
	}
	unlock, cancel := duty.LeaseCall()
	defer cancel()
	var freed bool
	if err := conn.QueryRow(unlock, keyUnlock, pgx.QueryExecModeExec, key).Scan(&freed); err != nil {
		return fmt.Errorf("%s %d was not freed, so it is held until Postgres ends its closed connection's session: unlock: %w", name, key, err)
	}
	if !freed {
		return fmt.Errorf("%s %d was not freed: pg_advisory_unlock answered false, so whatever the closed session holds is held until Postgres ends that session", name, key)
	}
	return nil
}

// prepareVersionTable readies schema_migrations before the runner applies anything, in one
// transaction that inMigrationLockTx opens on the connection that holds the runner's advisory key,
// and judges every version it records against the set.
//
// It creates the table, as the broker's runner creates its own, with the columns that hold what a
// runner records of each applied migration (pgmigrate.IdentityColumns). Created outside the lock,
// two processes booting at once against an empty database race `create table if not exists` on
// the catalog, and the loser exits on pg_type's unique index.
//
// On a table an earlier runner created, it adds the identity columns the table lacks and, when
// widen is set, widens the version column of a table from before the versions became timestamps,
// in one ALTER TABLE (pgmigrate.EnsureIdentityColumns), so the table's ACCESS EXCLUSIVE lock is
// taken once, and only where a column is owed. Pin's lock_timeout bounds that lock's wait at the
// store's lock discipline's Timeout (locking), pgmigrate.LockTimeout (5 s) in every deployment, and
// the lock is held to the commit of this short transaction: adding a nullable column with no
// default writes the catalog alone, and widening rewrites a table of a few hundred rows. Every
// statement an earlier runner sends on the table names its columns, so its prepared statements
// keep their result types when the columns are added, and a release before this one rolls beside
// it, its rows recording no name until this runner's next boot fills them.
//
// Beside it, in the same transaction, it creates index_build_declarations
// (indexBuildDeclarations), where the step declares each marked build it records, so every run
// can write that table whichever runner created schema_migrations; pgmigrate's version tables,
// and so the broker's, stay as they are.
//
// The column is a bigint because a migration added since the set stopped being numbered is named
// for the UTC moment it was created, 14 digits, which is past the 2147483647 an integer column
// holds. A database created before that change has the integer the statement used to create.
// It is widened only by a boot whose set holds such a version (widen), as the daemon widens its
// own in the first timestamped migration's transaction, and not by a boot that records nothing past
// an integer: the release before that change reads `max(version)` uncast, so a widening while its
// processes still serve fails that read once on every connection that prepared it ("cached plan
// must not change result type"). A release whose set first holds a timestamped migration is rolled
// out over processes of that one, which read the version cast.
//
// It then judges every row before the runner applies anything (pgmigrate.ReconcileRecorded, whose
// rule pgmigrate.Reconcile states): a refusal writes nothing and applies nothing. The fills commit
// with the table, and each is logged once they have (pgmigrate.LogFixes). It answers the versions
// that judgment read as recorded, which the runner applies nothing for (migrateThrough). This
// transaction gives the table each identity column it lacks before that judgment
// (pgmigrate.EnsureIdentityColumns), so that judgment, and each migration's recheck after the
// commit (pgmigrate.RecheckRecorded, in applyMigrationOnce), select the columns by name: a boot
// reads the table's columns from information_schema.columns here alone, not again before each
// migration.
//
// The callback pins its transaction first (the store's Locking's Pin), as applyMigrationOnce's
// does, so every statement the runner sends on its version table runs under one set of values:
// session_authorization, role and search_path at the values that RESET gives them, under which
// schema_migrations and information_schema.columns resolve as the version check resolves them, and
// lock_timeout at the store's Timeout. A lock wait that outlasts it rolls the
// transaction back and tries it again after a pause on the store's clock, as a migration is tried
// (pgmigrate.Locking.RetryVersionTableLockTimeouts), so a boot that starts while a pg_dump holds
// the table waits it out within the run's retry budget (pgmigrate.LockTimeoutRetryBudget in
// production) rather than fail on its first wait.
func (s *Store) prepareVersionTable(ctx context.Context, migrations []pgmigrate.Migration) (map[int]bool, error) {
	return s.prepareVersionTableWith(ctx, s.locking, migrations)
}

func (s *Store) prepareVersionTableWith(ctx context.Context, locking pgmigrate.Locking, migrations []pgmigrate.Migration) (map[int]bool, error) {
	widen := slices.ContainsFunc(migrations, func(m pgmigrate.Migration) bool { return m.Version > math.MaxInt32 })
	applied := map[int]bool{}
	var fixes []pgmigrate.Fix
	err := locking.RetryVersionTableLockTimeouts(ctx, versionTable, func(ctx context.Context) error {
		fixes = nil
		return s.inMigrationLockTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
			if err := locking.Pin(ctx, tx); err != nil {
				return fmt.Errorf("pin the runner's settings: %w", err)
			}
			if err := refuseAnotherSchema(ctx, tx); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `
				create table if not exists schema_migrations (
					version bigint primary key,
					applied_at timestamptz not null default now(),
					`+pgmigrate.IdentityColumns+`
				)
			`); err != nil {
				return fmt.Errorf("create schema migrations table: %w", err)
			}
			if _, err := tx.Exec(ctx, indexBuildDeclarations); err != nil {
				return fmt.Errorf("create the index build declarations table: %w", err)
			}
			if err := pgmigrate.EnsureIdentityColumns(ctx, tx, versionTable, func(columns map[string]string) []string {
				if widen && columns["version"] == "integer" {
					return []string{"alter column version type bigint"}
				}
				return nil
			}); err != nil {
				return err
			}
			rows, reconciled, err := pgmigrate.ReconcileRecorded(ctx, tx, versionTable, migrations)
			if err != nil {
				return pgmigrate.Labelled(versionTable, err)
			}
			fixes = reconciled
			clear(applied)
			for _, row := range rows {
				applied[row.Version] = true
			}
			return nil
		})
	})
	if err != nil {
		return nil, err
	}
	pgmigrate.LogFixes(versionTable, fixes)
	return applied, nil
}

// applyMigration applies one migration of migrations, the boot's whole set, trying it again while
// its lock wait outlasts lock_timeout, holding nothing between attempts, while what the run's
// timed-out attempts and pauses have spent, plus the next pause, fits within the run's retry
// budget (pgmigrate.LockTimeoutRetryBudget in production), whatever the attempt's number
// (pgmigrate.RetryLockTimeouts), each pause between them, doubling from
// pgmigrate.LockTimeoutRetryPause up to pgmigrate.LockTimeoutRetryPauseMax (2 s, 4 s, 8 s, then
// 10 s), on the store's clock (locking). A concurrent build's retry
// first drops an INVALID index of the migration's own name the previous attempt left on the
// migration's own table, then builds the index again. The optional CREATE statements do not
// time out waiting for locks; the other builds and every drop have IndexBuildTimeout.
func (s *Store) applyMigration(ctx context.Context, migrations []pgmigrate.Migration, migration pgmigrate.Migration) error {
	return s.applyMigrationWith(ctx, s.locking, migrations, migration)
}

// applyMigrationWith is applyMigration under locking, the run's (pgmigrate.Locking.ForRun) for a
// boot's run: each attempt applies the migration under it too, so the lock watch of its Exec or
// ExecNonTransactional cancels, from the attempt's cut on (once the attempt would take the run
// past its retry budget), only a wait that holds readers (a wait for ACCESS EXCLUSIVE on a
// relation, or for any lock while it holds a granted ACCESS EXCLUSIVE on a committed relation);
// a concurrent build's lock policy is separate. Where a pause wakes past the run's budget,
// it makes no further attempt and returns its last lock timeout before any later migration begins.
func (s *Store) applyMigrationWith(ctx context.Context, locking pgmigrate.Locking, migrations []pgmigrate.Migration, migration pgmigrate.Migration) error {
	return locking.RetryLockTimeouts(ctx, migration.Name, func(ctx context.Context) error {
		return s.applyMigrationOnce(ctx, locking, migrations, migration)
	})
}

func (s *Store) applyMigrationOnce(ctx context.Context, locking pgmigrate.Locking, migrations []pgmigrate.Migration, migration pgmigrate.Migration) error {
	if migration.NonTransactional {
		return s.applyNonTransactionalMigration(ctx, locking, migrations, migration)
	}
	// A migration is a transaction like any other, so it is marked like any other: nothing it
	// runs may take a second pooled connection while it is open. The key is taken first, on the
	// connection the transaction then runs on (inMigrationLockTx), so the migration and its
	// version record still commit together, and it is released before RetryLockTimeouts
	// diagnoses the holders of a timed-out attempt and pauses between attempts.
	var fixes []pgmigrate.Fix
	err := s.inMigrationLockTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		// The check below and the insert of the version name schema_migrations without its
		// schema. Pin gives the transaction the values that RESET gives session_authorization,
		// role and search_path, whatever session the pooled connection brings, so the check reads
		// the version table on the reset search_path, and bounds it by the store's Timeout.
		// Exec pins the transaction again after the migration's statements, so the insert runs
		// under the same values whatever the migration's own stored code set.
		if err := locking.Pin(ctx, tx); err != nil {
			return fmt.Errorf("pin the runner's settings: %w", err)
		}
		// The key was released after prepareVersionTable judged the table, so another process may
		// have recorded any version since. RecheckRecorded judges this version's row where there is
		// one, and, before this migration applies, every row against the whole set again, so no
		// migration is applied while the table records a version the set refuses. It reads the rows
		// with the identity columns named, which prepareVersionTable ensured, and reads no catalog.
		applied, recorded, err := pgmigrate.RecheckRecorded(ctx, tx, versionTable, migrations, migration)
		if err != nil {
			return fmt.Errorf("check migration: %w", err)
		}
		fixes = recorded
		if applied {
			return nil
		}
		// A baseline here is a step of a table that records a version: its statements never run
		// (pgmigrate.PlanRun), and it is recorded once every file it covers is. In a run through a
		// target each of those is below it and was a step before it in this run, or recorded before
		// the run, so a missing one is a row deleted while the run went; in a run of listed versions
		// (MigrateVersions) it can also be one the list leaves out. Either leaves the baseline
		// unrecorded.
		if migration.Baseline != nil {
			missing, err := pgmigrate.UnrecordedCovers(ctx, tx, versionTable, migration)
			if err != nil {
				return err
			}
			if len(missing) > 0 {
				return fmt.Errorf("record baseline %s: %s records no row of the versions %v it covers, so the baseline is not recorded; the next boot applies them and records it", migration.Name, versionTable, missing)
			}
			return pgmigrate.Record(ctx, tx, versionTable, migration)
		}
		// The horizon requires a writer's xid before an event insert draws its id. Record already
		// needs an xid; take it before Exec, including its first-table locks. This keeps the xid
		// visible, disabling the horizon's fast path until the attempt commits or rolls back. The
		// same read takes search_path as Pin gave it and the schemas it resolves to, which the
		// guard's settings checks compare with (guardPlan.text).
		var pinned guardSettings
		if err := tx.QueryRow(ctx, "select pg_catalog.current_setting('search_path'), "+resolvedGuardSchemas+" from pg_catalog.pg_current_xact_id()", pgx.QueryExecModeExec).Scan(&pinned.path, &pinned.schemas); err != nil {
			return fmt.Errorf("take the migration's transaction id and resolved search_path: %w", err)
		}
		// A migration with a statement the guard admitted by its table's size at the step runs with
		// a measure of that table right before the statement (guardPlan.text), whose size read takes
		// ACCESS SHARE on the table after the first locks ExecEach takes from the migration's own
		// text. The store's test of a change's added migrations runs it one top-level statement at a
		// time with its measures (guardPlan.pieceTexts), with s.statementCheck around each.
		plan := guardPlanOf(ctx)
		texts := []string{plan.text(migration, pinned)}
		var before, after func(context.Context, int) error
		var checked error
		if s.statementCheck != nil {
			var err error
			if texts, err = plan.pieceTexts(migration, pinned); err != nil {
				return executeError{err}
			}
			check := func(judge func(context.Context, pgmigrate.Querier, pgmigrate.Migration, int) error) func(context.Context, int) error {
				return func(ctx context.Context, piece int) error {
					checked = judge(ctx, tx, migration, piece)
					return checked
				}
			}
			before, after = check(s.statementCheck.before), check(s.statementCheck.after)
		}
		if err := locking.ExecEach(ctx, tx, migration, texts, before, after, s.Pool.Config().BeforeConnect); err != nil {
			if checked != nil {
				return checked
			}
			if refusal := plan.refusal(migration, err); refusal != nil {
				return refusal
			}
			return executeError{err}
		}
		return pgmigrate.Record(ctx, tx, versionTable, migration)
	})
	if err != nil {
		return err
	}
	pgmigrate.LogFixes(versionTable, fixes)
	return nil
}

// statementCheck judges each top-level statement of each migration the runner applies, where only
// the store's test of a change's added migrations sets one (Store.statementCheck): before runs
// right before the statement and after right after it, on the migration's transaction, or on its
// connection for a marked migration, which is one statement, and an error of either fails the
// migration with it. piece is the statement's place among the migration's top-level statements
// (pgmigrate.StatementTexts).
type statementCheck interface {
	before(ctx context.Context, q pgmigrate.Querier, migration pgmigrate.Migration, piece int) error
	after(ctx context.Context, q pgmigrate.Querier, migration pgmigrate.Migration, piece int) error
}

// executeError renders its message when read, after RetryLockTimeouts has filled any deferred
// holder diagnosis. An eagerly formatted wrapper would omit that diagnosis.
type executeError struct{ err error }

func (e executeError) Error() string { return "execute migration: " + e.err.Error() }

func (e executeError) Unwrap() error { return e.err }

// applyNonTransactionalMigration owns its connection, which it closes and drops from the pool
// rather than give back (freeKeyThenClose, closeAndDrop), so a cancellation or failed cleanup
// cannot return a session-level advisory lock to the pool. The key serializes builds of the
// same index through the statement and its separate version record. It is then
// freed before the connection is closed and the step returns (freeKeyThenClose). An unlock that
// does not free it is an error of the step: joined to the step's own error, which errors.As and
// errors.Is still find, so a lock timeout is still tried again and a cancelled boot still reads as
// cancelled; or, after a step that succeeded, the step's error, so the boot fails naming the key,
// and the next boot finds the version recorded once the closed session has ended and freed the
// key.
//
// This connection never goes back to the pool, so it needs no session reset: a migration's own SET
// or its stored code's set_config(…, false) dies with the connection that freeKeyThenClose closes,
// and reaches no later caller. A change that gave this connection back to the pool would have to
// reset its session first, as inMigrationLockTx does through unlockSessionKey
// (pgmigrate.ResetSession), or that leftover would reach the pool's next caller.
//
// Required migrations hold the migration key; optional indexes use a separate
// key so other servers can prepare the version table and start while they build.
//
// A marked build goes through the step's decision (applyMarkedBuild): it is built, or recorded as
// owed with no statement run, and declared in the transaction that records it; an optional index's
// build in the step waits for its locks with no lock timeout (ExecNonTransactionalWaiting). A
// marked drop, and a marked migration the statement reader does not read as one index build, runs
// as it stands, and ExecNonTransactional refuses what it refuses.
func (s *Store) applyNonTransactionalMigration(ctx context.Context, locking pgmigrate.Locking, migrations []pgmigrate.Migration, migration pgmigrate.Migration) (err error) {
	pooled, err := s.Pool.Acquire(ctx)
	if err != nil {
		return err
	}
	conn := pooled.Conn()
	key, lockName, keyName := migrationLockKey, migrationLockName, migrationKeyName
	exec := locking.ExecNonTransactional
	if deferredIndexVersion(migration.Version) {
		key, lockName, keyName = deferredIndexKey, "the deferred index advisory lock", "the deferred index key"
		locking.WatchConn = s.searchIndexWatchConn
		exec = locking.ExecNonTransactionalWaiting
	}
	if err := s.pollSessionKey(ctx, conn, key, lockName); err != nil {
		// As inMigrationLockTx's failed lock: the key may have been granted, and no unlock can
		// tell, so the close alone ends it.
		closeAndDrop(ctx, pooled, s.lockTimeout())
		return err
	}
	defer func() {
		if keyErr := s.freeKeyThenClose(ctx, pooled, key, keyName); keyErr != nil {
			err = errors.Join(err, keyErr)
		}
	}()
	// The check below and the version insert name schema_migrations without its schema.
	// PinSession gives the session the values that RESET gives session_authorization, role and
	// search_path, whatever session the pooled connection brings, and
	// bounds the check and the insert by the store's Timeout, as Pin
	// bounds the transactional runner's. No restore follows: freeKeyThenClose closes the connection
	// once the migration is recorded, so no later caller meets the pinned session.
	// ExecNonTransactional gives the session back the values it found on return, which are these,
	// so the insert after it runs under them too, whatever the build's own code set.
	if err := locking.PinSession(ctx, conn); err != nil {
		return fmt.Errorf("pin the runner's settings: %w", err)
	}
	// As in applyMigrationOnce. Each fill commits as its own statement here, so it is logged at
	// once, whether or not the build then succeeds.
	applied, fixes, err := pgmigrate.RecheckRecorded(ctx, conn, versionTable, migrations, migration)
	if err != nil {
		return fmt.Errorf("check migration: %w", err)
	}
	pgmigrate.LogFixes(versionTable, fixes)
	if applied {
		return nil
	}
	if s.statementCheck != nil {
		if err := s.statementCheck.before(ctx, conn, migration, 0); err != nil {
			return err
		}
	}
	if index, ok := indexBuildOf(migration); ok {
		if err := s.applyMarkedBuild(ctx, locking, conn, migrations, migration, index, deferredIndexVersion(migration.Version)); err != nil {
			return err
		}
		return s.checkAfter(ctx, conn, migration)
	}
	if err := exec(ctx, conn, migration, s.Pool.Config().BeforeConnect); err != nil {
		return err
	}
	if err := s.afterStatement(ctx, conn); err != nil {
		return err
	}
	if err := s.checkAfter(ctx, conn, migration); err != nil {
		return err
	}
	return pgmigrate.Record(ctx, conn, versionTable, migration)
}

// checkAfter runs statementCheck's after on migration's one statement, where a test set one.
func (s *Store) checkAfter(ctx context.Context, conn *pgx.Conn, migration pgmigrate.Migration) error {
	if s.statementCheck == nil {
		return nil
	}
	return s.statementCheck.after(ctx, conn, migration, 0)
}

// afterStatement runs afterNonTransactionalStatement on conn, where a test set it.
func (s *Store) afterStatement(ctx context.Context, conn *pgx.Conn) error {
	if s.afterNonTransactionalStatement == nil {
		return nil
	}
	return s.afterNonTransactionalStatement(ctx, conn)
}
