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
	var issueAccess, documentAccess, askAccess, commentAccess, messageAccess string
	if viewer != nil {
		parameter := viewer()
		issueAccess = ` and ` + access.IssueProjectClause("i.key", parameter)
		documentAccess = ` and ` + access.DocumentClause("a", parameter)
		askAccess = ` and ` + access.ItemOwnerClause("a.issue_key", "a.artifact_id", parameter)
		commentAccess = ` and ` + access.ItemOwnerClause("c.issue_key", "c.artifact_id", parameter)
		messageAccess = ` and ` + access.MessageClause("m", parameter)
	}
	return `not (` + graphstore.RunRowGoneSQL(run) + `) and not exists (
		select 1 from (
			select kind, item_id as id from going_request_sources where request_id = ` + run + `
			union all select data->>'kind', data->>'id' from going_events
				where request_id = ` + run + ` and name = '` + contracts.GoingEventItem + `'
			union all select 'comment', comment_id::text from going_request_posts
				where request_id = ` + run + ` and comment_id is not null
			union all select 'message', message_id::text from going_request_posts
				where request_id = ` + run + ` and message_id is not null
		) source where (case source.kind
			when 'issue' then exists (select 1 from issues i where i.key = source.id` + issueAccess + `)
			when 'document' then exists (select 1 from artifacts a where a.id = ` + id + documentAccess + `)
			when 'ask' then exists (select 1 from asks a where a.id = ` + id + askAccess + `)
			when 'comment' then exists (select 1 from comments c where c.id = ` + id + commentAccess + `)
			when 'message' then exists (select 1 from messages m where m.id = ` + id + messageAccess + `)
			else false end) is not true)`
}

var (
	shortCardSourcesStatement = sync.OnceValue(func() string {
		return `select ` + shortCardSourcesReadable("$1::uuid", nil)
	})
	heldShortCardSourcesStatement = sync.OnceValue(func() string {
		return `select ` + shortCardSourcesReadable("$1::uuid", func() string { return "$2" })
	})
)

// ShortCardSourcesReadable reports whether the short-answer run id still exists and viewer may read
// every model input, citation and post of it, each of which must still exist. A read of the run's
// node makes the same decision in the statement that selects its frames (interactionFrames).
func ShortCardSourcesReadable(ctx context.Context, q store.Queryer, viewer model.Viewer, id string) (bool, error) {
	statement, args := shortCardSourcesStatement(), []any{id}
	if !access.SeesEveryRow(viewer) {
		statement, args = heldShortCardSourcesStatement(), append(args, access.VisibilityArgument(viewer))
	}
	var readable bool
	err := q.QueryRow(ctx, statement, args...).Scan(&readable)
	return readable, err
}
