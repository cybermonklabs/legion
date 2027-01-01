package goingrun

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/searchorigin"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// EarlierTurn is one run that a run continues, directly or through others: the words asked, what
// the bar replied, whether what it asked for stands, and whether the person dropped its plan, by
// rejecting it or by undoing all that it changed. A plan that made some of its changes and no new
// issue, and failed at others, does not count as standing: planning it again finds the rest. A change
// whose Undo kept any of its fields still stands. Question says that the run took its words as a
// question and answered it, so that they asked for no change.
type EarlierTurn struct {
	ID, Words, Reply           string
	Changed, Dropped, Question bool
}

// Replied says whether run id has already answered its person.
func Replied(ctx context.Context, q store.Queryer, id string) (bool, error) {
	var replied bool
	err := q.QueryRow(ctx, `select exists (select from going_run_events where run_id = $1::uuid and name = 'reply')`, id).Scan(&replied)
	return replied, err
}

const replyWords = `e.name = 'reply' and jsonb_typeof(e.data->'text') = 'string' and e.data->>'text' <> ''`

// Replies answers the words of each reply the run has given, the oldest first. A reply may be a question.
func Replies(ctx context.Context, q store.Queryer, id string) ([]string, error) {
	rows, err := q.Query(ctx, `select e.data->>'text' from going_run_events e where e.run_id = $1::uuid and `+replyWords+`
		order by e.sequence`, id)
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

const landingStands = `l.effect is not null and (l.reversal is null or jsonb_path_exists(l.reversal, '$.fields[*] ? (@.ok != true && !(@.beside == true))'))`

// EarlierTurns answers the runs that run id continues, the oldest first, at most limit of them, where caller may
// read run id (visibleRun).
func EarlierTurns(ctx context.Context, q store.Queryer, id string, caller model.Actor, limit int) ([]EarlierTurn, error) {
	args, err := readBy(id, caller, limit)
	if err != nil {
		return nil, err
	}
	rows, err := q.Query(ctx, `
		with recursive chain as (
			select r.continues as id, 1 as back from going_runs r where `+visibleRun+`
			union all
			select r.continues, chain.back + 1 from chain join going_runs r on r.id = chain.id
			where r.author_login = $2 and chain.back < $7
		)
		select r.words,
		  coalesce((select string_agg(e.data->>'text', E'\n\n' order by e.sequence) from going_run_events e
		    where e.run_id = r.id and e.name = 'reply' and jsonb_typeof(e.data->'text') = 'string' and e.data->>'text' <> ''), ''),
		  exists (select from going_plan_landings l where l.run_id = r.id and `+landingStands+`
		    and (l.effect->>'kind' = 'create' or not exists (select from going_plan_rows p
		      where p.run_id = r.id and p.plan = l.plan and p.state in ('failed', 'approved')))),
		  coalesce((select p.state = 'rejected' from going_plans p where p.run_id = r.id order by p.plan desc limit 1), false)
		    or (exists (select from going_plan_landings l where l.run_id = r.id and l.reversal is not null)
		      and not exists (select from going_plan_landings l where l.run_id = r.id and `+landingStands+`)),
		  r.id::text,
		  coalesce(r.line = 'ask', false)
		from chain join going_runs r on r.id = chain.id and r.author_login = $2
		where coalesce(r.finished_at, r.created_at) > now() - interval '7 days'
		order by chain.back desc
	`, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (EarlierTurn, error) {
		var turn EarlierTurn
		err := row.Scan(&turn.Words, &turn.Reply, &turn.Changed, &turn.Dropped, &turn.ID, &turn.Question)
		return turn, err
	})
}
