package storetest

import "fmt"

// MovedPostsBaseMigration is the newest migration of the base this release stands on: a database
// migrated through it holds the message tables as the base's writers leave them, and every
// migration of this release sorts above it, so a merge of main or a restamp moves this one constant.
const MovedPostsBaseMigration = 20261227093001

// MovedPair is one pair of tables, or of rows of one table, that the mirror keeps equal while a
// build that reads messages and a build that reads comments serve one database: a moved post's
// message-side rows and their comment-side twins. Only tests read it: the column test, which
// holds every column of both sides to a rule, and the carry test, which compares each pair row by
// row and column by column after the migrations carried the shapes SeedMessageShapes writes.
type MovedPair struct {
	MessageTable, CommentTable string
	// MessageKey and CommentKey pair a row with its twin: the i-th entry of each is the same value
	// on both sides. Each is a column of its table or an SQL expression over its table's row.
	MessageKey, CommentKey []string
	Rows                   MovedRows
	Columns                []MovedColumn
	// Defaults gives each NOT NULL column, named "<table>.<column>", the value its side takes
	// where the other side holds null.
	Defaults map[string]string
	// UncarriedDelete says why no trigger carries a delete of one of the pair's rows to its twin,
	// where none does: a comment-side row may then stand with no message-side twin, once the
	// message side deleted it. It is empty for a pair whose mirror carries every delete.
	UncarriedDelete string
}

// Name is the pair as a failure names it: its two tables, or its one table's two kinds of row.
func (p MovedPair) Name() string {
	if p.MessageTable == p.CommentTable {
		return fmt.Sprintf("%s (%s)", p.MessageTable, p.Rows.What)
	}
	return p.MessageTable + " to " + p.CommentTable
}

// MovedRows names the rows of a pair that the mirror keeps: What says which, and Message and
// Comment select them, each an SQL condition over a row of its own side's table.
type MovedRows struct {
	What, Message, Comment string
}

// MovedColumn is one column of a pair and the rule its two sides compare by. A column only one
// side has names none on the other.
type MovedColumn struct {
	MessageColumn, CommentColumn string
	Rule                         MovedRule
}

// MovedRule is how the two sides of a MovedColumn compare: Same, Derived by a named function, or
// Excluded with its reason. It is a closed set: Same, Derived and Excluded make every rule.
type MovedRule struct {
	kind movedRuleKind
	// Function names the function a Derived column's twin is written by, and Holds is the SQL
	// condition over the message-side row m and the comment-side row c that is true where the
	// two sides are equal by it.
	Function, Holds string
	// Reason says why an Excluded column is not compared.
	Reason string
}

type movedRuleKind int

const (
	movedSame movedRuleKind = iota + 1
	movedDerived
	movedExcluded
)

// Same is the rule of a column whose two sides hold the same value.
var Same = MovedRule{kind: movedSame}

// Derived is the rule of a column whose twin the named function writes from the other side; holds
// is the condition, over the message-side row m and the comment-side row c, that it is.
func Derived(function, holds string) MovedRule {
	return MovedRule{kind: movedDerived, Function: function, Holds: holds}
}

// Excluded is the rule of a column the pair does not compare, for reason.
func Excluded(reason string) MovedRule {
	return MovedRule{kind: movedExcluded, Reason: reason}
}

// IsSame, IsDerived and IsExcluded say which of the three rules r is.
func (r MovedRule) IsSame() bool     { return r.kind == movedSame }
func (r MovedRule) IsDerived() bool  { return r.kind == movedDerived }
func (r MovedRule) IsExcluded() bool { return r.kind == movedExcluded }

// The conditions the Derived rules hold, over the message-side row m and the comment-side row c.
const (
	// movedThreadHead is the head of m's thread: the root its in_reply_to chain climbs to, or, for
	// a message more than 64 replies deep, the message 64 steps up, where the base's thread record
	// stops its walk; m's own id for a root.
	movedThreadHead = `(with recursive up(id, parent, steps) as (
		select m.id, m.in_reply_to, 0
		union all
		select p.id, p.in_reply_to, up.steps + 1 from up join messages p on p.id = up.parent where up.steps < 64
	) select id from up order by steps desc limit 1)`
	// movedOwnerSession is the session that owns m's thread: its head's session target with no
	// issue, or, for a head to a role with no issue, the first session an attempt of it reached;
	// none on an issue, none for a role post no attempt has brought to a session yet, and none for a
	// head whose target names neither a session nor a role.
	movedOwnerSession = `(select case
		when h.issue_key is not null then null
		when coalesce((select k.attempt_import_target from comments k where k.id = h.id), h.target) like 'session:%'
		then substring(coalesce((select k.attempt_import_target from comments k where k.id = h.id), h.target) from 9)
		when coalesce((select k.attempt_import_target from comments k where k.id = h.id), h.target) like 'role:%'
		then (select d.session_id from message_deliveries d
		      where d.message_id = h.id and d.session_id <> ''
		        and d.comment_target = coalesce((select k.attempt_import_target from comments k where k.id = h.id), h.target)
		      order by d.attempt limit 1)
	end from messages h where h.id = ` + movedThreadHead + `)`
	// movedCarriedRole is the target a thread with no issue was sent to where it names no session -
	// a role, or a target of another form the base never writes but its check admits - which marks
	// every post of it carried from a message.
	movedCarriedRole = `(select case when h.issue_key is null and h.target not like 'session:%' then h.target end
		from messages h where h.id = ` + movedThreadHead + `)`
)

// movedKind is the Derived rule of a kind column that names a message on one side and a comment
// on the other.
func movedKind(column, message, comment string) MovedColumn {
	return MovedColumn{column, column, Derived("the comment kind of a message kind",
		fmt.Sprintf(`m.%[1]s = '%[2]s' and c.%[1]s = '%[3]s'`, column, message, comment))}
}

// movedNode is the Derived rule of a column that holds a node or an owner key, which a message's
// spells message/<id> and its twin's comment/<id> (refs/item_blocks.go writes both forms).
func movedNode(message, comment string) MovedColumn {
	return MovedColumn{message, comment, Derived("the node of a message as a comment's",
		fmt.Sprintf(`c.%s is not distinct from regexp_replace(m.%s, '^message/', 'comment/')`, comment, message))}
}

// movedPlainPost is why a comment-only column holds nothing of a post carried from a message.
const movedPlainPost = "a comment-only column, which a post carried from a message leaves as the comment side's writer of a plain post does: a message has no anchor, suggestion, ask, document, resolution, turn or written version"

// movedMark is why the mark of a moved post is not compared.
const movedMark = "the comment side's mark of a moved post, which no message column holds and the mark triggers write"

// movedClaim is why an embeddings window's claim and failure counters are not compared.
const movedClaim = "the claim and the failure counters of a window: a carried park would leave the comment row parked too"

// movedOwedQueues are the owed-record queues, each a same-table pair of a moved post's (message,
// id) row and its (comment, id) row.
var movedOwedQueues = []string{
	"block_grammar_owed",
	"refs_decisions_forms_owed",
	"refs_decisions_forms_seed_owed",
	"refs_forms_owed",
	"refs_grammar_owed",
	"refs_one_source_owed",
	"refs_one_source_seed_owed",
	"refs_result_forms_owed",
	"refs_store_forms_owed",
}

// MovedPairs is every pair the mirror keeps equal: each table that names a message, with the
// comment-side table, column or rows that are its twin. A table that holds a message column and
// no pair here fails TestEveryMessageColumnHasItsCommentColumn, as does a column no pair names.
var MovedPairs = append([]MovedPair{
	{
		MessageTable: "messages", CommentTable: "comments",
		MessageKey: []string{"id"}, CommentKey: []string{"id"},
		Rows: MovedRows{
			What:    "every message, each a moved post",
			Message: "true",
			Comment: "id in (select messages.id from messages)",
		},
		Columns: []MovedColumn{
			{"issue_key", "issue_key", Same},
			{"author", "author", Same},
			{"body", "body", Same},
			{"created_at", "created_at", Same},
			{"search", "search", Excluded("comments_search writes the comment's own vector, and none for a post with no issue and no document")},
			{"in_reply_to", "answers", Derived("the parent, which a moved reply that names none takes as its thread's head",
				`c.answers is not distinct from m.in_reply_to or (c.answers is null and m.in_reply_to is not distinct from c.reply_to)`)},
			{"in_reply_to", "reply_to", Derived("the head of the thread", `c.reply_to is not distinct from nullif(`+movedThreadHead+`, m.id)`)},
			{"target", "direct_session_id", Derived("the session that owns the thread", `c.direct_session_id is not distinct from `+movedOwnerSession)},
			{"target", "carried_role", Derived("the role the thread was sent to", `c.carried_role is not distinct from `+movedCarriedRole)},
			{"broadcast_id", "broadcast_id", Same},
			{"broadcast_position", "broadcast_position", Same},
			movedNode("replies_to_block", "replies_to_block"),
			{"edited_at", "edited_at", Same},
			{"deleted_at", "deleted_at", Same},
			{"deleted_by", "deleted_by", Same},
			{"replies_to_quote", "replies_to_quote", Same},
			{"replies_to_occurrence", "replies_to_occurrence", Same},
			{"", "moved", Excluded(movedMark)},
			{"", "send_key_form", Derived("the message form, whose key a message's send goes under", `c.send_key_form = 'message'`)},
			{"", "attempt_import_target", Excluded("comment-owned fixed original target, with no mutable message-column twin")},
			{"", "attempt_import_through", Excluded("comment-owned fixed original range, with no mutable message-column twin")},
			{"", "anchor", Excluded(movedPlainPost)},
			{"", "resolved", Excluded(movedPlainPost)},
			{"", "suggestion", Excluded(movedPlainPost)},
			{"", "ask_id", Excluded(movedPlainPost)},
			{"", "artifact_id", Excluded(movedPlainPost)},
			{"", "resolved_by", Excluded(movedPlainPost)},
			{"", "resolved_at", Excluded(movedPlainPost)},
			{"", "turn", Excluded(movedPlainPost)},
			{"", "written_version", Excluded(movedPlainPost)},
			{"", "node_kind", Excluded("the graph census's comment pass states the node; the copy and the mirror write none")},
			{"", "node_address", Excluded("the graph census's comment pass states the node; the copy and the mirror write none")},
		},
		Defaults: map[string]string{"comments.resolved": "false"},
	},
	{
		MessageTable: "messages", CommentTable: "comment_mentions",
		MessageKey: []string{"id", "target"}, CommentKey: []string{"comment_id", "target"},
		Rows: MovedRows{
			What:    "a carried message's target, with an attempt, as the mention of its comment; a moved reply's other mentions have no message side",
			Message: "target is not null and exists (select from message_deliveries d where d.message_id = messages.id and d.comment_target = messages.target)",
			Comment: `comment_id in (select m.id from messages m where m.target = comment_mentions.target
				and exists (select from message_deliveries d where d.message_id = m.id and d.comment_target = m.target))`,
		},
		Columns: []MovedColumn{
			{"", "delivery", Derived("the mode of the literal target's first witnessed attempt",
				`c.delivery = (select d.delivery from message_deliveries d where d.message_id = m.id and d.comment_target = m.target order by d.attempt limit 1)`)},
			{"", "resolved_session_id", Derived("the session a target names",
				`c.resolved_session_id is not distinct from case when m.target like 'session:%' then substring(m.target from 9) end`)},
			{"", "added_at", Excluded("the time the comment's own writer added the mention, which no message column holds")},
		},
	},
	{
		MessageTable: "message_deliveries", CommentTable: "comment_deliveries",
		MessageKey: []string{"message_id", "attempt"},
		CommentKey: []string{"comment_id", "post_attempt"},
		Rows: MovedRows{
			What:    "every message attempt and every moved comment attempt",
			Message: "true",
			Comment: "comment_id in (select c.id from comments c where c.moved)",
		},
		Columns: []MovedColumn{
			{"attempt", "post_attempt", Same},
			{"comment_target", "target", Same},
			{"comment_attempt", "attempt", Same},
			{"delivery", "delivery", Same},
			{"session_id", "session_id", Same},
			{"envelope_id", "envelope_id", Same},
			{"state", "state", Same},
			{"error", "error", Same},
			{"reply_id", "reply_id", Same},
			{"created_at", "created_at", Same},
			{"claimed_at", "claimed_at", Same},
			{"duplicate", "duplicate", Same},
			{"requested_by", "requested_by", Same},
			{"accepted_at", "accepted_at", Same},
			{"accepted_as", "accepted_as", Same},
			{"urgency", "urgency", Same},
			{"connected_only", "connected_only", Same},
			{"withdrawn_at", "withdrawn_at", Same},
			{"command_outcome", "command_outcome", Same},
			{"command_outcome_at", "command_outcome_at", Same},
			{"", "resolve_error", Excluded("why a mention found no session, which a message's attempt, sent to its own target, never records")},
			{"", "queues_unknown_session", Excluded("a carried attempt queues an unknown session, but a comment-route reply carried back to messages keeps its unflagged attempt; neither side records which route wrote it")},
			{"", "text_version", Excluded("the version of the text the attempt's sends carry, which both builds keep on the comment's attempt alone")},
			{"", "text_version_set", Excluded("whether text_version is decided, kept on the comment's attempt alone")},
			{"", "person_retry", Excluded("whether a person's Retry opened the attempt or took it over, kept on the comment's attempt alone")},
			{"", "retry_number", Excluded("the number of a person's Retry in the ids of its sends, kept on the comment's attempt alone")},
			{"", "error_session_id", Excluded("the session that answered the attempt with an error, kept on the comment's attempt alone")},
			{"", "shown_as_comment", Excluded("a listener's report that a session was shown a btw as a card, kept on the comment's attempt alone")},
			{"", "unknown_result", Excluded("whether a try of the attempt ended with an unknown result, kept on the comment's attempt alone")},
			{"", "kept_sequence", Excluded("the lane's sequence of the kept send envelope_id names, kept on the comment's attempt alone, where the mirror clears it when it writes another envelope_id")},
		},
		Defaults: map[string]string{"message_deliveries.session_id": "''"},
	},
	{
		MessageTable: "message_blocks", CommentTable: "comment_blocks",
		MessageKey: []string{"message_id", "block_id"}, CommentKey: []string{"comment_id", "block_id"},
		Rows: MovedRows{
			What:    "a moved post's blocks",
			Message: "true",
			Comment: "comment_id in (select messages.id from messages)",
		},
		Columns: []MovedColumn{
			movedNode("node_id", "node_id"),
			{"position", "position", Same},
			{"type", "type", Same},
			{"text_sha256", "text_sha256", Same},
			{"excerpt", "excerpt", Same},
			{"created_at", "created_at", Same},
			{"made_at", "made_at", Derived("the time the block was made, the change's where a comment index left it null",
				`m.made_at = coalesce(c.made_at, c.changed_at)`)},
			{"changed_at", "changed_at", Same},
			{"removed_at", "removed_at", Same},
			{"", "changed_revision", Derived("the revision of the carried index that wrote the block",
				`c.changed_revision between 1 and (select s.revision from comment_block_state s where s.comment_id = c.comment_id)`)},
		},
	},
	{
		MessageTable: "message_block_state", CommentTable: "comment_block_state",
		MessageKey: []string{"message_id"}, CommentKey: []string{"comment_id"},
		Rows: MovedRows{
			What:    "a moved post's block state",
			Message: "true",
			Comment: "comment_id in (select messages.id from messages)",
		},
		Columns: []MovedColumn{
			{"body_sha256", "body_sha256", Same},
			{"owed_at", "owed_at", Same},
			{"windows_owed_at", "windows_owed_at", Same},
			{"", "revision", Derived("the carried index's revision, at least 1 wherever the body is indexed",
				`m.body_sha256 is null or c.revision >= 1`)},
			{"", "next_block", Derived("one past the highest block number the post holds, removed blocks included",
				`c.next_block > coalesce((select max(substring(b.block_id from '^b([0-9]+)$')::int) from message_blocks b where b.message_id = m.message_id), 0)`)},
		},
	},
	{
		MessageTable: "message_block_refs", CommentTable: "comment_block_refs",
		MessageKey: []string{"message_id", "block_id", "to_kind", "to_id", "kind"},
		CommentKey: []string{"comment_id", "block_id", "to_kind", "to_id", "kind"},
		Rows: MovedRows{
			What:    "a moved post's block references; a post with no issue holds them on the comment side alone",
			Message: "message_id in (select messages.id from messages where messages.issue_key is not null)",
			Comment: "comment_id in (select messages.id from messages where messages.issue_key is not null)",
		},
		Columns: []MovedColumn{
			movedNode("from_node", "from_node"),
			{"created_at", "created_at", Same},
			{"source_seq", "source_seq", Same},
		},
	},
	{
		MessageTable: "post_body_history", CommentTable: "post_body_history",
		MessageKey: []string{"message_id", "edited_at", "edited_by"}, CommentKey: []string{"comment_id", "edited_at", "edited_by"},
		Rows: MovedRows{
			What:    "a moved post's earlier bodies, a message_id row and the comment_id row of the same version",
			Message: "message_id is not null",
			Comment: "comment_id in (select messages.id from messages)",
		},
		Columns: []MovedColumn{
			{"body", "body", Same},
			{"id", "id", Excluded("each row's own serial: the twin is a row of its own")},
		},
	},
	{
		MessageTable: "going_request_posts", CommentTable: "going_request_posts",
		MessageKey: []string{"request_id", "message_id"}, CommentKey: []string{"request_id", "comment_id"},
		Rows: MovedRows{
			What:    "a going request's moved post, a message_id row and the comment_id row of the same request",
			Message: "message_id is not null",
			Comment: "comment_id in (select messages.id from messages)",
		},
	},
	{
		MessageTable: "item_person_mentions", CommentTable: "item_person_mentions",
		MessageKey: []string{"message_id", "login"}, CommentKey: []string{"comment_id", "login"},
		Rows: MovedRows{
			What:    "a person named on a moved post, a message_id row and the comment_id row of the same person",
			Message: "message_id is not null",
			Comment: "comment_id in (select messages.id from messages)",
		},
		Columns: []MovedColumn{
			{"writer", "writer", Same},
		},
	},
	{
		MessageTable: "user_agent_thread_dismissed", CommentTable: "user_agent_comment_thread_dismissed",
		MessageKey: []string{"message_id", "login"}, CommentKey: []string{"comment_id", "login"},
		Rows: MovedRows{
			What:    "a person's dismissal of a moved direct thread",
			Message: "true",
			Comment: "comment_id in (select messages.id from messages)",
		},
		Columns: []MovedColumn{
			{"dismissed_at", "dismissed_at", Same},
		},
	},
	{
		MessageTable: "message_send_request_keys", CommentTable: "comment_send_request_keys",
		MessageKey: []string{"message_id"}, CommentKey: []string{"comment_id"},
		Rows: MovedRows{
			What:    "a moved post's Send request key",
			Message: "true",
			Comment: "comment_id in (select messages.id from messages)",
		},
		Columns: []MovedColumn{
			{"send_request_key", "send_request_key", Same},
		},
	},
	{
		MessageTable: "ask_rewrites", CommentTable: "ask_rewrites",
		MessageKey: []string{"ask_id"}, CommentKey: []string{"ask_id"},
		Rows: MovedRows{
			What:    "a rewrite whose side question is a moved post, its comment column beside its message column",
			Message: "question_message is not null",
			Comment: "question_message is not null",
		},
		Columns: []MovedColumn{
			{"question_message", "question_comment", Same},
		},
	},
	{
		MessageTable: "outbox_role_undelivered_notes", CommentTable: "outbox_role_undelivered_notes",
		MessageKey: []string{"event_id", "role"}, CommentKey: []string{"event_id", "role"},
		Rows: MovedRows{
			What:    "a posted role-undelivered note, its comment column beside its message column",
			Message: "message_id is not null",
			Comment: "message_id is not null",
		},
		Columns: []MovedColumn{
			{"message_id", "comment_id", Same},
		},
	},
	{
		MessageTable: "kept_delivery_expiries", CommentTable: "kept_delivery_expiries",
		MessageKey: []string{"envelope_id", "role", "post_id"}, CommentKey: []string{"envelope_id", "role", "post_id"},
		Rows: MovedRows{
			What:    "a kept delivery's expiry, a message row and the comment row of the same post",
			Message: "post_kind = 'message'",
			Comment: "post_kind = 'comment' and post_id in (select messages.id from messages)",
		},
		Columns: []MovedColumn{
			movedKind("post_kind", "message", "comment"),
			{"forward_unconfirmed", "forward_unconfirmed", Same},
			{"recorded_at", "recorded_at", Same},
		},
		UncarriedDelete: "the base prunes its message row at 73 hours, and release 1 reads the comment row of an attempt still queued " +
			"until it settles it, then prunes both rows itself (store.PruneKeptDeliveryExpiries)",
	},
	{
		MessageTable: "request_keys", CommentTable: "request_keys",
		MessageKey: []string{"login", "idempotency_key"}, CommentKey: []string{"login", "idempotency_key"},
		Rows: MovedRows{
			What:    "a keyed message write's recovery point, its comment key beside its message key",
			Message: "recovery ? 'message_id'",
			Comment: "recovery ? 'message_id'",
		},
		Columns: []MovedColumn{
			{"recovery", "recovery", Derived("the recovery point's comment_id beside its message_id",
				`c.recovery->>'comment_id' is not distinct from m.recovery->>'message_id'`)},
		},
	},
	{
		MessageTable: "embeddings", CommentTable: "embeddings",
		MessageKey: []string{"substring(id from '^message/(.*)$')"}, CommentKey: []string{"substring(id from '^comment/(.*)$')"},
		Rows: MovedRows{
			What:    "a moved post's windows, a message_block row and its comment_block row",
			Message: "kind = 'message_block'",
			Comment: "kind = 'comment_block' and substring(id from '^comment/([0-9a-f-]{36})#') in (select messages.id::text from messages)",
		},
		Columns: []MovedColumn{
			movedKind("kind", "message_block", "comment_block"),
			movedNode("id", "id"),
			{"text_snapshot", "text_snapshot", Same},
			{"content_hash", "content_hash", Same},
			{"embedded_hash", "embedded_hash", Same},
			{"model", "model", Same},
			{"embedding", "embedding", Same},
			{"embedded_at", "embedded_at", Same},
			{"created_at", "created_at", Same},
			{"dead", "dead", Same},
			{"dead_model", "dead_model", Same},
			{"covers", "covers", Derived("each covered block's node as a comment's",
				`c.covers is not distinct from (select array_agg(regexp_replace(e, '^message/', 'comment/') order by o) from unnest(m.covers) with ordinality as u(e, o))`)},
			{"project_key", "project_key", Derived("embeddings_owner_project_key of the twin's kind and id",
				`c.project_key is not distinct from embeddings_owner_project_key(c.kind, c.id)`)},
			{"next_attempt_at", "next_attempt_at", Excluded(movedClaim)},
			{"attempt_count", "attempt_count", Excluded(movedClaim)},
			{"confirmed_failures", "confirmed_failures", Excluded(movedClaim)},
			{"pending_since", "pending_since", Excluded(movedClaim)},
			{"", "moved", Excluded(movedMark)},
		},
	},
	{
		MessageTable: "embedding_window_states", CommentTable: "embedding_window_states",
		MessageKey: []string{"substring(owner_key from '^message/(.*)$')"}, CommentKey: []string{"substring(owner_key from '^comment/(.*)$')"},
		Rows: MovedRows{
			What:    "the block state a moved post's windows were written at, a message_block row and its comment_block row",
			Message: "kind = 'message_block'",
			Comment: "kind = 'comment_block' and substring(owner_key from '^comment/(.*)$') in (select messages.id::text from messages)",
		},
		Columns: []MovedColumn{
			movedKind("kind", "message_block", "comment_block"),
			movedNode("owner_key", "owner_key"),
			{"block_state", "block_state", Same},
			{"written_at", "written_at", Same},
		},
	},
	{
		MessageTable: "refs", CommentTable: "refs",
		MessageKey: []string{"from_id", "to_kind", "to_id"}, CommentKey: []string{"from_id", "to_kind", "to_id"},
		Rows: MovedRows{
			What:    "a moved post's own references, a message row and its comment row; a post with no issue holds them on the comment side alone",
			Message: "from_kind = 'message' and from_id in (select messages.id::text from messages where messages.issue_key is not null)",
			Comment: "from_kind = 'comment' and from_id in (select messages.id::text from messages where messages.issue_key is not null)",
		},
		Columns: []MovedColumn{
			movedKind("from_kind", "message", "comment"),
			{"kind", "kind", Same},
			{"created_at", "created_at", Same},
			{"source_seq", "source_seq", Same},
			{"excerpt_block_id", "excerpt_block_id", Same},
			{"excerpt_text", "excerpt_text", Same},
			{"excerpt_version", "excerpt_version", Same},
		},
	},
	{
		MessageTable: "user_issue_state", CommentTable: "user_issue_state",
		MessageKey: []string{"login", "issue_key"}, CommentKey: []string{"login", "issue_key"},
		Rows: MovedRows{
			What:    "a person's pins of moved posts, each comment pin beside its message pin",
			Message: "dismissed::text like '%pinned_items:message:%'",
			Comment: "dismissed::text like '%pinned_items:message:%'",
		},
		Columns: []MovedColumn{
			{"dismissed", "dismissed", Derived("pinned_items:message:<id> written as pinned_items:comment:<id>",
				`not exists (select from jsonb_array_elements_text(m.dismissed) e(v)
					where v like 'pinned_items:message:%' and not c.dismissed ? ('pinned_items:comment:' || substring(v from 22)))`)},
		},
	},
	{
		MessageTable: "word_questions", CommentTable: "word_questions",
		MessageKey: []string{"substring(answers from '^message:(.*)$')"}, CommentKey: []string{"substring(answers from '^comment:(.*)$')"},
		Rows: MovedRows{
			What:    "a question whose answer is a moved post, its message:<id> row and its comment:<id> row",
			Message: "answers like 'message:%'",
			Comment: "answers like 'comment:%' and substring(answers from 9) in (select messages.id::text from messages)",
		},
		Columns: []MovedColumn{
			{"answers", "answers", Derived("message:<id> written as comment:<id>", `c.answers = 'comment:' || substring(m.answers from 9)`)},
			{"source", "source", Same},
			{"event_id", "event_id", Same},
			{"person", "person", Same},
			{"project", "project", Same},
			{"written_at", "written_at", Same},
			{"day", "day", Same},
			{"kind", "kind", Same},
			{"verdict", "verdict", Same},
			{"about_words", "about_words", Same},
			{"words", "words", Same},
			{"model", "model", Same},
			{"state", "state", Same},
			{"attempts", "attempts", Same},
			{"next_attempt_at", "next_attempt_at", Same},
			{"last_error", "last_error", Same},
			{"created_at", "created_at", Same},
			{"id", "id", Excluded("each row's own serial: the twin is a row of its own")},
			{"text_key", "text_key", Excluded("unique to each row, so the twin keys its own")},
		},
	},
}, movedOwedPairs()...)

// movedOwedPairs is the pair of each owed-record queue: a moved post on an issue owes its comment
// row where it owed its message row, while a direct post's reference queues are owed on the
// comment side alone.
func movedOwedPairs() []MovedPair {
	pairs := make([]MovedPair, 0, len(movedOwedQueues))
	for _, queue := range movedOwedQueues {
		pairs = append(pairs, MovedPair{
			MessageTable: queue, CommentTable: queue,
			MessageKey: []string{"id"}, CommentKey: []string{"id"},
			Rows: MovedRows{
				What:    "a moved post on an issue that the queue owes, a message row and its comment row",
				Message: "kind = 'message' and id in (select messages.id from messages where messages.issue_key is not null)",
				Comment: "kind = 'comment' and id in (select messages.id from messages where messages.issue_key is not null)",
			},
			Columns: []MovedColumn{
				movedKind("kind", "message", "comment"),
				{"enqueued_at", "enqueued_at", Same},
			},
		})
	}
	return pairs
}
