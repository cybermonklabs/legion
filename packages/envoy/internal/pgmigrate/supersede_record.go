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

// RecordResult holds newly inserted versions and a skip to log only after the write commits.
type RecordResult struct {
	Versions []int
	Skip     SupersedeStatus
}

// RecordSuperseding records migration and its superseded file in one statement, preserving any
// existing superseded row while still refusing a conflict on migration's own version.
// Versions lists newly inserted rows, with migration first; Skip also describes a reapplied N.
func RecordSuperseding(ctx context.Context, q versionTable, table string, set []Migration, migration Migration) (RecordResult, error) {
	if migration.Supersedes == nil {
		if err := Record(ctx, q, table, migration); err != nil {
			return RecordResult{}, err
		}
		return RecordResult{Versions: []int{migration.Version}}, nil
	}
	old, ok := supersededMigration(set, *migration.Supersedes)
	if !ok {
		return RecordResult{}, fmt.Errorf("record migration %s: superseded identity %s is not in the set", migration.Name, *migration.Supersedes)
	}
	newID, oldID := migration.RecordedIdentity(), old.RecordedIdentity()
	quoted := pgx.Identifier{table}.Sanitize()
	insert := `with applied as (
		insert into ` + quoted + ` (version, name, checksum, applied_checksum)
		values ($1::bigint, $2, $3, $4) returning applied_checksum
	), skipped as (
		insert into ` + quoted + ` (version, name, checksum, applied_checksum)
		select $5::bigint, $6, $7, applied_checksum from applied
		on conflict (version) do nothing returning version
	) select exists (select from skipped),
		(select applied_checksum from ` + quoted + ` where version = $5::bigint)
		where 1 / case when exists (select from applied) and (
			exists (select from skipped) or exists (select from ` + quoted + ` where version = $5::bigint)
		) then 1 else 0 end = 1`
	var inserted bool
	var applied *string
	if err := q.QueryRow(ctx, insert, pgx.QueryExecModeExec, migration.Version, newID.Name, newID.Checksum, migration.AppliedChecksum(), old.Version, oldID.Name, oldID.Checksum).Scan(&inserted, &applied); err != nil {
		return RecordResult{}, fmt.Errorf("record migration %s and its superseded file %s: %w", migration.Name, old.Name, err)
	}
	var result RecordResult
	if inserted {
		result.Versions = []int{migration.Version, old.Version}
	} else {
		result.Versions = []int{migration.Version}
	}
	if inserted || applied != nil && !old.acceptsText(*applied) && migration.acceptsText(*applied) {
		result.Skip = SupersedeStatus{Old: old.Name, New: migration.Name}
	}
	return result, nil
}

// RepairSuperseded records a missing superseded row from the actual text recorded for migration.
// Versions names only a newly inserted row; Skip is logged after commit. Neither file executes.
func RepairSuperseded(ctx context.Context, q versionTable, table string, set []Migration, migration Migration) (RecordResult, error) {
	if migration.Supersedes == nil {
		return RecordResult{}, nil
	}
	old, ok := supersededMigration(set, *migration.Supersedes)
	if !ok {
		return RecordResult{}, fmt.Errorf("repair migration %s: superseded identity %s is not in the set", migration.Name, *migration.Supersedes)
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
		return RecordResult{}, fmt.Errorf("record missing skip of %s by %s: %w", old.Name, migration.Name, err)
	}
	if skipped {
		return RecordResult{Versions: []int{old.Version}, Skip: SupersedeStatus{Old: old.Name, New: migration.Name}}, nil
	}
	return RecordResult{}, nil
}

// LogSuperseded logs the committed write's skip without reading the database again.
func LogSuperseded(ctx context.Context, table string, skip SupersedeStatus) {
	if skip.Old != "" {
		slog.InfoContext(ctx, "pgmigrate: skipped a superseded migration", "table", table, "skipped", skip.Old, "superseder", skip.New)
	}
}
