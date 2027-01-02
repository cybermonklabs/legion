// Package marks holds what a person marked. It is the only writer of the table user_agents, which has one row for each agent
// that a person marked: how far they read the conversation with it, up to when they cleared it, and when they pinned it.
//
// login is the person's canonical login (model.CanonicalLogin), and the caller holds the lock of the person's marks. A time in
// the future becomes the present time.
package marks

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
)

// ReadAgent writes that the person read the agent's conversation up to through. The time moves only forward.
func ReadAgent(ctx context.Context, tx pgx.Tx, login, session string, through time.Time) error {
	_, err := tx.Exec(ctx, `
		insert into user_agents as held (login, session_id, read_through)
		values ($1, $2, least($3::timestamptz, now()))
		on conflict (login, session_id) do update set read_through = greatest(held.read_through, excluded.read_through)
	`, login, session, through)
	return err
}

// ClearAgent writes that the person cleared the agent's conversation up to before, also where they cleared more of it earlier.
func ClearAgent(ctx context.Context, tx pgx.Tx, login, session string, before time.Time) error {
	_, err := tx.Exec(ctx, `
		insert into user_agents (login, session_id, cleared_before)
		values ($1, $2, least($3::timestamptz, now()))
		on conflict (login, session_id) do update set cleared_before = excluded.cleared_before
	`, login, session, before)
	return err
}

// PinAgent pins the agent for the person.
func PinAgent(ctx context.Context, tx pgx.Tx, login, session string) error {
	_, err := tx.Exec(ctx, `
		insert into user_agents (login, session_id, pinned_at)
		values ($1, $2, now())
		on conflict (login, session_id) do update set pinned_at = excluded.pinned_at
	`, login, session)
	return err
}

// UnpinAgent takes the person's pin from the agent, and the row with it where the pin is its only mark.
func UnpinAgent(ctx context.Context, tx pgx.Tx, login, session string) error {
	_, err := tx.Exec(ctx, `
		with gone as (
			delete from user_agents
			where login = $1 and session_id = $2 and num_nonnulls(read_through, cleared_before) = 0
		)
		update user_agents set pinned_at = null
		where login = $1 and session_id = $2 and pinned_at is not null and num_nonnulls(read_through, cleared_before) > 0
	`, login, session)
	return err
}
