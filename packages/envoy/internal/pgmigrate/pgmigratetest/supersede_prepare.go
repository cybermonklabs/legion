package pgmigratetest

import (
	"context"
	"fmt"
)

// SupersedeHistory is how a database reached the head's set, in which N supersedes L. Through is
// the newest version the earlier release's runner applied, by its migrations alone, with no
// application started: a release whose code needs what L makes cannot serve before L exists.
// Seed is the statement that writes the history's rows in the form that release left them. A zero
// Through is the empty history: the head migrates the database first, and Seed writes the head's
// form after it.
type SupersedeHistory struct {
	Through int
	Seed    string
}

// SupersedeSteps is how one caller migrates and writes one database. Through runs a store's
// runner over its set through version alone, as Store.MigrateThrough selects the prefix; Head
// brings the database to the head's whole set, by the head's runner or a boot of the head's
// server; Exec runs one statement on the database.
type SupersedeSteps struct {
	Through func(ctx context.Context, version int) error
	Head    func(ctx context.Context) error
	Exec    func(ctx context.Context, statement string) error
}

// PrepareSuperseded brings a database to h in the order a deployment reaches it: the earlier
// release's migrations through h.Through, its rows, then the head, which applies N and skips L
// where L is pending; or, for the empty history, the head and then the head's rows. The database
// is empty, or migrated by a release older than h.Through's. The store's three-way test and the
// two-build rollback test both prepare their databases here, so the order and the pairing of
// each history with its rows are written once.
func PrepareSuperseded(ctx context.Context, h SupersedeHistory, steps SupersedeSteps) error {
	if h.Through == 0 {
		if err := steps.Head(ctx); err != nil {
			return fmt.Errorf("migrate the empty database with the head: %w", err)
		}
		if err := steps.Exec(ctx, h.Seed); err != nil {
			return fmt.Errorf("seed the rows in the head's form: %w", err)
		}
		return nil
	}
	if err := steps.Through(ctx, h.Through); err != nil {
		return fmt.Errorf("migrate through version %d alone, as the earlier release left the database: %w", h.Through, err)
	}
	if err := steps.Exec(ctx, h.Seed); err != nil {
		return fmt.Errorf("seed the rows in the form version %d leaves: %w", h.Through, err)
	}
	if err := steps.Head(ctx); err != nil {
		return fmt.Errorf("migrate with the head over the seeded rows: %w", err)
	}
	return nil
}

// SupersedeRowsHistories are SupersedeRowsFiles' three histories, given the versions its before
// and landed files take in the caller's set: L applied (through L, its rows in L's form), L
// pending (through before, its rows in the form before L) and empty (N's form, after the head).
func SupersedeRowsHistories(before, landed int) (applied, pending, empty SupersedeHistory) {
	return SupersedeHistory{Through: landed, Seed: SupersedeRowsSeedLanded},
		SupersedeHistory{Through: before, Seed: SupersedeRowsSeedBefore},
		SupersedeHistory{Seed: SupersedeRowsSeedNew}
}
