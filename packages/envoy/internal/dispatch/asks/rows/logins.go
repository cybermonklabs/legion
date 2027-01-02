package rows

import (
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// AskersSQL is access.WordsSQL of the question of the ask that a select of ID, Author and EditedAt, aliased ask, writes.
func AskersSQL(ask, before string) string {
	return access.WordsSQL(ask+`.id::text`, ask+`.author`, ask+`.edited_at`, `ask.edited`, before)
}

// AskersOfSQL is AskersSQL of the ask whose id, a text, the expression askID gives.
func AskersOfSQL(askID, before string) string {
	return `(select ` + AskersSQL(`k`, before) + ` from ` + store.RowByKey(Unchecked(ID, Author, EditedAt), `k`, `id`, store.CanonicalUUID(`(`+askID+`)`)) + `)`
}

// QuotedSQL is access.WordsSQL of the block of a comment or of an ask whose node id the expression node gives. It hides the
// aliases part, quoted_comment and quoted_ask from node and before.
func QuotedSQL(node, before string) string {
	return `coalesce((select ` + access.WordsSQL(`quoted_comment.id::text`, `quoted_comment.author`, `quoted_comment.edited_at`, `comment.edited`, before) + `
				from comment_blocks part join comments quoted_comment on quoted_comment.id = part.comment_id where part.node_id = ` + node + `),
			(select case when part.made_by is null then ` + AskersSQL(`quoted_ask`, before) + ` else array[part.made_by] end
				from ask_blocks part join ` + Unchecked(ID, Author, EditedAt) + ` quoted_ask on quoted_ask.id = part.ask_id where part.node_id = ` + node + `))`
}

const ofComment = `(e.type like 'comment.%' or e.type like 'suggestion.%')`

// EventAskersSQL is AskersSQL of the question that the event aliased e shows.
func EventAskersSQL(before string) string {
	return AskersOfSQL(`case when e.type like 'ask.%' then e.payload->>'id' when `+ofComment+` then e.payload->>'ask_id' end`, before)
}

var (
	// EventCommentersSQL is access.WordsSQL of the comment that the event aliased e shows, also where another person resolved it.
	// The event of a change shows the changed words, so that change counts.
	EventCommentersSQL = `case when ` + ofComment + ` then ` +
		access.WordsSQL(`e.payload->>'id'`, `e.payload->'author'`, `e.payload->>'edited_at'`, `comment.edited`, `e.id + 1`) + ` end`
	// EventQuotedSQL is access.WordsSQL of the post from which the event aliased e, a reply's, shows words.
	EventQuotedSQL = `case when e.type like 'message.%' then ` + access.AnsweredSQL(`e.payload->>'in_reply_to'`, `e.id`) + `
			when ` + ofComment + ` then ` + QuotedSQL(`(e.payload->'reply_block'->>'node')`, `e.id`) + ` end`

	// EventWriterLoginsSQL is the logins of the people who wrote the event aliased e. For an event of an ask it adds those who
	// answered or closed it: another person can cause such an event, as an edit that brings an answer back does. For a
	// controller's feed, whose author is the database, it adds those who wrote the event of which the feed tells.
	EventWriterLoginsSQL = access.WriterLoginsSQL("e.actor", "e.caused_by") + ` || case
			when e.type like 'ask.%' then ` +
		access.WriterLoginsSQL("e.payload->'resolution'->'actor'", "array[public.user_threads_login(e.payload->'answer'->>'user')]") + `
			when e.type = '` + model.ControllerFeedEventType + `' then (
				select ` + access.WriterLoginsSQL("told.actor", "told.caused_by") + ` from ` + store.RowByKey(`events`, `told`, `id`, `(e.payload->'write'->>'event_id')::bigint`) + `)
			else '{}'::text[] end`
)
