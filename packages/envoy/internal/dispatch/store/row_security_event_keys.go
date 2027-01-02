//go:build testhooks

package store

import (
	"fmt"
	"slices"
	"strings"
)

type eventKeyRead struct{ function, parameters, arguments, body string }

func eventsWhere(condition string) string {
	return "  select t.id\n    from public.events t\n   where " + condition + "\n     and (%s)"
}

var eventKeyReads = []eventKeyRead{
	{"dispatch_ask_event_keys", "ask_ids text[]", "text[]", eventsWhere(`t.type in ('ask.opened', 'ask.answered', 'ask.resolved', 'ask.edited')
     and t.payload->>'id' = any(ask_ids)`)},
	{"dispatch_ask_state_event_keys", "ask_ids text[]", "text[]", eventsWhere(`t.type in ('ask.opened', 'ask.answered', 'ask.edited', 'ask.resolved', 'ask.handed_back', 'ask.asked_of', 'ask.anchor_refreshed')
     and t.created_at > '-infinity'
     and t.payload->>'id' = any(ask_ids)`)},
	{"dispatch_ask_follower_event_keys", "ask_ids text[]", "text[]", eventsWhere(`t.type in ('ask.follower_added', 'ask.follower_removed')
     and t.payload->>'ask_id' = any(ask_ids)`)},
	{"dispatch_approval_document_event_keys", "document_ids text[]", "text[]", eventsWhere(`t.type in ('ask.opened', 'ask.answered', 'ask.edited', 'ask.resolved', 'ask.handed_back', 'ask.asked_of', 'ask.anchor_refreshed')
     and t.payload ? 'approval'
     and (jsonb_path_query_array(t.payload, '$.approval.documents[*].artifact_id') ||
          jsonb_path_query_array(t.payload, '$.approval.artifact_id')) ?| document_ids`)},
	{"dispatch_comment_created_event_keys", "comment_ids text[]", "text[]", eventsWhere(`t.type = 'comment.created'
     and t.payload->>'id' = any(comment_ids)`)},
	{"dispatch_comment_state_event_keys", "comment_ids text[]", "text[]", eventsWhere(`t.type in ('comment.created', 'comment.answered', 'comment.edited', 'comment.deleted', 'comment.resolved', 'comment.reopened', 'comment.anchor_refreshed', 'suggestion.accepted', 'suggestion.rejected')
     and t.payload->>'id' = any(comment_ids)`)},
	{"dispatch_comment_receipt_event_keys", "comment_ids text[]", "text[]", eventsWhere(`t.type = 'comment.delivery'
     and t.payload->>'comment_id' = any(comment_ids)`)},
	{"dispatch_message_state_event_keys", "message_ids text[]", "text[]", eventsWhere(`t.type in ('message.created', 'message.answered', 'message.edited', 'message.deleted')
     and t.payload->>'id' = any(message_ids)`)},
	{"dispatch_message_copy_event_keys", "message_ids text[]", "text[]", eventsWhere(`t.type like 'message.%%'
     and coalesce(t.payload->>'message_id', t.payload->>'id') = any(message_ids)`)},
	{"dispatch_artifact_version_event_keys", "artifact_ids text[], version_numbers text[]", "text[], text[]", `  select found.id
    from (select distinct k.artifact, k.number from unnest(artifact_ids, version_numbers) k(artifact, number)) k
    cross join lateral (
      select t.id
        from public.events t
       where t.type = 'artifact.version'
         and t.payload->>'artifact_id' = k.artifact and t.payload->'version'->>'number' = k.number
         and (%s)
       offset 0
    ) found`},
	{"dispatch_artifact_renamed_event_keys", "artifact_ids text[]", "text[]", eventsWhere(`t.type = 'artifact.renamed'
     and t.payload->'artifact'->>'id' = any(artifact_ids)`)},
	{"dispatch_artifact_deleted_event_keys", "artifact_ids text[]", "text[]", eventsWhere(`t.type in ('artifact.removed', 'artifact.restored')
     and t.payload->'artifact'->>'id' = any(artifact_ids)`)},
	{"dispatch_issue_parent_event_keys", "parent_keys text[], through timestamptz", "text[], timestamptz", eventsWhere(`t.type in ('issue.created', 'issue.updated', 'issue.closed')
     and t.payload->>'parent' is not null
     and t.payload->>'parent' = any(parent_keys)
     and t.created_at <= through`)},
	{"dispatch_issue_blocker_event_keys", "blocker_key text, through timestamptz", "text, timestamptz", eventsWhere(`t.type in ('issue.created', 'issue.updated', 'issue.closed')
     and t.payload->'blocked_by' @> jsonb_build_array(blocker_key)
     and t.created_at <= through`)},
	{"dispatch_session_last_event_keys", "session_ids text[]", "text[]", `  select newest.id
    from (select distinct s.id from unnest(session_ids) s(id)) s
    cross join lateral (
      select t.id
        from public.events t
       where t.actor->>'kind' = 'session' and t.actor->>'id' = s.id
         and (%s)
         and ` + ownerNamesAgentSQL("t.actor", "s.id") + `
       order by t.created_at desc
       limit 1
    ) newest`},
	{"dispatch_session_failed_delivery_event_keys", "session_id text, since timestamptz, through timestamptz", "text, timestamptz, timestamptz", eventsWhere(`t.actor->>'kind' = 'session' and t.type = 'message.delivery' and t.payload->>'state' = 'failed'
     and t.actor->>'id' = session_id
     and t.created_at >= since and t.created_at <= through`)},
	{"dispatch_session_write_event_keys", "written_on text, session_id text, after_id bigint, most integer", "text, text, bigint, integer", eventsWhere(`t.actor->>'kind' = 'session' and t.type in ('message.created', 'comment.created', 'ask.opened') and t.issue_key is not null
     and t.issue_key = written_on
     and t.actor->>'id' = session_id
     and `+ownerNamesAgentSQL("t.actor", "session_id")+`
     and t.id > after_id
     and (t.type <> 'comment.created' or not coalesce(split_part(t.payload->>'body', E'\n', 1) ~ any(array[`+QuoteLiterals(CadenceRecordLineForms)+`]), false))`) + `
   order by t.id desc
   limit most`},
}

// subscriptionEventKeyReads stand in a file of their own, because the file of eventKeyReads is one that main holds.
var subscriptionEventKeyReads = []eventKeyRead{
	{"dispatch_subscription_event_keys", "session_ids text[]", "text[]", eventsWhere(`t.type in ('subscription.remove_requested', 'subscription.removed')
     and t.payload->>'session_id' = any(session_ids)`)},
}

var droppedEventKeyReads = []eventKeyRead{
	{"dispatch_person_words_event_keys", "topic text, since timestamptz, through timestamptz", "text, timestamptz, timestamptz", eventsWhere(`t.actor->>'kind' = 'user' and t.type in ('ask.answered', 'comment.created', 'message.created', 'message.answered', 'ask.resolved')
     and t.published_destinations @> array[topic]
     and t.created_at >= since and t.created_at <= through`)},
	{"dispatch_person_words_form_event_keys", "forms text[], since timestamptz, through timestamptz", "text[], timestamptz, timestamptz", `  select found.id
    from (
      select t.id, t.created_at
        from public.events t
       where t.actor->>'kind' = 'user' and t.type in ('ask.answered', 'comment.created', 'message.created', 'message.answered', 'ask.resolved')
         and t.published_destinations && forms
         and (%s)
       offset 0
    ) found
   where found.created_at >= since and found.created_at <= through`},
}

var eventKeyReadsAsMade = slices.Concat(eventKeyReads, droppedEventKeyReads)

const eventKeyHeader = `-- The operators that read inside an event's payload, its actor and its destinations are not leakproof, so a policy
-- keeps a request's condition on them out of the indexes of events. Each function searches one of those indexes as the
-- owner and gives only the ids of the events that the caller's policy admits. The owner's own work, which no policy
-- holds, gets every id, as it does from the table.
`

// RowSecurityEventKeySQL renders the owner-run functions that find a request's events by what their payload, actor or
// destinations name. Each serves one partial index of events and writes out that index's predicate, which the planner
// cannot prove from a parameter. One that takes an array of names keeps one plan, because PostgreSQL would plan its search
// again at each call, and a read at a cut calls once a row.
//
// It renders the file that made them, so it also writes those that a later migration drops (droppedEventKeyReads).
func RowSecurityEventKeySQL(classes RowSecurityList) (string, error) {
	functions, err := eventKeyFunctionsSQL(classes, eventKeyReadsAsMade)
	return eventKeyHeader + functions, err
}

const subscriptionEventKeyHeader = `-- 20270102130500_subscription_event_keys.up.sql: the function that finds for a request what was asked of an agent's
-- subscriptions and what its program reported, by the agent that the event's payload names (events_subscription_session).
-- A policy keeps a request's condition on the payload out of that index, because ->> is not leakproof. The function
-- searches the index as the owner and gives only the ids of the events that the caller's policy admits, as those of
-- 20261229080517_event_keys do. It locks no table and writes no row.
`

// RowSecuritySubscriptionEventKeySQL renders the file that makes subscriptionEventKeyReads.
func RowSecuritySubscriptionEventKeySQL() (string, error) {
	functions, err := eventKeyFunctionsSQL(RowSecurityClasses, subscriptionEventKeyReads)
	return subscriptionEventKeyHeader + functions, err
}

func eventKeyFunctionsSQL(classes RowSecurityList, reads []eventKeyRead) (string, error) {
	predicate, err := RowSecurityPredicate(classes, "events", "t", requestRowViewer.forFewRows())
	if err != nil {
		return "", err
	}
	readable := "not (select public.dispatch_request_role()) or (" + predicate + ")"
	var sql strings.Builder
	for _, read := range reads {
		plan := ""
		if strings.HasPrefix(read.arguments, "text[]") {
			plan = "\nset plan_cache_mode = force_generic_plan"
		}
		body := fmt.Sprintf(read.body, readable)
		if posts := directPostEventArms[read.function]; posts != "" && classes.holdDirectPosts() {
			body += "\n  union all\n" + fmt.Sprintf(eventsWhere(posts), readable)
		}
		sql.WriteString(requestReadSQL(read.function, read.parameters, read.arguments, "table (id bigint)", plan, body))
	}
	return sql.String(), nil
}

// RowSecurityEventKeyDownSQL drops what RowSecurityEventKeySQL creates.
func RowSecurityEventKeyDownSQL() string { return dropEventKeysSQL(eventKeyReadsAsMade) }

// RowSecuritySubscriptionEventKeyDownSQL drops what RowSecuritySubscriptionEventKeySQL creates.
func RowSecuritySubscriptionEventKeyDownSQL() string {
	return dropEventKeysSQL(subscriptionEventKeyReads)
}

func dropEventKeysSQL(reads []eventKeyRead) string {
	var sql strings.Builder
	for _, read := range reads {
		fmt.Fprintf(&sql, "drop function public.%s(%s);\n", read.function, read.arguments)
	}
	return sql.String()
}
