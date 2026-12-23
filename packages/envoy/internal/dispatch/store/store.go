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
	Pool                           *Pool
	TextVersionsReachMargin        time.Duration
	IssueSessionsFillRows          int
	afterNonTransactionalStatement func(ctx context.Context, conn *pgx.Conn) error
	beforeBaseline                 func(ctx context.Context) error
	inBaseline                     func(ctx context.Context) error
	retirementHooks                retirementHooks
	locking                        pgmigrate.Locking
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

// EmbeddedVersions reads this build's forward migrations in version order.
func EmbeddedVersions() ([]pgmigrate.Migration, error) {
	return pgmigrate.LoadBuilt(migrationFiles, "migrations")
}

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

// Migrate applies embedded migrations in version order. Unmarked files commit with their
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
// It loads and checks the embedded set once per process (embeddedMigrations): every later call of
// it, or of MigrateThrough, applies the set that load read, or refuses with the error that load
// gave. The files are fixed in the binary, so a second load would read the same set, and a process
// that runs many database subcommands, as cmd/dispatch's tests do, would otherwise read, hash and
// check every file again at each, about 100 ms of each run on a database that owes no migration.
func (s *Store) Migrate(ctx context.Context) error {
	return s.migrateSet(ctx, embeddedMigrations, math.MaxInt)
}

// MigrateForServing checks every recorded version but leaves optional indexes
// to MigrateDeferredIndexes once the HTTP server is ready.
func (s *Store) MigrateForServing(ctx context.Context) error {
	migrations, err := s.loadSet(embeddedMigrations)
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
	migrations, err := s.loadSet(embeddedMigrations)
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

func deferredIndexVersion(version int) bool {
	switch version {
	case 20261221100612, 20261221120305, 20261221211037,
		20261222175303, 20261222175305, 20261222175310:
		return true
	}
	return false
}

const deferredIndexKey int64 = 0x494e424f58494458

// MigrateThrough is Migrate for the embedded migrations numbered version or below alone: it leaves
// the schema a release whose newest migration is version leaves, and a later Migrate applies the
// rest, as the next release's boot does over that deployment. It refuses a version no embedded
// migration carries, which names no release. Tests read a store as an earlier release left it
// through it (cmd/dispatch's supertag node tests).
func (s *Store) MigrateThrough(ctx context.Context, version int) error {
	return s.migrateSet(ctx, embeddedMigrations, version)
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

// MigrateVersions applies unrecorded migrations in version order. It reads the files at the
// root of fsys, or the embedded set if fsys is nil. Nil versions selects all migrations.
// An empty, non-nil list selects none. If the set cannot be loaded or lacks a listed version,
// no migration is applied.
// A database copy needs exactly the versions its source recorded because migrations merge out
// of version order. The next boot's Migrate applies every version the copy has not recorded.
func (s *Store) MigrateVersions(ctx context.Context, fsys fs.FS, versions []int) error {
	load := embeddedMigrations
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
// a test that reads what the runner records of a file (pgmigrate.Migration.AppliedChecksum).
func EmbeddedMigrations() ([]pgmigrate.Migration, error) {
	set, err := embeddedMigrations()
	return slices.Clone(set), err
}

// MigrationText is the whole text of the embedded forward migration numbered version, comments
// included, as the runner applies it. It refuses a version no embedded forward migration carries,
// and one that two carry. A caller that names an operator's remedy reads a migration's statement
// here rather than keeping a second copy of it (graphcensus' refusal without its indexes).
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
	return s.applyPending(ctx, migrations, pgmigrate.Through(version))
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

func (s *Store) applyPending(ctx context.Context, migrations []pgmigrate.Migration, selected func(int) bool) error {
	run := s.locking.ForRun()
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
	for _, migration := range plan.Steps {
		if err := s.applyMigrationWith(ctx, run, migrations, migration); err != nil {
			return fmt.Errorf("apply migration %d: %w", migration.Version, err)
		}
	}
	return nil
}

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

var migrationLockBackoff = retry.Backoff{Base: KeyPollFirstPause, Cap: KeyPollMaxPause}

// NextKeyPollPause is the pause after pause in a poll for a session-level advisory key: twice
// pause, at most KeyPollMaxPause, or KeyPollFirstPause when pause is not positive.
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
	return s.applyMigrationWith(ctx, s.locking, migrations, migration)
}

func (s *Store) applyMigrationWith(ctx context.Context, locking pgmigrate.Locking, migrations []pgmigrate.Migration, migration pgmigrate.Migration) error {
	return locking.RetryLockTimeouts(ctx, migration.Name, func(ctx context.Context) error {
		return s.applyMigrationOnce(ctx, locking, migrations, migration)
	})
}

func (s *Store) applyMigrationOnce(ctx context.Context, locking pgmigrate.Locking, migrations []pgmigrate.Migration, migration pgmigrate.Migration) error {
	if migration.NonTransactional {
		return s.applyNonTransactionalMigration(ctx, locking, migrations, migration)
	}
	var fixes []pgmigrate.Fix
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
		if _, err := tx.Exec(ctx, "select pg_current_xact_id()", pgx.QueryExecModeExec); err != nil {
			return fmt.Errorf("take the migration's transaction id: %w", err)
		}
		if err := locking.Exec(ctx, tx, migration, s.Pool.Config().BeforeConnect); err != nil {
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

type executeError struct{ err error }

func (e executeError) Error() string { return "execute migration: " + e.err.Error() }

func (e executeError) Unwrap() error { return e.err }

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
		closeAndDrop(ctx, pooled, s.lockTimeout())
		return err
	}
	defer func() {
		if keyErr := s.freeKeyThenClose(ctx, pooled, key, keyName); keyErr != nil {
			err = errors.Join(err, keyErr)
		}
	}()
	if err := locking.PinSession(ctx, conn); err != nil {
		return fmt.Errorf("pin the runner's settings: %w", err)
	}
	applied, fixes, err := pgmigrate.RecheckRecorded(ctx, conn, versionTable, migrations, migration)
	if err != nil {
		return fmt.Errorf("check migration: %w", err)
	}
	pgmigrate.LogFixes(versionTable, fixes)
	if applied {
		return nil
	}
	if err := exec(ctx, conn, migration, s.Pool.Config().BeforeConnect); err != nil {
		return err
	}
	if s.afterNonTransactionalStatement != nil {
		if err := s.afterNonTransactionalStatement(ctx, conn); err != nil {
			return err
		}
	}
	return pgmigrate.Record(ctx, conn, versionTable, migration)
}
