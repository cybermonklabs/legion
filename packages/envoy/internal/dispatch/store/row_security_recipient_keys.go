package store

import (
	"fmt"
	"strings"
)

const recipientKeyHeader = `-- event_recipients says which agent or role each event goes to. It names no project, so no policy could judge a row by
-- itself, and requests may not read it. These functions find, as the owner, the events that went to one agent. They ask
-- once a call whether the caller may know that agent, and give only the ids of the events that the caller's policy
-- admits. The caller reads the events themselves under its own role. An agent always sees itself: its project can have
-- turned away from the person whose token it works with. Up to a time in the past, a row that the event's own write did
-- not store counts only where the event was published by then.
-- The third function finds the receipts of given posts among the events after one event and up to another. A request's own
-- condition on the post cannot use events_delivery_receipts, because the operators that read a payload are not leakproof.
-- The policy of a receipt holds each project that hides its post, so a hidden post has no receipt here.
`

const recipientRow = `r.addressee_kind = 'session' and r.person_words
     and r.addressee = session_id and r.event_at >= since`

const knowsRecipient = `(select not public.dispatch_request_role()
           or public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true)
           or session_id = public.dispatch_viewer_session()
           or public.dispatch_session_visible(session_id, jsonb_build_object(
                'open', public.dispatch_viewer_open(), 'person', public.dispatch_viewer_person(),
                'session', public.dispatch_viewer_session(), 'sees', to_jsonb(public.dispatch_viewer_projects()))))`

const receiptPost = `coalesce(t.payload->>'comment_id', t.payload->>'message_id')`

var recipientKeyReads = []eventKeyRead{
	{"dispatch_recipient_event_keys", "session_id text, since timestamptz, through timestamptz, added_later boolean", "text, timestamptz, timestamptz, boolean", `  select t.id
    from public.event_recipients r
    join public.events t on t.id = r.event_id
   where ` + recipientRow + ` and r.event_at <= through
     and (r.at_commit or through = 'infinity' or t.published_at <= through)
     and not (added_later and r.at_commit)
     and ` + knowsRecipient + `
     and (%s)`},
	{"dispatch_recipient_event_keys_among", "session_id text, since timestamptz, event_ids bigint[]", "text, timestamptz, bigint[]", `  select t.id
    from public.event_recipients r
    join public.events t on t.id = r.event_id
   where r.event_id = any(event_ids) and md5(r.addressee) = md5(session_id)
     and ` + recipientRow + `
     and ` + knowsRecipient + `
     and (%s)`},
	{"dispatch_delivery_receipt_event_keys", "post_ids text[], after_id bigint, through_id bigint", "text[], bigint, bigint", `  select found.id
    from (select distinct p.id from unnest(post_ids) p(id)) p
    cross join lateral (
      select t.id
        from public.events t
       where t.type in ('comment.delivery', 'message.delivery') and ` + receiptPost + ` is not null
         and ` + receiptPost + ` = p.id and (` + receiptPost + `, t.id) > (p.id, after_id)
         and t.id <= through_id
         and (%s)
       offset 0
    ) found`},
}

// RowSecurityRecipientKeySQL renders the owner-run functions that find the events of one agent in event_recipients, which
// is closed to requests: one by the time of the event, through event_recipients_session, and one among given events,
// through event_recipients_key. A third finds the receipts of given posts, through events_delivery_receipts. The two that
// take an array keep one plan, as the array functions of RowSecurityEventKeySQL do.
func RowSecurityRecipientKeySQL(classes RowSecurityList) (string, error) {
	predicate, err := RowSecurityPredicate(classes, "events", "t", requestRowViewer.forFewRows())
	if err != nil {
		return "", err
	}
	readable := "not (select public.dispatch_request_role()) or (" + predicate + ")"
	var sql strings.Builder
	sql.WriteString(recipientKeyHeader)
	for _, read := range recipientKeyReads {
		plan := ""
		if strings.Contains(read.arguments, "[]") {
			plan = "\nset plan_cache_mode = force_generic_plan"
		}
		sql.WriteString(requestReadSQL(read.function, read.parameters, read.arguments, "table (id bigint)", plan, fmt.Sprintf(read.body, readable)))
	}
	return sql.String(), nil
}

// RowSecurityRecipientKeyDownSQL drops what RowSecurityRecipientKeySQL creates.
func RowSecurityRecipientKeyDownSQL() string {
	var sql strings.Builder
	for _, read := range recipientKeyReads {
		fmt.Fprintf(&sql, "drop function public.%s(%s);\n", read.function, read.arguments)
	}
	return sql.String()
}
