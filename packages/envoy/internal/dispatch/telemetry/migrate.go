package telemetry

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

//go:embed schema/*.up.sql
var schemaFiles embed.FS

const schemaDir = "schema"

var embeddedSchema = sync.OnceValues(func() ([]pgmigrate.Migration, error) {
	return pgmigrate.LoadBuilt(schemaFiles, schemaDir)
})

const versionTable = "events.legion_schema_versions"

const versionTableDDL = `CREATE TABLE IF NOT EXISTS events.legion_schema_versions (
    version UInt64,
    name String,
    checksum String,
    applied_checksum String,
    applied_at DateTime64(3, 'UTC') DEFAULT now64(3, 'UTC')
) ENGINE = ReplicatedReplacingMergeTree
ORDER BY version
SETTINGS fsync_after_insert = 1, fsync_part_directory = 1`

const readRecordedStatement = "SELECT version, name, checksum, applied_checksum FROM events.legion_schema_versions FINAL ORDER BY version FORMAT JSONEachRow"

// Lock runs fn while its caller holds the key that one runner of the migrations holds at a time.
// held answers an error once the session that holds the key has ended, after which another runner
// can hold it.
type Lock func(ctx context.Context, fn func(ctx context.Context, held func(context.Context) error) error) error

func Migrate(ctx context.Context, client *Client, lock Lock) ([]int, error) {
	migrations, err := embeddedSchema()
	if err != nil {
		return nil, fmt.Errorf("load the clickhouse migrations: %w", err)
	}
	return migrate(ctx, client, lock, migrations)
}

// Unlocked is a Lock that holds no key, for a store that has one runner.
func Unlocked(ctx context.Context, fn func(context.Context, func(context.Context) error) error) error {
	return fn(ctx, func(context.Context) error { return nil })
}

// MigrateBefore applies the embedded migrations older than version, as the store of the release
// before that migration holds them, with no key held: a test then stores rows as that release would
// and applies the rest with Migrate (timeline_stored_test.go, repository_ci_test.go).
func MigrateBefore(ctx context.Context, client *Client, version int) ([]int, error) {
	return migrateRelease(ctx, client, func(migration pgmigrate.Migration) bool { return migration.Version < version })
}

// baseLacks is how many of the newest migrations MigrateBase leaves out where the change adds none, so
// that one pass of the runner over its store applies several: cmd/dispatch's boot test applies one.
const baseLacks = 2

// MigrateBase applies the embedded migrations whose versions the schema files named in base have, with
// no key held: the store that the change's own migrations meet (telemetrytest/cmd/storestate). A file
// renamed since then keeps its version, and a store that recorded the version skips it. Where the
// change adds a file, the store holds every version of base, so that a file older than base's newest
// runs after it, as a running store applies it. Where base has every version, or names no file, the
// baseLacks newest stay out.
func MigrateBase(ctx context.Context, client *Client, base []string) ([]int, error) {
	migrations, err := embeddedSchema()
	if err != nil {
		return nil, fmt.Errorf("load the clickhouse migrations: %w", err)
	}
	held := make(map[int]bool, len(migrations))
	added := false
	for _, migration := range migrations {
		held[migration.Version] = slices.ContainsFunc(base, func(name string) bool {
			return strings.HasPrefix(name, strconv.Itoa(migration.Version)+"_")
		})
		added = added || !held[migration.Version]
	}
	if len(base) == 0 || !added {
		for index, migration := range migrations {
			held[migration.Version] = index < len(migrations)-baseLacks
		}
	}
	return migrateRelease(ctx, client, func(migration pgmigrate.Migration) bool { return held[migration.Version] })
}

func migrateRelease(ctx context.Context, client *Client, holds func(pgmigrate.Migration) bool) ([]int, error) {
	migrations, err := embeddedSchema()
	if err != nil {
		return nil, fmt.Errorf("load the clickhouse migrations: %w", err)
	}
	release := slices.DeleteFunc(slices.Clone(migrations), func(migration pgmigrate.Migration) bool { return !holds(migration) })
	applied, err := migrate(ctx, client, Unlocked, release)
	if err != nil {
		return applied, err
	}
	recorded, err := readRecorded(ctx, client)
	if err != nil {
		return applied, err
	}
	for _, row := range recorded {
		if !slices.ContainsFunc(release, func(migration pgmigrate.Migration) bool { return migration.Version == row.Version }) {
			return applied, fmt.Errorf("the store records clickhouse migration %d, which the release asked for does not hold", row.Version)
		}
	}
	return applied, nil
}

func migrate(ctx context.Context, client *Client, lock Lock, migrations []pgmigrate.Migration) ([]int, error) {
	for _, migration := range migrations {
		if migration.NonTransactional {
			return nil, fmt.Errorf("clickhouse migration %s carries the Postgres runner's non-transactional marker, which this runner has no use for; none applied", migration.Name)
		}
	}
	var applied []int
	err := lock(ctx, func(ctx context.Context, held func(context.Context) error) error {
		exec := func(ctx context.Context, statement string) error {
			if err := held(ctx); err != nil {
				return fmt.Errorf("the run no longer holds the migration key, so it sends no further statement: %w", err)
			}
			return client.Exec(ctx, statement)
		}
		if os.Getenv("TELEMETRY_MIGRATION_PHASE_PROBE") == "1" {
			fmt.Println("TELEMETRY_MIGRATION_BEGIN create version table")
		}
		if err := exec(ctx, versionTableDDL); err != nil {
			return fmt.Errorf("make %s: %w", versionTable, err)
		}
		recorded, err := readRecorded(ctx, client)
		if err != nil {
			return err
		}
		if _, err := pgmigrate.Reconcile(migrations, recorded); err != nil {
			if pgmigrate.IsRefusal(err) {
				return refused(err)
			}
			return pgmigrate.Labelled(versionTable, err)
		}
		done := make(map[int]bool, len(recorded))
		for _, row := range recorded {
			done[row.Version] = true
		}
		for _, migration := range migrations {
			if done[migration.Version] {
				continue
			}
			if err := apply(ctx, exec, migration); err != nil {
				return err
			}
			applied = append(applied, migration.Version)
		}
		return nil
	})
	return applied, err
}

type refusal struct {
	message string
	err     error
}

func (r *refusal) Error() string { return r.message }
func (r *refusal) Unwrap() error { return r.err }

func refused(err error) error {
	errs := []error{err}
	if joined, ok := err.(interface{ Unwrap() []error }); ok {
		errs = joined.Unwrap()
	}
	var versions []string
	for _, each := range errs {
		var one *pgmigrate.Refusal
		switch {
		case !errors.As(each, &one):
			versions = append(versions, each.Error())
		case one.Text:
			versions = append(versions, fmt.Sprintf("version %d: the store applied text with sha256 %s, which this build's file %s does not name", one.Recorded.Version, one.Recorded.Applied, one.File.Identity()))
		default:
			versions = append(versions, fmt.Sprintf("version %d: the store records %s, and this build's file is %s", one.Recorded.Version, one.Recorded.Identity, one.File.Identity()))
		}
	}
	return &refusal{
		message: "clickhouse migrations refused, none applied: " + strings.Join(versions, "; ") +
			". A file the store has applied stays as it shipped: put that file back and make the change a migration of its own." +
			" The store holds the bus's history, which nothing writes again, so do not clear it to pass this check",
		err: err,
	}
}

type recordedRow struct {
	Version         int    `json:"version"`
	Name            string `json:"name"`
	Checksum        string `json:"checksum"`
	AppliedChecksum string `json:"applied_checksum"`
}

func readRecorded(ctx context.Context, client *Client) ([]pgmigrate.Recorded, error) {
	if os.Getenv("TELEMETRY_MIGRATION_PHASE_PROBE") == "1" {
		fmt.Println("TELEMETRY_MIGRATION_BEGIN read recorded versions")
	}
	answer, err := client.Query(ctx, readRecordedStatement)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", versionTable, err)
	}
	var recorded []pgmigrate.Recorded
	for line := range strings.Lines(answer) {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var row recordedRow
		if err := json.Unmarshal([]byte(line), &row); err != nil {
			return nil, fmt.Errorf("read %s: a row that is not JSON: %w", versionTable, err)
		}
		recorded = append(recorded, pgmigrate.Recorded{
			Version:  row.Version,
			Identity: pgmigrate.Identity{Name: row.Name, Checksum: row.Checksum},
			Applied:  row.AppliedChecksum,
		})
	}
	return recorded, nil
}

func apply(ctx context.Context, exec func(ctx context.Context, statement string) error, migration pgmigrate.Migration) error {
	statements, err := Statements(migration.SQL)
	if err != nil {
		return fmt.Errorf("clickhouse migration %s: %w", migration.Name, err)
	}
	probe := os.Getenv("TELEMETRY_MIGRATION_PHASE_PROBE") == "1"
	started := time.Now()
	var slowest time.Duration
	var slowestStatement int
	for index, statement := range statements {
		if probe {
			fmt.Printf("TELEMETRY_MIGRATION_BEGIN version=%d statement=%d\n", migration.Version, index+1)
		}
		startedStatement := time.Now()
		if err := exec(ctx, statement); err != nil {
			return fmt.Errorf("clickhouse migration %s, statement %d of %d: %w", migration.Name, index+1, len(statements), err)
		}
		if elapsed := time.Since(startedStatement); elapsed > slowest {
			slowest = elapsed
			slowestStatement = index + 1
		}
	}
	identity := migration.RecordedIdentity()
	row, err := json.Marshal(recordedRow{Version: migration.Version, Name: identity.Name, Checksum: identity.Checksum, AppliedChecksum: migration.Checksum})
	if err != nil {
		return err
	}
	const insertVersion = "INSERT INTO events.legion_schema_versions (version, name, checksum, applied_checksum)"
	insert := insertVersion
	if probe {
		insert += " SETTINGS async_insert = 0"
		fmt.Printf("TELEMETRY_MIGRATION_BEGIN version=%d record async_insert=0\n", migration.Version)
	}
	startedRecord := time.Now()
	if err := exec(ctx, insert+" FORMAT JSONEachRow\n"+string(row)); err != nil {
		return fmt.Errorf("record clickhouse migration %s: %w", migration.Name, err)
	}
	if probe {
		fmt.Printf("TELEMETRY_MIGRATION version=%d statements=%d total=%s record=%s slowest_statement=%d slowest=%s\n",
			migration.Version, len(statements), time.Since(started), time.Since(startedRecord), slowestStatement, slowest)
	}
	return nil
}

func Statements(text string) ([]string, error) {
	var statements []string
	start, code := 0, false
	keep := func(end int) {
		if statement := strings.TrimSpace(text[start:end]); statement != "" && code {
			statements = append(statements, statement)
		}
		start, code = end+1, false
	}
	for i := 0; i < len(text); i++ {
		switch c := text[i]; {
		case c == '-' && strings.HasPrefix(text[i:], "--"):
			end := strings.IndexByte(text[i:], '\n')
			if end < 0 {
				i = len(text)
			} else {
				i += end
			}
		case c == '/' && strings.HasPrefix(text[i:], "/*"):
			end := strings.Index(text[i+2:], "*/")
			if end < 0 {
				return nil, errors.New("a block comment is left open at byte " + strconv.Itoa(i))
			}
			i += end + 3
		case c == '\'' || c == '"' || c == '`':
			end, ok := closing(text, i)
			if !ok {
				return nil, fmt.Errorf("a %c-quoted string or name is left open at byte %d", c, i)
			}
			i, code = end, true
		case c == ';':
			keep(i)
		case c != ' ' && c != '\t' && c != '\n' && c != '\r':
			code = true
		}
	}
	keep(len(text))
	return statements, nil
}

func closing(text string, open int) (int, bool) {
	quote := text[open]
	for i := open + 1; i < len(text); i++ {
		switch text[i] {
		case '\\':
			i++
		case quote:
			if i+1 < len(text) && text[i+1] == quote {
				i++
				continue
			}
			return i, true
		}
	}
	return 0, false
}
