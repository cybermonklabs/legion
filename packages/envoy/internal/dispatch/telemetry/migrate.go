// Package telemetry holds Legion's event store in ClickHouse: the migrations that make it and the
// runner Dispatch's server applies them with at boot. ClickHouse reads the bus itself, with its
// NATS table engine, into a raw table, and typed tables keep one row for each event under its
// owner's id (REFERENCE.md). Dispatch writes no row: its part is the schema.
//
// The runner is Dispatch's Postgres runner's discipline over ClickHouse: the set is read by
// pgmigrate's loader and judged by its rule, each migration is applied once, in version order and
// forward only, while this process holds a Postgres advisory key of its own
// (store.WithClickHouseMigrationKey), and each applied version is a row of
// events.legion_schema_versions.
package telemetry

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"sync"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// The schema's files, <version>_<name>.up.sql, read by pgmigrate's loader. The directory is not
// named migrations: the repository's Postgres lints and edit checks read every
// packages/envoy/**/migrations/*.up.sql as Postgres.
//
//go:embed schema/*.up.sql
var schemaFiles embed.FS

// schemaDir is the directory of schemaFiles that holds the set.
const schemaDir = "schema"

// embeddedSchema is the embedded set as pgmigrate.LoadBuilt reads it, loaded once per process.
var embeddedSchema = sync.OnceValues(func() ([]pgmigrate.Migration, error) {
	return pgmigrate.LoadBuilt(schemaFiles, schemaDir)
})

// collectionToken is where a migration names the named collection of the NATS servers and the
// credential, which the deployment chooses (Config.NATSCollection). The file's text keeps the
// token, so its checksum is the same in every deployment.
const collectionToken = "{{nats_collection}}"

// collectionName is the form a named collection's name takes in a statement unquoted.
var collectionName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// CollectionName reports whether name is a named collection's name a migration can hold
// unquoted: letters, digits and _, not starting with a digit.
func CollectionName(name string) bool { return collectionName.MatchString(name) }

// versionTable is where the store records each applied migration: its version, the identity
// pgmigrate records of its file, the checksum of the text applied and when it was recorded, as
// Dispatch's schema_migrations does. The runner makes it before it reads it, so a store that never
// ran a migration reads none applied. applied_at takes the server's clock at the insert, which
// names no time of its own: the runner makes the table with CREATE TABLE IF NOT EXISTS, so a column
// it left with no default would read the epoch in every row of a store that already had the table.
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

// readRecordedStatement reads every version the store records, each once (FINAL).
const readRecordedStatement = "SELECT version, name, checksum, applied_checksum FROM events.legion_schema_versions FINAL ORDER BY version FORMAT JSONEachRow"

// Lock runs fn while the caller's process holds the runner's key, so two runners never apply at
// once: Dispatch's is store.Store.WithClickHouseMigrationKey.
type Lock func(ctx context.Context, fn func(context.Context) error) error

// Migrate applies every embedded migration client's store has not recorded, in version order,
// with the named collection collection, while lock is held, and answers the versions it applied.
// It reads the recorded versions under the key, so a version another runner recorded meanwhile is
// applied once, and judges them with pgmigrate.Reconcile before it applies anything: a version
// recorded under another file's identity refuses the run, and a version no file of the set holds,
// one a later release applied, is left as it is.
func Migrate(ctx context.Context, client *Client, lock Lock, collection string) ([]int, error) {
	migrations, err := embeddedSchema()
	if err != nil {
		return nil, fmt.Errorf("load the clickhouse migrations: %w", err)
	}
	return migrate(ctx, client, lock, collection, migrations)
}

func migrate(ctx context.Context, client *Client, lock Lock, collection string, migrations []pgmigrate.Migration) ([]int, error) {
	if !CollectionName(collection) {
		return nil, fmt.Errorf("the NATS named collection %q is not a name a statement can hold unquoted", collection)
	}
	for _, migration := range migrations {
		if migration.NonTransactional {
			return nil, fmt.Errorf("clickhouse migration %s carries the Postgres runner's non-transactional marker, which this runner has no use for; none applied", migration.Name)
		}
	}
	var applied []int
	err := lock(ctx, func(ctx context.Context) error {
		if err := client.Exec(ctx, versionTableDDL); err != nil {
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
			if err := apply(ctx, client, migration, collection); err != nil {
				return err
			}
			applied = append(applied, migration.Version)
		}
		return nil
	})
	return applied, err
}

// refusal is Reconcile's refusal of the store's recorded versions, in this runner's words.
// pgmigrate's own message offers a reset, which drops the database and migrates it from empty:
// that fits Dispatch's Postgres, whose rows Dispatch writes again, and not this store, which holds
// the bus's history and nothing writes again. It unwraps to the refusals, so pgmigrate.IsRefusal
// still finds them.
type refusal struct {
	message string
	err     error
}

func (r *refusal) Error() string { return r.message }
func (r *refusal) Unwrap() error { return r.err }

// refused is err, Reconcile's joined refusals, as a refusal naming each version and what the store
// and this build hold, and the remedy that keeps the store's rows.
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

// recordedRow is one row of versionTable as JSONEachRow answers it.
type recordedRow struct {
	Version         int    `json:"version"`
	Name            string `json:"name"`
	Checksum        string `json:"checksum"`
	AppliedChecksum string `json:"applied_checksum"`
}

// readRecorded reads every version the store records, each once (FINAL).
func readRecorded(ctx context.Context, client *Client) ([]pgmigrate.Recorded, error) {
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

// apply runs each statement of migration, then records it. ClickHouse has no transaction around
// DDL, so a migration that fails part way leaves the statements before the failed one applied;
// each statement of the set is written to run again over what it made, and the next run applies
// the whole file again.
func apply(ctx context.Context, client *Client, migration pgmigrate.Migration, collection string) error {
	text, err := render(migration.SQL, collection)
	if err != nil {
		return fmt.Errorf("clickhouse migration %s: %w", migration.Name, err)
	}
	statements, err := Statements(text)
	if err != nil {
		return fmt.Errorf("clickhouse migration %s: %w", migration.Name, err)
	}
	for index, statement := range statements {
		if err := client.Exec(ctx, statement); err != nil {
			return fmt.Errorf("clickhouse migration %s, statement %d of %d: %w", migration.Name, index+1, len(statements), err)
		}
	}
	identity := migration.RecordedIdentity()
	row, err := json.Marshal(recordedRow{Version: migration.Version, Name: identity.Name, Checksum: identity.Checksum, AppliedChecksum: migration.Checksum})
	if err != nil {
		return err
	}
	// The statement names its table in its own literal, not through versionTable, so a scan of the
	// module's SQL reads which table it writes.
	if err := client.Exec(ctx, "INSERT INTO events.legion_schema_versions (version, name, checksum, applied_checksum) FORMAT JSONEachRow\n"+string(row)); err != nil {
		return fmt.Errorf("record clickhouse migration %s: %w", migration.Name, err)
	}
	return nil
}

// render is text with collectionToken replaced by collection. A token of another name refuses
// the file, since nothing would fill it.
func render(text, collection string) (string, error) {
	rendered := strings.ReplaceAll(text, collectionToken, collection)
	if strings.Contains(rendered, "{{") {
		return "", errors.New("it holds a {{...}} token other than " + collectionToken)
	}
	return rendered, nil
}

// Statements splits text into its statements at each semicolon outside a quoted string, a quoted
// name and a comment, since ClickHouse's HTTP interface takes one statement a request. A
// statement that holds nothing but comments and space is dropped. A string, a name or a block
// comment left open refuses the text.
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

// closing is the index of the quote that closes the one at open, ClickHouse's way: a backslash
// escapes the byte after it, and the quote written twice stands for itself.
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
