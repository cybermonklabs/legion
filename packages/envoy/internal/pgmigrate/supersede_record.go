package pgmigrate

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/jackc/pgx/v5"
)

func acceptsApplied(set []Migration, m Migration, checksum string) bool {
	if m.acceptsText(checksum) {
		return true
	}
	newer, ok := SupersededBy(set, m)
	return ok && newer.acceptsText(checksum)
}

// RecordSuperseding records migration and its superseded file in one statement, preserving any
// existing superseded row while still refusing a conflict on migration's own version.
func RecordSuperseding(ctx context.Context, q versionTable, table string, set []Migration, migration Migration) error {
	if migration.Supersedes == nil {
		return Record(ctx, q, table, migration)
	}
	old, ok := supersededMigration(set, *migration.Supersedes)
	if !ok {
		return fmt.Errorf("record migration %s: superseded identity %s is not in the set", migration.Name, *migration.Supersedes)
	}
	newID, oldID := migration.RecordedIdentity(), old.RecordedIdentity()
	insert := `with applied as (
		insert into ` + pgx.Identifier{table}.Sanitize() + ` (version, name, checksum, applied_checksum)
		values ($1::bigint, $2, $3, $4) returning applied_checksum
	) insert into ` + pgx.Identifier{table}.Sanitize() + ` (version, name, checksum, applied_checksum)
		select $5::bigint, $6, $7, applied_checksum from applied where false on conflict (version) do nothing`
	if _, err := q.Exec(ctx, insert, pgx.QueryExecModeExec, migration.Version, newID.Name, newID.Checksum, migration.AppliedChecksum(), old.Version, oldID.Name, oldID.Checksum); err != nil {
		return fmt.Errorf("record migration %s and its superseded file %s: %w", migration.Name, old.Name, err)
	}
	return nil
}

// RepairSuperseded records a missing superseded row from the actual text recorded for migration.
// It executes neither migration's SQL.
func RepairSuperseded(ctx context.Context, q versionTable, table string, set []Migration, migration Migration) error {
	if migration.Supersedes == nil {
		return nil
	}
	old, ok := supersededMigration(set, *migration.Supersedes)
	if !ok {
		return fmt.Errorf("repair migration %s: superseded identity %s is not in the set", migration.Name, *migration.Supersedes)
	}
	id := old.RecordedIdentity()
	insert := `insert into ` + pgx.Identifier{table}.Sanitize() + ` (version, name, checksum, applied_checksum)
		select $1::bigint, $2, $3, coalesce(applied_checksum, checksum) from ` + pgx.Identifier{table}.Sanitize() + `
		where version = $4::bigint on conflict (version) do nothing`
	if _, err := q.Exec(ctx, insert, pgx.QueryExecModeExec, old.Version, id.Name, id.Checksum, migration.Version); err != nil {
		return fmt.Errorf("record missing skip of %s by %s: %w", old.Name, migration.Name, err)
	}
	return nil
}

// LogSuperseded logs a committed skip when the table records migration's text under the old file.
func LogSuperseded(ctx context.Context, q Querier, table string, set []Migration, migration Migration) {
	if migration.Supersedes == nil {
		return
	}
	old, ok := supersededMigration(set, *migration.Supersedes)
	if !ok {
		return
	}
	var applied *string
	if err := q.QueryRow(ctx, "select applied_checksum from "+pgx.Identifier{table}.Sanitize()+" where version = $1::bigint", pgx.QueryExecModeExec, old.Version).Scan(&applied); err == nil && applied != nil && !old.acceptsText(*applied) && migration.acceptsText(*applied) {
		slog.InfoContext(ctx, "pgmigrate: skipped a superseded migration", "table", table, "skipped", old.Name, "superseder", migration.Name)
	}
}
