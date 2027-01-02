package store

import (
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// A job holds its row of table_copies for a whole step. A save marks an item in table_copy_open at the
// same time, and the foreign key of that table looks at the row.
func TestAStepOfATableCopyHoldsUpNoSaveThatMarksAnItem(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := openTestStore(t)
	execFixture(t, ctx, database, "start the copy", `insert into table_copies (copy) values ('probe')`)
	now := time.Date(2027, 1, 1, 6, 0, 0, 0, time.UTC)

	step, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = step.Rollback(ctx) }()
	held, err := HoldTableCopy(ctx, step, "probe")
	if err != nil {
		t.Fatal(err)
	}
	held.Place, held.CopyStartedAt, held.Counts = []byte(`{"after": 7}`), &now, map[string]int64{"rows": 7}
	if err := held.Save(ctx, step); err != nil {
		t.Fatal(err)
	}

	err = pgx.BeginFunc(ctx, database.Pool, func(save pgx.Tx) error {
		if _, err := save.Exec(ctx, `set local lock_timeout = '2s'`); err != nil {
			return err
		}
		if _, err := HoldTableCopy(ctx, save, "probe"); !errors.Is(err, ErrTableCopyHeld) {
			t.Errorf("a second job holds the copy too: %v", err)
		}
		return MarkTableCopyOpen(ctx, save, "probe", []OpenTableCopyItem{{Kind: "step", ID: "s1", Why: TableCopyDiffers, Detail: "state"}})
	})
	if err != nil {
		t.Errorf("a save beside the step cannot mark an item: %v", err)
	}
	if err := step.Commit(ctx); err != nil {
		t.Fatal(err)
	}

	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		if _, err := HoldTableCopy(ctx, tx, "nothing"); !errors.Is(err, ErrTableCopyGone) {
			t.Errorf("a copy that no migration started is held: %v", err)
		}
		next, err := HoldTableCopy(ctx, tx, "probe")
		if err != nil {
			return err
		}
		if string(next.Place) != `{"after": 7}` || next.CopyStartedAt == nil || !next.CopyStartedAt.Equal(now) || next.Counts["rows"] != 7 || next.ProvedAt != nil {
			t.Errorf("the next step reads %+v with the place %s", next, next.Place)
		}
		if err := ClearTableCopyOpen(ctx, tx, "probe", TableCopyDiffers); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `update table_copies set ended_at = now() where copy = 'probe'`); err != nil {
			return err
		}
		if _, err := HoldTableCopy(ctx, tx, "probe"); !errors.Is(err, ErrTableCopyGone) {
			t.Errorf("a copy that has ended is held: %v", err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	var open int
	if err := database.Pool.QueryRow(ctx, `select count(*) from table_copy_open`).Scan(&open); err != nil || open != 0 {
		t.Errorf("%d items are still open (%v)", open, err)
	}
}
