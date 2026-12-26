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
// It returns newly inserted versions, with migration first.
func RecordSuperseding(ctx context.Context, q versionTable, table string, set []Migration, migration Migration) ([]int, error) {
	if migration.Supersedes == nil {
		if err := Record(ctx, q, table, migration); err != nil {
			return nil, err
		}
		return []int{migration.Version}, nil
	}
	old, ok := supersededMigration(set, *migration.Supersedes)
	if !ok {
		return nil, fmt.Errorf("record migration %s: superseded identity %s is not in the set", migration.Name, *migration.Supersedes)
	}
	newID, oldID := migration.RecordedIdentity(), old.RecordedIdentity()
	quoted := pgx.Identifier{table}.Sanitize()
	insert := `with applied as (
		insert into ` + quoted + ` (version, name, checksum, applied_checksum)
		values ($1::bigint, $2, $3, $4) returning applied_checksum
	), skipped as (
		insert into ` + quoted + ` (version, name, checksum, applied_checksum)
		select $5::bigint, $6, $7, $8::text from applied
		on conflict (version) do nothing returning version
	) select exists (select from skipped)
		where 1 / case when exists (select from applied) and (
			exists (select from skipped) or exists (select from ` + quoted + ` where version = $5::bigint)
		) then 1 else 0 end = 1`
	var skipped bool
	if err := q.QueryRow(ctx, insert, pgx.QueryExecModeExec, migration.Version, newID.Name, newID.Checksum, migration.AppliedChecksum(), old.Version, oldID.Name, oldID.Checksum, old.Checksum).Scan(&skipped); err != nil {
		return nil, fmt.Errorf("record migration %s and its superseded file %s: %w", migration.Name, old.Name, err)
	}
	if skipped {
		return []int{migration.Version, old.Version}, nil
	}
	return []int{migration.Version}, nil
}

// RepairSuperseded records a missing superseded row from the actual text recorded for migration.
// It returns only the newly inserted version and executes neither migration's SQL.
func RepairSuperseded(ctx context.Context, q versionTable, table string, set []Migration, migration Migration) ([]int, error) {
	if migration.Supersedes == nil {
		return nil, nil
	}
	old, ok := supersededMigration(set, *migration.Supersedes)
	if !ok {
		return nil, fmt.Errorf("repair migration %s: superseded identity %s is not in the set", migration.Name, *migration.Supersedes)
	}
	id := old.RecordedIdentity()
	quoted := pgx.Identifier{table}.Sanitize()
	insert := `with skipped as (
		insert into ` + quoted + ` (version, name, checksum, applied_checksum)
		select $1::bigint, $2, $3, coalesce(applied_checksum, checksum) from ` + quoted + `
		where version = $4::bigint on conflict (version) do nothing returning version
	) select exists (select from skipped)
		where 1 / case when exists (select from skipped) or
			exists (select from ` + quoted + ` where version = $1::bigint)
		then 1 else 0 end = 1`
	var skipped bool
	if err := q.QueryRow(ctx, insert, pgx.QueryExecModeExec, old.Version, id.Name, id.Checksum, migration.Version).Scan(&skipped); err != nil {
		return nil, fmt.Errorf("record missing skip of %s by %s: %w", old.Name, migration.Name, err)
	}
	if skipped {
		return []int{old.Version}, nil
	}
	return nil, nil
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
