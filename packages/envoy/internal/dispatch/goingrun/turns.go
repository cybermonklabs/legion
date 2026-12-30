package goingrun

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/searchorigin"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// EarlierTurn is one run that a run continues, directly or through others: the words asked, what
// the bar replied, whether the person approved its plan and did not undo it all, and whether the
// person dropped its plan, by rejecting it or by undoing all that it changed. An approved plan
// counts as changed even when some of its rows failed or were never written: a follow-up never
// plans the earlier request again.
type EarlierTurn struct {
	ID, Words, Reply string
	Changed, Dropped bool
}

// Replied says whether run id has already answered its person.
func Replied(ctx context.Context, q store.Queryer, id string) (bool, error) {
	var replied bool
	err := q.QueryRow(ctx, `select exists (select from going_run_events where run_id = $1::uuid and name = 'reply')`, id).Scan(&replied)
	return replied, err
}

// Replies answers the words of each reply the run has given, the oldest first. A reply may be a question.
func Replies(ctx context.Context, q store.Queryer, id string) ([]string, error) {
	rows, err := q.Query(ctx, `select data->>'text' from going_run_events
		where run_id = $1::uuid and name = 'reply' and jsonb_typeof(data->'text') = 'string' and data->>'text' <> ''
		order by sequence`, id)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// OriginOf names who asked for run id and from which client, for the searches the run makes.
func OriginOf(ctx context.Context, q store.Queryer, id string) (searchorigin.Origin, error) {
	var kind, caller, client string
	err := q.QueryRow(ctx, `select coalesce(caller_kind, ''), coalesce(caller_id, ''), coalesce(client, '')
		from going_runs where id = $1::uuid`, id).Scan(&kind, &caller, &client)
	return searchorigin.ForStoredRun(kind, caller, client), err
}

// EarlierTurns answers the runs that run id continues, the oldest first, at most limit of them.
func EarlierTurns(ctx context.Context, q store.Queryer, id, login string, limit int) ([]EarlierTurn, error) {
	rows, err := q.Query(ctx, `
		with recursive chain as (
			select r.continues as id, 1 as back from going_runs r where r.id = $1::uuid and r.author_login = $2
			union all
			select r.continues, chain.back + 1 from chain join going_runs r on r.id = chain.id
			where r.author_login = $2 and chain.back < $3
		)
		select r.words,
		  coalesce((select string_agg(e.data->>'text', E'\n\n' order by e.sequence) from going_run_events e
		    where e.run_id = r.id and e.name = 'reply' and jsonb_typeof(e.data->'text') = 'string' and e.data->>'text' <> ''), ''),
		  coalesce((select p.state in ('approved', 'done') from going_plans p where p.run_id = r.id order by p.plan desc limit 1), false)
		    and not (exists (select from going_plan_landings l where l.run_id = r.id and l.reversal is not null)
		      and not exists (select from going_plan_landings l where l.run_id = r.id and l.effect is not null and l.reversal is null)),
		  coalesce((select p.state = 'rejected' from going_plans p where p.run_id = r.id order by p.plan desc limit 1), false)
		    or (exists (select from going_plan_landings l where l.run_id = r.id and l.reversal is not null)
		      and not exists (select from going_plan_landings l where l.run_id = r.id and l.effect is not null and l.reversal is null)),
		  r.id::text
		from chain join going_runs r on r.id = chain.id and r.author_login = $2
		order by chain.back desc
	`, id, login, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (EarlierTurn, error) {
		var turn EarlierTurn
		err := row.Scan(&turn.Words, &turn.Reply, &turn.Changed, &turn.Dropped, &turn.ID)
		return turn, err
	})
}
