package store

import (
	"cmp"
	"context"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"math"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/retry"
	"github.com/sjawhar/envoy/internal/dispatch/roles"
	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/pgdsn"
	"github.com/sjawhar/envoy/poolguard"
)

type Store struct {
	Pool *Pool
	storeSettings
	ranking                    atomic.Pointer[SearchRanking]
	searchItemsQueueRows       atomic.Int64
	searchItemsQueueFiles      atomic.Int64
	searchItemsQueueFilesFirst atomic.Bool
	searchIndexesMissing       atomic.Pointer[searchIndexesMissingSince]
	recipientsCatchUp          recipientsCatchUp
	processNamed               sync.Once
	processName                string
	system                     *Store
	owable                     struct {
		once    sync.Once
		indexes []OwableIndex
		err     error
	}
}

type storeSettings struct {
	TextVersionsReachMargin    time.Duration
	SearchItemsWorkerIdle      time.Duration
	FileSearch                 FileSearch
	searchIndexStepTimeout     time.Duration
	searchIndexStepLockTimeout time.Duration
	locking                    pgmigrate.Locking
	budget                     time.Duration
	owedIndexBuildTimeout      time.Duration
	owedIndexDropTimeout       time.Duration
	storeHooks
}

// RequestStore is s with pool in place of its owner-authorized pool, for the SQL that requests send.
// It holds no copy of how keyword search ranks, so that a decision s makes later holds for it too.
func (s *Store) RequestStore(pool *Pool) *Store {
	return &Store{
		Pool: pool,
		storeSettings: storeSettings{
			TextVersionsReachMargin: s.TextVersionsReachMargin,
			FileSearch:              s.FileSearch,
			locking:                 s.locking,
		},
		system: s,
	}
}

func (s *Store) decidedRanking() *atomic.Pointer[SearchRanking] {
	if s.system != nil {
		return s.system.decidedRanking()
	}
	return &s.ranking
}

func (s *Store) clk() clock.Clock {
	if s.locking.Clock == nil {
		return clock.Real()
	}
	return s.locking.Clock
}

func (s *Store) lockTimeout() time.Duration {
	return cmp.Or(s.locking.Timeout, pgmigrate.LockTimeout)
}

//go:embed all:migrations
var migrationFiles embed.FS

func EmbeddedVersions() ([]pgmigrate.Migration, error) {
	return pgmigrate.LoadBuilt(migrationFiles, "migrations")
}

const (
	poolSizeParam           = "pool_max_conns"
	connLifetimeParam       = "pool_max_conn_lifetime"
	connLifetimeJitterParam = "pool_max_conn_lifetime_jitter"
)

const DSNSetting = "DATABASE_URL"

const (
	connLifetime       = 8 * time.Hour
	connLifetimeJitter = 2 * time.Hour
)

type OpenOption func(*openOptions)

type openOptions struct {
	roles               roles.Set
	sizes               PoolSizes
	leaseCallers        *LeaseCallers
	idleSessionEnded    func(EndedSession)
	locking             pgmigrate.Locking
	indexBuildBudget    time.Duration
	hasIndexBuildBudget bool
	acquireWaits        *metrics.Histogram
	decorators          []Decorator
	identity            uuid.UUID
	systemPart          bool
	hooks               openHooks
}

func WithRoles(set roles.Set) OpenOption {
	return func(o *openOptions) { o.roles = set }
}

func WithPoolSizes(sizes PoolSizes) OpenOption {
	return func(o *openOptions) { o.sizes = sizes }
}

func WithLeaseCallers(callers *LeaseCallers) OpenOption {
	return func(o *openOptions) { o.leaseCallers = callers }
}

// WithLocking runs the store's migrations, index builds and index retirements on the clock and under
// the limits of locking. A field at its zero value takes pgmigrate's default for it, as every field
// does in a store opened without this option.
func WithLocking(locking pgmigrate.Locking) OpenOption {
	return func(options *openOptions) { options.locking = locking }
}

// WithIdleSessionEnded calls ended each time a connection of the store's pools reads that Postgres ended its session for
// sitting idle in a transaction. A process reads that at its next statement on the connection.
func WithIdleSessionEnded(ended func(EndedSession)) OpenOption {
	return func(options *openOptions) { options.idleSessionEnded = ended }
}

// WithDecorator opens the pool under decorators, as NewPool does.
func WithDecorator(decorators ...Decorator) OpenOption {
	return func(o *openOptions) { o.decorators = decorators }
}

// WithIdentity ends the application_name of each session of the store's pools with identity
// (SessionName). A server process passes one of its own, so that the process that takes a lapsed
// hold from it can find its sessions.
func WithIdentity(identity uuid.UUID) OpenOption {
	return func(o *openOptions) { o.identity = identity }
}

// WithSystemPart opens the owner's pool with its part of the shared pool alone (Pool.SharedParts). A
// process that opens a request pool beside it (OpenRequestStore) passes it, so that the two hold
// together what the shared pool alone holds elsewhere.
func WithSystemPart() OpenOption {
	return func(o *openOptions) { o.systemPart = true }
}

func Open(ctx context.Context, databaseURL string, opts ...OpenOption) (*Store, error) {
	config, err := ReadConfig(databaseURL, opts...)
	if err != nil {
		return nil, err
	}
	return OpenConfig(ctx, config, opts...)
}

// ReadConfig is the configuration from which Open opens a store on databaseURL under opts. It refuses each URL that Open
// refuses, and connects to nothing.
func ReadConfig(databaseURL string, opts ...OpenOption) (*pgxpool.Config, error) {
	options, sizes, err := readOptions(opts)
	if err != nil {
		return nil, err
	}
	if err := pgdsn.Refusal(DSNSetting, databaseURL); err != nil {
		return nil, err
	}
	declared, err := declaredParams(databaseURL)
	if err != nil {
		return nil, err
	}
	if _, sized := declared[poolSizeParam]; sized {
		return nil, fmt.Errorf(
			"%s sets %s, which Dispatch does not honour: the selected pool ceiling is %d. Remove the parameter and use %s (default %d)",
			DSNSetting, poolSizeParam, sizes[sharedPool], poolTable[sharedPool].Setting, poolTable[sharedPool].DefaultFor(options.roles))
	}
	config, err := PoolConfig(databaseURL)
	if err != nil {
		return nil, err
	}
	config.MaxConns = int32(sizes[sharedPool])
	if options.systemPart {
		_, system := divideShared(options.roles, sizes[sharedPool])
		config.MaxConns = int32(system)
	}
	if _, own := declared[connLifetimeParam]; !own {
		config.MaxConnLifetime = connLifetime
		if _, own := declared[connLifetimeJitterParam]; !own {
			config.MaxConnLifetimeJitter = connLifetimeJitter
		}
	}
	return config, nil
}

func readOptions(opts []OpenOption) (openOptions, effectivePoolSizes, error) {
	options := openOptions{roles: roles.All}
	for _, opt := range opts {
		if opt != nil {
			opt(&options)
		}
	}
	if err := options.sizes.Check(options.roles); err != nil {
		return openOptions{}, effectivePoolSizes{}, err
	}
	if err := options.hooks.check(poolTable[sharedPool].checkRoles(options.roles)); err != nil {
		return openOptions{}, effectivePoolSizes{}, err
	}
	if options.hasIndexBuildBudget && options.indexBuildBudget <= 0 {
		return openOptions{}, effectivePoolSizes{}, fmt.Errorf("store.WithIndexBuildBudget(%s): the small-build budget is a positive duration", options.indexBuildBudget)
	}
	return options, options.hooks.sizes(options.sizes.effective(options.roles)), nil
}

// OpenConfig opens a store from config, which ReadConfig gave for the same opts.
func OpenConfig(ctx context.Context, config *pgxpool.Config, opts ...OpenOption) (*Store, error) {
	options, sizes, err := readOptions(opts)
	if err != nil {
		return nil, err
	}
	options.hooks.configure(config)
	cancels := &poolCancels{}
	cancels.countAs(poolTable[sharedPool].Name, config)
	onPgError := config.ConnConfig.OnPgError
	if options.idleSessionEnded != nil {
		config.ConnConfig.OnPgError = reportingIdleSessionEnds(poolTable[sharedPool].Name, onPgError, options.idleSessionEnded)
	}
	tracing := poolTracing{base: config.ConnConfig.Tracer, waits: options.acquireWaits}
	config.ConnConfig.Tracer = tracing.named(poolTable[sharedPool].Name)
	config.ConnConfig.OnNotice = pgmigrate.LogWarning
	stampSearchWrites(config.ConnConfig)
	baseAppName := config.ConnConfig.RuntimeParams["application_name"]
	if options.identity != uuid.Nil {
		config.ConnConfig.RuntimeParams["application_name"] = SessionName(baseAppName, options.identity)
	}
	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		return nil, pgdsn.ConnectError(DSNSetting, config.ConnString(), err)
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, pgdsn.ConnectError(DSNSetting, config.ConnString(), err)
	}
	wrapped := NewPool(pool, options.decorators...)
	wrapped.roles, wrapped.poolSizes = options.roles, sizes
	wrapped.baseAppName, wrapped.identity = baseAppName, options.identity
	wrapped.onPgError, wrapped.idleSessionEnded, wrapped.cancels = onPgError, options.idleSessionEnded, cancels
	wrapped.tracing = tracing
	if options.leaseCallers != nil {
		if err := wrapped.UseLeaseCallers(options.leaseCallers); err != nil {
			wrapped.Close()
			return nil, err
		}
	}
	s := &Store{Pool: wrapped}
	s.locking = options.locking
	s.budget = options.indexBuildBudget
	s.storeHooks = options.hooks.forStore()
	return s, nil
}

var sessionSettings = map[string]string{
	"jit":                           "off",
	"default_transaction_isolation": "read committed",
	"datestyle":                     "ISO",
	"intervalstyle":                 "postgres",
	"bytea_output":                  "hex",
	"extra_float_digits":            "3",
	idleTransactionSetting:          strconv.FormatInt(IdleTransactionTimeout.Milliseconds(), 10),
	"standard_conforming_strings":   "on",
	"client_encoding":               "UTF8",
}

func applySessionSettings(config *pgx.ConnConfig) {
	for name, value := range sessionSettings {
		pgdsn.SetRuntimeParam(config.RuntimeParams, name, value)
	}
}

// PoolConfig is the configuration the store opens its pools from, on databaseURL. Each session
// starts with jit off. Each connection carries the lock registry's tracer and write clock
// (advisorystore.TracePool), which time each take through the registry on it, and records its
// session's default statement_timeout as it connects (recordDefaultStatementTimeout). Where the
// client of a request ends it while one of the request's statements runs (accesslog.ClientEnded),
// each connection cancels that statement and keeps the connection by the rule of
// AbortedStatementBound; any other ended context closes the connection, as pgx does. The health,
// room-appends, listen and lease pools keep pgx's close.
func PoolConfig(databaseURL string) (*pgxpool.Config, error) {
	config, err := pgxpool.ParseConfig(databaseURL)
	if err != nil {
		return nil, pgdsn.ConnectError(DSNSetting, databaseURL, err)
	}
	if err := refuseQueryMode(config.ConnConfig); err != nil {
		return nil, err
	}
	observeIndexBuildErrors(&config.ConnConfig.Config)
	config.AfterConnect = scanTimestampsInUTC
	advisorystore.TracePool(config)
	advisorystore.RefreshLiftedPrepares(config.ConnConfig)
	config.ConnConfig.AfterConnect = recordDefaultStatementTimeout
	applySessionSettings(config.ConnConfig)
	cancelOnRequestAbort(config)
	return config, nil
}

// ConnConfig is the configuration of one connection to Dispatch's database at databaseURL. The
// connection carries the lock registry's tracer and write clock (advisorystore.TraceConn), which
// time each take through the registry on it, and records its session's default
// statement_timeout as it connects (recordDefaultStatementTimeout).
func ConnConfig(databaseURL string) (*pgx.ConnConfig, error) {
	config, err := pgx.ParseConfig(databaseURL)
	if err != nil {
		return nil, pgdsn.ConnectError(DSNSetting, databaseURL, err)
	}
	if err := refuseQueryMode(config); err != nil {
		return nil, err
	}
	observeIndexBuildErrors(&config.Config)
	advisorystore.TraceConn(config)
	advisorystore.RefreshLiftedPrepares(config)
	config.AfterConnect = recordDefaultStatementTimeout
	applySessionSettings(config)
	return config, nil
}

// ErrQueryModeRefused is the refusal of a database address by the default_query_exec_mode that it sets.
var ErrQueryModeRefused = errors.New("which Dispatch refuses: the store judges each statement of a batch by its text, and only cache_statement, the default, has Postgres parse the whole batch before a statement of it runs. Remove the parameter")

func refuseQueryMode(config *pgx.ConnConfig) error {
	mode := config.DefaultQueryExecMode
	if mode == pgx.QueryExecModeCacheStatement {
		return nil
	}
	return fmt.Errorf("%s sets default_query_exec_mode=%s, %w", DSNSetting, strings.ReplaceAll(mode.String(), " ", "_"), ErrQueryModeRefused)
}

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

func declaredParams(databaseURL string) (map[string]string, error) {
	config, err := pgx.ParseConfig(databaseURL)
	if err != nil {
		return nil, pgdsn.ConnectError(DSNSetting, databaseURL, err)
	}
	return config.RuntimeParams, nil
}

// Migrate applies every pending migration of the store's set.
//
// ensureReadRole makes dispatch_reader, where the role is absent, on a database that records
// 20261224052013, before the runner applies a later migration, so a database restored into a
// server without the role migrates; a login that may not make roles stops there, before any
// migration. The runner does not make the role on a database that has not run 20261224052013:
// that migration makes the role when it runs, and so does a baseline that covers it.
//
// If a run commits its baseline but fails or stops before finishing the subsequent vacuums,
// rerunning migration does not repeat them because the versions are already recorded. With
// statement_timeout at 0, run VACUUM (INDEX_CLEANUP ON) <table> for each table that an UPDATE of
// the newest baseline rewrites and whose vacuum did not finish: the run stops at its first failure
// and names only that table; pruning alone cannot free dead items, and a plain VACUUM can skip
// index cleanup while they sit on fewer than 2% of the table's pages. PostgreSQL sets no page
// all-visible while it holds a dead item, so until that vacuum the table's index-only scans also
// read the heap. The runner's vacuum also leaves dead rows, without an error, while a snapshot that
// reaches back before the baseline's commit is open in the database, such as one of an automatic
// ANALYZE: at most the rows that the newest baseline rewrites. No answer changes by it, and a later
// autovacuum or the VACUUM above removes them.
func (s *Store) Migrate(ctx context.Context) error {
	_, err := s.MigrateLoaded(ctx, s.migrationSet, pgmigrate.Through(math.MaxInt))
	return err
}

// MigrateLoaded applies the migrations that load answers and whose versions selected picks. It answers
// the versions this call recorded, in the order it recorded them, also when it fails part way: a
// version another runner recorded first is not among them.
func (s *Store) MigrateLoaded(ctx context.Context, load func() ([]pgmigrate.Migration, error), selected func(version int) bool) ([]int, error) {
	defer measureStoreReplay(ctx, "migrate-loaded")()
	migrations, err := s.loadSet(load)
	if err != nil {
		return nil, err
	}
	return s.applyPending(ctx, migrations, selected)
}

func Migrations() fs.FS {
	return migrationFiles
}

func EmbeddedMigrations() ([]pgmigrate.Migration, error) {
	set, err := embeddedMigrations()
	return slices.Clone(set), err
}

func (s *Store) migrationSet() ([]pgmigrate.Migration, error) {
	embedded, err := embeddedMigrations()
	if err != nil {
		return nil, err
	}
	return s.migrationsFor(embedded), nil
}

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

const versionTable = "schema_migrations"

const migrationSchema = "public"

func refuseAnotherSchema(ctx context.Context, tx pgx.Tx) error {
	var schema *string
	if err := tx.QueryRow(ctx, "select current_schema()").Scan(&schema); err != nil {
		return fmt.Errorf("read the schema the migrations would be created in: %w", err)
	}
	const remedy = "give the connection a search_path whose first schema that exists is public, as search_path=public in " + DSNSetting + " does"
	if schema == nil {
		return fmt.Errorf("migrations refused, none applied: the connection's search_path names no schema that exists, so current_schema() is null and no schema was found to create the migrations in, and Dispatch's migrations name schema %s; %s", migrationSchema, remedy)
	}
	if *schema != migrationSchema {
		return fmt.Errorf("migrations refused, none applied: the migrations would be created in schema %q, the connection's current_schema(), and Dispatch's migrations name schema %s; %s", *schema, migrationSchema, remedy)
	}
	return nil
}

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

func (s *Store) migrationRun() pgmigrate.Locking {
	run := s.locking.ForRun()
	run.GiveWayTo = IndexBuildApplication
	run.GiveWayKeys = []int64{OwedIndexLockKey, SearchIndexLockKey, meaningVectorsIndexLockKey, MeaningGraphBuildsKey, IndexRetirementLockKey}
	return run
}

func (s *Store) applyPending(ctx context.Context, migrations []pgmigrate.Migration, selected func(int) bool) ([]int, error) {
	ctx, endRun := s.guardMigrationRun(ctx)
	defer endRun()
	run := s.migrationRun()
	recorded, err := s.prepareVersionTableWith(ctx, run, migrations)
	if err != nil {
		return nil, err
	}
	openRoleServes := recorded[openRoleMigration]
	if slices.ContainsFunc(migrations, func(m pgmigrate.Migration) bool {
		return (m.Baseline == nil || len(recorded) == 0) && selected(m.Version) && createsTextsearch(m)
	}) {
		if err := s.decideSearchRanking(ctx, s.inMigrationLockTx); err != nil {
			return nil, err
		}
		migrations = withoutTextsearchCreation(migrations)
	}
	migrations = withVectorUpdateWhereAllowed(migrations)
	var applied []int
	plan := pgmigrate.PlanRun(migrations, recorded, selected)
	for plan.Baseline != nil {
		s.beforeBaselineRun(ctx)
		rewritten, versions, err := s.executeBaselineWith(ctx, run, migrations, *plan.Baseline)
		if err != nil {
			return applied, fmt.Errorf("apply migration %d: %w", plan.Baseline.Version, err)
		}
		applied = append(applied, versions...)
		if err := s.vacuumRewritten(ctx, run, *plan.Baseline, rewritten); err != nil {
			return applied, fmt.Errorf("apply migration %d: %w", plan.Baseline.Version, err)
		}
		if recorded, err = s.prepareVersionTableWith(ctx, run, migrations); err != nil {
			return applied, err
		}
		plan = pgmigrate.PlanRun(migrations, recorded, selected)
	}
	if len(plan.Steps) > 0 && recorded[readRoleMigration] {
		if err := s.ensureReadRole(ctx, run); err != nil {
			return applied, err
		}
	}
	step := &runState{builds: indexBuildStep{budget: s.budget}}
	for _, migration := range plan.Steps {
		ran, err := s.applyMigrationWith(ctx, run, migrations, migration, step, openRoleServes)
		if ran {
			applied = append(applied, migration.Version)
		}
		if err != nil {
			return applied, fmt.Errorf("apply migration %d: %w", migration.Version, err)
		}
	}
	finishGrantRunnerTables := measureStoreReplay(ctx, "grant-runner-tables")
	if err := s.grantRunnerTables(ctx, run); err != nil {
		return applied, err
	}
	finishGrantRunnerTables()
	return applied, s.finishRequestRoles(ctx, run)
}

type runState struct {
	builds indexBuildStep
	judged pgmigrate.Judged
}

func (r *runState) buildStep() *indexBuildStep {
	if r == nil {
		return nil
	}
	return &r.builds
}

func (r *runState) judgedTable() *pgmigrate.Judged {
	if r == nil {
		return nil
	}
	return &r.judged
}

const migrationLockKey int64 = 8150001

// deferredIndexKey is the advisory key under which a process of the release before this one builds
// the six index migrations that release defers, in its migrate run or in a step-off process's
// background startup job: "INBOXIDX" as a 64-bit key. No process of this release takes it. Such a
// build's CREATE INDEX CONCURRENTLY runs with lock_timeout 0, so it can queue for its table's lock with no bound
// and no progress row, holding a snapshot that a search index build's last wait would wait for:
// a search index build reads this key before its first drop or build of each index and defers while a
// session holds it, which a session does only while a process of that release runs.
const deferredIndexKey int64 = 0x494e424f58494458

const (
	KeyPollFirstPause = 50 * time.Millisecond
	KeyPollMaxPause   = time.Second
)

var migrationLockBackoff = retry.Backoff{Base: KeyPollFirstPause, Cap: KeyPollMaxPause}

func NextKeyPollPause(pause time.Duration) time.Duration { return migrationLockBackoff.Next(pause) }

const migrationLockName = "the migration advisory lock"

func (s *Store) pollSessionKey(ctx context.Context, conn *pgx.Conn, key int64, name string) error {
	ensureMigrationRunKey(ctx)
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

func (s *Store) inMigrationLockTx(ctx context.Context, fn func(context.Context, pgx.Tx) error) error {
	return s.withSessionKey(ctx, migrationLockKey, migrationLockName, func(ctx context.Context, conn *pgxpool.Conn) error {
		return pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error { return fn(ctx, tx) })
	})
}

func (s *Store) withSessionKey(ctx context.Context, key int64, name string, fn func(context.Context, *pgxpool.Conn) error) error {
	finishAcquire := measureStoreReplay(ctx, "session-acquire")
	conn, err := s.Pool.Acquire(ctx)
	finishAcquire()
	if err != nil {
		return err
	}
	ctx, unmark := poolguard.HoldsConnection(ctx)
	defer unmark()
	finishKey := measureStoreReplay(ctx, "session-key")
	if err := s.pollSessionKey(ctx, conn.Conn(), key, name); err != nil {
		closeAndDrop(ctx, conn, s.lockTimeout())
		return err
	}
	finishKey()
	defer func() {
		defer measureStoreReplay(ctx, "session-unlock-reset")()
		unlockSessionKey(conn, key, name)
	}()
	return fn(ctx, conn)
}

const keyUnlock = "select pg_advisory_unlock($1)"

func unlockSessionKey(conn *pgxpool.Conn, key int64, name string) {
	err := duty.FreeSessionLockThenReset(conn, resetLent, keyUnlock, pgx.QueryExecModeExec, key)
	switch {
	case err == nil:
	case errors.Is(err, duty.ErrSessionClosed):
		slog.Info("dispatch: "+name+"'s connection was closed before the unlock; its session ended the key",
			"key", key, "error", err)
	default:
		logUnreleasedKey(name, key, err)
	}
}

func logUnreleasedKey(name string, key int64, err error) {
	slog.Error("dispatch: "+name+" was not released; its connection leaves the pool",
		"key", key, "error", err)
}

func closeAndDrop(ctx context.Context, pooled *pgxpool.Conn, bound time.Duration) {
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), bound)
	defer cancel()
	_ = pooled.Conn().Close(cleanup)
	pooled.Release()
}

func (s *Store) freeKeyThenClose(ctx context.Context, pooled *pgxpool.Conn, key int64, name string) error {
	defer closeAndDrop(ctx, pooled, s.lockTimeout())
	return s.unlockKey(pooled.Conn(), key, name)
}

func (s *Store) unlockKey(conn *pgx.Conn, key int64, name string) error {
	if conn.IsClosed() {
		return fmt.Errorf("%s %d was not freed: its connection was closed before the unlock, so the key is held until Postgres ends that session", name, key)
	}
	unlock, cancel := duty.LeaseCallOn(s.clk())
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

func (s *Store) prepareVersionTableWith(ctx context.Context, locking pgmigrate.Locking, migrations []pgmigrate.Migration) (map[int]bool, error) {
	defer measureStoreReplay(ctx, "prepare-version-table")()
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

const documentBlockPositionMigration = "20261223223505_document_block_position.up.sql"

func (s *Store) applyMigrationWith(ctx context.Context, locking pgmigrate.Locking, migrations []pgmigrate.Migration, migration pgmigrate.Migration, step *runState, equalRoles bool) (bool, error) {
	var ran bool
	attempt := func(ctx context.Context) error {
		recorded, err := s.applyMigrationOnce(ctx, locking, migrations, migration, step, equalRoles)
		ran = ran || recorded
		return err
	}
	if migration.Name == documentBlockPositionMigration {
		err := locking.RetryTableLockTimeouts(ctx, "migration "+migration.Name, "document_blocks", attempt)
		return ran, s.bm25BuildHoldingTable(ctx, migration, err)
	}
	err := locking.RetryLockTimeouts(ctx, migration.Name, attempt)
	return ran, s.bm25BuildHoldingTable(ctx, migration, err)
}

func (s *Store) applyMigrationOnce(ctx context.Context, locking pgmigrate.Locking, migrations []pgmigrate.Migration, migration pgmigrate.Migration, step *runState, equalRoles bool) (bool, error) {
	defer measureStoreReplay(ctx, "transaction-or-nontransaction-step")()
	if migration.NonTransactional {
		defer measureStoreReplay(ctx, "nontransactional-step")()
		return s.applyNonTransactionalMigration(ctx, locking, migrations, migration, step)
	}
	var fixes []pgmigrate.Fix
	var ran bool
	err := s.inMigrationLockTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		defer measureStoreReplay(ctx, "transaction-body")()
		finishPinSettings := measureStoreReplay(ctx, "pin-settings")
		if err := locking.Pin(ctx, tx); err != nil {
			return fmt.Errorf("pin the runner's settings: %w", err)
		}
		finishPinSettings()
		finishCheckLedger := measureStoreReplay(ctx, "check-ledger")
		applied, recorded, err := pgmigrate.RecheckRecordedSince(ctx, tx, versionTable, migrations, migration, step.judgedTable())
		finishCheckLedger()
		if err != nil {
			return fmt.Errorf("check migration: %w", err)
		}
		fixes = recorded
		if applied {
			return nil
		}
		ran = true
		if migration.Baseline != nil {
			missing, err := pgmigrate.UnrecordedCovers(ctx, tx, versionTable, migration)
			if err != nil {
				return err
			}
			if len(missing) > 0 {
				return fmt.Errorf("record baseline %s: %s records no row of the versions %v it covers, so the baseline is not recorded; the next run applies them and records it", migration.Name, versionTable, missing)
			}
			return pgmigrate.Record(ctx, tx, versionTable, migration)
		}
		if migration.Name == ownerLockGateContractMigration {
			if err := s.awaitOwnerLockGateDrain(ctx, tx); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `select pg_catalog.set_config('dispatch.owner_lock_gate_drained', 'on', true)`, pgx.QueryExecModeExec); err != nil {
				return fmt.Errorf("attest that the owner-lock gate's old calls drained: %w", err)
			}
		}
		finishAssignXid := measureStoreReplay(ctx, "assign-xid")
		if _, err := tx.Exec(ctx, "select pg_current_xact_id()", pgx.QueryExecModeExec); err != nil {
			return fmt.Errorf("take the migration's transaction id: %w", err)
		}
		finishAssignXid()
		if migration.Name == documentBlockPositionMigration {
			if err := locking.LockTableGivingWay(ctx, tx, migration.Name, "document_blocks", pgmigrate.AccessExclusiveLock); err != nil {
				return executeError{err}
			}
		}
		finishExecuteSql := measureStoreReplay(ctx, "execute-sql")
		if err := quietly(ctx, tx, migration.Version, func() error {
			return locking.Exec(ctx, tx, migration, s.Pool.Config().BeforeConnect)
		}); err != nil {
			return executeError{err}
		}
		finishExecuteSql()
		if equalRoles && changesRights.MatchString(migration.SQL) {
			if err := equalRequestRoles(ctx, tx); err != nil {
				if ReadSQLState(err).Is(pgerrcode.LockNotAvailable) {
					return &pgmigrate.LockTimeoutError{Migration: migration.Name, Timeout: s.lockTimeout(), Err: err}
				}
				return err
			}
		}
		defer measureStoreReplay(ctx, "record-ledger")()
		return pgmigrate.Record(ctx, tx, versionTable, migration)
	})
	if err != nil {
		return false, err
	}
	if ran {
		step.judgedTable().Recorded(migration)
	}
	pgmigrate.LogFixes(versionTable, fixes)
	return ran, nil
}

type executeError struct{ err error }

func (e executeError) Error() string { return "execute migration: " + e.err.Error() }

func (e executeError) Unwrap() error { return e.err }

func (s *Store) applyNonTransactionalMigration(ctx context.Context, locking pgmigrate.Locking, migrations []pgmigrate.Migration, migration pgmigrate.Migration, step *runState) (bool, error) {
	var ran bool
	err := s.withSessionKey(ctx, migrationLockKey, migrationLockName, func(ctx context.Context, pooled *pgxpool.Conn) error {
		conn := pooled.Conn()
		if err := locking.PinSession(ctx, conn); err != nil {
			return fmt.Errorf("pin the runner's settings: %w", err)
		}
		applied, fixes, err := pgmigrate.RecheckRecordedSince(ctx, conn, versionTable, migrations, migration, step.judgedTable())
		if err != nil {
			return fmt.Errorf("check migration: %w", err)
		}
		pgmigrate.LogFixes(versionTable, fixes)
		if applied {
			return nil
		}
		if index, ok := indexBuildOf(migration); ok {
			ran, err = s.applyMarkedBuild(ctx, locking, conn, step.buildStep(), markedBuild{migrations: migrations, migration: migration, index: index, declare: !s.retires(index.Name())})
			if ran && err == nil {
				step.judgedTable().Recorded(migration)
			}
			return err
		}
		if err := locking.ExecNonTransactional(ctx, conn, migration, s.Pool.Config().BeforeConnect); err != nil {
			return err
		}
		if err := pgmigrate.Record(ctx, conn, versionTable, migration); err != nil {
			return err
		}
		ran = true
		step.judgedTable().Recorded(migration)
		return nil
	})
	return ran, err
}

type storeReplayProbeKey struct{}

type storeReplayTiming struct {
	count   int
	elapsed time.Duration
}

func measureStoreReplay(ctx context.Context, phase string) func() {
	profile, _ := ctx.Value(storeReplayProbeKey{}).(map[string]storeReplayTiming)
	if profile == nil {
		return func() {}
	}
	started := time.Now()
	return func() {
		value := profile[phase]
		value.count++
		value.elapsed += time.Since(started)
		profile[phase] = value
	}
}
