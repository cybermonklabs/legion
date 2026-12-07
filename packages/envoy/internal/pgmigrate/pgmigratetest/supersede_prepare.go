package pgmigratetest

import (
	"context"
	"fmt"
)

// SupersedeHistory is how a database reached the head's set, in which N supersedes L. Only
// SupersedeCase.Histories makes one, so no caller writes a history whose parts disagree. A history
// is either the empty one (HeadFirst), whose head migrates the empty database first and whose seed
// then writes the head's form, or one an earlier release migrated: through is the newest version
// that release's runner applied, by its migrations alone, with no application started, since a
// release whose code needs what L makes cannot serve before L exists, and its seed writes the rows
// in the form that release left them. A zero through is a release that applied no migration, as one
// before a first L is: the database is still empty when its seed runs.
type SupersedeHistory struct {
	headFirst bool
	through   int
	seed      string
}

// HeadFirst says whether h is the empty history, which the head migrates first.
func (h SupersedeHistory) HeadFirst() bool { return h.headFirst }

// SupersedeSteps is how one caller migrates and writes one database. Through runs a store's
// runner over its set through version alone, as Store.MigrateThrough selects the prefix; Head
// brings the database to the head's whole set, by the head's runner or a boot of the head's
// server; Exec runs SQL text on the database.
type SupersedeSteps struct {
	Through func(ctx context.Context, version int) error
	Head    func(ctx context.Context) error
	Exec    func(ctx context.Context, sql string) error
}

// PrepareSuperseded brings a database to h in the order a deployment reaches it: the earlier
// release's migrations through h's version, none where it is zero, its rows, then the head, which
// applies N and skips L where L is pending; or, for the empty history, the head and then the head's
// rows. The database is empty, or migrated by a release older than h's. The store's three-way test,
// the two-build rollback test and the supersede-fixture command (PrepareSupersedeWitness) all
// prepare their databases here, so the order and the pairing of each history with its rows are
// written once.
func PrepareSuperseded(ctx context.Context, h SupersedeHistory, steps SupersedeSteps) error {
	if h.headFirst {
		if err := steps.Head(ctx); err != nil {
			return fmt.Errorf("migrate the empty database with the head: %w", err)
		}
		if err := steps.Exec(ctx, h.seed); err != nil {
			return fmt.Errorf("seed the rows in the head's form: %w", err)
		}
		return nil
	}
	form := "the form of a database no migration has reached"
	if h.through > 0 {
		if err := steps.Through(ctx, h.through); err != nil {
			return fmt.Errorf("migrate through version %d alone, as the earlier release left the database: %w", h.through, err)
		}
		form = fmt.Sprintf("the form version %d leaves", h.through)
	}
	if err := steps.Exec(ctx, h.seed); err != nil {
		return fmt.Errorf("seed the rows in %s: %w", form, err)
	}
	if err := steps.Head(ctx); err != nil {
		return fmt.Errorf("migrate with the head over the seeded rows: %w", err)
	}
	return nil
}

// Histories are the case's three histories, given the versions the migration before L and L take
// in the base's set: L applied (through L, its rows in L's form), L pending (through before, its
// rows in the form before L; a zero before, where L is the first migration, runs no migration
// before the rows) and empty (the head first, then its rows in N's form).
func (c SupersedeCase) Histories(before, landed int) (applied, pending, empty SupersedeHistory) {
	return SupersedeHistory{through: landed, seed: c.Seeds.Landed},
		SupersedeHistory{through: before, seed: c.Seeds.Before},
		SupersedeHistory{headFirst: true, seed: c.Seeds.New}
}
