package asks

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// Snooze hides the ask from the person's Inbox until a time. lock is the lock of the ask's
// project. It returns the time that was stored before, or nil, and pgx.ErrNoRows for no ask.
func Snooze(ctx context.Context, tx pgx.Tx, lock store.OwnerLock, project, login, askID string, until time.Time) (stored time.Time, previous *time.Time, err error) {
	if err := lock.Covers(tx, store.ProjectOwner(project)); err != nil {
		return time.Time{}, nil, notLocked(askID, err)
	}
	var written *time.Time
	if err := tx.QueryRow(ctx, `
		with previous as (
			select snoozed_until from user_ask_snooze where login = $1 and ask_id = $2
		), snoozed as (
			insert into user_ask_snooze (login, ask_id, snoozed_until)
			select $1, id, $3::timestamptz from asks where id = $2
			on conflict (login, ask_id) do update set snoozed_until = excluded.snoozed_until
			returning snoozed_until
		)
		select (select snoozed_until from snoozed), (select snoozed_until from previous)
	`, login, askID, until).Scan(&written, &previous); err != nil {
		return time.Time{}, nil, err
	}
	if written == nil {
		return time.Time{}, nil, pgx.ErrNoRows
	}
	return *written, previous, nil
}

// Unsnooze ends the person's snooze of the ask, and says whether there was one. lock is the lock
// of the ask's project.
func Unsnooze(ctx context.Context, tx pgx.Tx, lock store.OwnerLock, project, login, askID string) (bool, error) {
	if err := lock.Covers(tx, store.ProjectOwner(project)); err != nil {
		return false, notLocked(askID, err)
	}
	removed, err := tx.Exec(ctx, `delete from user_ask_snooze where login = $1 and ask_id = $2`, login, askID)
	return removed.RowsAffected() > 0, err
}
