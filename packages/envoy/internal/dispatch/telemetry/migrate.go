package telemetry

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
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

type Lock func(ctx context.Context, fn func(context.Context) error) error

// ProbeLogf is a timing probe (INFRA-9347 r4 profile only).
var ProbeLogf = func(string, ...any) {}

// ProbeAfterStatement is a timing probe (INFRA-9347 r4 option F only).
var ProbeAfterStatement func(context.Context, string) error

func probeHead(statement string) string {
	var kept []string
	for line := range strings.Lines(statement) {
		if !strings.HasPrefix(strings.TrimSpace(line), "--") {
			kept = append(kept, line)
		}
	}
	text := strings.Join(strings.Fields(strings.Join(kept, " ")), " ")
	return text[:min(len(text), 110)]
}

func Migrate(ctx context.Context, client *Client, lock Lock) ([]int, error) {
	migrations, err := embeddedSchema()
	if err != nil {
		return nil, fmt.Errorf("load the clickhouse migrations: %w", err)
	}
	return migrate(ctx, client, lock, migrations)
}

// MigrateBefore applies the embedded migrations older than version, as the store of the release
// before that migration holds them, with no key held: a test then stores rows as that release would
// and applies the rest with Migrate (timeline_stored_test.go, repository_ci_test.go).
func MigrateBefore(ctx context.Context, client *Client, version int) ([]int, error) {
	migrations, err := embeddedSchema()
	if err != nil {
		return nil, fmt.Errorf("load the clickhouse migrations: %w", err)
	}
	var before []pgmigrate.Migration
	for _, migration := range migrations {
		if migration.Version < version {
			before = append(before, migration)
		}
	}
	applied, err := migrate(ctx, client, func(ctx context.Context, fn func(context.Context) error) error { return fn(ctx) }, before)
	if err != nil {
		return applied, err
	}
	recorded, err := readRecorded(ctx, client)
	if err != nil {
		return applied, err
	}
	for _, row := range recorded {
		if row.Version >= version {
			return applied, fmt.Errorf("the store records clickhouse migration %d, so it holds a later schema than the release before %d", row.Version, version)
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
	err := lock(ctx, func(ctx context.Context) error {
		probeStart := time.Now()
		if err := client.Exec(ctx, versionTableDDL); err != nil {
			return fmt.Errorf("make %s: %w", versionTable, err)
		}
		ProbeLogf("probe: migrate: version table DDL %d ms", time.Since(probeStart).Milliseconds())
		probeStart = time.Now()
		recorded, err := readRecorded(ctx, client)
		if err != nil {
			return err
		}
		ProbeLogf("probe: migrate: read recorded %d ms, %d rows", time.Since(probeStart).Milliseconds(), len(recorded))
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
			if err := apply(ctx, client, migration); err != nil {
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

func apply(ctx context.Context, client *Client, migration pgmigrate.Migration) error {
	statements, err := Statements(migration.SQL)
	if err != nil {
		return fmt.Errorf("clickhouse migration %s: %w", migration.Name, err)
	}
	migrationStart := time.Now()
	for index, statement := range statements {
		statementStart := time.Now()
		if err := client.Exec(ctx, statement); err != nil {
			return fmt.Errorf("clickhouse migration %s, statement %d of %d: %w", migration.Name, index+1, len(statements), err)
		}
		if ProbeAfterStatement != nil {
			if err := ProbeAfterStatement(ctx, statement); err != nil {
				return fmt.Errorf("probe: after clickhouse migration %s, statement %d of %d: %w", migration.Name, index+1, len(statements), err)
			}
		}
		ProbeLogf("probe: stmt\t%s\t%d/%d\t%d\t%s", migration.Name, index+1, len(statements), time.Since(statementStart).Milliseconds(), probeHead(statement))
	}
	recordStart := time.Now()
	identity := migration.RecordedIdentity()
	row, err := json.Marshal(recordedRow{Version: migration.Version, Name: identity.Name, Checksum: identity.Checksum, AppliedChecksum: migration.Checksum})
	if err != nil {
		return err
	}
	if err := client.Exec(ctx, "INSERT INTO events.legion_schema_versions (version, name, checksum, applied_checksum) FORMAT JSONEachRow\n"+string(row)); err != nil {
		return fmt.Errorf("record clickhouse migration %s: %w", migration.Name, err)
	}
	ProbeLogf("probe: migration\t%s\t%d statements\t%d ms\trecord %d ms", migration.Name, len(statements), time.Since(migrationStart).Milliseconds(), time.Since(recordStart).Milliseconds())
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

type Grant struct {
	Privileges  string
	On          string
	GrantOption bool
}

var SchemaGrants = []Grant{
	{Privileges: "SELECT, INSERT, CREATE TABLE, CREATE VIEW, ALTER TABLE, ALTER VIEW, DROP TABLE, DROP VIEW", On: "events.*", GrantOption: true},
	{Privileges: "CREATE ROLE, CLUSTER", On: "*.*"},
	{Privileges: "ALTER ROLE", On: RoleReader},
	{Privileges: "ALTER ROLE", On: RoleDispatchReader},
}

var BusWriterGrants = []Grant{
	{Privileges: "INSERT, SELECT", On: "events.bus_in"},
}

const (
	RoleReader         = "legion_reader"
	RoleDispatchReader = "legion_dispatch_reader"
	RoleBusWriter      = "legion_bus_writer"
)
