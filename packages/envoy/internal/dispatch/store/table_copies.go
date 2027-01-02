package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// TableCopy is the row that a one-time copy of an old table into a new one keeps in table_copies: how
// far it is, and whether both sides were equal at its end. Place is JSON of the job's own, which says
// where its next step goes on.
type TableCopy struct {
	Name             string
	Place            []byte
	CopyStartedAt    *time.Time
	CopiedAt         *time.Time
	CompareStartedAt *time.Time
	ComparedAt       *time.Time
	ProvedAt         *time.Time
	Counts           map[string]int64
}

var (
	// ErrTableCopyGone says that a copy has ended for good, or that no migration started it. Its job has
	// nothing to do.
	ErrTableCopyGone = errors.New("table_copies holds no row of that copy, or the copy has ended")
	// ErrTableCopyHeld says that another transaction holds the row of a copy.
	ErrTableCopyHeld = errors.New("another process runs a step of that copy")
	// ErrTableCopyHeldTooLong says that the copy of one text took longer than a save may wait for it.
	ErrTableCopyHeldTooLong = errors.New("the copy of the text took longer than a save may wait")
)

// HoldTableCopy locks the row of the copy name until tx ends, so that one process at a time runs a
// step of it. It waits for no other: ErrTableCopyHeld says that one is at work. The lock leaves room
// for a save that marks an item in table_copy_open, whose foreign key checks this row.
func HoldTableCopy(ctx context.Context, tx pgx.Tx, name string) (TableCopy, error) {
	held := TableCopy{Name: name}
	var ended bool
	err := tx.QueryRow(ctx, `
		select place, copy_started_at, copied_at, compare_started_at, compared_at, proved_at, counts, ended_at is not null
		from public.table_copies where copy = $1 for no key update skip locked`, name).Scan(
		&held.Place, &held.CopyStartedAt, &held.CopiedAt, &held.CompareStartedAt, &held.ComparedAt, &held.ProvedAt, &held.Counts, &ended)
	if err == nil && ended {
		err = ErrTableCopyGone
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		if err != nil {
			err = fmt.Errorf("hold the copy %s: %w", name, err)
		}
		return held, err
	}
	var stands bool
	if err := tx.QueryRow(ctx, `select exists (select from public.table_copies where copy = $1)`, name).Scan(&stands); err != nil {
		return held, fmt.Errorf("read whether the copy %s stands: %w", name, err)
	}
	if stands {
		return held, fmt.Errorf("hold the copy %s: %w", name, ErrTableCopyHeld)
	}
	return held, fmt.Errorf("hold the copy %s: %w", name, ErrTableCopyGone)
}

// Save writes the row that HoldTableCopy locked in tx.
func (c TableCopy) Save(ctx context.Context, tx pgx.Tx) error {
	if _, err := tx.Exec(ctx, `
		update public.table_copies set place = $2, copy_started_at = $3, copied_at = $4, compare_started_at = $5,
			compared_at = $6, proved_at = $7, counts = $8
		where copy = $1`, c.Name, c.Place, c.CopyStartedAt, c.CopiedAt, c.CompareStartedAt, c.ComparedAt, c.ProvedAt, c.Counts); err != nil {
		return fmt.Errorf("save how far the copy %s is: %w", c.Name, err)
	}
	return nil
}

// TableCopyDiffers is the reason why an item stands in table_copy_open that the comparison of a copy
// found different. The table's own check lists the other reasons.
const TableCopyDiffers = "differs"

// OpenTableCopyItem is an item that a copy does not have right yet. Why is TableCopyFailed,
// TableCopyToBuild or TableCopyDiffers. Detail names columns, the code of an error or, for
// TableCopyToBuild, why the item was left to the job, such as large, locked, moved or slow. It holds no
// word of a text.
type OpenTableCopyItem struct {
	Kind   string `json:"kind"`
	ID     string `json:"id"`
	Why    string `json:"why"`
	Detail string `json:"detail"`
}

func (i OpenTableCopyItem) text() string { return i.Kind + " " + i.ID }

// MarkTableCopyOpen stores items in table_copy_open for the copy name. Each item stands once in items:
// PostgreSQL refuses a second one with the same kind and id. An item that stands in the table for the
// same reason takes the new detail, and one that stands there for another reason stays as it is. Triggers
// that mark an item write the table themselves.
//
// Beside such triggers, a transaction that does not hold the lock that a save of the items takes marks
// one item, and holds nothing that a save can wait for. An insert waits for the mark that a save has not committed yet, so a
// transaction that holds another mark by then can deadlock with that save, and PostgreSQL may end the
// save.
func MarkTableCopyOpen(ctx context.Context, tx pgx.Tx, name string, items []OpenTableCopyItem) error {
	kinds, ids := make([]string, len(items)), make([]string, len(items))
	whys, details := make([]string, len(items)), make([]string, len(items))
	for index, item := range items {
		kinds[index], ids[index], whys[index], details[index] = item.Kind, item.ID, item.Why, item.Detail
	}
	if _, err := tx.Exec(ctx, `
		insert into public.table_copy_open as held (copy, kind, id, why, detail)
		select $1, item.kind, item.id, item.why, item.detail
		from unnest($2::text[], $3::text[], $4::text[], $5::text[]) as item(kind, id, why, detail)
		on conflict (copy, kind, id) do update set detail = excluded.detail, at = excluded.at where held.why = excluded.why`,
		name, kinds, ids, whys, details); err != nil {
		return fmt.Errorf("mark items of the copy %s as open: %w", name, err)
	}
	return nil
}

// ClearTableCopyOpen takes each item of the copy name out of table_copy_open that stands there for the
// reason why. It is for a copy whose triggers mark no item. Beside triggers that do, no reason is safe: an
// item that a save could not copy a moment ago then stands nowhere, and no job does it again. That holds
// for TableCopyDiffers too, since such a save leaves the mark of an item that differs as it is.
func ClearTableCopyOpen(ctx context.Context, tx pgx.Tx, name, why string) error {
	if _, err := tx.Exec(ctx, `delete from public.table_copy_open where copy = $1 and why = $2`, name, why); err != nil {
		return fmt.Errorf("clear the open items of the copy %s: %w", name, err)
	}
	return nil
}

// TableCopyCompared is what one batch of the comparison of a copy found. Next is where the next batch
// goes on. Differs are the texts that are not the same on both sides. Waits says that the comparison
// leaves a text out that it has to read again later, so that this pass proves nothing. Counts are added
// up over a pass. Done says that the batch was the last one of its pass.
type TableCopyCompared struct {
	Next        json.RawMessage
	Differs     []OpenTableCopyItem
	Waits, Done bool
	Counts      map[string]int64
}
