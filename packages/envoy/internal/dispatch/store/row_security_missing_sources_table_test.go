package store

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

// columnValues holds a row by the names of its columns.
type columnValues map[string]any

// tableRow is a row and its table.
type tableRow struct {
	table  string
	values columnValues
}

// unstoredSource is a row that names one item, its source, which is not stored yet.
type unstoredSource struct {
	name        string
	row, source tableRow
	before      []tableRow
	// follows marks a source that itself names the row, and so comes after it in every order.
	follows bool
}

const (
	unstoredID    = "00000000-0000-4000-8000-0000000000ff"
	unstoredIssue = "KXB-9"
	unstoredAgent = "s-gone"
	unstoredLogin = "alice@example.com"
)

func unstoredRowID(number int) string { return fmt.Sprintf("00000000-0000-4000-8000-%012x", number) }

func agentOf(session string) columnValues { return columnValues{"kind": "session", "id": session} }

func personOf() columnValues { return columnValues{"kind": "user", "id": unstoredLogin} }

func personThroughAgent() columnValues {
	return columnValues{"kind": "user", "id": unstoredLogin, "act": columnValues{"session": unstoredAgent}}
}

// unstoredItems holds the item of each table that a row names before it is stored. All of them belong to project KXB, or
// are project KXC.
var unstoredItems = map[string]columnValues{
	"issues":                {"key": unstoredIssue, "project_key": "KXB", "number": 9, "title": "late"},
	"artifacts":             {"id": unstoredID, "project_key": "KXB", "ref_key": "KXB/late", "slug": "late", "name": "late", "kind": "doc"},
	"artifact_versions":     {"id": unstoredID, "artifact_id": unstoredRowID(2), "number": 7, "markdown": "late"},
	"comments":              {"id": unstoredID, "issue_key": "KXB-1", "body": "late"},
	"asks":                  {"id": unstoredID, "issue_key": "KXB-1", "question": "late"},
	"messages":              {"id": unstoredID, "issue_key": "KXB-1", "body": "late"},
	"broadcasts":            {"id": unstoredID, "author": agentOf("sb"), "body": "late"},
	"definitions":           {"id": unstoredID, "person": unstoredLogin, "artifact_id": unstoredRowID(2)},
	"events":                {"id": 999, "issue_key": "KXB-1", "seq": 9, "type": "issue.updated", "payload": columnValues{}},
	"check_results":         {"id": unstoredID, "issue_key": "KXB-1", "verdict": "pass"},
	"handoffs":              {"id": unstoredID, "issue_key": "KXB-1", "body": "late"},
	"components":            {"project_key": "KXB", "id": "comp9", "title": "late"},
	"projects":              {"key": "KXC", "name": "late", "default_assignee": "owner@example.com"},
	"agent_sessions":        {"id": unstoredAgent, "project_key": "KXB", "placed_by_broker": true},
	"going_requests":        {"id": unstoredID, "project": "KXB", "words": "late"},
	"going_runs":            {"id": unstoredID, "author_login": unstoredLogin, "words": "late", "context": columnValues{"project": "KXB"}},
	"going_plans":           {"run_id": unstoredRowID(42), "plan": 9},
	"going_plan_rows":       {"run_id": unstoredRowID(42), "plan": 1, "row": 9},
	"going_request_sources": {"request_id": unstoredRowID(51), "kind": "issue", "item_id": "KXB-1"},
	"search_text_versions":  {"kind": "issue", "id": "KXB-1", "issue_key": "KXB-1", "project_key": "KXB", "event_seq": 9, "body": "late"},
	"workflow_run_reports":  {"id": unstoredID, "issue_key": "KXB-1"},
	"graph_nodes":           {"kind": "lens", "id": "late"},
}

// storedBeforehand is what the rows find: in each of the projects KXA and KXB an agent and one item of each kind.
func storedBeforehand() []tableRow {
	var rows []tableRow
	add := func(table string, values columnValues) { rows = append(rows, tableRow{table, values}) }
	for at, project := range []string{"KXA", "KXB"} {
		issue, agent := project+"-1", []string{"sa", "sb"}[at]
		add("projects", columnValues{"key": project, "name": project, "default_assignee": "owner@example.com"})
		add("issues", columnValues{"key": issue, "project_key": project, "number": 1, "title": "stored"})
		add("agent_sessions", columnValues{"id": agent, "project_key": project, "placed_by_broker": true})
		add("artifacts", columnValues{"id": unstoredRowID(1 + at), "project_key": project, "ref_key": project + "/doc", "slug": "doc", "name": "stored", "kind": "doc"})
		add("comments", columnValues{"id": unstoredRowID(11 + at), "issue_key": issue, "body": "stored"})
		add("asks", columnValues{"id": unstoredRowID(21 + at), "issue_key": issue, "question": "stored"})
		add("messages", columnValues{"id": unstoredRowID(31 + at), "issue_key": issue, "body": "stored"})
		add("going_runs", columnValues{"id": unstoredRowID(41 + at), "author_login": unstoredLogin, "words": "stored", "context": columnValues{"project": project}})
		add("going_plans", columnValues{"run_id": unstoredRowID(41 + at), "plan": 1})
		add("going_requests", columnValues{"id": unstoredRowID(51 + at), "project": project, "words": "stored"})
	}
	return append(rows, tableRow{"events", columnValues{"id": 101, "issue_key": "KXA-1", "seq": 1, "type": "issue.updated", "payload": columnValues{}}})
}

// homesOf holds what a row needs beside its missing source, where a column alone names the source.
var homesOf = map[string]columnValues{
	"check_results":       {"issue_key": "KXA-1"},
	"check_states":        {"issue_key": "KXA-1"},
	"check_state_sets":    {"issue_key": "KXA-1"},
	"issue_facts":         {"issue_key": "KXA-1", "project_key": "KXA"},
	"issue_filings":       {"issue_key": "KXA-1", "project_key": "KXA"},
	"issue_links":         {"issue_key": "KXA-1", "target_key": "KXA-1"},
	"going_run_events":    {"run_id": unstoredRowID(41)},
	"going_request_posts": {"request_id": unstoredRowID(51)},
	"events":              {"issue_key": "KXA-1", "seq": 5, "type": "issue.updated", "payload": columnValues{}},
	"messages":            {"body": "words"},
}

const (
	heldByKey   = "a foreign key holds the item, and only this test drops it"
	ownQuestion = "it is the person's own question and copies no item; the server checks only the form of the key"
	storedFirst = "each writer stores the item first, in the same transaction"
)

// finishedWithoutSource says, by the start of its name, why a row may be finished although its source is missing.
var finishedWithoutSource = map[string]string{
	"events: ":                                               storedFirst,
	"artifacts: a project":                                   heldByKey,
	"artifact_versions: a document":                          heldByKey,
	"artifact_reviews: a document":                           heldByKey,
	"decision_keeps: a document":                             heldByKey,
	"user_document_reads: a document":                        heldByKey,
	"definitions: a document":                                heldByKey,
	"user_threads: ":                                         "the triggers of the three posts run after the insert, and RecordMentions is queued behind it",
	"word_questions: ":                                       "RecordDefineUse is the only writer, and runs after the definition is stored",
	"write_suggestions: suggested ":                          "the server stores what its search has just found",
	"going_requests: a project":                              ownQuestion,
	"going_runs: the page's ":                                ownQuestion,
	"going_runs: a copied issue":                             "no code writes this column",
	"check_results: the pass that it carries":                "the server reads the earlier pass before it stores the copy",
	"issue_facts: the root":                                  "the root is a stored issue above this one",
	"issue_filings: the root":                                "the root is a stored issue above the filed one",
	"issue_filings: the filer's issue":                       "a filing stands in the project that the key of its filer's issue names",
	"request_keys: bound to ":                                "the server binds the key after it has stored the item",
	"request_keys: the source ":                              "no code writes these two columns",
	"request_keys: bound to a broadcast before its messages": "the server binds the key after it has stored the messages; a key that an earlier build bound before them expires within 24 hours",
	"events: a document":                                     heldByKey,
	"messages: the message that it quotes":                   heldByKey,
	"going_runs: continues":                                  heldByKey,
}

// linksWithTheirOwnRule are the tables of links. A link whose target is not found keeps its own rule: it copies nothing of
// the target, so it is finished without it.
var linksWithTheirOwnRule = []string{"block_refs", "graph_tuples", "refs", "workflow_tuples"}

// columnAlone matches the condition of an edge in which one column of the row, t, names its parent, p.
var columnAlone = regexp.MustCompile(`^p\.(\w+) = t\.(\w+)$`)

func unstoredSources(tables []string) []unstoredSource {
	var rows []unstoredSource
	add := func(table, name string, values columnValues, source string) *unstoredSource {
		rows = append(rows, unstoredSource{name: table + ": " + name, row: tableRow{table, values}, source: tableRow{source, unstoredItems[source]}})
		return &rows[len(rows)-1]
	}
	with := func(values columnValues, more columnValues) columnValues {
		joined := columnValues{}
		maps.Copy(joined, values)
		maps.Copy(joined, more)
		return joined
	}

	event := func(name string, values columnValues, source string) *unstoredSource {
		return add("events", name, with(columnValues{"seq": 5, "payload": columnValues{}}, values), source)
	}
	for _, post := range []struct{ kind, source string }{{"ask", "asks"}, {"comment", "comments"}, {"message", "messages"}} {
		for _, field := range []string{post.kind + "_id", "id"} {
			payload := columnValues{field: unstoredID}
			event(fmt.Sprintf("%s.created with the post as %s", post.kind, field), columnValues{"issue_key": "KXA-1", "type": post.kind + ".created", "payload": payload}, post.source)
			event(fmt.Sprintf("%s.created on no issue with the post as %s", post.kind, field), columnValues{"type": post.kind + ".created", "payload": payload}, post.source)
		}
	}
	event("child.added", columnValues{"issue_key": "KXA-1", "type": "child.added", "payload": columnValues{"child_key": unstoredIssue}}, "issues")
	for _, kind := range []string{"step.recorded", "plan.recorded"} {
		event(kind, columnValues{"type": kind, "payload": columnValues{"issue": unstoredIssue}}, "issues")
	}
	for _, kind := range []string{"result.recorded", "result.retracted"} {
		event(kind, columnValues{"issue_key": "KXA-1", "type": kind, "payload": columnValues{"issue": unstoredIssue}}, "issues")
	}
	for at, field := range []string{"result_id", "supersedes"} {
		payload := columnValues{"result_id": unstoredRowID(95), "supersedes": unstoredRowID(95)}
		payload[field] = unstoredID
		event("result.superseded with "+[]string{"the later", "the earlier"}[at]+" result", columnValues{"issue_key": "KXA-1", "type": "result.superseded", "payload": payload}, "check_results")
	}
	event("a document", columnValues{"type": "artifact.updated", "artifact_id": unstoredID}, "artifacts")
	event("references.published", columnValues{"type": "references.published", "payload": columnValues{"artifact_id": unstoredRowID(2), "version": 7}}, "artifact_versions")
	event("user_agent_state.updated", columnValues{"type": "user_agent_state.updated", "payload": columnValues{"session_id": unstoredAgent, "login": unstoredLogin}}, "agent_sessions")
	event("message.delivery without its delivery", columnValues{"type": "message.delivery", "payload": columnValues{"message_id": unstoredRowID(31), "attempt": 9}}, "messages").source =
		tableRow{"message_deliveries", columnValues{"message_id": unstoredRowID(31), "attempt": 9, "error": "words", "error_author": agentOf("sb")}}
	event("comment.delivery without its delivery", columnValues{"issue_key": "KXA-1", "type": "comment.delivery",
		"payload": columnValues{"comment_id": unstoredRowID(11), "attempt": 9, "target": "session:sb"}}, "comments").source =
		tableRow{"comment_deliveries", columnValues{"comment_id": unstoredRowID(11), "target": "session:sb", "attempt": 9, "error": "words", "error_author": agentOf("sb")}}
	event("its agent", columnValues{"type": "access_group.changed", "actor": agentOf(unstoredAgent)}, "agent_sessions")
	event("the agent that a person acts through", columnValues{"type": "access_group.changed", "actor": personThroughAgent()}, "agent_sessions")

	for name, values := range map[string]columnValues{
		"its recipient":                            {"target": "session:" + unstoredAgent},
		"its writer, to a known agent":             {"author": agentOf(unstoredAgent), "target": "session:sa"},
		"the agent that a person acts through":     {"author": personThroughAgent(), "target": "session:sa"},
		"the recipient of a known agent's message": {"author": agentOf("sa"), "target": "session:" + unstoredAgent},
		"its writer, to a person":                  {"author": agentOf(unstoredAgent), "target": "person:bob@example.com"},
		"its writer, to a role":                    {"author": agentOf(unstoredAgent), "target": "role:reviewer"},
	} {
		add("messages", name, with(columnValues{"body": "words"}, values), "agent_sessions")
	}
	add("messages", "the message that it answers", columnValues{"body": "words", "in_reply_to": unstoredID, "target": "session:sa"}, "messages")
	add("messages", "the message that it quotes", columnValues{"body": "words", "in_reply_to": unstoredID, "replies_to_quote": "words", "target": "session:sa"}, "messages")
	add("messages", "the question that it rewrites", columnValues{"author": columnValues{"kind": "system", "id": "dispatch-reviewer"}, "body": "Ask " + unstoredID + " again, so that", "target": "session:sa"}, "asks")
	for table, values := range map[string]columnValues{
		"message_deliveries": {"message_id": unstoredRowID(31), "attempt": 3},
		"comment_deliveries": {"comment_id": unstoredRowID(11), "target": "session:sa", "attempt": 3},
	} {
		add(table, "the author of its error", with(values, columnValues{"error": "words", "error_author": agentOf(unstoredAgent)}), "agent_sessions")
	}
	recipient := columnValues{"id": unstoredID, "issue_key": "KXB-1", "body": "late", "broadcast_id": unstoredRowID(77)}
	broadcast := add("broadcasts", "its messages", columnValues{"id": unstoredRowID(77), "body": "words"}, "messages")
	broadcast.source.values, broadcast.follows = recipient, true
	add("broadcasts", "its writer", columnValues{"body": "words", "author": agentOf(unstoredAgent)}, "agent_sessions")

	file := columnValues{"slug": "file", "name": "words", "kind": "file"}
	add("artifacts", "the agent of its conversation", with(file, columnValues{"session_id": unstoredAgent}), "agent_sessions")
	add("artifacts", "its writer in a known agent's conversation", with(file, columnValues{"session_id": "sa", "created_by": agentOf(unstoredAgent)}), "agent_sessions")
	add("artifacts", "the conversation of a known agent's file", with(file, columnValues{"session_id": unstoredAgent, "created_by": agentOf("sa")}), "agent_sessions")
	add("artifacts", "a project", with(file, columnValues{"project_key": "KXC"}), "projects")
	versioned := add("artifacts", "its newest version", with(file, columnValues{"id": unstoredRowID(79), "slug": "versioned", "session_id": "sa"}), "artifact_versions")
	versioned.source.values, versioned.follows = columnValues{"artifact_id": unstoredRowID(79), "number": 1, "authors": []columnValues{agentOf("sb")}}, true
	knownFile := tableRow{"artifacts", with(file, columnValues{"id": unstoredRowID(61), "session_id": "sa"})}
	unknownFile := tableRow{"artifacts", with(file, columnValues{"id": unstoredRowID(62), "slug": "other", "session_id": unstoredAgent})}
	add("artifact_versions", "its writer in a known agent's conversation", columnValues{"artifact_id": unstoredRowID(61), "number": 1, "authors": []columnValues{agentOf(unstoredAgent)}}, "agent_sessions").before = []tableRow{knownFile}
	add("artifact_versions", "the agent of its conversation", columnValues{"artifact_id": unstoredRowID(62), "number": 1}, "agent_sessions").before = []tableRow{unknownFile}
	add("artifact_reviews", "its writer", columnValues{"artifact_id": unstoredRowID(61), "actor": agentOf(unstoredAgent)}, "agent_sessions").before = []tableRow{knownFile}
	for table, values := range map[string]columnValues{
		"artifact_versions": {"number": 1}, "artifact_reviews": {}, "decision_keeps": {"kept_by": unstoredLogin},
		"user_document_reads": {"login": unstoredLogin}, "definitions": {"person": unstoredLogin},
	} {
		add(table, "a document", with(values, columnValues{"artifact_id": unstoredID}), "artifacts")
	}
	add("definitions", "a question", columnValues{"ask_id": unstoredID, "person": unstoredLogin}, "asks")
	add("definitions", "the agent that answered", columnValues{"person": unstoredLogin, "agent_answer": "words", "writer": agentOf(unstoredAgent)}, "agent_sessions")
	add("session_titles", "its agent", columnValues{"session_id": unstoredAgent, "title": "words", "writer_actor": agentOf(unstoredAgent)}, "agent_sessions")

	for _, post := range []struct{ kind, source string }{{"ask", "asks"}, {"comment", "comments"}, {"message", "messages"}} {
		for _, project := range []any{nil, "KXA"} {
			add("user_threads", fmt.Sprintf("a %s, with project %v", post.kind, project), columnValues{"login": unstoredLogin, "kind": post.kind, "thread_id": unstoredID, "project_key": project}, post.source)
		}
	}
	for _, project := range []any{nil, "KXA"} {
		add("word_questions", fmt.Sprintf("a definition, with project %v", project), columnValues{"source": "define", "text_key": "define:" + unstoredID, "project": project}, "definitions")
		add("word_questions", fmt.Sprintf("an event, with project %v", project), columnValues{"source": "event", "event_id": 999, "text_key": "words", "project": project}, "events")
	}
	add("word_questions", "a project", columnValues{"source": "define", "text_key": "words", "project": "KXC"}, "projects")

	for column, source := range map[string]string{"source_issue_key": "issues", "source_ask_id": "asks", "source_artifact_id": "artifacts"} {
		named := any(unstoredID)
		if source == "issues" {
			named = unstoredIssue
		}
		add("write_suggestions", "its "+column, columnValues{column: named}, source)
	}
	suggestion := columnValues{"source_issue_key": "KXA-1"}
	for _, item := range []struct{ kind, id, source string }{
		{"issue", unstoredIssue, "issues"}, {"artifact", unstoredID, "artifacts"}, {"artifact", "KXB/late", "artifacts"}, {"document", unstoredID, "artifacts"},
		{"ask", unstoredID, "asks"}, {"comment", unstoredID, "comments"}, {"message", unstoredID, "messages"}, {"block", "KXB/late#b1", "artifacts"},
		{"comment_block", "comment/" + unstoredID + "#b1", "comments"}, {"ask_block", "ask/" + unstoredID + "#b1", "asks"}, {"message_block", "message/" + unstoredID + "#b1", "messages"},
		{"result", unstoredID, "check_results"}, {"component", "KXB/comp9", "components"}, {"handoff", unstoredID, "handoffs"}, {"project", "KXC", "projects"}, {"session", unstoredAgent, "agent_sessions"}, {"lens", "late", "graph_nodes"},
	} {
		add("write_suggestions", "suggested "+item.kind+" "+item.id, with(suggestion, columnValues{"suggested_kind": item.kind, "suggested_id": item.id}), item.source)
	}
	add("write_suggestions", "the issue of a suggested comment", with(suggestion, columnValues{"suggested_kind": "comment", "suggested_id": unstoredRowID(11), "suggested_issue_key": unstoredIssue}), "issues")

	for _, item := range []struct{ kind, id, source string }{{"issue", unstoredIssue, "issues"}, {"document", unstoredID, "artifacts"}, {"comment", unstoredID, "comments"}, {"ask", unstoredID, "asks"}, {"message", unstoredID, "messages"}} {
		add("search_items", "its "+item.kind, columnValues{"kind": item.kind, "id": item.id}, item.source)
		add("going_request_sources", "its "+item.kind, columnValues{"request_id": unstoredRowID(51), "kind": item.kind, "item_id": item.id}, item.source)
		add("going_events", "the "+item.kind+" that it shows", columnValues{"request_id": unstoredRowID(51), "name": "item", "data": columnValues{"kind": item.kind, "id": item.id}}, item.source)
	}
	add("going_events", "the sources of an answer", columnValues{"request_id": unstoredRowID(51), "name": "delta", "data": columnValues{"text": "words"}}, "going_request_sources")
	for _, window := range []struct{ kind, owner, source string }{
		{"document_block", unstoredID, "artifacts"}, {"comment_block", "comment/" + unstoredID, "comments"}, {"message_block", "message/" + unstoredID, "messages"}, {"ask_part", "ask/" + unstoredID, "asks"},
	} {
		add("embeddings", "the item of a "+window.kind, columnValues{"kind": window.kind, "id": window.owner + "#b1"}, window.source)
		add("embedding_window_states", "the item of a "+window.kind, columnValues{"kind": window.kind, "owner_key": window.owner}, window.source)
	}
	add("embeddings", "its issue", columnValues{"kind": "issue", "id": unstoredIssue}, "issues")
	add("embedding_window_states", "its issue", columnValues{"kind": "issue", "owner_key": unstoredIssue}, "issues")
	for _, post := range []struct{ kind, source string }{{"ask", "asks"}, {"comment", "comments"}, {"message", "messages"}} {
		for _, project := range []any{nil, "KXA"} {
			add("search_text_versions", fmt.Sprintf("a %s, with project %v", post.kind, project), columnValues{"kind": post.kind, "id": unstoredID, "project_key": project, "event_seq": 1, "body": "words"}, post.source)
		}
	}
	add("search_text_versions", "its issue", columnValues{"kind": "issue", "id": unstoredIssue, "issue_key": unstoredIssue, "event_seq": 1, "body": "words"}, "issues")
	add("search_text_versions_spec", "its version", columnValues{"id": "KXB-1", "event_seq": 9}, "search_text_versions")
	for _, table := range []string{"kept_delivery_expiries", "delivery_intents"} {
		for kind, source := range map[string]string{"comment": "comments", "message": "messages", "broadcast": "messages"} {
			add(table, "a "+kind, columnValues{"post_kind": kind, "post_id": unstoredID}, source)
		}
	}

	request := columnValues{"id": unstoredRowID(78), "project": "KXA", "words": "words"}
	add("going_requests", "a project", columnValues{"project": "KXC", "words": "words"}, "projects")
	add("going_requests", "its writer", columnValues{"author": agentOf(unstoredAgent), "words": "words"}, "agent_sessions")
	posted := add("going_requests", "its posts", request, "comments")
	posted.source, posted.follows = tableRow{"going_request_posts", columnValues{"request_id": unstoredRowID(78), "comment_id": unstoredRowID(12)}}, true
	sourced := add("going_requests", "its sources", request, "issues")
	sourced.source, sourced.follows = tableRow{"going_request_sources", columnValues{"request_id": unstoredRowID(78), "kind": "issue", "item_id": "KXB-1"}}, true
	run := columnValues{"author_login": unstoredLogin, "words": "words"}
	add("going_runs", "the page's issue", with(run, columnValues{"context": columnValues{"issue": unstoredIssue}}), "issues")
	add("going_runs", "the page's issue beside a project", with(run, columnValues{"context": columnValues{"issue": unstoredIssue, "project": "KXA"}}), "issues")
	add("going_runs", "the page's project", with(run, columnValues{"context": columnValues{"project": "KXC"}}), "projects")
	add("going_runs", "a copied issue", with(run, columnValues{"context": columnValues{"project": "KXA"}, "issues": []string{unstoredIssue}}), "issues")
	add("going_run_events", "its plan", columnValues{"run_id": unstoredRowID(42), "name": "plan", "data": columnValues{"plan": 9}}, "going_plans")
	add("going_plan_rows", "its plan", columnValues{"run_id": unstoredRowID(42), "plan": 9, "row": 1}, "going_plans")
	add("going_plan_landings", "its row", columnValues{"run_id": unstoredRowID(42), "plan": 1, "row": 9}, "going_plan_rows")
	for _, table := range []string{"document_block_texts", "document_indexed_versions"} {
		add(table, "its version", columnValues{"artifact_id": unstoredRowID(2), "version": 7}, "artifact_versions")
	}

	result := columnValues{"check_artifact_id": unstoredRowID(1), "check_block_id": "b1", "verdict": "pass"}
	add("check_results", "the pass that it carries", with(result, columnValues{"issue_key": "KXA-1", "commit_sha": "c2", "carried_from": "c1", "event_seq": 20}), "check_results").source.values =
		with(result, columnValues{"id": unstoredID, "issue_key": "KXB-1", "commit_sha": "c1", "event_seq": 10})
	filing := homesOf["issue_filings"]
	add("issue_facts", "the root", with(homesOf["issue_facts"], columnValues{"root_key": unstoredIssue}), "issues")
	add("issue_filings", "the root", with(filing, columnValues{"root_key": unstoredIssue}), "issues")
	add("issue_filings", "the filer's issue", with(filing, columnValues{"filer_issue": unstoredIssue}), "issues")

	key := columnValues{"login": unstoredLogin, "idempotency_key": "key", "method": "POST", "path": "/path"}
	for _, bound := range []struct {
		name, source string
		recovery     columnValues
	}{
		{"a message", "messages", columnValues{"message_id": unstoredID}}, {"a comment", "comments", columnValues{"comment_id": unstoredID}},
		{"a broadcast", "broadcasts", columnValues{"broadcast_id": unstoredID}}, {"a document", "artifacts", columnValues{"artifact_id": unstoredID}},
		{"a definition", "definitions", columnValues{"definition_id": unstoredID}}, {"a changed issue", "issues", columnValues{"issue": columnValues{"key": unstoredIssue}}},
		{"an answer's issue", "issues", columnValues{"answer": columnValues{"issue": unstoredIssue}}}, {"an answer's project", "projects", columnValues{"answer": columnValues{"project": "KXC"}}},
		{"a report", "workflow_run_reports", columnValues{"receipt": unstoredID}},
	} {
		add("request_keys", "bound to "+bound.name, with(key, columnValues{"recovery": bound.recovery}), bound.source)
	}
	sentLater := add("request_keys", "bound to a broadcast before its messages", with(key, columnValues{"recovery": columnValues{"broadcast_id": unstoredRowID(77)}}), "messages")
	sentLater.source.values, sentLater.before = recipient, []tableRow{{"broadcasts", columnValues{"id": unstoredRowID(77), "body": "words"}}}
	for _, source := range []string{"messages", "comments", "asks", "broadcasts", "artifacts", "definitions", "issues", "projects", "check_results", "handoffs", "going_requests", "going_runs"} {
		item := unstoredItems[source]
		named := item["id"]
		if named == nil {
			named = item["key"]
		}
		add("request_keys", "the source "+source, with(key, columnValues{"source_relation": source, "source_id": named}), source)
	}
	stepped := add("request_keys", "its steps", key, "issues")
	stepped.source, stepped.follows = tableRow{"request_key_steps", columnValues{"login": unstoredLogin, "idempotency_key": "key", "entry": columnValues{"key": "KXB-1"}}}, true
	add("request_key_steps", "its issue", columnValues{"login": unstoredLogin, "idempotency_key": "key", "entry": columnValues{"key": unstoredIssue}}, "issues")

	named := map[string]bool{}
	for _, row := range rows {
		for column, value := range row.row.values {
			named[fmt.Sprint(row.row.table, ".", column, "=", value)] = true
		}
	}
	for _, table := range tables {
		for _, edge := range RowSecurityClasses[table].edges() {
			columns := columnAlone.FindStringSubmatch(edge.On)
			if columns == nil {
				continue
			}
			value, found := unstoredItems[edge.Table][columns[1]]
			if at := fmt.Sprint(table, ".", columns[2], "=", value); found && !named[at] {
				named[at] = true
				add(table, columns[2], with(homesOf[table], columnValues{columns[2]: value}), edge.Table)
			}
		}
	}
	slices.SortStableFunc(rows, func(a, b unstoredSource) int { return strings.Compare(a.name, b.name) })
	return rows
}

// sourceTrial stores rows in a database without foreign keys, and reads what their stamps gave them.
type sourceTrial struct {
	columns map[string][]trialColumn
	made    int
}

type trialColumn struct {
	name, kind      string
	primary, filled bool
}

type trialReading struct {
	complete bool
	keys     string
	found    []bool
}

func (r trialReading) finished() bool {
	return r.complete && !strings.Contains(r.keys, `"`+NobodyTarget+`"`)
}

// openSourceTrial lets a row stand without the rows and the columns that it needs, and stops every trigger that gives no
// keys.
func openSourceTrial(t *testing.T, database *Store) *sourceTrial {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `
		select format('alter table %s %s', relation, string_agg(change, ', ')) from (
			select conrelid::regclass as relation, format('drop constraint %I cascade', conname) as change from pg_constraint
			where connamespace = 'public'::regnamespace and contype in ('f', 'c') and conrelid <> 0 and conislocal and conparentid = 0
			union all
			select a.attrelid::regclass, format('alter column %I drop not null', a.attname) from pg_attribute a join pg_class c on c.oid = a.attrelid
			where c.relnamespace = 'public'::regnamespace and c.relkind in ('r', 'p') and not c.relispartition and a.attnum > 0 and a.attnotnull
			  and not a.attisdropped and a.attidentity = ''
			  and not exists (select from pg_constraint k where k.conrelid = c.oid and k.contype = 'p' and a.attnum = any(k.conkey))
			union all
			select t.tgrelid::regclass, format('disable trigger %I', t.tgname) from pg_trigger t join pg_class c on c.oid = t.tgrelid
			where c.relnamespace = 'public'::regnamespace and not t.tgisinternal and t.tgparentid = 0
			  and t.tgname not like 'zz_row_security%' and t.tgname <> 'session_titles_writer'
		) changes group by relation order by relation`)
	if err != nil {
		t.Fatal(err)
	}
	changes, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	for _, change := range changes {
		if _, err := database.Pool.Exec(t.Context(), change); err != nil {
			t.Fatalf("%s: %v", change, err)
		}
	}
	trial := &sourceTrial{columns: map[string][]trialColumn{}, made: 5000}
	rows, err = database.Pool.Query(t.Context(), `
		select c.relname::text, a.attname::text, format_type(a.atttypid, null),
			exists (select from pg_constraint k where k.conrelid = c.oid and k.contype = 'p' and a.attnum = any(k.conkey)), a.atthasdef or a.attidentity <> ''
		from pg_class c join pg_attribute a on a.attrelid = c.oid
		where c.relnamespace = 'public'::regnamespace and c.relkind in ('r', 'p') and a.attnum > 0 and not a.attisdropped and a.attgenerated = ''`)
	if err != nil {
		t.Fatal(err)
	}
	var table string
	var column trialColumn
	if _, err := pgx.ForEachRow(rows, []any{&table, &column.name, &column.kind, &column.primary, &column.filled}, func() error {
		trial.columns[table] = append(trial.columns[table], column)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return trial
}

// store stores a row and returns what finds it again. A part of its primary key and a maker that the row does not name are
// made up.
func (s *sourceTrial) store(ctx context.Context, db pgx.Tx, row tableRow) (string, error) {
	values, key := maps.Clone(row.values), []string{}
	for _, column := range s.columns[row.table] {
		if column.primary {
			key = append(key, column.name)
		}
		if _, given := values[column.name]; given {
			continue
		}
		if column.primary && !column.filled {
			s.made++
			switch column.kind {
			case "uuid":
				values[column.name] = unstoredRowID(s.made)
			case "text":
				values[column.name] = "words"
			case "timestamp with time zone":
				values[column.name] = "2026-01-01T00:00:00Z"
			default:
				values[column.name] = s.made
			}
		}
		if column.kind == "jsonb" && slices.Contains([]string{"author", "actor", "created_by", "made_by", "requested_by", "who"}, column.name) {
			values[column.name] = personOf()
		}
	}
	encoded, err := json.Marshal(values)
	if err != nil {
		return "", err
	}
	var names []string
	for _, name := range slices.Sorted(maps.Keys(values)) {
		names = append(names, pgx.Identifier{name}.Sanitize())
	}
	if len(key) == 0 {
		key = slices.Collect(maps.Keys(row.values))
	}
	table := pgx.Identifier{"public", row.table}.Sanitize()
	var found string
	err = db.QueryRow(ctx, fmt.Sprintf(`
		with stored as (
			insert into %[1]s as t (%[2]s) overriding system value select %[2]s from jsonb_populate_record(null::%[1]s, $1::jsonb) returning to_jsonb(t) as row
		)
		select (select jsonb_object_agg(held.key, held.value) from jsonb_each(stored.row) held where held.key = any($2))::text from stored`,
		table, strings.Join(names, ", ")), string(encoded), key).Scan(&found)
	if err != nil {
		return "", fmt.Errorf("store %s: %w", row.table, err)
	}
	return found, nil
}

// read tells whether a row has every key, which keys those are, and which edges of its class find a source.
func (s *sourceTrial) read(ctx context.Context, db pgx.Tx, table, row string) (trialReading, error) {
	class := RowSecurityClasses[table]
	metadata, err := RowSecurityMetadataFor(RowSecurityClasses, table)
	if err != nil {
		return trialReading{}, err
	}
	var conditions []string
	for _, edge := range class.edges() {
		conditions = append(conditions, "exists (select from public."+edge.Table+" p where "+edge.On+")")
	}
	var reading trialReading
	err = db.QueryRow(ctx, `select (`+metadata.Complete+`) is true,
		(select jsonb_object_agg(held.key, held.value) from jsonb_each(to_jsonb(t)) held where held.key = any($2))::text, array[`+strings.Join(conditions, ", ")+`]::boolean[]
		from public.`+pgx.Identifier{table}.Sanitize()+` t where to_jsonb(t) @> $1::jsonb`,
		row, []string{class.KeyColumn(), "owner", class.TargetColumn()}).Scan(&reading.complete, &reading.keys, &reading.found)
	if err != nil {
		return trialReading{}, fmt.Errorf("read %s: %w", table, err)
	}
	return reading, nil
}

// readings are the keys of a row stored before its source, the same keys once the source has come, and those of the row
// stored after its source.
type readings struct{ first, later, wanted trialReading }

func (s *sourceTrial) judge(ctx context.Context, database *Store, trial unstoredSource, begun []string) (readings, error) {
	var got readings
	for _, sourceFirst := range []bool{false, true} {
		if sourceFirst && trial.follows {
			got.wanted = got.later
			continue
		}
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			return got, err
		}
		err = func() error {
			defer tx.Rollback(ctx)
			for _, row := range trial.before {
				if _, err := s.store(ctx, tx, row); err != nil {
					return err
				}
			}
			if _, err := tx.Exec(ctx, `insert into key_fills (table_name, started_at) select unnest($1::text[]), now()`, begun); err != nil {
				return err
			}
			if sourceFirst {
				if _, err := s.store(ctx, tx, trial.source); err != nil {
					return err
				}
			}
			row, err := s.store(ctx, tx, trial.row)
			if err != nil {
				return err
			}
			reading, err := s.read(ctx, tx, trial.row.table, row)
			if err != nil {
				return err
			}
			if sourceFirst {
				got.wanted = reading
				return nil
			}
			got.first = reading
			if _, err := s.store(ctx, tx, trial.source); err != nil {
				return err
			}
			got.later, err = s.read(ctx, tx, trial.row.table, row)
			return err
		}()
		if err != nil {
			return got, err
		}
	}
	return got, nil
}

// TestARowWithoutItsSourceIsNotFinished stores a row for each source that a stamp reads, before that source is stored. The
// row waits, is closed, or gets the right keys once the source comes; else finishedWithoutSource says why no writer stores
// it so. After the fill of a table has begun, a row of an agent that is not stored is finished: by then each agent is
// stored before its first row. A new edge of a class is red here until it has a row.
func TestARowWithoutItsSourceIsNotFinished(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	trial := openSourceTrial(t, database)
	if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
		for _, row := range storedBeforehand() {
			if _, err := trial.store(t.Context(), tx, row); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	rows, err := database.Pool.Query(t.Context(), `
		select c.relname::text from pg_trigger t join pg_class c on c.oid = t.tgrelid
		where t.tgname = 'zz_row_security_stamp' and t.tgparentid = 0 order by 1`)
	if err != nil {
		t.Fatal(err)
	}
	stamped, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	stamped = slices.DeleteFunc(stamped, func(table string) bool { return slices.Contains(linksWithTheirOwnRule, table) })

	found, used := map[string]bool{}, map[string]bool{}
	for _, source := range unstoredSources(stamped) {
		if !slices.Contains(stamped, source.row.table) {
			t.Errorf("%s: the table has no stamp", source.name)
			continue
		}
		reason := ""
		for start := range finishedWithoutSource {
			if strings.HasPrefix(source.name, start) && len(start) > len(reason) {
				reason = start
			}
		}
		for _, begun := range [][]string{{}, stamped} {
			got, err := trial.judge(t.Context(), database, source, begun)
			if err != nil {
				t.Errorf("%s: %v", source.name, err)
				continue
			}
			for at, edge := range RowSecurityClasses[source.row.table].edges() {
				if got.wanted.found[at] && !got.first.found[at] {
					found[source.row.table+": "+edge.Table+" by "+edge.On] = true
				}
			}
			wrong := got.first.keys != got.wanted.keys && got.later.keys != got.wanted.keys
			if source.follows {
				wrong = !strings.Contains(got.later.keys, `"KXB"`)
			}
			switch {
			case !got.first.finished() || !wrong:
			case len(begun) != 0 && source.source.table == "agent_sessions":
			case reason != "":
				used[reason] = true
			default:
				t.Errorf("%s: finished without it as %s, and as %s once it is stored; want %s (fill begun: %t)", source.name, got.first.keys, got.later.keys, got.wanted.keys, len(begun) != 0)
			}
		}
	}
	for _, reason := range slices.Sorted(maps.Keys(finishedWithoutSource)) {
		if !used[reason] {
			t.Errorf("no row needs the reason of %q", reason)
		}
	}
	for _, table := range stamped {
		for _, edge := range RowSecurityClasses[table].edges() {
			if name := table + ": " + edge.Table + " by " + edge.On; !found[name] {
				found[name] = true
				t.Errorf("no row has this source missing: %s", name)
			}
		}
	}
}
