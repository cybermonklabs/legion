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
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/retry"
	"github.com/sjawhar/envoy/internal/dispatch/roles"
	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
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
	TextVersionsReachMargin        time.Duration
	SearchItemsWorkerIdle          time.Duration
	FileSearch                     FileSearch
	searchIndexStepTimeout         time.Duration
	searchIndexStepLockTimeout     time.Duration
	beforeSearchIndexStepCommit    func(ctx context.Context, tx pgx.Tx) error
	afterNonTransactionalStatement func(ctx context.Context, conn *pgx.Conn) error
	beforeBaseline                 func(ctx context.Context) error
	readRoleName                   string
	inBaseline                     func(ctx context.Context) error
	retirementHooks                retirementHooks
	searchIndexHooks               searchIndexHooks
	locking                        pgmigrate.Locking
	largeTableBytes                int64
	budget                         time.Duration
	retired                        []retiredIndex
	markedBuildBytes               func(ctx context.Context, q pgmigrate.Querier, table string) (int64, error)
	migrations                     []pgmigrate.Migration
	owedIndexBuildTimeout          time.Duration
	owedIndexDropTimeout           time.Duration
	afterOwedBuildFailure          func(ctx context.Context, index IndexName)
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
	largeTableBytes     int64
	hasLargeTableBytes  bool
	extraMigrations     fs.FS
	indexBuildBudget    time.Duration
	hasIndexBuildBudget bool
	retired             []string
	decorators          []Decorator
	identity            uuid.UUID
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

func Open(ctx context.Context, databaseURL string, opts ...OpenOption) (*Store, error) {
	options := openOptions{roles: roles.All}
	for _, opt := range opts {
		if opt != nil {
			opt(&options)
		}
	}
	if err := options.sizes.Check(options.roles); err != nil {
		return nil, err
	}
	if err := poolTable[sharedPool].checkRoles(options.roles); err != nil {
		return nil, err
	}
	sizes, err := options.hooks.sizes(options.sizes.effective(options.roles))
	if err != nil {
		return nil, err
	}
	if options.hasLargeTableBytes && options.largeTableBytes <= 0 {
		return nil, fmt.Errorf("store.WithLargeTableBytes(%d): the large-table bound is a positive count of bytes", options.largeTableBytes)
	}
	if options.hasIndexBuildBudget && options.indexBuildBudget <= 0 {
		return nil, fmt.Errorf("store.WithIndexBuildBudget(%s): the small-build budget is a positive duration", options.indexBuildBudget)
	}
	retired, err := parseRetiredIndexes(options.retired)
	if err != nil {
		return nil, err
	}
	var migrations []pgmigrate.Migration
	if options.extraMigrations != nil {
		var err error
		if migrations, err = extendedMigrations(options.extraMigrations); err != nil {
			return nil, fmt.Errorf("the extra migrations refused: %w", err)
		}
	}
	s, err := open(ctx, databaseURL, options, sizes)
	if err != nil {
		return nil, err
	}
	s.largeTableBytes = options.largeTableBytes
	s.budget = options.indexBuildBudget
	s.retired = retired
	s.migrations = migrations
	return s, nil
}

func open(ctx context.Context, databaseURL string, options openOptions, sizes effectivePoolSizes) (*Store, error) {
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
	if setsApplicationName(config.ConnConfig.RuntimeParams, IndexBuildApplication) {
		return nil, fmt.Errorf("the connection config (%s, PGAPPNAME or PGOPTIONS) sets application_name to %s, by a parameter of that name in any letter case or by a -c or -- switch of options, the name Dispatch reserves for the background index build's own session (store.IndexBuildApplication), which a migration run cancels where it holds a lock the run waits for; set another application_name", DSNSetting, IndexBuildApplication)
	}
	config.MaxConns = int32(sizes[sharedPool])
	if _, own := declared[connLifetimeParam]; !own {
		config.MaxConnLifetime = connLifetime
		if _, own := declared[connLifetimeJitterParam]; !own {
			config.MaxConnLifetimeJitter = connLifetimeJitter
		}
	}
	options.hooks.configure(config)
	cancels := &poolCancels{}
	cancels.countAs(poolTable[sharedPool].Name, config)
	onPgError := config.ConnConfig.OnPgError
	if options.idleSessionEnded != nil {
		config.ConnConfig.OnPgError = reportingIdleSessionEnds(poolTable[sharedPool].Name, onPgError, options.idleSessionEnded)
	}
	config.ConnConfig.Tracer = withFailedPreparationCleanup(withArgumentRelease(withRequestTime(config.ConnConfig.Tracer)))
	config.ConnConfig.OnNotice = pgmigrate.LogWarning
	stampSearchWrites(config.ConnConfig)
	baseAppName := config.ConnConfig.RuntimeParams["application_name"]
	if options.identity != uuid.Nil {
		config.ConnConfig.RuntimeParams["application_name"] = SessionName(baseAppName, options.identity)
	}
	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		return nil, pgdsn.ConnectError(DSNSetting, databaseURL, err)
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, pgdsn.ConnectError(DSNSetting, databaseURL, err)
	}
	wrapped := (&Pool{
		pool:             pool,
		roles:            options.roles,
		poolSizes:        sizes,
		baseAppName:      baseAppName,
		identity:         options.identity,
		onPgError:        onPgError,
		idleSessionEnded: options.idleSessionEnded,
		cancels:          cancels,
	}).under(options.decorators)
	if options.leaseCallers != nil {
		if err := wrapped.UseLeaseCallers(options.leaseCallers); err != nil {
			wrapped.Close()
			return nil, err
		}
	}
	return &Store{Pool: wrapped}, nil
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

func (s *Store) Migrate(ctx context.Context) error {
	return s.migrateSet(ctx, s.migrationSet, math.MaxInt)
}

func (s *Store) MigrateOn(ctx context.Context, c clock.Clock, lockTimeout, statementTimeout time.Duration) error {
	return s.onBounds(c, lockTimeout, statementTimeout).Migrate(ctx)
}

func (s *Store) MigrateSetOn(ctx context.Context, set fs.FS, c clock.Clock, lockTimeout, statementTimeout time.Duration) error {
	return s.onBounds(c, lockTimeout, statementTimeout).MigrateSet(ctx, set)
}

func (s *Store) onBounds(c clock.Clock, lockTimeout, statementTimeout time.Duration) *Store {
	on := &Store{Pool: s.Pool, storeSettings: s.storeSettings, system: s.system}
	on.ranking.Store(s.ranking.Load())
	on.searchIndexesMissing.Store(s.missingSince())
	on.locking.Clock = c
	on.locking.Timeout = lockTimeout
	on.locking.IndexBuildTimeout = lockTimeout
	on.locking.StatementTimeout = statementTimeout
	on.locking.RetryBudget = lockTimeout
	return on
}

func (s *Store) MigrateThrough(ctx context.Context, version int) error {
	return s.migrateSet(ctx, s.migrationSet, version)
}

func (s *Store) MigrateSet(ctx context.Context, set fs.FS) error {
	return s.migrate(ctx, set)
}

func (s *Store) MigrateSetThrough(ctx context.Context, set fs.FS, version int) error {
	return s.migrateThrough(ctx, set, version)
}

func (s *Store) MigrateSetWithAppliedTexts(ctx context.Context, set fs.FS, applied map[int]string) error {
	return s.migrateSet(ctx, func() ([]pgmigrate.Migration, error) {
		return loadMigrationsWithTexts(set, "migrations", func([]pgmigrate.Migration) pgmigrate.EarlierTexts {
			return pgmigrate.EarlierTexts{Versions: applied}
		})
	}, math.MaxInt)
}

func Migrations() fs.FS {
	return migrationFiles
}

func loadMigrationsWithTexts(fsys fs.FS, dir string, texts func([]pgmigrate.Migration) pgmigrate.EarlierTexts) ([]pgmigrate.Migration, error) {
	set, err := pgmigrate.LoadBuilt(fsys, dir)
	if err != nil {
		return nil, err
	}
	if err := pgmigrate.RecordEarlierTexts(set, texts(set)); err != nil {
		return nil, err
	}
	return set, nil
}

// LoadMigrations is the set of the directory fsys, as MigrateVersions applies it: each file whose
// earlier text this build lists names that text as applied.
func LoadMigrations(fsys fs.FS) ([]pgmigrate.Migration, error) {
	return loadMigrationsWithTexts(fsys, ".", func(set []pgmigrate.Migration) pgmigrate.EarlierTexts {
		texts := earlierTexts
		texts.Versions = map[int]string{}
		for i := range set {
			version := set[i].Version
			if checksum, ok := earlierTexts.Versions[version]; ok {
				texts.Versions[version] = checksum
			}
		}
		return texts
	})
}

// MigrateVersions applies the migrations of fsys, or the embedded set where fsys is nil, whose
// versions are listed, or every migration where versions is nil. It answers the versions this
// call recorded, in the order it recorded them, also when it fails part way: a version another
// runner recorded first is not among them.
func (s *Store) MigrateVersions(ctx context.Context, fsys fs.FS, versions []int) ([]int, error) {
	load := embeddedMigrations
	if fsys != nil {
		load = func() ([]pgmigrate.Migration, error) { return LoadMigrations(fsys) }
	}
	migrations, err := s.loadSet(load)
	if err != nil {
		return nil, err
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
			return nil, fmt.Errorf("no embedded migration carries these versions: %v (none applied)", unknown)
		}
		return nil, fmt.Errorf("no migration in the supplied set carries these versions: %v (none applied)", unknown)
	}
	return s.applyPending(ctx, migrations, func(version int) bool { return requested[version] })
}

func EmbeddedMigrations() ([]pgmigrate.Migration, error) {
	set, err := embeddedMigrations()
	return slices.Clone(set), err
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

func MigrationCount() (int, error) {
	migrations, err := embeddedMigrations()
	if err != nil {
		return 0, fmt.Errorf("migrations refused: %w", err)
	}
	return pgmigrate.PlanRun(migrations, nil, pgmigrate.Through(math.MaxInt)).Len(), nil
}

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

func (s *Store) migrate(ctx context.Context, fsys fs.FS) error {
	return s.migrateThrough(ctx, fsys, math.MaxInt)
}

func (s *Store) migrateThrough(ctx context.Context, fsys fs.FS, version int) error {
	return s.migrateSet(ctx, func() ([]pgmigrate.Migration, error) {
		return pgmigrate.LoadBuilt(fsys, "migrations")
	}, version)
}

func (s *Store) migrateSet(ctx context.Context, load func() ([]pgmigrate.Migration, error), version int) error {
	migrations, err := s.loadSet(load)
	if err != nil {
		return err
	}
	if version != math.MaxInt && !slices.ContainsFunc(migrations, func(m pgmigrate.Migration) bool { return m.Version == version }) {
		return fmt.Errorf("migrate through %d: no embedded migration carries that version, none applied", version)
	}
	_, err = s.applyPending(ctx, migrations, pgmigrate.Through(version))
	return err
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
	run.GiveWayTo, run.GiveWayKey = IndexBuildApplication, OwedIndexLockKey
	return run
}

func (s *Store) applyPending(ctx context.Context, migrations []pgmigrate.Migration, selected func(int) bool) ([]int, error) {
	run := s.migrationRun()
	recorded, err := s.prepareVersionTableWith(ctx, run, migrations)
	if err != nil {
		return nil, err
	}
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
		if s.beforeBaseline != nil {
			if err := s.beforeBaseline(ctx); err != nil {
				return applied, err
			}
		}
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
	step := &indexBuildStep{budget: s.budget}
	for _, migration := range plan.Steps {
		ran, err := s.applyMigrationWith(ctx, run, migrations, migration, step)
		if ran {
			applied = append(applied, migration.Version)
		}
		if err != nil {
			return applied, fmt.Errorf("apply migration %d: %w", migration.Version, err)
		}
	}
	return applied, s.grantRunnerTables(ctx, run)
}

const migrationLockKey int64 = 8150001

const migrationKeyName = "the migration key"

// deferredIndexKey is the advisory key under which a process of the release before this one builds
// the six index migrations that release defers, in its migrate run or after a step-off process
// serves: "INBOXIDX" as a 64-bit key. No process of this release takes it. Such a build's CREATE
// INDEX CONCURRENTLY runs with lock_timeout 0, so it can queue for its table's lock with no bound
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

func (s *Store) lockMigrations(ctx context.Context, conn *pgx.Conn) error {
	return s.pollSessionKey(ctx, conn, migrationLockKey, migrationLockName)
}

const migrationLockName = "the migration advisory lock"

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

func (s *Store) inMigrationLockTx(ctx context.Context, fn func(context.Context, pgx.Tx) error) error {
	return s.withSessionKey(ctx, migrationLockKey, migrationLockName, func(ctx context.Context, conn *pgxpool.Conn) error {
		return pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error { return fn(ctx, tx) })
	})
}

func (s *Store) withSessionKey(ctx context.Context, key int64, name string, fn func(context.Context, *pgxpool.Conn) error) error {
	conn, err := s.Pool.Acquire(ctx)
	if err != nil {
		return err
	}
	ctx, unmark := poolguard.HoldsConnection(ctx)
	defer unmark()
	if err := s.pollSessionKey(ctx, conn.Conn(), key, name); err != nil {
		closeAndDrop(ctx, conn, s.lockTimeout())
		return err
	}
	defer unlockSessionKey(conn, key, name)
	return fn(ctx, conn)
}

const keyUnlock = "select pg_advisory_unlock($1)"

func unlockSessionKey(conn *pgxpool.Conn, key int64, name string) {
	err := duty.FreeSessionLockThenReset(conn, resetLent, keyUnlock, key)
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

func (s *Store) applyMigration(ctx context.Context, migrations []pgmigrate.Migration, migration pgmigrate.Migration) error {
	_, err := s.applyMigrationWith(ctx, s.locking, migrations, migration, nil)
	return err
}

const documentBlockPositionMigration = "20261223223505_document_block_position.up.sql"

func (s *Store) applyMigrationWith(ctx context.Context, locking pgmigrate.Locking, migrations []pgmigrate.Migration, migration pgmigrate.Migration, step *indexBuildStep) (bool, error) {
	var ran bool
	attempt := func(ctx context.Context) error {
		recorded, err := s.applyMigrationOnce(ctx, locking, migrations, migration, step)
		ran = ran || recorded
		return err
	}
	if migration.Name == documentBlockPositionMigration {
		err := locking.RetryTableLockTimeouts(ctx, "migration "+migration.Name, "document_blocks", attempt)
		return ran, err
	}
	err := locking.RetryLockTimeouts(ctx, migration.Name, attempt)
	return ran, err
}

func (s *Store) applyMigrationOnce(ctx context.Context, locking pgmigrate.Locking, migrations []pgmigrate.Migration, migration pgmigrate.Migration, step *indexBuildStep) (bool, error) {
	if migration.NonTransactional {
		return s.applyNonTransactionalMigration(ctx, locking, migrations, migration, step)
	}
	var fixes []pgmigrate.Fix
	var ran bool
	err := s.inMigrationLockTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if err := locking.Pin(ctx, tx); err != nil {
			return fmt.Errorf("pin the runner's settings: %w", err)
		}
		applied, recorded, err := pgmigrate.RecheckRecorded(ctx, tx, versionTable, migrations, migration)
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
		if _, err := tx.Exec(ctx, "select pg_current_xact_id()", pgx.QueryExecModeExec); err != nil {
			return fmt.Errorf("take the migration's transaction id: %w", err)
		}
		if migration.Name == documentBlockPositionMigration {
			if err := locking.LockTableGivingWay(ctx, tx, migration.Name, "document_blocks", pgmigrate.AccessExclusiveLock); err != nil {
				return executeError{err}
			}
		}
		if err := quietly(ctx, tx, migration.Version, func() error {
			return locking.Exec(ctx, tx, migration, s.Pool.Config().BeforeConnect)
		}); err != nil {
			return executeError{err}
		}
		return pgmigrate.Record(ctx, tx, versionTable, migration)
	})
	if err != nil {
		return false, err
	}
	pgmigrate.LogFixes(versionTable, fixes)
	return ran, nil
}

type executeError struct{ err error }

func (e executeError) Error() string { return "execute migration: " + e.err.Error() }

func (e executeError) Unwrap() error { return e.err }

func (s *Store) applyNonTransactionalMigration(ctx context.Context, locking pgmigrate.Locking, migrations []pgmigrate.Migration, migration pgmigrate.Migration, step *indexBuildStep) (ran bool, err error) {
	pooled, err := s.Pool.Acquire(ctx)
	if err != nil {
		return false, err
	}
	conn := pooled.Conn()
	if err := s.pollSessionKey(ctx, conn, migrationLockKey, migrationLockName); err != nil {
		closeAndDrop(ctx, pooled, s.lockTimeout())
		return false, err
	}
	defer func() {
		if keyErr := s.freeKeyThenClose(ctx, pooled, migrationLockKey, migrationKeyName); keyErr != nil {
			err = errors.Join(err, keyErr)
		}
	}()
	if err := locking.PinSession(ctx, conn); err != nil {
		return false, fmt.Errorf("pin the runner's settings: %w", err)
	}
	applied, fixes, err := pgmigrate.RecheckRecorded(ctx, conn, versionTable, migrations, migration)
	if err != nil {
		return false, fmt.Errorf("check migration: %w", err)
	}
	pgmigrate.LogFixes(versionTable, fixes)
	if applied {
		return false, nil
	}
	if index, ok := indexBuildOf(migration); ok {
		return s.applyMarkedBuild(ctx, locking, conn, step, markedBuild{migrations: migrations, migration: migration, index: index, declare: !s.retires(index.Name())})
	}
	if err := locking.ExecNonTransactional(ctx, conn, migration, s.Pool.Config().BeforeConnect); err != nil {
		return false, err
	}
	if err := s.afterStatement(ctx, conn); err != nil {
		return false, err
	}
	if err := pgmigrate.Record(ctx, conn, versionTable, migration); err != nil {
		return false, err
	}
	return true, nil
}

func (s *Store) afterStatement(ctx context.Context, conn *pgx.Conn) error {
	if s.afterNonTransactionalStatement == nil {
		return nil
	}
	return s.afterNonTransactionalStatement(ctx, conn)
}
