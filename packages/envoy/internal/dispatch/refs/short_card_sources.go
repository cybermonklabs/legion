package refs

import (
	"context"
	"encoding/json"
	"errors"
	"sync"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type shortCardSource struct {
	Kind     *string `json:"kind"`
	ID       *string `json:"id"`
	Post     bool    `json:"post"`
	Sequence *int    `json:"sequence"`
}

func shortCardSourceRows(run string) string {
	return `select kind, item_id as id, false as post, null::integer as sequence from going_request_sources where request_id = ` + run + `
		union all select data->>'kind', data->>'id', false, sequence from going_events
			where request_id = ` + run + ` and name = '` + contracts.GoingEventItem + `'
		union all select 'comment', comment_id::text, true, null::integer from going_request_posts
			where request_id = ` + run + ` and comment_id is not null
		union all select 'message', message_id::text, true, null::integer from going_request_posts
			where request_id = ` + run + ` and message_id is not null`
}

func shortCardSourceLost(held func(table, alias string) string, session, project string) string {
	return `(case source.kind
			when 'issue' then exists (select 1 from issues i where i.key = source.id` + held("issues", "i") + `)
			when 'document' then exists (select 1 from artifacts a where a.id = source.item_id` + held("artifacts", "a") + `)
			when 'ask' then exists (select 1 from asks a where a.id = source.item_id` + held("asks", "a") + `)
			when 'comment' then exists (select 1 from comments c where c.id = source.item_id` + held("comments", "c") + `)
			when 'message' then exists (select 1 from messages m where m.id = source.item_id` + held("messages", "m") + `)
			when 'session' then ` + session + `
			when 'project' then ` + project + `
			else false end) is not true`
}

func shortCardSourcesStand(run string) string {
	return `not exists (
		select 1 from (
			select listed.kind, listed.id, ` + store.CastableUUID("listed.id") + ` as item_id
			from (` + shortCardSourceRows(run) + `) listed
			offset 0
		) source
		where ` + shortCardSourceLost(func(string, string) string { return "" }, "true", "true") + `)`
}

func shortCardSourcesReadable(run, sources, viewer string) string {
	held := func(table, alias string) string {
		readable := ` and ` + access.StoredRowReadable(table, alias, viewer)
		if table == "comments" || table == "messages" {
			return ` and (not source.post or ` + alias + `.deleted_at is null)` + readable
		}
		return readable
	}
	session := `exists (select 1 from agent_sessions claimant where claimant.id = source.id and claimant.project_key is not null
				and ` + access.ProjectClause("claimant.project_key", viewer) + ` offset 0)`
	return `not exists (
		select 1 from (
			select listed.kind, listed.id, listed.post, listed.sequence, ` + store.CastableUUID("listed.id") + ` as item_id
			from jsonb_to_recordset(` + sources + `::jsonb) listed(kind text, id text, post boolean, sequence integer)
			offset 0
		) source
		where ` + shortCardSourceLost(held, session, access.ProjectClause("source.id", viewer)) + `
			or (case
				when source.sequence is not null then not exists (select from going_events e
					where e.request_id = ` + run + ` and e.sequence = source.sequence
						and ` + access.StoredRowReadable("going_events", "e", viewer) + `)
				when source.post then not exists (select from going_request_posts p
					where p.request_id = ` + run + ` and ((source.kind = 'comment' and p.comment_id::text = source.id)
						or (source.kind = 'message' and p.message_id::text = source.id))
						and ` + access.StoredRowReadable("going_request_posts", "p", viewer) + `)
				else not exists (select from going_request_sources s
					where s.request_id = ` + run + ` and s.kind = source.kind and s.item_id = source.id
						and ` + access.StoredRowReadable("going_request_sources", "s", viewer) + `)
				end))`
}

var shortCardAdmitted = sync.OnceValue(func() string {
	return `exists (select from going_requests r where r.id = ` + store.CanonicalUUID("$1::text") + `
		and ` + graphstore.RunAuthorIsSQL("r.author", "$2") + `
		and ` + access.StoredRowReadable("going_requests", "r", "$3") + `)`
})

var shortCardEvidenceSQL = `select source.kind, source.id, source.post, source.sequence from going_requests r
	cross join lateral (` + shortCardSourceRows("r.id") + `) source
	where r.id = ` + store.CanonicalUUID("$1::text") + ` and ` + graphstore.RunAuthorIsSQL("r.author", "$2")

func shortCardEvidence(ctx context.Context, q store.Queryer, who model.Actor, id string) ([]byte, int, bool, error) {
	var admitted bool
	if err := q.QueryRow(ctx, `select `+shortCardAdmitted(), id, VisibilityArg(who),
		access.VisibilityArgument(*who.Viewer)).Scan(&admitted); err != nil || !admitted {
		return nil, 0, false, err
	}
	var sources []shortCardSource
	var ending int
	err := store.AsOwnerIn(ctx, q, store.OwnerReadsGoingReplayEvidence, func(owner store.Queryer) error {
		rows, err := owner.Query(ctx, shortCardEvidenceSQL, id, VisibilityArg(who))
		if err != nil {
			return err
		}
		sources, err = pgx.CollectRows(rows, pgx.RowToStructByPos[shortCardSource])
		if err == nil {
			err = owner.QueryRow(ctx, `select coalesce(`+graphstore.RunEndingSQL("r.id")+`, `+
				graphstore.RunNextSequenceSQL("r.id")+`) from going_requests r where r.id = `+store.CanonicalUUID("$1::text")+` and `+
				graphstore.RunAuthorIsSQL("r.author", "$2"), id, VisibilityArg(who)).Scan(&ending)
		}
		return err
	})
	if err != nil {
		return nil, 0, false, err
	}
	encoded, err := json.Marshal(sources)
	return encoded, ending, true, err
}

var (
	standingShortCardSourcesStatement = sync.OnceValue(func() string {
		return `select not (` + graphstore.RunRowGoneSQL("$1::uuid") + `) and not ` + graphstore.RunWithdrawnSQL("$1::uuid") + `
			and ` + shortCardSourcesStand("$1::uuid")
	})
	heldShortCardSourcesStatement = sync.OnceValue(func() string {
		return `select (select ` + shortCardAdmitted() + `) and ` + shortCardSourcesReadable(store.CanonicalUUID("$1::text"), "$4", "$3")
	})
)

// ShortCardSourcesReadable reports whether the short-answer run id still exists and is not
// withdrawn (graphstore.RunWithdrawnSQL), and who may read its inputs, citations and posts.
// Item sources must still exist; a reader that sees every row needs no session or project source
// row. Any other reader must be the run's own credential. A source that the row rules hide is
// missing from the reader's own list of them, so that list is read as the tables' owner and each
// source of it is then asked for as the reader, in one snapshot. It asks for withdrawal itself,
// since a post can be deleted after its caller read the run's state. The run's node makes the same
// decision while selecting its frames (interactionFrames).
func ShortCardSourcesReadable(ctx context.Context, q store.Queryer, who model.Actor, id string) (bool, error) {
	argument, err := readerAccess(who)
	if err != nil {
		return false, err
	}
	var readable bool
	if argument == nil {
		err := q.QueryRow(ctx, standingShortCardSourcesStatement(), id).Scan(&readable)
		return readable, err
	}
	err = inShortCardSnapshot(ctx, q, who, func(ctx context.Context, q store.Queryer, who model.Actor) error {
		sources, _, admitted, err := shortCardEvidence(ctx, q, who, id)
		if err != nil || !admitted {
			return err
		}
		return q.QueryRow(ctx, heldShortCardSourcesStatement(), id, VisibilityArg(who),
			access.VisibilityArgument(*who.Viewer), sources).Scan(&readable)
	})
	return readable && err == nil, err
}

func inShortCardSnapshot(ctx context.Context, q store.Queryer, who model.Actor, read func(context.Context, store.Queryer, model.Actor) error) error {
	if _, ok := q.(pgx.Tx); ok {
		return read(ctx, q, who)
	}
	pool, ok := q.(interface {
		BeginTx(context.Context, pgx.TxOptions) (pgx.Tx, error)
	})
	if !ok {
		return errors.New("refs: Going replay needs a transaction or a transaction-capable reader")
	}
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return err
	}
	defer tx.Rollback(context.WithoutCancel(ctx))
	viewer, err := access.Resolve(ctx, tx, who)
	if err != nil {
		return err
	}
	if err := store.SetViewer(ctx, tx, store.Viewer{Person: viewer.Person, Session: viewer.Session,
		Sees: viewer.Sees, Open: viewer.Open, HeldTo: viewer.HeldTo}); err != nil {
		return err
	}
	who.Viewer = &viewer
	if err := read(ctx, tx, who); err != nil {
		return err
	}
	return tx.Commit(ctx)
}
