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
	return `(select ` + AskersSQL(`k`, before) + ` from ` + Unchecked(ID, Author, EditedAt) + ` k where k.id::text = ` + askID + `)`
}

// QuotedSQL is access.WordsSQL of the part of a comment or of an ask whose address the expression node gives. The words of an
// answer are those of the person who gave it, also where the ask has another answer now. It hides the aliases quoted_comment,
// quoted_ask, edition and held from node and before.
func QuotedSQL(node, before string) string {
	item := func(kind string) string {
		return store.CanonicalUUID(`case when starts_with(` + node + `, '` + kind + `/') then split_part(substr(` + node + `, length('` + kind + `/') + 1), '#', 1) end`)
	}
	return `coalesce((select ` + access.WordsSQL(`quoted_comment.id::text`, `quoted_comment.author`, `quoted_comment.edited_at`, `comment.edited`, before) + `
				from comments quoted_comment where quoted_comment.id = ` + item(`comment`) + `),
			(select case when quoted.answered_by is null then ` + AskersSQL(`quoted_ask`, before) + ` else array[jsonb_build_object('kind', 'user', 'id', quoted.answered_by)] end
				from ` + Unchecked(ID, Author, EditedAt) + ` quoted_ask
				left join lateral (
					select case when edition.part_types[held.place] = 'answer' then text_edition_answered_by(edition) end as answered_by
					from text_editions edition
					cross join lateral (select array_position(edition.part_ids, split_part(` + node + `, '#', 2)) as place) held
					where edition.ask_id = quoted_ask.id and edition.number is not null and held.place is not null
					order by edition.number desc limit 1
				) quoted on true
				where quoted_ask.id = ` + item(`ask`) + `))`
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
				select ` + access.WriterLoginsSQL("told.actor", "told.caused_by") + ` from events told where told.id = (e.payload->'write'->>'event_id')::bigint)
			else '{}'::text[] end`
)
