package asks

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asks/rows"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

// SnoozeTarget is what a change of a snooze must know first: whether the time that it names is still
// to come, and the project of the ask, or nil where there is no such ask or it was hidden
// (access.Hide).
type SnoozeTarget struct {
	Future  bool
	Project *string
}

// SnoozeTargetUnchecked reads the target of a snooze of the ask until a time, or of its end where until is
// nil.
func SnoozeTargetUnchecked(ctx context.Context, q store.Queryer, askID string, until *time.Time) (SnoozeTarget, error) {
	var target SnoozeTarget
	err := q.QueryRow(ctx, `select coalesce($2::timestamptz > now(), false), (
		select a.project_key from `+rows.Judged(rows.ID, rows.ProjectKey)+` a where a.id = $1)`, askID, until).Scan(&target.Future, &target.Project)
	if access.HidesID(ctx, askID) {
		target.Project = nil
	}
	return target, err
}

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
