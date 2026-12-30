package refs

import (
	"context"
	"sync"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func shortCardSourcesReadable(run string, viewer func() string) string {
	id := store.CastableUUID("source.id")
	held := func(kind string) string { return heldAccessFor(viewer, kind, "source.id", false) }
	session, project := `true`, `true`
	if viewer != nil {
		session = `exists (select 1 from agent_sessions claimant where claimant.id = source.id and claimant.project_key is not null
				and ` + access.ProjectClause("claimant.project_key", viewer()) + ` offset 0)`
		project = access.ProjectClause("source.id", viewer())
	}
	return `not (` + graphstore.RunRowGoneSQL(run) + `) and not exists (
		select 1 from (
			select kind, item_id as id from going_request_sources where request_id = ` + run + `
			union all select data->>'kind', data->>'id' from going_events
				where request_id = ` + run + ` and name = '` + contracts.GoingEventItem + `'
			union all select data->'owner'->>'kind', coalesce(data->'owner'->>'key', data->'owner'->>'artifact_id') from going_events
				where request_id = ` + run + ` and name = '` + contracts.GoingEventItem + `' and data->'owner' is not null
			union all select 'comment', comment_id::text from going_request_posts
				where request_id = ` + run + ` and comment_id is not null
			union all select 'message', message_id::text from going_request_posts
				where request_id = ` + run + ` and message_id is not null
		) source where (case source.kind
			when 'issue' then exists (select 1 from issues i where i.key = source.id)` + held(graphstore.KindIssue) + `
			when 'document' then exists (select 1 from artifacts a where a.id = ` + id + `)` + held(graphstore.KindArtifact) + `
			when 'ask' then exists (select 1 from asks a where a.id = ` + id + `)` + held(graphstore.KindAsk) + `
			when 'comment' then exists (select 1 from comments c where c.id = ` + id + `)` + held(graphstore.KindComment) + `
			when 'message' then exists (select 1 from messages m where m.id = ` + id + `)` + held(graphstore.KindMessage) + `
			when 'session' then ` + session + `
			when 'project' then ` + project + `
			else false end) is not true)`
}

var (
	shortCardSourcesStatement = sync.OnceValue(func() string {
		return `select not ` + graphstore.RunWithdrawnSQL("$1::uuid") + ` and ` + shortCardSourcesReadable("$1::uuid", nil)
	})
	heldShortCardSourcesStatement = sync.OnceValue(func() string {
		return `select not ` + graphstore.RunWithdrawnSQL("$1::uuid") + ` and ` + shortCardSourcesReadable("$1::uuid", func() string { return "$2" })
	})
)

// ShortCardSourcesReadable reports whether the short-answer run id still exists and is not
// withdrawn (graphstore.RunWithdrawnSQL), and viewer may read its inputs, citations and posts.
// Item sources must still exist; a viewer that sees every row needs no session or project source
// row. It asks for withdrawal itself, since a post can be deleted after its caller read the run's
// state. The run's node makes the same decision while selecting its frames (interactionFrames).
func ShortCardSourcesReadable(ctx context.Context, q store.Queryer, viewer model.Viewer, id string) (bool, error) {
	statement, args := shortCardSourcesStatement(), []any{id}
	if !access.SeesEveryRow(viewer) {
		statement, args = heldShortCardSourcesStatement(), append(args, access.VisibilityArgument(viewer))
	}
	var readable bool
	err := q.QueryRow(ctx, statement, args...).Scan(&readable)
	return readable, err
}
