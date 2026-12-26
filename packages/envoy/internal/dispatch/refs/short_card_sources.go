package refs

import (
	"context"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func shortCardSourcesReadable(run, viewer string) string {
	id := store.CastableUUID("source.id")
	return `not exists (
		select 1 from (
			select kind, item_id as id from going_request_sources where request_id = ` + run + `
			union all select data->>'kind', data->>'id' from going_events
				where request_id = ` + run + ` and name = '` + contracts.GoingEventItem + `'
			union all select 'comment', comment_id::text from going_request_posts
				where request_id = ` + run + ` and comment_id is not null
			union all select 'message', message_id::text from going_request_posts
				where request_id = ` + run + ` and message_id is not null
		) source where (case source.kind
			when 'issue' then exists (select 1 from issues i where i.key = source.id
				and ` + access.IssueProjectClause("i.key", viewer) + `)
			when 'document' then exists (select 1 from artifacts a where a.id = ` + id + `
				and ` + access.DocumentClause("a", viewer) + `)
			when 'ask' then exists (select 1 from asks a where a.id = ` + id + `
				and ` + access.ItemOwnerClause("a.issue_key", "a.artifact_id", viewer) + `)
			when 'comment' then exists (select 1 from comments c where c.id = ` + id + `
				and ` + access.ItemOwnerClause("c.issue_key", "c.artifact_id", viewer) + `)
			when 'message' then exists (select 1 from messages m where m.id = ` + id + `
				and ` + access.MessageClause("m", viewer) + `)
			else false end) is not true)`
}

var shortCardSourcesStatement = `select ` + shortCardSourcesReadable("$1::uuid", "$2")

// ShortCardSourcesReadable reports whether the viewer can still read every model input,
// citation and post of a short-answer run. The caller resolves the current viewer before
// replay; the graph embeds the same decision in its frame-selection statement.
func ShortCardSourcesReadable(ctx context.Context, q store.Queryer, viewer model.Viewer, id string) (bool, error) {
	var readable bool
	err := q.QueryRow(ctx, shortCardSourcesStatement, id, access.VisibilityArgument(viewer)).Scan(&readable)
	return readable, err
}
