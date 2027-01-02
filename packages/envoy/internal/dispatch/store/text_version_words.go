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
// question, and the event of a comment or a message. An event holds at most 32,000 UTF-16 units of a body. The words of
// a longer one stand in the comment or the message until an edit or a delete replaces them, and then in the row that
// kept them, so that many kept rows from the end as there are such events after the row's own.
//
// It names no column body, so a row is read the same with and without it. It runs with the rights of its caller.
func TextVersionWords(row string) string {
	return `(case ` + row + `.kind
	    when 'issue' then ` + TextVersionWordsOf("issue", row) + `
	    when 'ask' then ` + TextVersionWordsOf("ask", row) + `
	    when 'comment' then ` + TextVersionWordsOf("comment", row) + `
	    when 'message' then ` + TextVersionWordsOf("message", row) + `
	  end)`
}

// TextVersionWordsOf is TextVersionWords for a row whose kind is known, with the reads of that kind alone.
func TextVersionWordsOf(kind, row string) string {
	event := func(words string) string {
		return `(select ` + words + ` from public.events e where e.id = ` + row + `.event_id)`
	}
	switch kind {
	case "issue":
		return `coalesce((select e.payload->>'title' from public.events e
	             where e.issue_key = ` + row + `.id and e.type in ('issue.created', 'issue.updated', 'issue.closed') and e.seq <= ` + row + `.event_seq
	             order by e.seq desc limit 1), (select i.title from public.issues i where i.key = ` + row + `.id))`
	case "ask":
		return event(AskEventWords)
	case "comment":
		id := CanonicalUUID(row + ".id")
		return `(case when ` + row + `.body_from in ('event', 'cut') then ` + event(postEventWords) + `
	      else coalesce(case when ` + row + `.body_from = 'blocks'
	          then (select public.text_edition_words(t) from public.text_editions t where t.comment_id = ` + id + ` and t.number = 1)
	          else ` + postWordsSince(row, commentStateTypes, `select c.body from public.comments c where c.id = `+id,
			`select public.text_edition_words(t) from public.text_editions t
	                    where t.comment_id = `+id+` and t.correction_id is not null order by t.correction_id + 0 desc`) + `
	        end, ` + event(postEventWords) + `) end)`
	case "message":
		id := CanonicalUUID(row + ".id")
		return `(case when ` + row + `.body_from in ('event', 'cut') then ` + event(postEventWords) + `
	      else coalesce(` + postWordsSince(row, messageStateTypes, `select m.body from public.messages m where m.id = `+id,
			`select h.body from public.post_body_history h where h.message_id = `+id+` order by h.id + 0 desc`) + `, ` + event(postEventWords) + `) end)`
	}
	panic("the keyword table has no kind " + kind)
}

func postWordsSince(row, states, present, kept string) string {
	return `(select case when later.changes = 0 then (` + present + `) else (` + kept + ` offset later.changes - 1 limit 1) end
	            from (select count(*) as changes
	                    from (select e.id, e.type from public.events e where e.payload->>'id' = ` + row + `.id and e.type in (` + states + `) offset 0) r
	                   where r.type in ('comment.edited', 'comment.deleted', 'message.edited', 'message.deleted') and r.id > ` + row + `.event_id) later)`
}
