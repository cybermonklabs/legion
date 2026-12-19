// Package store owns Dispatch's Postgres connection and schema migrations.
package store

import (
	"cmp"
	"context"
	"embed"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/pgdsn"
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
	// SearchItemsWorkerIdle is the idle_in_transaction_session_timeout each worker batch sets for
	// its own transaction (TryDrainSearchItemsQueue). Zero, as Open leaves it and as production
	// runs, is SearchItemsWorkerIdleTimeout (30 s). A test sets a shorter one, on the store of the
	// process whose batch it freezes, so Postgres ends that batch's session sooner.
	SearchItemsWorkerIdle time.Duration
	// afterNonTransactionalStatement runs on the connection a marked migration was applied on,
	// once its statement has returned and before its version is recorded, and its error fails
	// that migration. Only a test sets it: the runner closes that connection before Migrate
	// returns, so this is the one place the session that applied the statement can be asked
	// whether it held a transaction around it. Nil, as Open leaves it, runs nothing.
	afterNonTransactionalStatement func(ctx context.Context, conn *pgx.Conn) error
	// locking is the store's lock discipline. A migration run uses its ForRun copy, sharing one
	// retry budget and attempt cut across its steps. Timeout bounds transactional lock waits,
	// closeAndDrop and the search index watch's pool wait; IndexBuildTimeout bounds concurrent
	// index build and drop lock waits. RetryBudget bounds time spent in timed-out attempts and
	// pauses. Deadline bounds holder diagnosis and the restore of build or drop session settings.
	// Clock drives the runner's timers, watch, diagnosis and build settings restore, the
	// advisory-key polling, the search index watch's pool wait and the fill timers. closeAndDrop
	// instead uses the wall clock. A store returned by Open uses pgmigrate's zero Locking:
	// LockTimeout, IndexBuildLockTimeout, retries within LockTimeoutRetryBudget and the real clock.
	// Only a test changes the bounds or runs the
	// timers on a clocktest.Fake that it moves past the timer it waits out, so how long the machine
	// takes decides nothing.
	locking pgmigrate.Locking
}

// clk is the clock of lockMigrations' pause between two tries of the migration key, of the search
// index build's lock watch's wait for a connection of the shared pool (searchIndexWatchConn), of
// the held time a search items fill batch answers (fillSearchItemsBatch) and of the issue_sessions
// fill's retry pause after a batch's nowait lock failed (fillIssueSessionsBatch), and of no other
// timer of the store: the Clock of locking, the clock a test set, or clock.Real where none is set,
// as in every Store Open returns. pgmigrate reads the same field itself for the runner's own
// timers, a nil Clock as clock.Real() too (locking's doc lists them).
func (s *Store) clk() clock.Clock {
	if s.locking.Clock == nil {
		return clock.Real()
	}
	return s.locking.Clock
}

// lockTimeout is the bound the store gives each wait of its own that pgmigrate's lock discipline
// bounds for the runner: the close of a connection whose session state is unknown (closeAndDrop),
// the search index build's wait for a connection of the shared pool for its lock watch
// (searchIndexWatchConn), and the read and the close that end an outlived build
// (logOutlivedBuildEnd, buildOutlivingContext). It is the Timeout of locking, the one a test set,
// or pgmigrate.LockTimeout where none is set, as in every Store Open returns, which is every
// deployment.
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

// OpenOption configures the database pools Open creates.
type OpenOption func(*openOptions)

type openOptions struct {
	budget             int
	hasBudget          bool
	maxConnIdleTime    time.Duration
	hasMaxConnIdleTime bool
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
// parse answers too), since Dispatch logs it.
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
	return open(ctx, databaseURL, sizes, options.maxConnIdleTime)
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
