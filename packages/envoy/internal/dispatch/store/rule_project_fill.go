package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"math/rand/v2"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// ErrRuleProjectFillGone is the fill's record, rule_project_fill and the switch's two rows
// (migrations 20261212195000 and 20261212195002), not being there to read: a row absent, or a
// table absent from the database. Every read of the record answers it wrapped around Postgres's
// own error (progressRowGone), so the loop that runs the fill (api.RunRuleProjectFill) stops for
// good rather than trying again for the life of the process, as the other fills' loops do.
var ErrRuleProjectFillGone = errors.New("the rule project fill has no record to read")

// ErrRuleProjectFleetNotOneBuild is a pass that cannot start, or cannot turn reading on, because
// a build without R1's copies may still serve (EarlierRuleProjectWriter, plan section 6, "When"):
// the pass changed nothing of the switch, and the caller tries again at its own retry
// (api.RunRuleProjectFill). The pass logs ruleProjectFillWaitsLine, once a minute at most.
var ErrRuleProjectFleetNotOneBuild = errors.New("a Dispatch build without the copied projects may still serve, so the rule project fill waits for the fleet to be one build")

// errRuleProjectFillStopped is a pass that a batch or its end found overtaken: writing off, or
// the mark's generation moved since the pass recorded it (an arrival, or the last graceful
// deregistration, section 6). The pass writes nothing more and Run decides again, which starts a
// full pass once the fleet is one build.
var errRuleProjectFillStopped = errors.New("the rule project fill's pass was overtaken by a change of the switch")

// RuleProjectFillBatch is how many rows of one table a batch of the fill examines: it locks them,
// with their sources, sets each copy that is not its lookup's answer and moves the cursor, in one
// transaction (plan section 6, "Size").
//
// What a batch holds is its rows' locks, each own row `for update` or `for no key update` and
// each of their sources `for key share`, until its commit: a person's write of one of those rows,
// or a change of one of those sources, waits for the batch, as an enqueue waits for an
// EmbeddingProjectKeyBatch, whose note set the bound this one keeps: the longest batch holds its
// locks under one second. What a row costs is its lookups, one or two for each copy, each a
// locking read of a few rows by a primary key (P2), and a heap tuple for the rows it writes; the
// cost grows with the depth of the lookup (a document's block reads the document, the document
// its issue) and is largest for refs, whose block end counts the blocks at an address. The initial
// size is 500 rows. This is not a plant measurement: T7 measures the longest batch on plant 4
// (R5), records its lock-holding time beside the pass's duration, and sets this constant from that
// measurement so no batch holds its row locks for one second or longer.
const RuleProjectFillBatch = 500

// ruleProjectFillRetryPause is how long a batch refused a lock (55P03, or 40P01) waits before it
// tries again: a short, jittered pause, since the holder is a person's write or a hand statement
// of a moment, and the batch holds nothing while it waits.
const ruleProjectFillRetryPause = 100 * time.Millisecond

// ruleProjectFillPoll is how often the full pass reads pg_stat_activity and pg_prepared_xacts
// while it waits for the transactions that began before its switch (section 6, "A full pass").
const ruleProjectFillPoll = time.Second

// ruleProjectFillSayEvery is how often a line that repeats while the fill waits is written: the
// wait for the fleet, and each backend or prepared transaction the pass waits for.
const ruleProjectFillSayEvery = time.Minute

// The fill's lines (plan section 6, "Log lines"). Each carries the process's commit.
const (
	ruleProjectFillBatchLine      = "dispatch: the rule project fill wrote a batch"
	ruleProjectFillTableLine      = "dispatch: the rule project fill finished a table"
	ruleProjectFillFinishedLine   = "dispatch: the rule project fill finished"
	ruleProjectFillStartPassLine  = "dispatch: the rule project fill's pass at start finished"
	ruleProjectFillWaitsLine      = "dispatch: the rule project fill waits for the fleet to be one build"
	ruleProjectFillWritingLine    = "dispatch: the rule project fill turned writing on"
	ruleProjectFillReadingLine    = "dispatch: the rule project fill turned reading on"
	ruleProjectFillArrivalLine    = "dispatch: the rule project fill saw an earlier build turn the copies off"
	ruleProjectFillRefusedLine    = "dispatch: a rule project fill batch was refused a lock"
	ruleProjectFillRestartLine    = "dispatch: the rule project fill restarted a table's walk after a rewrite of its heap"
	ruleProjectFillBackendLine    = "dispatch: the rule project fill waits for a transaction that began before its switch"
	ruleProjectFillSnapshotLine   = "dispatch: the rule project fill waits for a snapshot taken before its switch"
	ruleProjectFillPreparedLine   = "dispatch: the rule project fill waits for a prepared transaction"
	ruleProjectFillStoppedLine    = "dispatch: the rule project fill's pass stopped: the switch changed while it walked"
	ruleProjectFillEndRefusedLine = "dispatch: the rule project fill's pass did not turn reading on: the switch changed or an earlier build is live"
)

// ruleProjectCopy is one copy column of a table of R1's class and the lookup of P2 that answers
// it, an expression over the row, which the batch's subquery names l.
type ruleProjectCopy struct{ column, lookup string }

// ruleProjectSource is one table a row's lookups read by keys the row itself holds, a source the
// batch locks `for key share nowait` before its first write (section 6, "Order"): its columns
// keys, and for each own row the tuples of those keys it names, one expression for each key over
// the row l. A row names more than one tuple where two of its ends read the same table (an
// issue_links row's two issues).
type ruleProjectSource struct {
	table string
	keys  []string
	rows  [][]string
}

// ruleProjectFillTable is one table of the class as the fill sets it: its copies and their
// lookups, and the sources the batch locks.
type ruleProjectFillTable struct {
	copies  []ruleProjectCopy
	sources []ruleProjectSource
}

// keyedBy is a source read by one column, each value an expression over the row.
func keyedBy(table, key string, values ...string) ruleProjectSource {
	rows := make([][]string, len(values))
	for index, value := range values {
		rows[index] = []string{value}
	}
	return ruleProjectSource{table: table, keys: []string{key}, rows: rows}
}

// ruleProjectCopied is a table of one copy, rule_project.
func ruleProjectCopied(lookup string, sources ...ruleProjectSource) ruleProjectFillTable {
	return ruleProjectFillTable{copies: []ruleProjectCopy{{"rule_project", lookup}}, sources: sources}
}

func ruleProjectSourced(lookup, source string, sources ...ruleProjectSource) ruleProjectFillTable {
	return ruleProjectFillTable{copies: []ruleProjectCopy{{"rule_project", lookup}, {"source_rule_project", source}}, sources: sources}
}

// ofIssue, ofDocument, ofAsk, ofComment, ofMessage, ofCheckResult, ofEvent and ofGoingRequest are
// the tables whose rule reads one parent by one column (plan section 1's groups I, D, K, C, MC, CR,
// EC and GR's children): the parent's lookup, and the parent the batch locks.
func ofIssue(column string) ruleProjectFillTable {
	return ruleProjectCopied("public.dispatch_rule_project_of_issue(l."+column+")", keyedBy("issues", "key", "l."+column))
}

func ofDocument(column string) ruleProjectFillTable {
	return ruleProjectCopied("public.dispatch_rule_project_of_document(l."+column+")", keyedBy("artifacts", "id", "l."+column))
}

func ofAsk(column string) ruleProjectFillTable {
	return ruleProjectCopied("public.dispatch_rule_project_of_ask(l."+column+")", keyedBy("asks", "id", "l."+column))
}

func ofComment(column string) ruleProjectFillTable {
	return ruleProjectCopied("public.dispatch_rule_project_of_comment(l."+column+")", keyedBy("comments", "id", "l."+column))
}

func ofMessage(column string) ruleProjectFillTable {
	return ruleProjectSourced("public.dispatch_rule_project_of_message(l."+column+")",
		"public.dispatch_rule_project_of_message_party(l."+column+")", keyedBy("messages", "id", "l."+column))
}

func ofEvent(column string) ruleProjectFillTable {
	return ruleProjectSourced("public.dispatch_rule_project_of_event(l."+column+")",
		"public.dispatch_rule_project_of_event_source(l."+column+")", keyedBy("events", "id", "l."+column))
}

func ofGoingRequest(column string) ruleProjectFillTable {
	return ruleProjectCopied("public.dispatch_rule_project_of_going_request(l."+column+")", keyedBy("going_requests", "id", "l."+column))
}

// ofIssueOrDocument is group O: the issue's project where issue_key is set, else the document's.
var ofIssueOrDocument = ruleProjectCopied("public.dispatch_rule_project_of_issue_or_document(l.issue_key, l.artifact_id)",
	keyedBy("issues", "key", "l.issue_key"),
	keyedBy("artifacts", "id", "case when l.issue_key is null then l.artifact_id end"))

// graphNodeOf names the graph node a tuple's end reads, as dispatch_rule_project_of_node does:
// the end itself for project-bearing kinds, the owning item's node for an item block, and
// no node for a component or a native result.
func graphNodeOf(kind, id string) []string {
	return []string{
		"case when " + kind + " in ('issue', 'artifact', 'ask', 'comment', 'message', 'block', 'lens', 'risk', 'constraint', 'interaction') then " + kind +
			" when " + kind + " in ('ask_block', 'comment_block', 'message_block') then split_part(split_part(" + id + ", '#', 1), '/', 1) end",
		"case when " + kind + " in ('issue', 'artifact', 'ask', 'comment', 'message', 'block', 'lens', 'risk', 'constraint', 'interaction') then " + id +
			" when " + kind + " in ('ask_block', 'comment_block', 'message_block') then split_part(split_part(" + id + ", '#', 1), '/', 2) end",
	}
}

// ruleProjectFillTables is each table of R1's class (plan section 1) as the fill sets it: each
// copy and the lookup of P2 its rule reads, mirroring the per-row arm of the table's #6138 policy,
// and the sources whose rows the batch locks before its first write. The fill's record,
// rule_project_fill, holds one row for each of them (migration 20261212195000), and a pass
// refuses to start where the two differ (ruleProjectFillPlanOf).
var ruleProjectFillTables = map[string]ruleProjectFillTable{
	// I: one issue.
	"check_results":              ofIssue("issue_key"),
	"design_gates":               ofIssue("issue"),
	"embedding_issue_sources":    ofIssue("key"),
	"handoffs":                   ofIssue("issue_key"),
	"issue_components":           ofIssue("issue_key"),
	"issue_external_links":       ofIssue("issue_key"),
	"issue_role_holders":         ofIssue("issue_key"),
	"issue_role_session_holders": ofIssue("issue_key"),
	"issue_sessions":             ofIssue("issue_key"),
	"search_coverage_issues":     ofIssue("key"),
	"search_text_versions_spec":  ofIssue("id"),
	"user_issue_state":           ofIssue("issue_key"),
	// L: two issues.
	"issue_links": {
		copies: []ruleProjectCopy{
			{"rule_project", "public.dispatch_rule_project_of_issue(l.issue_key)"},
			{"target_rule_project", "public.dispatch_rule_project_of_issue(l.target_key)"},
		},
		sources: []ruleProjectSource{keyedBy("issues", "key", "l.issue_key", "l.target_key")},
	},
	// O: an issue or a document.
	"asks":                     ofIssueOrDocument,
	"comments":                 ofIssueOrDocument,
	"comment_watermarks":       ofIssueOrDocument,
	"question_owner_revisions": ofIssueOrDocument,
	"definitions": ruleProjectCopied(
		"case when l.ask_id is not null then public.dispatch_rule_project_of_ask(l.ask_id) else public.dispatch_rule_project_of_document(l.artifact_id) end",
		keyedBy("asks", "id", "l.ask_id"),
		keyedBy("artifacts", "id", "case when l.ask_id is null then l.artifact_id end")),
	// A: documents.
	"artifacts": ruleProjectCopied("public.dispatch_rule_project_of_artifact(l.issue_key, l.project_key)",
		keyedBy("issues", "key", "l.issue_key")),
	// D: through a document.
	"artifact_deletions":          ofDocument("artifact_id"),
	"artifact_reviews":            ofDocument("artifact_id"),
	"artifact_versions":           ofDocument("artifact_id"),
	"artifact_retirements":        ofDocument("artifact_id"),
	"question_document_revisions": ofDocument("artifact_id"),
	"question_version_revisions":  ofDocument("artifact_id"),
	"block_refs":                  ofDocument("artifact_id"),
	"decision_keeps":              ofDocument("artifact_id"),
	"doc_ask_block_authors":       ofDocument("artifact_id"),
	"doc_checkpoints":             ofDocument("artifact_id"),
	"doc_closed_edit_sources":     ofDocument("artifact_id"),
	"doc_conditional_edit_queue":  ofDocument("artifact_id"),
	"doc_pending_authors":         ofDocument("artifact_id"),
	"doc_retired_clients":         ofDocument("artifact_id"),
	"doc_snapshots":               ofDocument("artifact_id"),
	"doc_updates":                 ofDocument("artifact_id"),
	"document_block_texts":        ofDocument("artifact_id"),
	"document_block_versions":     ofDocument("artifact_id"),
	"document_blocks":             ofDocument("artifact_id"),
	"document_edit_notices":       ofDocument("artifact_id"),
	"document_indexed_versions":   ofDocument("artifact_id"),
	"document_search":             ofDocument("artifact_id"),
	"reference_excerpt_freshness": ofDocument("artifact_id"),
	"reference_excerpt_owed":      ofDocument("artifact_id"),
	"user_document_reads":         ofDocument("artifact_id"),
	// K: through an ask.
	"ask_block_refs":  ofAsk("ask_id"),
	"ask_block_state": ofAsk("ask_id"),
	"ask_block_texts": ofAsk("ask_id"),
	"ask_blocks":      ofAsk("ask_id"),
	"ask_followers":   ofAsk("ask_id"),
	"user_ask_snooze": ofAsk("ask_id"),
	"ask_rewrites":    ofAsk("ask_id"),
	// C: through a comment.
	"comment_block_refs":      ofComment("comment_id"),
	"comment_block_state":     ofComment("comment_id"),
	"comment_block_texts":     ofComment("comment_id"),
	"comment_blocks":          ofComment("comment_id"),
	"comment_deliveries":      ofComment("comment_id"),
	"comment_fallback_copies": ofComment("comment_id"),
	"comment_mentions":        ofComment("comment_id"),
	"comment_thread_follows":  ofComment("comment_id"),
	// M: messages, the issue's project where issue_key is set.
	"messages": ofIssue("issue_key"),
	// MC: through a message.
	"message_block_refs":          ofMessage("message_id"),
	"message_block_state":         ofMessage("message_id"),
	"message_blocks":              ofMessage("message_id"),
	"message_deliveries":          ofMessage("message_id"),
	"message_send_request_keys":   ofMessage("message_id"),
	"user_agent_thread_dismissed": ofMessage("message_id"),
	// PB: a comment's or a message's body history.
	"post_body_history": ruleProjectSourced(
		"case when l.comment_id is not null then public.dispatch_rule_project_of_comment(l.comment_id) else public.dispatch_rule_project_of_message(l.message_id) end",
		"case when l.comment_id is null then public.dispatch_rule_project_of_message_party(l.message_id) end",
		keyedBy("comments", "id", "l.comment_id"),
		keyedBy("messages", "id", "case when l.comment_id is null then l.message_id end")),
	"kept_delivery_expiries": ruleProjectSourced(
		"case when l.post_kind = 'comment' then public.dispatch_rule_project_of_comment(l.post_id) else public.dispatch_rule_project_of_message(l.post_id) end",
		"case when l.post_kind = 'message' then public.dispatch_rule_project_of_message_party(l.post_id) end",
		keyedBy("comments", "id", "case when l.post_kind = 'comment' then l.post_id end"),
		keyedBy("messages", "id", "case when l.post_kind = 'message' then l.post_id end")),
	// CR: a check result's retraction.
	"check_result_retractions": ruleProjectCopied("public.dispatch_rule_project_of_check_result(l.result_id)",
		keyedBy("check_results", "id", "l.result_id")),
	// E: events, their owner's project.
	"events": ruleProjectSourced("public.dispatch_rule_project_of_event_row(l.project_key, l.issue_key, l.artifact_id, l.type, l.payload)",
		"public.dispatch_rule_project_of_event_source_row(l.project_key, l.issue_key, l.artifact_id, l.type, l.payload)",
		keyedBy("issues", "key", "case when l.project_key is null then l.issue_key end"),
		keyedBy("artifacts", "id", "case when l.project_key is null and l.issue_key is null then coalesce(l.artifact_id, case when l.type = 'references.published' then public.dispatch_uuid_of(l.payload->>'artifact_id') end) end"),
		keyedBy("messages", "id", "case when l.project_key is null and l.issue_key is null and l.artifact_id is null and l.type like 'message.%' then public.dispatch_uuid_of(coalesce(l.payload->>'message_id', l.payload->>'id')) end")),
	// EC: through an event.
	"outbox_role_copy_expiries":     ofEvent("event_id"),
	"outbox_role_undelivered_notes": ofEvent("event_id"),
	"project_access_changes":        ofEvent("event_id"),
	"event_write_ids":               ofEvent("event_id"),
	// GR: going requests and their children.
	"going_events":        ofGoingRequest("request_id"),
	"going_request_posts": ofGoingRequest("request_id"),
	// EW: an embedding window's owner, by its kind.
	"embedding_window_states": ruleProjectSourced("public.dispatch_rule_project_of_embedding_window(l.kind, l.owner_key)",
		"public.dispatch_rule_project_of_window_source(l.kind, l.owner_key)",
		keyedBy("artifacts", "id", "case when l.kind = 'document_block' then public.dispatch_uuid_of(l.owner_key) end"),
		keyedBy("comments", "id", "case when l.kind = 'comment_block' then public.dispatch_uuid_of(split_part(l.owner_key, '/', 2)) end"),
		keyedBy("messages", "id", "case when l.kind = 'message_block' then public.dispatch_uuid_of(split_part(l.owner_key, '/', 2)) end"),
		keyedBy("asks", "id", "case when l.kind = 'ask_part' then public.dispatch_uuid_of(split_part(l.owner_key, '/', 2)) end")),
	"graph_nodes": {
		copies: []ruleProjectCopy{
			{"rule_project", "case when l.kind = 'result' then public.dispatch_rule_project_of_check_result(public.dispatch_uuid_of(l.id)) when l.kind in ('ask_block','comment_block','message_block') then public.dispatch_rule_project_of_node(l.kind,l.id) end"},
			{"check_rule_project", "public.dispatch_rule_project_of_node_check(l.kind, l.id)"},
			{"source_rule_project", "public.dispatch_rule_project_of_node_source(l.kind,l.id)"},
		},
		sources: []ruleProjectSource{
			keyedBy("check_results", "id", "case when l.kind = 'result' then public.dispatch_uuid_of(l.id) end"),
			keyedBy("messages", "id", "case when l.kind = 'message' then public.dispatch_uuid_of(l.id) when l.kind = 'message_block' then public.dispatch_uuid_of(split_part(split_part(l.id, '#', 1), '/', 2)) end"),
			{table: "graph_nodes", keys: []string{"kind", "id"}, rows: [][]string{{
				"case when l.kind in ('ask_block','comment_block','message_block') then split_part(split_part(l.id, '#', 1), '/', 1) end",
				"case when l.kind in ('ask_block','comment_block','message_block') then split_part(split_part(l.id, '#', 1), '/', 2) end",
			}}},
		},
	},
	// GT: graph tuples, each end's node.
	"graph_tuples": {
		copies: []ruleProjectCopy{
			{"from_rule_project", "public.dispatch_rule_project_of_node(l.from_kind, l.from_id)"},
			{"to_rule_project", "public.dispatch_rule_project_of_node(l.to_kind, l.to_id)"},
			{"from_check_rule_project", "public.dispatch_rule_project_of_node_check(l.from_kind, l.from_id)"},
			{"to_check_rule_project", "public.dispatch_rule_project_of_node_check(l.to_kind, l.to_id)"},
			{"from_source_rule_project", "public.dispatch_rule_project_of_node_source(l.from_kind, l.from_id)"},
			{"to_source_rule_project", "public.dispatch_rule_project_of_node_source(l.to_kind, l.to_id)"},
		},
		sources: []ruleProjectSource{
			{table: "graph_nodes", keys: []string{"kind", "id"},
				rows: [][]string{graphNodeOf("l.from_kind", "l.from_id"), graphNodeOf("l.to_kind", "l.to_id")}},
			keyedBy("check_results", "id",
				"case when l.from_kind = 'result' then public.dispatch_uuid_of(l.from_id) end",
				"case when l.to_kind = 'result' then public.dispatch_uuid_of(l.to_id) end"),
			keyedBy("messages", "id",
				"case l.from_kind when 'message' then public.dispatch_uuid_of(l.from_id) when 'message_block' then public.dispatch_uuid_of(split_part(split_part(l.from_id, '#', 1), '/', 2)) end",
				"case l.to_kind when 'message' then public.dispatch_uuid_of(l.to_id) when 'message_block' then public.dispatch_uuid_of(split_part(split_part(l.to_id, '#', 1), '/', 2)) end"),
		},
	},
	// R: references, each end as dispatch_ref_visible reads it.
	"refs": {
		copies: []ruleProjectCopy{
			{"from_rule_project", "public.dispatch_rule_project_of_ref_end(true, l.from_kind, l.from_id)"},
			{"to_rule_project", "public.dispatch_rule_project_of_ref_end(false, l.to_kind, l.to_id)"},
			{"from_source_rule_project", "public.dispatch_rule_project_of_ref_source(true, l.from_kind, l.from_id)"},
			{"to_source_rule_project", "public.dispatch_rule_project_of_ref_source(false, l.to_kind, l.to_id)"},
			{"to_check_rule_project", "public.dispatch_rule_project_of_node_check(l.to_kind, l.to_id)"},
		},
		sources: []ruleProjectSource{
			keyedBy("issues", "key", "case when l.to_kind = 'issue' then l.to_id end"),
			keyedBy("check_results", "id", "case when l.to_kind = 'result' then public.dispatch_uuid_of(l.to_id) end"),
			keyedBy("artifacts", "id", "case when l.from_kind = 'artifact' then public.dispatch_uuid_of(l.from_id) end"),
			keyedBy("artifacts", "ref_key", "case when l.to_kind = 'artifact' then l.to_id end"),
			keyedBy("asks", "id",
				"case when l.from_kind = 'ask' then public.dispatch_uuid_of(l.from_id) end",
				"case l.to_kind when 'ask' then public.dispatch_uuid_of(l.to_id) when 'ask_block' then public.dispatch_uuid_of(split_part(split_part(l.to_id, '#', 1), '/', 2)) end"),
			keyedBy("comments", "id",
				"case when l.from_kind = 'comment' then public.dispatch_uuid_of(l.from_id) end",
				"case l.to_kind when 'comment' then public.dispatch_uuid_of(l.to_id) when 'comment_block' then public.dispatch_uuid_of(split_part(split_part(l.to_id, '#', 1), '/', 2)) end"),
			keyedBy("messages", "id",
				"case when l.from_kind = 'message' then public.dispatch_uuid_of(l.from_id) end",
				"case l.to_kind when 'message' then public.dispatch_uuid_of(l.to_id) when 'message_block' then public.dispatch_uuid_of(split_part(split_part(l.to_id, '#', 1), '/', 2)) end"),
			keyedBy("document_blocks", "node_id", "case when l.to_kind = 'block' then l.to_id end"),
		},
	},
	// WF: workflow nodes, the issue their attributes name or else their newest part_of tuple's,
	// and their tuples, their from node's (the to end's copy is always empty).
	"workflow_nodes": ruleProjectCopied("public.dispatch_rule_project_of_workflow_node(l.kind, l.id, l.attributes)",
		keyedBy("issues", "key", "l.attributes ->> 'issue'"),
		keyedBy("workflow_tuples", "seq", "(select part_of.seq from public.workflow_tuples part_of "+
			"where l.attributes ->> 'issue' is null and part_of.from_kind = l.kind and part_of.from_id = l.id "+
			"and part_of.kind = 'part_of' and part_of.to_kind = 'issue' order by part_of.seq desc limit 1)")),
	"workflow_tuples": {
		copies: []ruleProjectCopy{
			{"from_rule_project", "public.dispatch_rule_project_of_workflow_tuple(l.from_kind, l.from_id)"},
			{"to_rule_project", "null::text"},
		},
		sources: []ruleProjectSource{{table: "workflow_nodes", keys: []string{"kind", "id"}, rows: [][]string{{"l.from_kind", "l.from_id"}}}},
	},
	// PR: priorities, the issue's project for an issue end.
	"priority_tuples": {
		copies: []ruleProjectCopy{
			{"from_rule_project", "case when l.from_kind = 'issue' then public.dispatch_rule_project_of_issue(l.from_id) end"},
			{"to_rule_project", "case when l.to_kind = 'issue' then public.dispatch_rule_project_of_issue(l.to_id) end"},
		},
		sources: []ruleProjectSource{keyedBy("issues", "key",
			"case when l.from_kind = 'issue' then l.from_id end", "case when l.to_kind = 'issue' then l.to_id end")},
	},
	// Q: mixed queues, the arm that applies.
	"search_term_queue": ruleProjectSourced(
		"case when l.issue_key is not null then public.dispatch_rule_project_of_issue(l.issue_key) "+
			"when l.artifact_id is not null then public.dispatch_rule_project_of_document(l.artifact_id) "+
			"when l.kind = 'message' then public.dispatch_rule_project_of_message(l.item_id) end",
		"case when l.issue_key is null and l.artifact_id is null and l.kind = 'message' then public.dispatch_rule_project_of_message_party(l.item_id) end",
		keyedBy("issues", "key", "l.issue_key"),
		keyedBy("artifacts", "id", "case when l.issue_key is null then l.artifact_id end"),
		keyedBy("messages", "id", "case when l.issue_key is null and l.artifact_id is null and l.kind = 'message' then l.item_id end")),
	"write_suggestions": ruleProjectCopied(
		"case when l.source_ask_id is not null then public.dispatch_rule_project_of_ask(l.source_ask_id) "+
			"when l.source_issue_key is not null then public.dispatch_rule_project_of_issue(l.source_issue_key) "+
			"else public.dispatch_rule_project_of_document(l.source_artifact_id) end",
		keyedBy("asks", "id", "l.source_ask_id"),
		keyedBy("issues", "key", "case when l.source_ask_id is null then l.source_issue_key end"),
		keyedBy("artifacts", "id", "case when l.source_ask_id is null and l.source_issue_key is null then l.source_artifact_id end")),
	// RI: repository rows with an issue arm.
	"delivery_pull_requests": ofIssue("issue_key"),
	"pull_request_heads":     ofIssue("issue_key"),
	"pull_request_attribution_moves": {
		copies: []ruleProjectCopy{
			{"from_rule_project", "public.dispatch_rule_project_of_issue(l.from_key)"},
			{"to_rule_project", "public.dispatch_rule_project_of_issue(l.to_key)"},
		},
		sources: []ruleProjectSource{keyedBy("issues", "key", "l.from_key", "l.to_key")},
	},
	"pull_request_reads_owed": ruleProjectCopied("public.dispatch_rule_project_of_pull_request(l.repo, l.number)",
		ruleProjectSource{table: "pull_request_heads", keys: []string{"repo", "number"}, rows: [][]string{{"l.repo", "l.number"}}}),
	"pull_request_texts": ruleProjectCopied("public.dispatch_rule_project_of_pull_request(l.repo, l.number)",
		ruleProjectSource{table: "pull_request_heads", keys: []string{"repo", "number"}, rows: [][]string{{"l.repo", "l.number"}}}),
}

// ruleProjectWalkKey is one column of a walk's key: an expression over the row l and the type its
// cursor's text is read back as.
type ruleProjectWalkKey struct{ expression, typ string }

// ruleProjectSegment is one range of a table's walk: the rows its filter takes, by its key. A table
// with a primary key walks one segment of every row by that key.
type ruleProjectSegment struct {
	filter string
	keys   []ruleProjectWalkKey
}

// ruleProjectWalks are the walks of the four tables of the class with no primary key (section 6,
// "Walk"), each by its unique index: comment_watermarks by issue_key where set, then by artifact_id
// where set (its two unique partial indexes; its check holds exactly one of them set);
// doc_ask_block_authors by (artifact_id, block_id_key(block_id)); going_events by (request_id,
// sequence); going_request_posts, which has no unique index, by (request_id, ctid) through
// going_request_posts_request, so a batch holds at most its size of rows, a request with more posts
// than a batch included. Every update of a post moves its ctid, and P4 runs a post's lookup on
// every update, so a post an update moves behind the cursor gets its copy from that update.
var ruleProjectWalks = map[string][]ruleProjectSegment{
	"comment_watermarks": {
		{filter: "l.issue_key is not null", keys: []ruleProjectWalkKey{{"l.issue_key", "text"}}},
		{filter: "l.artifact_id is not null", keys: []ruleProjectWalkKey{{"l.artifact_id", "uuid"}}},
	},
	"doc_ask_block_authors":       {{keys: []ruleProjectWalkKey{{"l.artifact_id", "uuid"}, {"public.block_id_key(l.block_id)", "bytea"}}}},
	"going_events":                {{keys: []ruleProjectWalkKey{{"l.request_id", "uuid"}, {"l.sequence", "integer"}}}},
	"going_request_posts":         {{keys: []ruleProjectWalkKey{{"l.request_id", "uuid"}, {"l.ctid", "tid"}}}},
	"question_document_revisions": {{keys: []ruleProjectWalkKey{{"l.artifact_id", "uuid"}, {"l.xid", "xid8"}, {"l.ctid", "tid"}}}},
	"question_version_revisions":  {{keys: []ruleProjectWalkKey{{"l.artifact_id", "uuid"}, {"l.number", "integer"}, {"l.xid", "xid8"}, {"l.ctid", "tid"}}}},
	"question_owner_revisions": {
		{filter: "l.issue_key is not null", keys: []ruleProjectWalkKey{{"l.issue_key", "text"}, {"l.xid", "xid8"}, {"l.ctid", "tid"}}},
		{filter: "l.artifact_id is not null", keys: []ruleProjectWalkKey{{"l.artifact_id", "uuid"}, {"l.xid", "xid8"}, {"l.ctid", "tid"}}},
	},
}

// ruleProjectCatalogReads are the catalog tables a batch's statements read with no row lock
// beyond pg_class, which every batch reads for its table's relfilenode (section 6, "Walk"):
// pull_request_texts' base trigger pull_request_texts_keys, which a copy-only update still fires,
// calls attribution_reading(), which reads pg_proc
// (20261130131127_attribution_reading.up.sql).
var ruleProjectCatalogReads = map[string][]string{
	"pull_request_texts": {"pg_catalog.pg_proc"},
}

// ruleProjectLookupCall finds the lookups an expression of ruleProjectFillTables calls.
var ruleProjectLookupCall = regexp.MustCompile(`\bdispatch_rule_project_of_[a-z0-9_]+`)

// ruleProjectCopyColumns are the names of the copy columns of R1's class (plan section 1).
var ruleProjectCopyColumns = map[string]bool{"rule_project": true, "target_rule_project": true, "from_rule_project": true, "to_rule_project": true, "check_rule_project": true, "from_check_rule_project": true, "to_check_rule_project": true, "source_rule_project": true, "from_source_rule_project": true, "to_source_rule_project": true}

// ruleProjectPlanTable is one table of the class as a pass walks it: its copies and sources, its
// walk, whether another table's lookup reads its copy (so its own rows are locked `for update`, as
// section 5 rule 1's trigger locks them when that copy changes), the tables whose copy its lookups
// read (which the walk sets before it), and the tables its batch locks before its first write.
type ruleProjectPlanTable struct {
	name      string
	spec      ruleProjectFillTable
	segments  []ruleProjectSegment
	forUpdate bool
	after     []string
	// sourceKeys are each source table's primary key, which the batch locks the source's rows in
	// the order of.
	sourceKeys map[string][]string
	// rowShare are the tables other than the walk's own whose rows the batch's statements and its
	// lookups lock `for key share`; accessShare the tables they read with no row lock.
	rowShare    []string
	accessShare []string
}

// ruleProjectPlan is a pass's reading of the catalog: each table of the class and the order the
// walk sets them in.
type ruleProjectPlan struct {
	order  []string
	tables map[string]*ruleProjectPlanTable
}

// ruleProjectFillPlanOf reads the catalog a pass walks by, as the owner: the tables of
// rule_project_fill, which must be ruleProjectFillTables' tables; each table's primary key, the
// walk's key where ruleProjectWalks names none; and, from pg_depend of the lookups (P2, whose
// SQL-standard bodies record each table and column they read), the tables each lookup reads and
// the copy columns among them, from which the walk's order and each batch's locks follow.
func ruleProjectFillPlanOf(ctx context.Context, q interface {
	Query(context.Context, string, ...any) (pgx.Rows, error)
}) (*ruleProjectPlan, error) {
	recorded, err := ruleProjectRead(ctx, q, `select table_name from public.rule_project_fill order by table_name collate "C"`,
		func(rows pgx.Rows) (string, error) {
			var name string
			err := rows.Scan(&name)
			return name, err
		})
	if err != nil {
		return nil, fmt.Errorf("read the tables of the rule project fill's record: %w", progressRowGone(ErrRuleProjectFillGone, err))
	}
	if want := slices.Sorted(maps.Keys(ruleProjectFillTables)); !slices.Equal(recorded, want) {
		return nil, fmt.Errorf("the rule project fill's record holds the tables %v and the fill sets %v: each table of R1's class holds one row of rule_project_fill (migration 20261212195000) and one entry of store.ruleProjectFillTables", recorded, want)
	}
	named := map[string]bool{}
	for table, spec := range ruleProjectFillTables {
		named[table] = true
		for _, source := range spec.sources {
			named[source.table] = true
		}
	}
	type keyColumn struct{ table, column, typ string }
	keyColumns, err := ruleProjectRead(ctx, q, `
		select c.relname::text, a.attname::text, pg_catalog.format_type(a.atttypid, a.atttypmod)
		from pg_catalog.pg_index x
		join pg_catalog.pg_class c on c.oid = x.indrelid
		cross join lateral unnest(x.indkey) with ordinality k(attnum, ord)
		join pg_catalog.pg_attribute a on a.attrelid = c.oid and a.attnum = k.attnum
		where x.indisprimary and c.relnamespace = 'public'::regnamespace and c.relname = any($1)
		order by c.relname, k.ord`, func(rows pgx.Rows) (keyColumn, error) {
		var column keyColumn
		err := rows.Scan(&column.table, &column.column, &column.typ)
		return column, err
	}, slices.Sorted(maps.Keys(named)))
	if err != nil {
		return nil, fmt.Errorf("read the primary keys of R1's class and its sources: %w", err)
	}
	primary := map[string][]ruleProjectWalkKey{}
	for _, column := range keyColumns {
		primary[column.table] = append(primary[column.table], ruleProjectWalkKey{"l." + column.column, column.typ})
	}
	type lookupRead struct{ lookup, table, column string }
	reads, err := ruleProjectRead(ctx, q, `
		with recursive called(root, fn) as (
			select p.oid, p.oid from pg_catalog.pg_proc p
			where p.pronamespace = 'public'::regnamespace and p.proname like 'dispatch\_rule\_project\_of\_%'
			union
			select c.root, d.refobjid from called c
			join pg_catalog.pg_depend d on d.classid = 'pg_catalog.pg_proc'::regclass and d.objid = c.fn
				and d.refclassid = 'pg_catalog.pg_proc'::regclass
		)
		select distinct r.proname::text, t.relname::text, coalesce(a.attname::text, '')
		from called c
		join pg_catalog.pg_proc r on r.oid = c.root
		join pg_catalog.pg_depend d on d.classid = 'pg_catalog.pg_proc'::regclass and d.objid = c.fn
			and d.refclassid = 'pg_catalog.pg_class'::regclass
		join pg_catalog.pg_class t on t.oid = d.refobjid and t.relkind in ('r', 'p')
			and t.relnamespace = 'public'::regnamespace
		left join pg_catalog.pg_attribute a on a.attrelid = t.oid and a.attnum = d.refobjsubid and d.refobjsubid > 0`,
		func(rows pgx.Rows) (lookupRead, error) {
			var read lookupRead
			err := rows.Scan(&read.lookup, &read.table, &read.column)
			return read, err
		})
	if err != nil {
		return nil, fmt.Errorf("read the tables the lookups of R1's copies read: %w", err)
	}
	lookupTables := map[string]map[string]bool{}
	lookupCopies := map[string]map[string]bool{}
	readCopies := map[string]bool{}
	for _, read := range reads {
		if lookupTables[read.lookup] == nil {
			lookupTables[read.lookup], lookupCopies[read.lookup] = map[string]bool{}, map[string]bool{}
		}
		lookupTables[read.lookup][read.table] = true
		if _, inClass := ruleProjectFillTables[read.table]; inClass && ruleProjectCopyColumns[read.column] {
			lookupCopies[read.lookup][read.table] = true
			readCopies[read.table] = true
		}
	}
	plan := &ruleProjectPlan{tables: map[string]*ruleProjectPlanTable{}}
	for name, spec := range ruleProjectFillTables {
		table := &ruleProjectPlanTable{name: name, spec: spec, forUpdate: readCopies[name], sourceKeys: map[string][]string{}}
		if segments, ok := ruleProjectWalks[name]; ok {
			table.segments = segments
		} else if keys := primary[name]; len(keys) > 0 {
			table.segments = []ruleProjectSegment{{keys: keys}}
		} else {
			return nil, fmt.Errorf("%s, a table of R1's class, has no primary key and no walk of its own in store.ruleProjectWalks", name)
		}
		rowShare, after := map[string]bool{}, map[string]bool{}
		for _, source := range spec.sources {
			rowShare[source.table] = true
			keys := primary[source.table]
			if len(keys) == 0 {
				return nil, fmt.Errorf("%s, a source the fill locks for %s, has no primary key to lock its rows in the order of", source.table, name)
			}
			if _, ordered := table.sourceKeys[source.table]; ordered {
				continue
			}
			for _, key := range keys {
				table.sourceKeys[source.table] = append(table.sourceKeys[source.table], strings.TrimPrefix(key.expression, "l."))
			}
		}
		// Copy-only guards can read their trigger markers as well as the fill marker. Acquire that
		// read lock before any owner row, even when a guard's short-circuit skips the marker read.
		accessShare := map[string]bool{"pg_catalog.pg_class": true, "public.rule_project_own_updates": true}
		for _, read := range ruleProjectCatalogReads[name] {
			accessShare[read] = true
		}
		for _, copied := range spec.copies {
			for _, lookup := range ruleProjectLookupCall.FindAllString(copied.lookup, -1) {
				if lookupTables[lookup] == nil {
					return nil, fmt.Errorf("%s's copy %s calls %s, which reads no table in the catalog: the lookups of migration 20261212195300 are missing", name, copied.column, lookup)
				}
				for read := range lookupTables[lookup] {
					// dispatch_rule_project_reading reads rule_project_reading with no row lock; every
					// other table a lookup reads it locks for key share (P2).
					if read == "rule_project_reading" {
						accessShare["public."+read] = true
					} else {
						rowShare[read] = true
					}
				}
				for read := range lookupCopies[lookup] {
					if read != name {
						after[read] = true
					}
				}
			}
		}
		delete(rowShare, name)
		table.rowShare = slices.Sorted(maps.Keys(rowShare))
		table.accessShare = slices.Sorted(maps.Keys(accessShare))
		table.after = slices.Sorted(maps.Keys(after))
		plan.tables[name] = table
	}
	order, err := ruleProjectWalkOrder(plan.tables)
	if err != nil {
		return nil, err
	}
	plan.order = order
	return plan, nil
}

// ruleProjectWalkOrder is the order the walk sets the tables in (section 6, "Order"): each table
// after every table whose copy its lookups read, ties by name. It fails on a cycle.
func ruleProjectWalkOrder(tables map[string]*ruleProjectPlanTable) ([]string, error) {
	placed := map[string]bool{}
	var order []string
	for len(order) < len(tables) {
		var ready []string
		for name, table := range tables {
			if placed[name] {
				continue
			}
			if !slices.ContainsFunc(table.after, func(before string) bool { return !placed[before] }) {
				ready = append(ready, name)
			}
		}
		if len(ready) == 0 {
			var left []string
			for name, table := range tables {
				if !placed[name] {
					left = append(left, name+" after "+strings.Join(table.after, ", "))
				}
			}
			slices.Sort(left)
			return nil, fmt.Errorf("the lookups of R1's copies read each other's copies in a cycle, so no walk sets each table after the copies it reads: %s", strings.Join(left, "; "))
		}
		slices.Sort(ready)
		order = append(order, ready[0])
		placed[ready[0]] = true
	}
	return order, nil
}

// ruleProjectRead runs a query and scans each row with scan.
func ruleProjectRead[T any](ctx context.Context, q interface {
	Query(context.Context, string, ...any) (pgx.Rows, error)
}, sql string, scan func(pgx.Rows) (T, error), args ...any) ([]T, error) {
	rows, err := q.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []T
	for rows.Next() {
		value, err := scan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, value)
	}
	return out, rows.Err()
}

// ruleProjectStatement is one statement of a batch and the table it locks, which the batch's
// refused line names as `refused` where the statement is refused a lock (section 6, "Order"): the
// code that sent it knows its table, never a parse of PostgreSQL's message.
type ruleProjectStatement struct{ sql, locks string }

// ruleProjectBatchSQL is every statement one table's batch sends, in the order it sends them.
type ruleProjectBatchSQL struct {
	gate                string
	markLock, markRead  ruleProjectStatement
	tableLocks          []ruleProjectStatement
	cursorRow           ruleProjectStatement
	heap                string
	firstRows, nextRows []ruleProjectStatement
	sources             []ruleProjectStatement
	filling             string
	content             string
	move, done          string
}

// ruleProjectFillBatch is one table's batch, as statements (section 6, "Order", "Walk"; the lock
// order of plan section 12's owner-row lock guard): (1) the gate, shared, the batch's one blocking
// lock; (2) the mark's table in row share mode and the mark's row for key share, each nowait, the
// row lock P4's read of the mark takes again later; (3) the table locks each statement after them
// needs, nowait, one table to a statement so that a refused one names its table: rule_project_fill
// and the walk's table in row exclusive mode, each table whose rows its row-lock statements or its
// lookups lock in row share mode, each table they read with no row lock in access share mode
// (rule_project_reading, pg_class, and pg_proc for pull_request_texts); (4) its row locks, nowait:
// its row of rule_project_fill for update, its own rows (for update where another lookup reads
// their copy, else for no key update), then each source's rows for key share, one statement for
// each source, in the source's key order; (5) its writes: filling_xact, then the content update,
// whose lookups lock with skip locked only sources the batch already holds, then the cursor's move.
// Every lock clause carries nowait (the lookups' carry skip locked), so once the batch holds an
// owner row it waits for no table lock, no row lock and no advisory lock.
//
// start is the pass at each start, which examines only rows with an empty copy and sets only an
// empty copy whose lookup answers a project; otherwise the batch sets every copy that is not its
// lookup's answer.
func ruleProjectFillBatch(table *ruleProjectPlanTable, start bool) ruleProjectBatchSQL {
	name := table.name
	batch := ruleProjectBatchSQL{
		gate:      `select pg_catalog.pg_advisory_xact_lock_shared($1, $2)`,
		markLock:  ruleProjectStatement{`lock table public.rule_project_earlier_mark in row share mode nowait`, "rule_project_earlier_mark"},
		markRead:  ruleProjectStatement{`select mark.writing, mark.generation from public.rule_project_earlier_mark mark where mark.singleton for key share of mark nowait`, "rule_project_earlier_mark"},
		cursorRow: ruleProjectStatement{`select fill.cursor::text from public.rule_project_fill fill where fill.table_name = $1 for update of fill nowait`, "rule_project_fill"},
		heap:      `select c.relfilenode from pg_catalog.pg_class c where c.oid = $1::text::regclass`,
		filling:   `update public.rule_project_fill set filling_xact = pg_catalog.pg_current_xact_id() where table_name = $1`,
		move:      `update public.rule_project_fill set cursor = $2::jsonb, examined = examined + $3, written = written + $4 where table_name = $1`,
		done:      `update public.rule_project_fill set cursor = $2::jsonb, examined = examined + $3, written = written + $4, done_at = pg_catalog.now() where table_name = $1`,
	}
	batch.tableLocks = append(batch.tableLocks,
		ruleProjectStatement{`lock table public.rule_project_fill in row exclusive mode nowait`, "rule_project_fill"},
		ruleProjectStatement{fmt.Sprintf(`lock table public.%s in row exclusive mode nowait`, name), name})
	for _, read := range table.rowShare {
		batch.tableLocks = append(batch.tableLocks, ruleProjectStatement{fmt.Sprintf(`lock table public.%s in row share mode nowait`, read), read})
	}
	for _, read := range table.accessShare {
		batch.tableLocks = append(batch.tableLocks, ruleProjectStatement{fmt.Sprintf(`lock table %s in access share mode nowait`, read), strings.TrimPrefix(strings.TrimPrefix(read, "pg_catalog."), "public.")})
	}
	ownLock := "for no key update of l nowait"
	if table.forUpdate {
		ownLock = "for update of l nowait"
	}
	var empty []string
	for _, copied := range table.spec.copies {
		empty = append(empty, "l."+copied.column+" is null")
	}
	for _, segment := range table.segments {
		var keys, texts, order, params []string
		for index, key := range segment.keys {
			keys = append(keys, key.expression)
			texts = append(texts, key.expression+"::text")
			order = append(order, key.expression)
			params = append(params, fmt.Sprintf("$%d::text::%s", index+2, key.typ))
		}
		var where []string
		if segment.filter != "" {
			where = append(where, segment.filter)
		}
		if start {
			where = append(where, "("+strings.Join(empty, " or ")+")")
		}
		first := slices.Clone(where)
		next := append(slices.Clone(where), "("+strings.Join(keys, ", ")+") > ("+strings.Join(params, ", ")+")")
		form := func(conditions []string) string {
			filter := ""
			if len(conditions) > 0 {
				filter = " where " + strings.Join(conditions, " and ")
			}
			return fmt.Sprintf(`select l.ctid::text, array[%s] from public.%s l%s order by %s limit $1 %s`,
				strings.Join(texts, ", "), name, filter, strings.Join(order, ", "), ownLock)
		}
		batch.firstRows = append(batch.firstRows, ruleProjectStatement{form(first), name})
		batch.nextRows = append(batch.nextRows, ruleProjectStatement{form(next), name})
	}
	bySource := map[string][]ruleProjectSource{}
	for _, source := range table.spec.sources {
		bySource[source.table] = append(bySource[source.table], source)
	}
	for _, source := range slices.Sorted(maps.Keys(bySource)) {
		var matches []string
		for _, entry := range bySource[source] {
			var columns, values, tuples []string
			for index, key := range entry.keys {
				columns = append(columns, "s."+key)
				values = append(values, fmt.Sprintf("v.k%d", index))
			}
			for _, row := range entry.rows {
				tuples = append(tuples, "("+strings.Join(row, ", ")+")")
			}
			var names []string
			for index := range entry.keys {
				names = append(names, fmt.Sprintf("k%d", index))
			}
			matches = append(matches, fmt.Sprintf(`(%s) in (select %s from public.%s l cross join lateral (values %s) v(%s) where l.ctid = any($1::text[]::tid[]))`,
				strings.Join(columns, ", "), strings.Join(values, ", "), name, strings.Join(tuples, ", "), strings.Join(names, ", ")))
		}
		var order []string
		for _, key := range table.sourceKeys[source] {
			order = append(order, "s."+key)
		}
		batch.sources = append(batch.sources, ruleProjectStatement{
			fmt.Sprintf(`select from public.%s s where %s order by %s for key share of s nowait`, source, strings.Join(matches, " or "), strings.Join(order, ", ")),
			source})
	}
	var sets, computed, changed []string
	for _, copied := range table.spec.copies {
		column := copied.column
		if start {
			sets = append(sets, fmt.Sprintf("%s = coalesce(r.%s, v.%s)", column, column, column))
			computed = append(computed, fmt.Sprintf("case when l.%s is null then %s end as %s", column, copied.lookup, column))
			changed = append(changed, fmt.Sprintf("(r.%s is null and v.%s is not null)", column, column))
		} else {
			sets = append(sets, fmt.Sprintf("%s = v.%s", column, column))
			computed = append(computed, fmt.Sprintf("%s as %s", copied.lookup, column))
			changed = append(changed, fmt.Sprintf("r.%s is distinct from v.%s", column, column))
		}
	}
	batch.content = fmt.Sprintf(`update public.%s r set %s from (select l.ctid as fill_row, %s from public.%s l where l.ctid = any($1::text[]::tid[]) offset 0) v where r.ctid = any($1::text[]::tid[]) and r.ctid = v.fill_row and (%s)`,
		name, strings.Join(sets, ", "), strings.Join(computed, ", "), name, strings.Join(changed, " or "))
	return batch
}

// statements lists the batch's statements in the order it sends them, with the table each locks.
func (b ruleProjectBatchSQL) statements() []RuleProjectFillStatement {
	out := []RuleProjectFillStatement{{SQL: b.gate}, {SQL: b.markLock.sql, Locks: b.markLock.locks}, {SQL: b.markRead.sql, Locks: b.markRead.locks}}
	for _, lock := range b.tableLocks {
		out = append(out, RuleProjectFillStatement{SQL: lock.sql, Locks: lock.locks})
	}
	out = append(out, RuleProjectFillStatement{SQL: b.cursorRow.sql, Locks: b.cursorRow.locks}, RuleProjectFillStatement{SQL: b.heap})
	for index := range b.firstRows {
		out = append(out, RuleProjectFillStatement{SQL: b.firstRows[index].sql, Locks: b.firstRows[index].locks},
			RuleProjectFillStatement{SQL: b.nextRows[index].sql, Locks: b.nextRows[index].locks})
	}
	for _, source := range b.sources {
		out = append(out, RuleProjectFillStatement{SQL: source.sql, Locks: source.locks})
	}
	return append(out, RuleProjectFillStatement{SQL: b.filling}, RuleProjectFillStatement{SQL: b.content},
		RuleProjectFillStatement{SQL: b.move}, RuleProjectFillStatement{SQL: b.done})
}

// RuleProjectFillStatement is one statement a batch of the fill sends, and the table it locks
// where it is a lock statement or a row-lock statement (the batch's refused line names it).
type RuleProjectFillStatement struct{ SQL, Locks string }

// RuleProjectFillTablePlan is one table of R1's class as a pass of the fill walks it: the tables
// whose copy its lookups read, which the walk sets before it, and the statements of its batch in
// the order it sends them (ruleProjectFillBatch). The tests read it
// (TestEachRowHoldsTheProjectItsRuleReads/the_walk_follows_the_copies_it_reads and
// TestACopiedProjectNeverOutlivesItsSource/every_fill_batch_locks_its_tables_first).
type RuleProjectFillTablePlan struct {
	Table      string
	After      []string
	Statements []RuleProjectFillStatement
}

// RuleProjectFillPlan answers the walk a pass of the fill would make on this database, table by
// table in its order, from the catalog as a pass reads it.
func (s *Store) RuleProjectFillPlan(ctx context.Context) ([]RuleProjectFillTablePlan, error) {
	plan, err := ruleProjectFillPlanOf(ctx, s.Pool)
	if err != nil {
		return nil, err
	}
	out := make([]RuleProjectFillTablePlan, 0, len(plan.order))
	for _, name := range plan.order {
		table := plan.tables[name]
		out = append(out, RuleProjectFillTablePlan{Table: name, After: table.after, Statements: ruleProjectFillBatch(table, false).statements()})
	}
	return out, nil
}

// RuleProjectFillStep is a point of a pass a test can stand at (RuleProjectFill.Step).
type RuleProjectFillStep int

const (
	// RuleProjectFillSwitched is after a full pass's start committed, writing on, before its waits.
	RuleProjectFillSwitched RuleProjectFillStep = iota
	// RuleProjectFillWalking is after a full pass's waits, or a pass at start's begin, before its
	// first batch.
	RuleProjectFillWalking
	// RuleProjectFillBatchStarting is before a batch takes any table or row lock.
	RuleProjectFillBatchStarting
	// RuleProjectFillBatchLocked is inside a batch, after its own rows' statement and before its
	// sources' row locks.
	RuleProjectFillBatchLocked
	// RuleProjectFillBatched is after a batch committed; the step names the table.
	RuleProjectFillBatched
	// RuleProjectFillWalked is after the walk's last batch, before the count of each table's rows.
	RuleProjectFillWalked
	// RuleProjectFillEnding is inside a full pass's end transaction, after it took the gate and
	// read the mark, before it writes.
	RuleProjectFillEnding
	// RuleProjectFillStopped is after a pass a change of the switch overtook stopped (a batch read
	// writing off or a moved generation, or the end found one), before Run decides again.
	RuleProjectFillStopped
)

// RuleProjectSwitch is a full pass's switch: the transaction of its start, whose id the waits
// compare each snapshot with, and the generation it recorded.
type RuleProjectSwitch struct {
	Xact       uint64
	Generation int64
}

// RuleProjectFillControls take out one part of the fill each, for the negative controls of its
// tests alone; production leaves them zero.
type RuleProjectFillControls struct {
	// NoHeapCheck takes out the batch's read of its table's relfilenode
	// (a_heap_rewrite_restarts_the_walk).
	NoHeapCheck bool
	// NoMarkRead takes out the batch's read of the mark (an_arrival_between_batches).
	NoMarkRead bool
	// WaitForCursorRow removes nowait from the cursor row's lock
	// (a_fill_batch_behind_its_bookkeeping's negative control).
	WaitForCursorRow bool
	// Waits, where set, replaces the full pass's three waits (a_late_commit_after_the_switch).
	Waits func(ctx context.Context, switched RuleProjectSwitch) error
}

// RuleProjectFill is how a pass of R1's fill runs: the process's commit, which each line carries,
// and for tests a smaller batch, a faster poll, a logger of their own, a hook at each step and the
// negative controls. The zero value is production's but its commit.
type RuleProjectFill struct {
	Commit string
	// Batch is the rows of a batch; zero is RuleProjectFillBatch.
	Batch int
	// Poll is how often the waits read; zero is ruleProjectFillPoll.
	Poll time.Duration
	// Logger writes the fill's lines; nil is slog.Default().
	Logger *slog.Logger
	// Step, where set, is called at each step of a pass; an error it answers ends the pass with
	// that error, as a failure of the database would.
	Step     func(ctx context.Context, step RuleProjectFillStep, table string) error
	Controls RuleProjectFillControls
}

// FillRuleProjects runs the pass this start of Dispatch owes R1's copies (plan section 6) with
// production's settings, and answers the rows its batches set.
func (s *Store) FillRuleProjects(ctx context.Context) (int64, error) {
	return RuleProjectFill{}.Run(ctx, s)
}

func (f RuleProjectFill) logger() *slog.Logger {
	if f.Logger != nil {
		return f.Logger
	}
	return slog.Default()
}

func (f RuleProjectFill) batchSize() int {
	if f.Batch > 0 {
		return f.Batch
	}
	return RuleProjectFillBatch
}

func (f RuleProjectFill) poll() time.Duration {
	if f.Poll > 0 {
		return f.Poll
	}
	return ruleProjectFillPoll
}

func (f RuleProjectFill) step(ctx context.Context, step RuleProjectFillStep, table string) error {
	if f.Step == nil {
		return nil
	}
	return f.Step(ctx, step, table)
}

// RuleProjectFillState is the switch and the fill's record as one read gives them: the mark's
// generation and writing, the commit of the newest earlier build that arrived, reading, and the
// generation the newest full pass recorded (absent before the first).
type RuleProjectFillState struct {
	Generation     int64
	Writing        bool
	Reading        bool
	ArrivedCommit  string
	PassGeneration *int64
	// Ended is whether every row of the record has ended its pass; MaxPass the newest pass's number.
	Ended   bool
	MaxPass int64
}

// Due answers whether a full pass is owed: no full pass has ended since the copies were last
// turned off (section 6, "When"). Otherwise a start runs the pass at start.
func (st RuleProjectFillState) Due() bool {
	return !(st.Reading && st.Writing && st.PassGeneration != nil && *st.PassGeneration == st.Generation)
}

// Moved answers whether the mark's generation is past the one the newest full pass recorded: an
// earlier build arrived, or the last graceful deregistration turned the copies off, since.
func (st RuleProjectFillState) Moved() bool {
	return st.PassGeneration != nil && st.Generation > *st.PassGeneration
}

// RuleProjectFillState reads the switch and the fill's record, as the owner, in one statement that
// takes no lock: the watcher's read at each retry (api.RunRuleProjectFill) and each pass's first.
func (s *Store) RuleProjectFillState(ctx context.Context) (RuleProjectFillState, error) {
	var st RuleProjectFillState
	var arrived *string
	err := s.Pool.QueryRow(ctx, `
		select mark.generation, mark.writing, public.dispatch_rule_project_reading(), mark.arrived_commit, fill.generation, fill.ended, fill.pass
		from public.rule_project_earlier_mark mark
		cross join public.rule_project_reading held
		cross join (select max(generation) as generation, coalesce(bool_and(ended_at is not null), false) as ended,
			coalesce(max(pass), 0) as pass from public.rule_project_fill) fill
		where mark.singleton and held.singleton`).
		Scan(&st.Generation, &st.Writing, &st.Reading, &arrived, &st.PassGeneration, &st.Ended, &st.MaxPass)
	if err != nil {
		return st, fmt.Errorf("read the rule project fill's switch and record: %w", progressRowGone(ErrRuleProjectFillGone, err))
	}
	if arrived != nil {
		st.ArrivedCommit = *arrived
	}
	return st, nil
}

// Run runs the pass this start owes R1's copies, and answers the rows its batches set. Where the
// switch reads no full pass ended since the copies were last turned off, it runs a full pass:
// that sets writing at its start, waits for every transaction and snapshot older than its switch,
// sets every copy, empty and stale alike, and sets reading at its end only where generation did
// not move. Otherwise it runs the pass at start, which sets each empty copy whose lookup now
// answers a project. A pass overtaken by a change of the switch decides again, so an arrival
// during a pass at start makes it a full pass. Where an earlier build may serve it answers
// ErrRuleProjectFleetNotOneBuild without changing the switch at that check; earlier iterations
// may already have turned writing on and committed batches.
func (f RuleProjectFill) Run(ctx context.Context, s *Store) (int64, error) {
	var written int64
	for {
		rows, err := f.pass(ctx, s)
		written += rows
		if errors.Is(err, errRuleProjectFillStopped) {
			if err := f.step(ctx, RuleProjectFillStopped, ""); err != nil {
				return written, err
			}
			continue
		}
		return written, err
	}
}

// ruleProjectFillWaitSaid is when this process last wrote ruleProjectFillWaitsLine, as Unix
// nanoseconds, so the line repeats once a minute at most whatever calls the fill.
var ruleProjectFillWaitSaid atomic.Int64

// pass runs one pass, the full one or the one at start, as the state reads.
func (f RuleProjectFill) pass(ctx context.Context, s *Store) (int64, error) {
	state, err := s.RuleProjectFillState(ctx)
	if err != nil {
		return 0, err
	}
	plan, err := ruleProjectFillPlanOf(ctx, s.Pool)
	if err != nil {
		return 0, err
	}
	if state.Due() {
		if state.Moved() {
			f.logger().Info(ruleProjectFillArrivalLine, "generation", state.Generation, "arrived_commit", state.ArrivedCommit, "commit", f.Commit)
		}
		return f.fullPass(ctx, s, plan)
	}
	return f.startPass(ctx, s, plan, state)
}

// ruleProjectPass is what a pass's batches share: the generation it recorded, whether it is the
// pass at start, and its counts by table.
type ruleProjectPass struct {
	generation int64
	start      bool
	retries    map[string]int64
	batches    map[string]int64
}

// fullPass is section 6's full pass: its start, its waits, its walk and its end.
func (f RuleProjectFill) fullPass(ctx context.Context, s *Store, plan *ruleProjectPlan) (int64, error) {
	started := time.Now()
	switched, fresh, err := f.switchOn(ctx, s)
	if err != nil {
		return 0, err
	}
	if fresh {
		f.logger().Info(ruleProjectFillWritingLine, "generation", switched.Generation, "commit", f.Commit)
	}
	if err := f.step(ctx, RuleProjectFillSwitched, ""); err != nil {
		return 0, err
	}
	if f.Controls.Waits != nil {
		err = f.Controls.Waits(ctx, switched)
	} else {
		err = f.waitForOlderWriters(ctx, s, switched)
	}
	if err != nil {
		return 0, err
	}
	if err := f.step(ctx, RuleProjectFillWalking, ""); err != nil {
		return 0, err
	}
	pass := &ruleProjectPass{generation: switched.Generation, retries: map[string]int64{}, batches: map[string]int64{}}
	written, err := f.walk(ctx, s, plan, pass)
	if err != nil {
		return written, err
	}
	if err := f.step(ctx, RuleProjectFillWalked, ""); err != nil {
		return written, err
	}
	counts, err := s.ruleProjectTableCounts(ctx, plan.order)
	if err != nil {
		return written, err
	}
	ended, err := f.endPass(ctx, s, switched.Generation, true)
	if err != nil {
		return written, err
	}
	if !ended {
		f.logger().Info(ruleProjectFillEndRefusedLine, "generation", switched.Generation, "commit", f.Commit)
		return written, errRuleProjectFillStopped
	}
	duration := time.Since(started)
	f.logger().Info(ruleProjectFillReadingLine, "generation", switched.Generation, "commit", f.Commit)
	f.logger().Info(ruleProjectFillFinishedLine, "reading", true, "full", true, "generation", switched.Generation,
		"tables", len(plan.order), counts.attrs("rows", pass), "duration", duration, "commit", f.Commit)
	return written, nil
}

// switchOn is a full pass's start: a short transaction that takes the gate shared, reads the fleet
// and the mark under it, and where the fleet is one build sets writing true and records the mark's
// generation and its own transaction id in every row of rule_project_fill, its cursors back at the
// first key. An arrival in flight holds the gate exclusively, so the start waits for its commit
// and reads it. Where the switch already reads this pass's generation with writing on (a full pass
// a stopped process left part walked, or one whose end found an earlier build live), it resumes:
// it writes nothing and its transaction is still the one the waits compare with, which waits for
// every transaction older than the resume and so for every one older than the switch. It answers
// whether it turned writing on.
func (f RuleProjectFill) switchOn(ctx context.Context, s *Store) (RuleProjectSwitch, bool, error) {
	ctx = WithTransactionTracking(ctx)
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return RuleProjectSwitch{}, false, fmt.Errorf("begin the rule project fill's start: %w", err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `select pg_catalog.pg_advisory_xact_lock_shared($1, $2)`, RuleProjectGateNamespace, RuleProjectGateKey); err != nil {
		return RuleProjectSwitch{}, false, fmt.Errorf("take the gate of R1's copies for the fill's start: %w", err)
	}
	earlier, err := EarlierRuleProjectWriter(ctx, tx)
	if err != nil {
		return RuleProjectSwitch{}, false, err
	}
	if earlier {
		f.sayFleetWait()
		return RuleProjectSwitch{}, false, ErrRuleProjectFleetNotOneBuild
	}
	var switched RuleProjectSwitch
	var writing bool
	var recorded *int64
	if err := tx.QueryRow(ctx, `
		select mark.generation, mark.writing, (select max(fill.generation) from public.rule_project_fill fill)
		from public.rule_project_earlier_mark mark where mark.singleton`).Scan(&switched.Generation, &writing, &recorded); err != nil {
		return RuleProjectSwitch{}, false, fmt.Errorf("read the switch of R1's copies at the fill's start: %w", progressRowGone(ErrRuleProjectFillGone, err))
	}
	fresh := !writing || recorded == nil || *recorded != switched.Generation
	if fresh {
		if _, err := tx.Exec(ctx, `update public.rule_project_earlier_mark set writing = true where singleton`); err != nil {
			return RuleProjectSwitch{}, false, fmt.Errorf("turn writing on: %w", err)
		}
		if _, err := tx.Exec(ctx, `
			update public.rule_project_fill
			set cursor = '{}', examined = 0, written = 0, done_at = null, ended_at = null, pass = 0,
				filling_xact = pg_catalog.pg_current_xact_id(), generation = $1`, switched.Generation); err != nil {
			return RuleProjectSwitch{}, false, fmt.Errorf("record the full pass's start in rule_project_fill: %w", err)
		}
	}
	var xact string
	if err := tx.QueryRow(ctx, `select pg_catalog.pg_current_xact_id()::text`).Scan(&xact); err != nil {
		return RuleProjectSwitch{}, false, fmt.Errorf("read the fill's start's transaction id: %w", err)
	}
	if switched.Xact, err = strconv.ParseUint(xact, 10, 64); err != nil {
		return RuleProjectSwitch{}, false, fmt.Errorf("read the fill's start's transaction id %q: %w", xact, err)
	}
	if err := tx.Commit(ctx); err != nil {
		return RuleProjectSwitch{}, false, fmt.Errorf("commit the rule project fill's start: %w", err)
	}
	return switched, fresh, nil
}

// sayFleetWait writes ruleProjectFillWaitsLine where this process has not written it within
// ruleProjectFillSayEvery.
func (f RuleProjectFill) sayFleetWait() {
	now := time.Now().UnixNano()
	said := ruleProjectFillWaitSaid.Load()
	if now-said < int64(ruleProjectFillSayEvery) || !ruleProjectFillWaitSaid.CompareAndSwap(said, now) {
		return
	}
	f.logger().Info(ruleProjectFillWaitsLine, "commit", f.Commit)
}

// ruleProjectOlderBackends reads, over the other client backends of this database, each in a
// transaction that began before $1, and each in a transaction whose start the owner cannot read:
// a backend that shows no xact_start, whose state is not idle (compared with `is distinct from`,
// since a hidden row's state is null) and that holds a virtualxid lock, as
// textVersionsOpenWritersQuery reads one (track_activities off, or another role's backend). Only
// client backends are read, those Postgres shows as such and, hidden, another role's backend,
// which shows its usesysid: a walsender, an autovacuum worker or a parallel worker writes no copy.
const ruleProjectOlderBackends = `
	with in_transaction as materialized (
		select distinct l.pid from pg_catalog.pg_locks l where l.locktype = 'virtualxid')
	select a.pid::text, coalesce(a.application_name, ''), coalesce(a.xact_start::text, 'hidden')
	from pg_catalog.pg_stat_activity a
	left join in_transaction x on x.pid = a.pid
	where a.datname = pg_catalog.current_database() and a.pid <> pg_catalog.pg_backend_pid()
		and (a.backend_type = 'client backend' or a.backend_type is null and a.usesysid is not null)
		and (a.xact_start < $1 or (a.xact_start is null and a.state is distinct from 'idle' and x.pid is not null))
	order by a.pid`

// ruleProjectOlderSnapshots reads each other client backend of this database whose backend_xmin
// is at or below $1, the switch's 64-bit transaction id: a snapshot taken before the switch
// committed, an imported one and a REPEATABLE READ transaction's included. backend_xmin is shown
// to every role as backend_xid is, and is 32 bits, widened against the snapshot's xmax as
// events/horizon.go widens its ids (xidWidenedSQL's form).
const ruleProjectOlderSnapshots = `
	with next as (select pg_catalog.pg_snapshot_xmax(pg_catalog.pg_current_snapshot())::text::numeric as nx)
	select a.pid::text, coalesce(a.application_name, ''), a.backend_xmin::text
	from pg_catalog.pg_stat_activity a, next
	where a.datid = (select d.oid from pg_catalog.pg_database d where d.datname = pg_catalog.current_database())
		and a.pid <> pg_catalog.pg_backend_pid()
		and (a.backend_type = 'client backend' or a.backend_type is null and a.usesysid is not null)
		and a.backend_xmin is not null
		and a.backend_xmin::text::numeric + 4294967296 * (floor(next.nx / 4294967296)
			+ case
				when a.backend_xmin::text::numeric - mod(next.nx, 4294967296) > 2147483648 then -1
				when mod(next.nx, 4294967296) - a.backend_xmin::text::numeric > 2147483648 then 1
				else 0
			end) <= $1::text::numeric
	order by a.pid`

// ruleProjectPrepared reads the prepared transactions of this database.
const ruleProjectPrepared = `
	select p.gid, p.prepared from pg_catalog.pg_prepared_xacts p
	where p.database = pg_catalog.current_database()`

// waitForOlderWriters is a full pass's three waits (section 6, "A full pass"), each read once a
// poll as the owner, each thing it waits for logged once a minute: first, until no other backend
// of this database is in a transaction that began before the switch committed (now(), read in a
// transaction that begins after it), as CREATE INDEX CONCURRENTLY waits, since a trigger reads
// writing in a statement of its own transaction, so a writer that read it false began before the
// switch whatever transaction id it takes later; then until no other client backend holds a
// snapshot at or below the switch's transaction id; then until each transaction that
// pg_prepared_xacts listed has left it, read after the backends since a transaction that prepares
// is listed there before it leaves its backend. So every write whose trigger read writing false
// has ended before the walk reads its rows.
func (f RuleProjectFill) waitForOlderWriters(ctx context.Context, s *Store, switched RuleProjectSwitch) error {
	var after time.Time
	if err := s.Pool.QueryRow(ctx, `select pg_catalog.now()`).Scan(&after); err != nil {
		return fmt.Errorf("read the time the fill's switch committed before: %w", err)
	}
	type held struct{ id, application, at string }
	said := map[string]time.Time{}
	say := func(line, kind, field string, h held) {
		key := kind + " " + h.id + " " + h.at
		if last, ok := said[key]; ok && time.Since(last) < ruleProjectFillSayEvery {
			return
		}
		said[key] = time.Now()
		f.logger().Info(line, kind, h.id, "application_name", h.application, field, h.at, "commit", f.Commit)
	}
	waitFor := func(what, line, kind, field, sql string, args ...any) error {
		for {
			outstanding, err := ruleProjectRead(ctx, s.Pool, sql, func(rows pgx.Rows) (held, error) {
				var h held
				err := rows.Scan(&h.id, &h.application, &h.at)
				return h, err
			}, args...)
			if err != nil {
				return fmt.Errorf("read the %s the fill waits for: %w", what, err)
			}
			if len(outstanding) == 0 {
				return nil
			}
			for _, h := range outstanding {
				say(line, kind, field, h)
			}
			if err := sleepContext(ctx, f.poll()); err != nil {
				return err
			}
		}
	}
	if err := waitFor("transactions older than the switch", ruleProjectFillBackendLine, "pid", "xact_start", ruleProjectOlderBackends, after); err != nil {
		return err
	}
	if err := waitFor("snapshots older than the switch", ruleProjectFillSnapshotLine, "pid", "backend_xmin", ruleProjectOlderSnapshots, strconv.FormatUint(switched.Xact, 10)); err != nil {
		return err
	}
	type prepared struct {
		gid string
		at  time.Time
	}
	listed, err := ruleProjectRead(ctx, s.Pool, ruleProjectPrepared, func(rows pgx.Rows) (prepared, error) {
		var p prepared
		err := rows.Scan(&p.gid, &p.at)
		return p, err
	})
	if err != nil {
		return fmt.Errorf("read the prepared transactions the fill waits for: %w", err)
	}
	if len(listed) == 0 {
		return nil
	}
	gids := make([]string, len(listed))
	ats := make([]time.Time, len(listed))
	for index, p := range listed {
		gids[index], ats[index] = p.gid, p.at
	}
	return waitFor("prepared transactions", ruleProjectFillPreparedLine, "gid", "prepared", `
		select p.gid, '', p.prepared::text from pg_catalog.pg_prepared_xacts p
		where p.database = pg_catalog.current_database()
			and (p.gid, p.prepared) in (select * from unnest($1::text[], $2::timestamptz[]))`, gids, ats)
}

// sleepContext waits d, or until ctx ends.
func sleepContext(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// walk sets each table of the plan in its order, batch by batch, skipping the tables whose walk
// this pass has finished already, so an interrupted pass resumes where its last committed batch
// left it.
func (f RuleProjectFill) walk(ctx context.Context, s *Store, plan *ruleProjectPlan, pass *ruleProjectPass) (int64, error) {
	type progress struct {
		name string
		done bool
	}
	read, err := ruleProjectRead(ctx, s.Pool, `select table_name, done_at is not null from public.rule_project_fill`,
		func(rows pgx.Rows) (progress, error) {
			var p progress
			err := rows.Scan(&p.name, &p.done)
			return p, err
		})
	if err != nil {
		return 0, fmt.Errorf("read the rule project fill's progress: %w", progressRowGone(ErrRuleProjectFillGone, err))
	}
	done := map[string]bool{}
	for _, p := range read {
		done[p.name] = p.done
	}
	var written int64
	for _, name := range plan.order {
		if done[name] {
			continue
		}
		table := plan.tables[name]
		statements := ruleProjectFillBatch(table, pass.start)
		var examinedTable, writtenTable int64
		for {
			result, err := f.batch(ctx, s, table, statements, pass)
			written += result.written
			if err != nil {
				return written, err
			}
			examinedTable += result.examined
			writtenTable += result.written
			pass.batches[name]++
			if result.done {
				f.logger().Info(ruleProjectFillTableLine, "table", name, "examined", examinedTable, "written", writtenTable,
					"batches", pass.batches[name], "retries", pass.retries[name], "start", pass.start, "commit", f.Commit)
			} else {
				f.logger().Info(ruleProjectFillBatchLine, "table", name, "examined", result.examined, "written", result.written,
					"batches", pass.batches[name], "start", pass.start, "commit", f.Commit)
			}
			if err := f.step(ctx, RuleProjectFillBatched, name); err != nil {
				return written, err
			}
			if result.done {
				break
			}
		}
	}
	return written, nil
}

// ruleProjectBatchResult is what one batch did.
type ruleProjectBatchResult struct {
	examined, written int64
	done              bool
}

// batch runs one batch of table, trying it again after each refusal of a lock: SQLSTATE 55P03,
// which a nowait lock answers, and 40P01, a deadlock PostgreSQL broke by aborting it (section 5
// rule 7), each of which rolls the batch back with its cursor where it was. It logs each refusal
// with the walk's table, the SQLSTATE, the table whose lock refused it and the tries so far.
func (f RuleProjectFill) batch(ctx context.Context, s *Store, table *ruleProjectPlanTable, batch ruleProjectBatchSQL, pass *ruleProjectPass) (ruleProjectBatchResult, error) {
	for tries := int64(1); ; tries++ {
		result, refused, err := f.tryBatch(ctx, s, table, batch, pass)
		var pgErr *pgconn.PgError
		if err == nil || !errors.As(err, &pgErr) || (pgErr.Code != "55P03" && pgErr.Code != "40P01") || ctx.Err() != nil {
			return result, err
		}
		pass.retries[table.name]++
		f.logger().Info(ruleProjectFillRefusedLine, "table", table.name, "sqlstate", pgErr.Code, "refused", refused,
			"tries", tries, "commit", f.Commit)
		pause := ruleProjectFillRetryPause/2 + time.Duration(rand.Int64N(int64(ruleProjectFillRetryPause)))
		if err := sleepContext(ctx, pause); err != nil {
			return ruleProjectBatchResult{}, err
		}
	}
}

// ruleProjectCursor is a table's place in its walk, rule_project_fill.cursor: the relfilenode the
// walk began on, the segment it is in, and the key of the last row it examined, each column as
// text.
type ruleProjectCursor struct {
	Heap    *uint32  `json:"relfilenode,omitempty"`
	Segment int      `json:"segment,omitempty"`
	Key     []string `json:"key,omitempty"`
}

// tryBatch runs one batch in a transaction of its own and commits it (ruleProjectFillBatch gives
// its statements and their order). It answers the table of the statement that was running where it
// fails, which a refused lock's line names.
func (f RuleProjectFill) tryBatch(ctx context.Context, s *Store, table *ruleProjectPlanTable, batch ruleProjectBatchSQL, pass *ruleProjectPass) (ruleProjectBatchResult, string, error) {
	ctx = WithTransactionTracking(ctx)
	var result ruleProjectBatchResult
	refused := ""
	if err := f.step(ctx, RuleProjectFillBatchStarting, table.name); err != nil {
		return result, refused, err
	}
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return result, refused, fmt.Errorf("begin a rule project fill batch of %s: %w", table.name, err)
	}
	defer tx.Rollback(ctx)
	exec := func(statement ruleProjectStatement, args ...any) error {
		refused = statement.locks
		_, err := tx.Exec(ctx, statement.sql, args...)
		return err
	}
	if _, err := tx.Exec(ctx, batch.gate, RuleProjectGateNamespace, RuleProjectGateKey); err != nil {
		return result, refused, fmt.Errorf("take the gate of R1's copies for a batch of %s: %w", table.name, err)
	}
	if !f.Controls.NoMarkRead {
		if err := exec(batch.markLock); err != nil {
			return result, refused, fmt.Errorf("lock the mark's table for a batch of %s: %w", table.name, err)
		}
		var writing bool
		var generation int64
		refused = batch.markRead.locks
		if err := tx.QueryRow(ctx, batch.markRead.sql).Scan(&writing, &generation); err != nil {
			return result, refused, fmt.Errorf("read the mark for a batch of %s: %w", table.name, err)
		}
		if !writing || generation != pass.generation {
			f.logger().Info(ruleProjectFillStoppedLine, "table", table.name, "writing", writing, "generation", generation,
				"pass_generation", pass.generation, "commit", f.Commit)
			return result, "", errRuleProjectFillStopped
		}
	}
	for _, lock := range batch.tableLocks {
		if err := exec(lock); err != nil {
			return result, refused, fmt.Errorf("lock %s for a batch of %s: %w", lock.locks, table.name, err)
		}
	}
	var cursorText string
	cursorSQL := batch.cursorRow.sql
	if f.Controls.WaitForCursorRow {
		cursorSQL = strings.TrimSuffix(cursorSQL, " nowait")
	}
	refused = batch.cursorRow.locks
	if err := tx.QueryRow(ctx, cursorSQL, table.name).Scan(&cursorText); err != nil {
		return result, refused, fmt.Errorf("lock %s's row of rule_project_fill: %w", table.name, progressRowGone(ErrRuleProjectFillGone, err))
	}
	var cursor ruleProjectCursor
	if err := json.Unmarshal([]byte(cursorText), &cursor); err != nil {
		return result, refused, fmt.Errorf("read %s's cursor %s: %w", table.name, cursorText, err)
	}
	refused = ""
	var heap uint32
	if err := tx.QueryRow(ctx, batch.heap, "public."+table.name).Scan(&heap); err != nil {
		return result, refused, fmt.Errorf("read %s's relfilenode: %w", table.name, err)
	}
	switch {
	case cursor.Heap == nil:
		cursor = ruleProjectCursor{Heap: &heap}
	case *cursor.Heap != heap && !f.Controls.NoHeapCheck:
		f.logger().Info(ruleProjectFillRestartLine, "table", table.name, "relfilenode", heap, "was", *cursor.Heap, "commit", f.Commit)
		cursor = ruleProjectCursor{Heap: &heap}
	}
	var ctids, last []string
	for {
		statement := batch.firstRows[cursor.Segment]
		args := []any{f.batchSize()}
		if len(cursor.Key) > 0 {
			statement = batch.nextRows[cursor.Segment]
			for _, key := range cursor.Key {
				args = append(args, key)
			}
		}
		refused = statement.locks
		rows, err := tx.Query(ctx, statement.sql, args...)
		if err != nil {
			return result, refused, fmt.Errorf("lock a batch of %s's rows: %w", table.name, err)
		}
		for rows.Next() {
			var ctid string
			if err := rows.Scan(&ctid, &last); err != nil {
				rows.Close()
				return result, refused, fmt.Errorf("read a batch of %s's rows: %w", table.name, err)
			}
			ctids = append(ctids, ctid)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return result, refused, fmt.Errorf("lock a batch of %s's rows: %w", table.name, err)
		}
		if len(ctids) > 0 || cursor.Segment+1 >= len(table.segments) {
			break
		}
		cursor = ruleProjectCursor{Heap: cursor.Heap, Segment: cursor.Segment + 1}
	}
	if err := f.step(ctx, RuleProjectFillBatchLocked, table.name); err != nil {
		return result, refused, err
	}
	if len(ctids) == 0 {
		moved, err := json.Marshal(cursor)
		if err != nil {
			return result, refused, err
		}
		refused = "rule_project_fill"
		if _, err := tx.Exec(ctx, batch.done, table.name, string(moved), 0, 0); err != nil {
			return result, refused, fmt.Errorf("record %s's walk done: %w", table.name, err)
		}
		if err := tx.Commit(ctx); err != nil {
			return result, refused, fmt.Errorf("commit the last batch of %s: %w", table.name, err)
		}
		result.done = true
		return result, refused, nil
	}
	for _, source := range batch.sources {
		if err := exec(source, ctids); err != nil {
			return result, refused, fmt.Errorf("lock the %s rows a batch of %s reads: %w", source.locks, table.name, err)
		}
	}
	refused = "rule_project_fill"
	if _, err := tx.Exec(ctx, batch.filling, table.name); err != nil {
		return result, refused, fmt.Errorf("record a batch of %s's transaction: %w", table.name, err)
	}
	refused = table.name
	tag, err := tx.Exec(ctx, batch.content, ctids)
	if err != nil {
		return result, refused, fmt.Errorf("set a batch of %s's copies: %w", table.name, err)
	}
	cursor.Key = last
	moved, err := json.Marshal(cursor)
	if err != nil {
		return result, refused, err
	}
	result.examined, result.written = int64(len(ctids)), tag.RowsAffected()
	refused = "rule_project_fill"
	if _, err := tx.Exec(ctx, batch.move, table.name, string(moved), result.examined, result.written); err != nil {
		return result, refused, fmt.Errorf("move %s's cursor: %w", table.name, err)
	}
	if err := tx.Commit(ctx); err != nil {
		return ruleProjectBatchResult{}, refused, fmt.Errorf("commit a batch of %s: %w", table.name, err)
	}
	return result, "", nil
}

// ruleProjectCounts are each table's rows beside the rows the pass set in it.
type ruleProjectCounts struct {
	order   []string
	rows    map[string]int64
	written map[string]int64
}

// attrs is the counts as one group of an end line named name, a table to an attribute: "<set> of
// <rows>", with the batches' refusals where the pass met any.
func (c ruleProjectCounts) attrs(name string, pass *ruleProjectPass) slog.Attr {
	var attrs []any
	for _, table := range c.order {
		value := fmt.Sprintf("%d set of %d", c.written[table], c.rows[table])
		if pass != nil && pass.retries[table] > 0 {
			value += fmt.Sprintf(", %d refused", pass.retries[table])
		}
		attrs = append(attrs, slog.String(table, value))
	}
	return slog.Group(name, attrs...)
}

// ruleProjectTableCounts reads each table's count(*) and the rows the pass set in it (its record's
// written), as the owner in one read-only repeatable read transaction after the walk, never the
// rows examined: a row an update moves can be examined twice by a walk that follows the rows'
// place, so a count of rows examined is no count of the table (section 6, "The pass at each
// start").
func (s *Store) ruleProjectTableCounts(ctx context.Context, order []string) (ruleProjectCounts, error) {
	counts := ruleProjectCounts{order: order, rows: map[string]int64{}, written: map[string]int64{}}
	ctx = WithTransactionTracking(ctx)
	tx, err := s.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return counts, fmt.Errorf("begin the rule project fill's count: %w", err)
	}
	defer tx.Rollback(ctx)
	var parts []string
	for _, name := range order {
		parts = append(parts, fmt.Sprintf(`select '%s', count(*) from public.%s`, name, name))
	}
	type count struct {
		name string
		rows int64
	}
	read, err := ruleProjectRead(ctx, tx, strings.Join(parts, " union all "), func(rows pgx.Rows) (count, error) {
		var c count
		err := rows.Scan(&c.name, &c.rows)
		return c, err
	})
	if err != nil {
		return counts, fmt.Errorf("count the rows of R1's class: %w", err)
	}
	for _, c := range read {
		counts.rows[c.name] = c.rows
	}
	written, err := ruleProjectRead(ctx, tx, `select table_name, written from public.rule_project_fill`, func(rows pgx.Rows) (count, error) {
		var c count
		err := rows.Scan(&c.name, &c.rows)
		return c, err
	})
	if err != nil {
		return counts, fmt.Errorf("read the rows the rule project fill set: %w", err)
	}
	for _, c := range written {
		counts.written[c.name] = c.rows
	}
	return counts, tx.Commit(ctx)
}

// endPass commits a pass's end under the shared gate, then the mark's row. A moved generation,
// writing off, or a live earlier process invalidates the walk. Only a full pass turns reading on;
// a pass at start checks the same generation but leaves the reading row untouched.
func (f RuleProjectFill) endPass(ctx context.Context, s *Store, generation int64, full bool) (bool, error) {
	ctx = WithTransactionTracking(ctx)
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return false, fmt.Errorf("begin the rule project fill's end: %w", err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `select pg_catalog.pg_advisory_xact_lock_shared($1, $2)`, RuleProjectGateNamespace, RuleProjectGateKey); err != nil {
		return false, fmt.Errorf("take the gate of R1's copies for the fill's end: %w", err)
	}
	var now int64
	var writing bool
	if err := tx.QueryRow(ctx, `select mark.generation, mark.writing from public.rule_project_earlier_mark mark where mark.singleton for key share of mark`).Scan(&now, &writing); err != nil {
		return false, fmt.Errorf("read the mark at the fill's end: %w", progressRowGone(ErrRuleProjectFillGone, err))
	}
	live, err := EarlierRuleProjectProcessLive(ctx, tx)
	if err != nil {
		return false, err
	}
	if err := f.step(ctx, RuleProjectFillEnding, ""); err != nil {
		return false, err
	}
	var complete bool
	if err := tx.QueryRow(ctx, `select coalesce(bool_and(generation is not distinct from $1 and done_at is not null), false)
		from public.rule_project_fill`, generation).Scan(&complete); err != nil {
		return false, fmt.Errorf("read whether every registered copied table completed its walk: %w", err)
	}
	if now != generation || !writing || live || !complete {
		if _, err := tx.Exec(ctx, `update public.rule_project_fill set cursor = '{}', examined = 0, written = 0, done_at = null`); err != nil {
			return false, fmt.Errorf("put the rule project fill's cursors back: %w", err)
		}
		return false, tx.Commit(ctx)
	}
	if full {
		if _, err := tx.Exec(ctx, `update public.rule_project_reading set reading = true where singleton`); err != nil {
			return false, fmt.Errorf("turn reading on: %w", err)
		}
	}
	if _, err := tx.Exec(ctx, `update public.rule_project_fill set ended_at = pg_catalog.now()`); err != nil {
		return false, fmt.Errorf("record the full pass ended: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return false, fmt.Errorf("commit the rule project fill's end: %w", err)
	}
	return true, nil
}

// startPass is section 6's pass at each start: it begins a pass of its own, its number one past
// the last (the full pass being 0), or resumes one a stopped process left part walked; deletes
// the markers of rule_project_own_updates whose transaction no longer reads as in progress; walks
// each table in the same batches and order, setting only each empty copy whose lookup now answers
// a project; counts each table; and records its pass ended.
func (f RuleProjectFill) startPass(ctx context.Context, s *Store, plan *ruleProjectPlan, state RuleProjectFillState) (int64, error) {
	started := time.Now()
	if state.Ended {
		if _, err := s.Pool.Exec(ctx, `
			update public.rule_project_fill
			set pass = $1, cursor = '{}', examined = 0, written = 0, done_at = null, ended_at = null`, state.MaxPass+1); err != nil {
			return 0, fmt.Errorf("begin the rule project fill's pass at start: %w", err)
		}
	}
	tag, err := s.Pool.Exec(ctx, `
		delete from public.rule_project_own_updates
		where pg_catalog.pg_xact_status(xact) is distinct from 'in progress'`)
	if err != nil {
		return 0, fmt.Errorf("delete the markers of ended transactions: %w", err)
	}
	if err := f.step(ctx, RuleProjectFillWalking, ""); err != nil {
		return 0, err
	}
	pass := &ruleProjectPass{generation: *state.PassGeneration, start: true, retries: map[string]int64{}, batches: map[string]int64{}}
	written, err := f.walk(ctx, s, plan, pass)
	if err != nil {
		return written, err
	}
	if err := f.step(ctx, RuleProjectFillWalked, ""); err != nil {
		return written, err
	}
	counts, err := s.ruleProjectTableCounts(ctx, plan.order)
	if err != nil {
		return written, err
	}
	ended, err := f.endPass(ctx, s, pass.generation, false)
	if err != nil {
		return written, err
	}
	if !ended {
		return written, errRuleProjectFillStopped
	}
	var retries int64
	for _, n := range pass.retries {
		retries += n
	}
	f.logger().Info(ruleProjectFillStartPassLine, "started_at", started, "duration", time.Since(started), "retries", retries,
		"own_updates_deleted", tag.RowsAffected(), counts.attrs("tables", pass), "commit", f.Commit)
	return written, nil
}
