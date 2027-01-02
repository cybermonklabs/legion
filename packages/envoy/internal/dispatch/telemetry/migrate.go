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

	"github.com/sjawhar/envoy/eventstoreaccess"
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

// EmbeddedSchema is the event store's migrations that this build holds, in version order.
func EmbeddedSchema() ([]pgmigrate.Migration, error) {
	migrations, err := embeddedSchema()
	if err != nil {
		return nil, fmt.Errorf("load the clickhouse migrations: %w", err)
	}
	return migrations, nil
}

func Migrate(ctx context.Context, client *eventstoreaccess.Client, lock Lock) ([]int, error) {
	migrations, err := EmbeddedSchema()
	if err != nil {
		return nil, err
	}
	return MigrateWith(ctx, client, lock, migrations)
}

// MigrateWith applies those of migrations that the store does not record, in their order, while lock
// holds the key.
func MigrateWith(ctx context.Context, client *eventstoreaccess.Client, lock Lock, migrations []pgmigrate.Migration) ([]int, error) {
	for _, migration := range migrations {
		if migration.NonTransactional {
			return nil, fmt.Errorf("clickhouse migration %s carries the Postgres runner's non-transactional marker, which this runner has no use for; none applied", migration.Name)
		}
	}
	var applied []int
	err := lock(ctx, func(ctx context.Context, held func(context.Context) error) error {
		send := migrationExecutor(client)
		exec := func(ctx context.Context, statement string) error {
			if err := held(ctx); err != nil {
				return fmt.Errorf("the run no longer holds the migration key, so it sends no further statement: %w", err)
			}
			return send(ctx, statement)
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

const replicaQuorumParameter = "{event_store_replica_count:UInt32}"

func migrationExecutor(client *eventstoreaccess.Client) func(context.Context, string) error {
	quorum := 0
	return func(ctx context.Context, statement string) error {
		if strings.HasPrefix(statement, "CREATE OR REPLACE VIEW events.public_session_keys\n") {
			status, err := client.Query(ctx, statement)
			if err != nil {
				return err
			}
			quorum, err = evidenceReplicaQuorum(status)
			if err == nil && quorum > 1 {
				select {
				case <-time.After(time.Minute):
				case <-ctx.Done():
					return ctx.Err()
				}
			}
			return err
		}
		if strings.Contains(statement, replicaQuorumParameter) {
			if quorum == 0 {
				return errors.New("the ownership fill needs the replica acknowledgements for its lookup view")
			}
			statement = strings.ReplaceAll(statement, replicaQuorumParameter, strconv.Itoa(quorum))
		}
		return client.Exec(ctx, statement)
	}
}

func evidenceReplicaQuorum(status string) (int, error) {
	replicas := 0
	for line := range strings.Lines(strings.TrimSpace(status)) {
		fields := strings.Split(line, "\t")
		if len(fields) != 5 || fields[2] != "OK" {
			return 0, errors.New("ClickHouse did not confirm the ownership lookup on every replica")
		}
		replicas++
	}
	if replicas == 0 {
		return 0, errors.New("ClickHouse returned no replica acknowledgements for the ownership lookup")
	}
	return replicas, nil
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

func readRecorded(ctx context.Context, client *eventstoreaccess.Client) ([]pgmigrate.Recorded, error) {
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
	for index, statement := range statements {
		if err := exec(ctx, statement); err != nil {
			return fmt.Errorf("clickhouse migration %s, statement %d of %d: %w", migration.Name, index+1, len(statements), err)
		}
	}
	identity := migration.RecordedIdentity()
	row, err := json.Marshal(recordedRow{Version: migration.Version, Name: identity.Name, Checksum: identity.Checksum, AppliedChecksum: migration.Checksum})
	if err != nil {
		return err
	}
	if err := exec(ctx, "INSERT INTO events.legion_schema_versions (version, name, checksum, applied_checksum) FORMAT JSONEachRow\n"+string(row)); err != nil {
		return fmt.Errorf("record clickhouse migration %s: %w", migration.Name, err)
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
