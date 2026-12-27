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
	"sync/atomic"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/retry"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/pgdsn"
	"github.com/sjawhar/envoy/poolguard"
)

type Store struct {
	Pool                           *Pool
	TextVersionsReachMargin        time.Duration
	IssueSessionsFillRows          int
	CursorFillBatchSize            int
	afterNonTransactionalStatement func(ctx context.Context, conn *pgx.Conn) error
	afterRunKey                    func(ctx context.Context) error
	beforeBaseline                 func(ctx context.Context) error
	inBaseline                     func(ctx context.Context) error
	retirementHooks                retirementHooks
	locking                        pgmigrate.Locking
	ranking                        atomic.Pointer[SearchRanking]
	largeTableBytes                int64
	budget                         time.Duration
	noLongerOwed                   []string
	markedBuildBytes               func(ctx context.Context, q pgmigrate.Querier, table string) (int64, error)
	statementCheck                 statementCheck
	migrations                     []pgmigrate.Migration
	owable                         struct {
		once    sync.Once
		indexes []OwableIndex
		err     error
	}
	superseded            []SupersededMigration
	admitted              pgmigrate.AdmittedTexts
	owedIndexBuildTimeout time.Duration
	owedIndexDropTimeout  time.Duration
	afterOwedBuildFailure func(ctx context.Context, index string)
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

const poolSizeParam = "pool_max_conns"

const DSNSetting = "DATABASE_URL"

type OpenOption func(*openOptions)

type openOptions struct {
	budget              int
	hasBudget           bool
	maxConnIdleTime     time.Duration
	hasMaxConnIdleTime  bool
	largeTableBytes     int64
	hasLargeTableBytes  bool
	extraMigrations     fs.FS
	indexBuildBudget    time.Duration
	hasIndexBuildBudget bool
	noLongerOwed        []string
	admitted            pgmigrate.AdmittedTexts
}

func WithPoolBudget(budget int) OpenOption {
	return func(options *openOptions) {
		options.budget = budget
		options.hasBudget = true
	}
}

func WithMaxConnIdleTime(idle time.Duration) OpenOption {
	return func(options *openOptions) {
		options.maxConnIdleTime = idle
		options.hasMaxConnIdleTime = true
	}
}

func WithAdmittedTexts(texts pgmigrate.AdmittedTexts) OpenOption {
	return func(options *openOptions) {
		options.admitted = texts
	}
}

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
	if options.hasIndexBuildBudget && options.indexBuildBudget <= 0 {
		return nil, fmt.Errorf("store.WithIndexBuildBudget(%s): the small-build budget is a positive duration", options.indexBuildBudget)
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

var sessionSettings = map[string]string{"jit": "off", "default_transaction_isolation": "read committed"}

func applySessionSettings(config *pgx.ConnConfig) {
	for name, value := range sessionSettings {
		pgdsn.SetRuntimeParam(config.RuntimeParams, name, value)
	}
}

func PoolConfig(databaseURL string) (*pgxpool.Config, error) {
	config, err := pgxpool.ParseConfig(databaseURL)
	if err != nil {
		return nil, pgdsn.ConnectError(DSNSetting, databaseURL, err)
	}
	config.AfterConnect = scanTimestampsInUTC
	config.ConnConfig.AfterConnect = recordDefaultStatementTimeout
	applySessionSettings(config.ConnConfig)
	return config, nil
}

func ConnConfig(databaseURL string) (*pgx.ConnConfig, error) {
	config, err := pgx.ParseConfig(databaseURL)
	if err != nil {
		return nil, pgdsn.ConnectError(DSNSetting, databaseURL, err)
	}
	config.AfterConnect = recordDefaultStatementTimeout
	applySessionSettings(config)
	return config, nil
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

func declaresPoolSize(databaseURL string) (bool, error) {
	config, err := pgx.ParseConfig(databaseURL)
	if err != nil {
		return false, pgdsn.ConnectError(DSNSetting, databaseURL, err)
	}
	_, declared := config.RuntimeParams[poolSizeParam]
	return declared, nil
}

func (s *Store) Migrate(ctx context.Context) error {
	return s.migrateSet(ctx, s.migrationSet, math.MaxInt)
}

func (s *Store) MigrateForServing(ctx context.Context) error {
	migrations, err := s.loadSet(s.migrationSet)
	if err != nil {
		return err
	}
	_, err = s.applyPending(ctx, migrations, func(version int) bool { return !deferredIndexVersion(version) })
	return err
}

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
		if _, err := s.applyMigrationWith(ctx, s.locking.ForRun(), migrations, migration); err != nil {
			failures = append(failures, fmt.Errorf("apply migration %d: %w", migration.Version, err))
			if ctx.Err() != nil {
				break
			}
			slog.ErrorContext(ctx, "dispatch: deferred index migration failed", "migration", migration.Name, "error", err)
		}
	}
	return errors.Join(failures...)
}

func deferredIndexVersion(version int) bool {
	switch version {
	case 20261221100612, 20261221120305, 20261221211037,
		20261222175303, 20261222175305, 20261222175310:
		return true
	}
	return false
}

const deferredIndexKey int64 = 0x494e424f58494458

func (s *Store) MigrateThrough(ctx context.Context, version int) error {
	return s.migrateSet(ctx, s.migrationSet, version)
}

func (s *Store) MigrateSet(ctx context.Context, set fs.FS) error {
	return s.migrate(ctx, set)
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

func loadDirectoryMigrations(fsys fs.FS) ([]pgmigrate.Migration, error) {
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

// MigrateVersions applies the migrations of fsys, or the store's set where fsys is nil, whose
// versions are listed, or every migration where versions is nil. It answers the versions this
// call recorded, in the order it recorded them, also when it fails part way: a version another
// runner recorded first is not among them.
func (s *Store) MigrateVersions(ctx context.Context, fsys fs.FS, versions []int) ([]int, error) {
	load := s.migrationSet
	if fsys != nil {
		load = func() ([]pgmigrate.Migration, error) { return loadDirectoryMigrations(fsys) }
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

func refuseAnotherSchema(ctx context.Context, q pgmigrate.Querier) error {
	var schema *string
	var path string
	var resolved []string
	if err := q.QueryRow(ctx, `select pg_catalog.current_schema(), pg_catalog.current_setting('search_path'), `+
		resolvedSchemaNames).Scan(&schema, &path, &resolved); err != nil {
		return fmt.Errorf("read the schema the migrations would be created in: %w", err)
	}
	const remedy = "give the connection a search_path that resolves to pg_catalog and then public alone, as search_path=public in " + DSNSetting + " does"
	if schema == nil {
		return fmt.Errorf("the connection's search_path names no schema that exists, so current_schema() is null and no schema was found to create the migrations in, and Dispatch's migrations name schema %s; %s", migrationSchema, remedy)
	}
	if *schema != migrationSchema {
		return fmt.Errorf("the migrations would be created in schema %q, the connection's current_schema(), and Dispatch's migrations name schema %s; %s", *schema, migrationSchema, remedy)
	}
	if !slices.Equal(resolved, []string{"pg_catalog", migrationSchema}) {
		return fmt.Errorf("the connection's search_path %q resolves to the schemas %s, the session's temporary schema aside, and the large-table guard judges each unqualified name of a migration as PostgreSQL resolves it in pg_catalog and then %s alone; %s", path, strings.Join(resolved, ", "), migrationSchema, remedy)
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
	run.GiveWayTo = IndexBuildApplication
	return run
}

func (s *Store) applyPending(ctx context.Context, migrations []pgmigrate.Migration, selected func(int) bool) (applied []int, err error) {
	run := s.migrationRun()
	recorded, err := s.prepareVersionTableWith(ctx, run, migrations)
	if err != nil {
		return nil, err
	}
	if slices.ContainsFunc(migrations, func(m pgmigrate.Migration) bool { return selected(m.Version) && createsTextsearch(m) }) {
		if _, err := s.decideSearchRanking(ctx, s.inMigrationLockTx); err != nil {
			return nil, err
		}
		migrations = withoutTextsearchCreation(migrations)
	}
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
	if len(plan.Steps) == 0 {
		return applied, nil
	}
	runKey, err := s.takeRunKey(ctx)
	if err != nil {
		return applied, err
	}
	defer func() {
		if keyErr := s.freeRunKey(ctx, runKey); keyErr != nil {
			err = errors.Join(err, keyErr)
		}
	}()
	if s.afterRunKey != nil {
		if err := s.afterRunKey(ctx); err != nil {
			return applied, err
		}
	}
	judged := make(map[int]bool, len(plan.Steps))
	for _, step := range plan.Steps {
		judged[step.Version] = step.Baseline == nil
	}
	guard, err := s.guardRun(ctx, runKey, run, migrations, recorded, func(version int) bool { return judged[version] })
	if err != nil {
		return applied, err
	}
	migrations = withVectorUpdateWhereAllowed(migrations)
	plan.Steps = withVectorUpdateWhereAllowed(plan.Steps)
	guard.withVectorUpdateWhereAllowed()
	superseded := s.supersededByVersion()
	ctx = withIndexBuildStep(withGuardPlan(ctx, guard), &indexBuildStep{budget: s.budget, texts: &setTexts{set: migrations}})
	for _, migration := range plan.Steps {
		if entry, ok := superseded[migration.Version]; ok {
			ran, err := s.recordSupersededMigration(ctx, run, migrations, migration, entry)
			if ran {
				applied = append(applied, migration.Version)
			}
			if err != nil {
				return applied, fmt.Errorf("record superseded migration %d: %w", migration.Version, err)
			}
			continue
		}
		ran, err := s.applyMigrationWith(ctx, run, migrations, migration)
		if ran {
			applied = append(applied, migration.Version)
		}
		if err != nil {
			return applied, fmt.Errorf("apply migration %d: %w", migration.Version, err)
		}
	}
	return applied, nil
}

func (s *Store) executeBaselineWith(ctx context.Context, locking pgmigrate.Locking, migrations []pgmigrate.Migration, baseline pgmigrate.Migration) (rewritten []pgx.Identifier, recorded []int, err error) {
	err = locking.RetryLockTimeouts(ctx, baseline.Name, func(ctx context.Context) error {
		rewritten, recorded = nil, nil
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
			if err := refuseAnotherSchema(ctx, tx); err != nil {
				return fmt.Errorf("record baseline %s refused: %w", baseline.Name, err)
			}
			versions, err := pgmigrate.RecordBaseline(ctx, tx, versionTable, migrations, baseline)
			if err != nil {
				return err
			}
			tables, err := rewrittenTables(ctx, tx)
			if err != nil {
				return err
			}
			rewritten, recorded = tables, versions
			if s.inBaseline != nil {
				return s.inBaseline(ctx)
			}
			return nil
		})
	})
	if err != nil {
		return nil, nil, err
	}
	return rewritten, recorded, nil
}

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
				if ReadSQLState(err).Is(pgerrcode.LockNotAvailable) {
					return errors.Join(err, locking.GiveWayOn(ctx, conn, "baseline "+baseline.Name, name, pgmigrate.ShareUpdateExclusiveLock))
				}
				return err
			})
		})
		if err != nil {
			return fmt.Errorf("vacuum %s, which baseline %s rewrote: %w", name, baseline.Name, err)
		}
	}
	return nil
}

const migrationLockKey int64 = 8150001

const migrationKeyName = "the migration key"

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

func closeAndDrop(ctx context.Context, pooled *pgxpool.Conn, bound time.Duration) {
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), bound)
	defer cancel()
	_ = pooled.Conn().Close(cleanup)
	pooled.Release()
}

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
				return fmt.Errorf("migrations refused, none applied: %w", err)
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
	_, err := s.applyMigrationWith(ctx, s.locking, migrations, migration)
	return err
}

const documentBlockPositionMigration = "20261223223505_document_block_position.up.sql"

func (s *Store) applyMigrationWith(ctx context.Context, locking pgmigrate.Locking, migrations []pgmigrate.Migration, migration pgmigrate.Migration) (bool, error) {
	var ran bool
	attempt := func(ctx context.Context) error {
		recorded, err := s.applyMigrationOnce(ctx, locking, migrations, migration)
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

func (s *Store) applyMigrationOnce(ctx context.Context, locking pgmigrate.Locking, migrations []pgmigrate.Migration, migration pgmigrate.Migration) (bool, error) {
	if migration.NonTransactional {
		return s.applyNonTransactionalMigration(ctx, locking, migrations, migration)
	}
	var fixes []pgmigrate.Fix
	var ran bool
	err := s.inMigrationLockTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if err := locking.Pin(ctx, tx); err != nil {
			return fmt.Errorf("pin the runner's settings: %w", err)
		}
		if err := refuseAnotherSchema(ctx, tx); err != nil {
			return fmt.Errorf("migration %s refused (earlier migrations of this run may already be applied): %w", migration.Name, err)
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
				return fmt.Errorf("record baseline %s: %s records no row of the versions %v it covers, so the baseline is not recorded; the next boot applies them and records it", migration.Name, versionTable, missing)
			}
			return pgmigrate.Record(ctx, tx, versionTable, migration)
		}
		var pinned guardSettings
		if err := tx.QueryRow(ctx, "select pg_catalog.current_setting('search_path'), "+resolvedGuardSchemas+", "+resolvedSchemaNames+" from pg_catalog.pg_current_xact_id()", pgx.QueryExecModeExec).Scan(&pinned.path, &pinned.schemas, &pinned.names); err != nil {
			return fmt.Errorf("take the migration's transaction id and resolved search_path: %w", err)
		}
		if migration.Name == documentBlockPositionMigration {
			if err := locking.LockTableGivingWay(ctx, tx, migration.Name, "document_blocks", pgmigrate.AccessExclusiveLock); err != nil {
				return executeError{err}
			}
		}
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
		if err := refuseAnotherSchema(ctx, tx); err != nil {
			return fmt.Errorf("record migration %s refused: %w", migration.Name, err)
		}
		return pgmigrate.Record(ctx, tx, versionTable, migration)
	})
	if err != nil {
		return false, err
	}
	pgmigrate.LogFixes(versionTable, fixes)
	return ran, nil
}

type statementCheck interface {
	before(ctx context.Context, q pgmigrate.Querier, migration pgmigrate.Migration, piece int) error
	after(ctx context.Context, q pgmigrate.Querier, migration pgmigrate.Migration, piece int) error
}

type executeError struct{ err error }

func (e executeError) Error() string { return "execute migration: " + e.err.Error() }

func (e executeError) Unwrap() error { return e.err }

func (s *Store) applyNonTransactionalMigration(ctx context.Context, locking pgmigrate.Locking, migrations []pgmigrate.Migration, migration pgmigrate.Migration) (ran bool, err error) {
	pooled, err := s.Pool.Acquire(ctx)
	if err != nil {
		return false, err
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
		closeAndDrop(ctx, pooled, s.lockTimeout())
		return false, err
	}
	defer func() {
		if keyErr := s.freeKeyThenClose(ctx, pooled, key, keyName); keyErr != nil {
			err = errors.Join(err, keyErr)
		}
	}()
	if err := locking.PinSession(ctx, conn); err != nil {
		return false, fmt.Errorf("pin the runner's settings: %w", err)
	}
	if err := refuseAnotherSchema(ctx, conn); err != nil {
		return false, fmt.Errorf("migration %s refused (earlier migrations of this run may already be applied): %w", migration.Name, err)
	}
	applied, fixes, err := pgmigrate.RecheckRecorded(ctx, conn, versionTable, migrations, migration)
	if err != nil {
		return false, fmt.Errorf("check migration: %w", err)
	}
	pgmigrate.LogFixes(versionTable, fixes)
	if applied {
		return false, nil
	}
	if s.statementCheck != nil {
		if err := s.statementCheck.before(ctx, conn, migration, 0); err != nil {
			return false, err
		}
	}
	if index, ok := indexBuildOf(migration); ok {
		if err := s.applyMarkedBuild(ctx, locking, conn, migrations, migration, index, deferredIndexVersion(migration.Version)); err != nil {
			return false, err
		}
		return true, s.checkAfter(ctx, conn, migration)
	}
	if err := exec(ctx, conn, migration, s.Pool.Config().BeforeConnect); err != nil {
		return false, err
	}
	if err := s.afterStatement(ctx, conn); err != nil {
		return false, err
	}
	if err := s.checkAfter(ctx, conn, migration); err != nil {
		return false, err
	}
	if err := refuseAnotherSchema(ctx, conn); err != nil {
		return false, fmt.Errorf("record migration %s refused: %w", migration.Name, err)
	}
	if err := pgmigrate.Record(ctx, conn, versionTable, migration); err != nil {
		return false, err
	}
	return true, nil
}

func (s *Store) checkAfter(ctx context.Context, conn *pgx.Conn, migration pgmigrate.Migration) error {
	if s.statementCheck == nil {
		return nil
	}
	return s.statementCheck.after(ctx, conn, migration, 0)
}

func (s *Store) afterStatement(ctx context.Context, conn *pgx.Conn) error {
	if s.afterNonTransactionalStatement == nil {
		return nil
	}
	return s.afterNonTransactionalStatement(ctx, conn)
}
