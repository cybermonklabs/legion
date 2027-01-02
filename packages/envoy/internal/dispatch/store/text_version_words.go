package store

// AskEventWords is the text that a search reads of an ask, made from the payload of its event e: the question, a space
// and ask_search_suffix of the options and the answer, as the ask's own search column makes it of the ask's row. It is
// null where the payload holds no question, and reads any JSON value without failing.
const AskEventWords = `(e.payload->>'question') || ' ' || ask_search_suffix(e.payload->'options', e.payload->'answer')`

const postEventWords = `case when e.type in ('comment.deleted', 'message.deleted') then '' else e.payload->>'body' end`

const (
	commentStateTypes = `'comment.created', 'comment.answered', 'comment.edited', 'comment.deleted', 'comment.resolved', 'comment.reopened',
	                      'comment.anchor_refreshed', 'suggestion.accepted', 'suggestion.rejected'`
	messageStateTypes = `'message.created', 'message.answered', 'message.edited', 'message.deleted'`
)

// TextVersionWords is the SQL expression of the words of the row of search_text_versions that the alias row names, read
// from the one place that holds them: the title that the issue's newest event up to the row gives, the event of a
// question, and the event of a comment. It names no column body, and runs with the rights of its caller. The row has its
// columns kind, id, event_id, event_seq, body_from and search. A row of kind message is a version of the comment with its
// id, whose events can be of both kinds (TextVersionKinds).
//
// An issue whose log does not hold its start has its present title until an event names another one. From then on nothing
// holds the title before it, and the words are null.
//
// An event holds only the start of a body of more than 32,000 UTF-16 units. Such a body stands in the comment until an
// edit or a delete replaces it, and then in the edition that kept it: with n of these events after the row's own, in the
// nth kept edition from the end. While the newest edition is still to be written, that is the row of an
// earlier body. So kept words are the row's only where they begin as its event does and make its vector, and otherwise
// the event gives what it has.
func TextVersionWords(row string) string {
	return `(case ` + row + `.kind
	    when 'issue' then ` + TextVersionWordsOf("issue", row) + `
	    when 'ask' then ` + TextVersionWordsOf("ask", row) + `
	    else ` + TextVersionWordsOf("comment", row) + `
	  end)`
}

// TextVersionWordsOf is TextVersionWords of a row whose kind is known, with the reads of that kind alone.
func TextVersionWordsOf(kind, row string) string {
	id := CanonicalUUID(row + ".id")
	switch kind {
	case "issue":
		return `coalesce((select e.payload->>'title' from public.events e
	             where e.issue_key = ` + row + `.id and e.type in ('issue.created', 'issue.updated', 'issue.closed') and e.seq <= ` + row + `.event_seq
	             order by e.seq desc limit 1),
	           (select i.title from public.issues i where i.key = ` + row + `.id and not exists (select from public.events e
	             where e.issue_key = ` + row + `.id and e.type in ('issue.created', 'issue.updated', 'issue.closed') and e.seq > ` + row + `.event_seq)))`
	case "ask":
		return `(select ` + AskEventWords + ` from public.events e where e.id = ` + row + `.event_id)`
	case "comment":
		return `(select case when ` + row + `.body_from in ('event', 'cut') then said.words
	            else (select case when starts_with(whole.words, said.words)
	                               and (whole.stands or public.search_vector('', public.search_text(whole.words)) = ` + row + `.search)
	                              then whole.words else said.words end
	                    from (select later.changes = 0 as stands, case
	                       when ` + row + `.body_from = 'blocks' then
	                       (select public.text_edition_words(t) from public.text_editions t where t.comment_id = ` + id + ` and t.number = 1)
	                       when later.changes = 0 then (select c.body from public.comments c where c.id = ` + id + `)
	                       else (select public.text_edition_words(t) from public.text_editions t
	                              where t.comment_id = ` + id + ` and t.correction_id is not null
	                              order by t.correction_id + 0 desc offset later.changes - 1 limit 1) end as words
	                       from (select count(*) as changes
	                               from ((select e.id, e.type from public.events e where e.payload->>'id' = ` + row + `.id and e.type in (` + commentStateTypes + `) offset 0)
	                                     union all
	                                     (select e.id, e.type from public.events e where e.payload->>'id' = ` + row + `.id and e.type in (` + messageStateTypes + `) offset 0)) stated
	                              where stated.type in ('comment.edited', 'comment.deleted', 'message.edited', 'message.deleted') and stated.id > ` + row + `.event_id) later
	                       offset 0) whole) end
	            from (select ` + postEventWords + ` as words from public.events e where e.id = ` + row + `.event_id offset 0) said)`
	}
	panic("the keyword table has no kind " + kind)
}
