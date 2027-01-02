package store

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
)

// PersonNodesFillBatch is the most rows that one transaction of the fill writes. A save that ties
// a node to the same person waits for that transaction at its own commit.
const PersonNodesFillBatch = 250

const (
	reachedAttemptsBatch       = 1000
	reachedAttemptsRetry       = 200 * time.Millisecond
	personNodesFillReadTimeout = 10 * time.Minute
)

// markReachedAttempts examines the next attempts with no mark and marks those that are sent or queued, those whose own session
// wrote the error, and those that a receipt in events says were sent to the session before they failed. The key fill copies
// the author of the error from a receipt and can end after the fill, so this reads that receipt too. The limit is on the
// attempts examined, each at most two such reads, because a send waits for the rows locked.
var markReachedAttempts = `
	with examined as materialized (
		select d.comment_id, d.target, d.attempt, d.state, d.session_id, d.error, d.error_author from public.comment_deliveries d
		where (d.comment_id, d.target, d.attempt) > ($1::uuid, $2::text, $3::integer) and d.session_id is not null and d.reached_at is null
		order by d.comment_id, d.target, d.attempt limit $4
	), reached as materialized (
		select d.comment_id, d.target, d.attempt from examined d
		where d.state in ('sent', 'queued') or coalesce(d.error_author, (
			select event.actor from public.events event
			where ` + errorReceipts["comment_deliveries"].of("d", "event") + `
			order by event.id desc limit 1
		)) @> jsonb_build_object('kind', 'session', 'id', d.session_id) or exists (
			select from public.events event
			where ` + errorReceipts["comment_deliveries"].ofAttempt("d", "event") + `
			  and event.payload ->> 'state' in ('sent', 'queued') and event.payload ->> 'session_id' = d.session_id
		)
	), batch as materialized (
		select d.comment_id, d.target, d.attempt from reached
		join public.comment_deliveries d on d.comment_id = reached.comment_id and d.target = reached.target and d.attempt = reached.attempt
		where d.reached_at is null
		for no key update of d skip locked
	), marked as (
		update public.comment_deliveries d set reached_at = d.created_at
		from batch where d.comment_id = batch.comment_id and d.target = batch.target and d.attempt = batch.attempt
		returning 1
	)
	select comment_id, target, attempt, (select count(*) from marked), (select count(*) from reached)
	from examined order by comment_id desc, target desc, attempt desc limit 1`

const (
	personNodesPeople = `
		with recursive tied(login) as (
			(select t.to_id from graph_tuples t where t.to_kind = 'person' order by t.to_id limit 1)
			union all
			select later.to_id from tied cross join lateral (
				select t.to_id from graph_tuples t where t.to_kind = 'person' and t.to_id > tied.login order by t.to_id limit 1
			) later
		)
		select login from tied
		order by login`
	personNodesDiffering = `
		with recursive sessions(session_id, asserted) as (
			(select t.from_id, t.asserted from graph_tuples t
			 where t.to_kind = 'person' and t.to_id = $1 and t.kind = 'alias_of' and t.from_kind = 'session'
			 order by t.from_id, t.seq desc limit 1)
			union all
			select later.from_id, later.asserted from sessions cross join lateral (
				select t.from_id, t.asserted from graph_tuples t
				where t.to_kind = 'person' and t.to_id = $1 and t.kind = 'alias_of' and t.from_kind = 'session'
				  and t.from_id > sessions.session_id
				order by t.from_id, t.seq desc limit 1
			) later
		), ties as (
			select kind, id, max(session_id) as session_id, bool_or(session_id is null) as wrote, bool_or(session_id is not null) as received
			from (
				select from_kind as kind, from_id as id, null as session_id from (
					select distinct on (t.from_kind, t.from_id) t.from_kind, t.from_id, t.asserted from graph_tuples t
					where t.to_kind = 'person' and t.to_id = $1 and t.kind = 'authored_by'
					order by t.from_kind, t.from_id, t.seq desc
				) written where asserted
				union all
				select 'comment', reached.comment_id::text, reached.session_id from comment_reached_sessions reached
				where reached.session_id = any(array(select session_id from sessions where asserted))
			) tie
			group by kind, id
		), compared as (
			select kind, id, ties.session_id, ties.kind is not null as tied, kept.kind is not null as stood,
			       (ties.wrote, ties.received) is distinct from (kept.wrote, kept.received) as differs
			from ties full join (select kind, id, wrote, received from person_nodes where login = $1) kept using (kind, id)
		)
		select compared.kind, compared.id, compared.session_id, compared.stood, compared.tied and post.direct is not true as tied, post.direct is true as direct
		from compared
		left join lateral (
			select c.created_at, c.issue_key is null and c.artifact_id is null as direct from comments c
			where c.id = case when compared.kind = 'comment' and pg_input_is_valid(compared.id, 'uuid') then compared.id::uuid end
		) post on true
		where compared.differs and (compared.stood or post.direct is not true) or compared.stood and post.direct
		order by post.created_at, compared.kind, compared.id`
)

// PersonNodesFilled is what FillPersonNodes did: how many attempts it marked, and what it changed on
// the list of each person who had a tie, the longest list first.
type PersonNodesFilled struct {
	Attempts int64
	People   []PersonNodesOfPerson
}

// PersonNodesOfPerson counts the rows of one person after the fill, and those that it added, changed
// and removed. Direct counts the removed rows of direct posts, which no list shows, and Left the
// rows that still differ from what the graph and the records say, which should be none.
type PersonNodesOfPerson struct{ Rows, Added, Changed, Removed, Direct, Left int64 }

// FillPersonNodes gives each older attempt that is sent or queued, or that its own session refused, its own time as the time
// at which it reached its session, and then compares the rows of person_nodes with what the graph and the records of the deliveries say,
// writes each one that differs, and counts them for each person. Each batch commits by itself and a
// later run starts from what is missing, so a run that stops halfway loses at most one batch. The
// triggers keep every write beside it, and once a run has ended no release runs it again: they alone
// write the tables from then on. A deletion can hold the comment of an attempt that has no access keys
// yet and wait for that attempt, while the batch that holds the attempt reads the keys from the
// comment. PostgreSQL then ends one of the two, and a batch that it ended wrote nothing and is taken
// again. It ends with a vacuum, because the read of a page can take an hour's rows from the table's
// index alone only where the table's pages are marked visible.
func FillPersonNodes(ctx context.Context, pool *Pool) (PersonNodesFilled, error) {
	var filled PersonNodesFilled
	marked, err := fillReachedAttempts(ctx, pool)
	filled.Attempts = marked
	if err != nil {
		return filled, err
	}
	people, err := readForPersonNodesFill(ctx, pool, "the people with a tie", pgx.RowTo[string], personNodesPeople)
	if err != nil {
		return filled, err
	}
	for _, login := range people {
		person, err := fillPersonNodesOf(ctx, pool, login)
		if err != nil {
			return filled, err
		}
		filled.People = append(filled.People, person)
	}
	slices.SortStableFunc(filled.People, func(a, b PersonNodesOfPerson) int { return cmp.Compare(b.Rows, a.Rows) })
	for _, table := range [...]string{"person_nodes", "person_node_hours"} {
		if _, err := pool.Exec(ctx, `vacuum (analyze) `+table); err != nil {
			return filled, fmt.Errorf("vacuum %s: %w", table, err)
		}
	}
	return filled, nil
}

func fillReachedAttempts(ctx context.Context, pool *Pool) (int64, error) {
	var marked int64
	for {
		comment, target, attempt := uuid.Nil.String(), "", 0
		var passedOver int64
		for {
			var batch, reached int64
			err := pool.QueryRow(ctx, markReachedAttempts, comment, target, attempt, reachedAttemptsBatch).Scan(&comment, &target, &attempt, &batch, &reached)
			if errors.Is(err, pgx.ErrNoRows) {
				break
			}
			if ReadSQLState(err).Is(pgerrcode.DeadlockDetected) {
				passedOver++
				break
			}
			if err != nil {
				return marked, fmt.Errorf("mark a batch of attempts that reached their session: %w", err)
			}
			marked += batch
			passedOver += reached - batch
		}
		if passedOver == 0 {
			return marked, nil
		}
		select {
		case <-ctx.Done():
			return marked, ctx.Err()
		case <-time.After(reachedAttemptsRetry):
		}
	}
}

func fillPersonNodesOf(ctx context.Context, pool *Pool, login string) (PersonNodesOfPerson, error) {
	type entry struct {
		Kind, ID            string
		Session             *string
		Stood, Tied, Direct bool
	}
	var person PersonNodesOfPerson
	differing := func() ([]entry, error) {
		return readForPersonNodesFill(ctx, pool, "the nodes of a person whose row of person_nodes differs", pgx.RowToStructByPos[entry], personNodesDiffering, login)
	}
	entries, err := differing()
	if err != nil {
		return person, err
	}
	for batch := range slices.Chunk(entries, PersonNodesFillBatch) {
		logins, kinds, ids, sessions := make([]string, len(batch)), make([]string, len(batch)), make([]string, len(batch)), make([]*string, len(batch))
		for n, entry := range batch {
			logins[n], kinds[n], ids[n], sessions[n] = login, entry.Kind, entry.ID, entry.Session
			switch {
			case !entry.Stood:
				person.Added++
			case entry.Tied:
				person.Changed++
			default:
				person.Removed++
				if entry.Direct {
					person.Direct++
				}
			}
		}
		if _, err := pool.Exec(ctx, `select person_nodes_bring($1::text[], $2::text[], $3::text[], $4::text[])`, logins, kinds, ids, sessions); err != nil {
			return person, fmt.Errorf("fill a batch of person_nodes: %w", err)
		}
	}
	if len(entries) > 0 {
		left, err := differing()
		if err != nil {
			return person, err
		}
		person.Left = int64(len(left))
	}
	if err := pool.QueryRow(ctx, `select count(*) from person_nodes where login = $1`, login).Scan(&person.Rows); err != nil {
		return person, fmt.Errorf("count the rows of a person in person_nodes: %w", err)
	}
	return person, nil
}

func readForPersonNodesFill[Row any](ctx context.Context, pool *Pool, what string, to pgx.RowToFunc[Row], query string, args ...any) ([]Row, error) {
	var read []Row
	err := pgx.BeginTxFunc(ctx, pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, StatementTimeoutSetting(personNodesFillReadTimeout)); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, query, args...)
		if err != nil {
			return err
		}
		read, err = pgx.CollectRows(rows, to)
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", what, err)
	}
	return read, nil
}
