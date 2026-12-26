package store

import (
	"context"
	"fmt"
	"log/slog"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// SupersededObject is a schema object whose definition, and for a table or a column whose rows,
// may differ between a database that ran a superseded migration and one that skipped it.
type SupersededObject interface{ isSupersededObject() }

// SupersededTable is a table: its definition and its rows.
type SupersededTable struct{ Schema, Name string }

// SupersededColumn is a column of a table: its line of the table's definition, its default where
// pg_dump writes it apart (a default that calls nextval of a sequence the column owns), and its
// values.
type SupersededColumn struct{ Schema, Table, Name string }

// SupersededIndex is an index: its definition.
type SupersededIndex struct{ Schema, Name string }

// SupersededConstraint is a constraint of a table: its definition.
type SupersededConstraint struct{ Schema, Table, Name string }

// SupersededSequence is a sequence: its definition and the column that owns it, such as the
// sequence a serial or an identity column makes.
type SupersededSequence struct{ Schema, Name string }

func (SupersededTable) isSupersededObject()      {}
func (SupersededColumn) isSupersededObject()     {}
func (SupersededIndex) isSupersededObject()      {}
func (SupersededConstraint) isSupersededObject() {}
func (SupersededSequence) isSupersededObject()   {}

// SupersededMigration is a migration of the embedded set that the runner records without running
// it, and the objects that may differ because it did not run.
type SupersededMigration struct {
	Version int
	By      int
	Differs []SupersededObject
}

var supersededMigrations []SupersededMigration

// SupersededMigrations is every migration this release records without running, each with the
// later migration that carries its effect and the objects that may differ.
func SupersededMigrations() []SupersededMigration {
	return slices.Clone(supersededMigrations)
}

func (s *Store) supersededList() []SupersededMigration {
	if s.superseded != nil {
		return s.superseded
	}
	return SupersededMigrations()
}

func (s *Store) supersededByVersion() map[int]SupersededMigration {
	list := s.supersededList()
	byVersion := make(map[int]SupersededMigration, len(list))
	for _, entry := range list {
		byVersion[entry.Version] = entry
	}
	return byVersion
}

func (s *Store) recordSupersededMigration(ctx context.Context, run pgmigrate.Locking, migrations []pgmigrate.Migration, migration pgmigrate.Migration, entry SupersededMigration) (bool, error) {
	var fixes []pgmigrate.Fix
	var wrote bool
	err := run.RetryLockTimeouts(ctx, migration.Name, func(ctx context.Context) error {
		fixes, wrote = nil, false
		return s.inMigrationLockTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
			if err := run.Pin(ctx, tx); err != nil {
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
			if err := pgmigrate.Record(ctx, tx, versionTable, migration); err != nil {
				return err
			}
			wrote = true
			return nil
		})
	})
	if err != nil {
		return false, err
	}
	pgmigrate.LogFixes(versionTable, fixes)
	if wrote {
		slog.Info("dispatch: recorded a superseded migration without running it", "migration", migration.Name, "by", entry.By)
	}
	return wrote, nil
}
