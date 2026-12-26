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

func shortCardStoredReadable(table, alias, viewer string) string {
	predicate, err := store.RowSecurityPredicate(store.RowSecurityClasses, table, alias, store.RowSecurityViewer{
		Projects: `array(select jsonb_array_elements_text(` + viewer + `::jsonb->'sees'))`,
		Open:     `coalesce((` + viewer + `::jsonb->>'open')::boolean, false)`,
		Parties:  `array_remove(array['person:' || (` + viewer + `::jsonb->>'person')], null)`,
	})
	if err != nil {
		panic(err)
	}
	return predicate
}

func shortCardSourcesReadable(run, sources, seen, viewer string) string {
	return `not exists (
		select 1 from (
			select listed.kind, listed.id, listed.post, listed.sequence, ` + store.CastableUUID("listed.id") + ` as item_id
			from jsonb_to_recordset(` + sources + `::jsonb) listed(kind text, id text, post boolean, sequence integer)
			offset 0
		) source
		where (case source.kind
			when 'issue' then exists (select 1 from issues i where i.key = source.id
				and ` + VisibleKind("issue", "i.key", seen) + ` and ` + shortCardStoredReadable("issues", "i", viewer) + `)
			when 'document' then exists (select 1 from artifacts a where a.id = source.item_id
				and ` + VisibleKind("artifact", "a.ref_key", seen) + ` and ` + shortCardStoredReadable("artifacts", "a", viewer) + `)
			when 'ask' then exists (select 1 from asks a where a.id = source.item_id
				and ` + VisibleKind("ask", "a.id::text", seen) + ` and ` + shortCardStoredReadable("asks", "a", viewer) + `)
			when 'comment' then exists (select 1 from comments c where c.id = source.item_id and (not source.post or c.deleted_at is null)
				and ` + VisibleKind("comment", "c.id::text", seen) + ` and ` + shortCardStoredReadable("comments", "c", viewer) + `)
			when 'message' then exists (select 1 from messages m where m.id = source.item_id and (not source.post or m.deleted_at is null)
				and ` + VisibleKind("message", "m.id::text", seen) + ` and ` + shortCardStoredReadable("messages", "m", viewer) + `)
			else false end) is not true
			or (case
				when source.sequence is not null then not exists (select from going_events e
					where e.request_id = ` + run + ` and e.sequence = source.sequence
						and ` + shortCardStoredReadable("going_events", "e", viewer) + `)
				when source.post then not exists (select from going_request_posts p
					where p.request_id = ` + run + ` and ((source.kind = 'comment' and p.comment_id::text = source.id)
						or (source.kind = 'message' and p.message_id::text = source.id))
						and ` + shortCardStoredReadable("going_request_posts", "p", viewer) + `)
				else not exists (select from going_request_sources s
					where s.request_id = ` + run + ` and s.kind = source.kind and s.item_id = source.id
						and ` + shortCardStoredReadable("going_request_sources", "s", viewer) + `)
				end))`
}

var shortCardAdmittedSQL = sync.OnceValue(func() string {
	return `select exists (select from going_requests r where r.id = ` + store.CanonicalUUID("$1::text") + `
		and ` + graphstore.RunAuthorIsSQL("r.author", "$2") + `
		and ` + shortCardStoredReadable("going_requests", "r", "$3") + `)`
})

var shortCardEvidenceSQL = `select source.kind, source.id, source.post, source.sequence from going_requests r
	cross join lateral (
		select kind, item_id as id, false as post, null::integer as sequence from going_request_sources where request_id = r.id
		union all select data->>'kind', data->>'id', false, sequence from going_events
			where request_id = r.id and name = '` + contracts.GoingEventItem + `'
		union all select 'comment', comment_id::text, true, null::integer from going_request_posts
			where request_id = r.id and comment_id is not null
		union all select 'message', message_id::text, true, null::integer from going_request_posts
			where request_id = r.id and message_id is not null
	) source where r.id = ` + store.CanonicalUUID("$1::text") + ` and ` + graphstore.RunAuthorIsSQL("r.author", "$2")

func shortCardEvidence(ctx context.Context, q store.Queryer, who model.Actor, id string) ([]byte, int, bool, error) {
	var admitted bool
	if err := q.QueryRow(ctx, shortCardAdmittedSQL(), id, VisibilityArg(who),
		access.VisibilityArgument(*who.Viewer)).Scan(&admitted); err != nil || !admitted {
		return nil, 0, false, err
	}
	sources := []shortCardSource{}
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
	if sources == nil {
		sources = []shortCardSource{}
	}
	encoded, err := json.Marshal(sources)
	return encoded, ending, true, err
}

var shortCardSourcesStatement = sync.OnceValue(func() string {
	return `select (` + shortCardAdmittedSQL() + `) and ` + shortCardSourcesReadable(store.CanonicalUUID("$1::text"), "$4", "$2", "$3")
})

// ShortCardSourcesReadable checks every retained input of the calling credential's run.
// The caller supplies a resolved viewer; a transaction keeps enumeration and caller-role checks in its snapshot.
func ShortCardSourcesReadable(ctx context.Context, q store.Queryer, who model.Actor, id string) (bool, error) {
	if who.Viewer == nil {
		return false, store.ErrNoViewer
	}
	var readable bool
	err := inShortCardSnapshot(ctx, q, who, func(ctx context.Context, q store.Queryer, who model.Actor) error {
		sources, _, admitted, err := shortCardEvidence(ctx, q, who, id)
		if err != nil || !admitted {
			return err
		}
		return q.QueryRow(ctx, shortCardSourcesStatement(), id, VisibilityArg(who),
			access.VisibilityArgument(*who.Viewer), sources).Scan(&readable)
	})
	return readable && err == nil, err
}

func inShortCardSnapshot(ctx context.Context, q store.Queryer, who model.Actor, read func(context.Context, store.Queryer, model.Actor) error) error {
	if who.Viewer == nil {
		return store.ErrNoViewer
	}
	if who.Credential == nil {
		return access.ErrUnresolvedActor
	}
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
