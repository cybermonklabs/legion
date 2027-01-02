//go:build testhooks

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

type columnValues map[string]any

type tableRow struct {
	table  string
	values columnValues
}

type unstoredSource struct {
	name               string
	row, source        tableRow
	before             []tableRow
	follows            bool
	reason             string
	closedBeforeSource bool
	settleClaims       bool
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
	"graph_nodes":           {"kind": "lens", "id": unstoredID, "supertag": "lens", "visibility": "project", "state": "live", "made_at": "2026-01-01T00:00:00Z", "source_event": 0},
}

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
		add("check_results", columnValues{"id": unstoredRowID(65 + at), "issue_key": issue, "verdict": "pass"})
	}
	return append(rows, tableRow{"events", columnValues{"id": 101, "issue_key": "KXA-1", "seq": 1, "type": "issue.updated", "payload": columnValues{}}})
}

var homesOf = map[string]columnValues{
	"check_results":              {"issue_key": "KXA-1"},
	"check_states":               {"issue_key": "KXA-1"},
	"check_result_supersessions": {"later_result_id": unstoredRowID(65), "earlier_result_id": unstoredRowID(65)},
	"check_state_sets":           {"issue_key": "KXA-1"},
	"issue_facts":                {"issue_key": "KXA-1", "project_key": "KXA"},
	"issue_filings":              {"issue_key": "KXA-1", "project_key": "KXA"},
	"issue_links":                {"issue_key": "KXA-1", "target_key": "KXA-1"},
	"going_run_events":           {"run_id": unstoredRowID(41)},
	"going_request_posts":        {"request_id": unstoredRowID(51)},
	"events":                     {"issue_key": "KXA-1", "seq": 5, "type": "issue.updated", "payload": columnValues{}},
	"messages":                   {"body": "words"},
}

const (
	heldByKey   = "a foreign key holds the item, and only this test drops it"
	ownQuestion = "it is the person's own question and copies no item; the server checks only the form of the key"
	storedFirst = "each writer stores the item first, in the same transaction"
)

var linksWithTheirOwnRule = []string{"block_refs", "graph_tuples", "refs", "workflow_tuples"}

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
	excused := func(source *unstoredSource, reason string) *unstoredSource {
		source.reason = reason
		return source
	}

	event := func(name string, values columnValues, source string) *unstoredSource {
		return add("events", name, with(columnValues{"seq": 5, "payload": columnValues{}}, values), source)
	}
	for _, post := range []struct{ kind, source string }{{"ask", "asks"}, {"comment", "comments"}, {"message", "messages"}} {
		for _, field := range []string{post.kind + "_id", "id"} {
			payload := columnValues{field: unstoredID}
			excused(event(fmt.Sprintf("%s.created with the post as %s", post.kind, field), columnValues{"issue_key": "KXA-1", "type": post.kind + ".created", "payload": payload}, post.source), storedFirst)
			excused(event(fmt.Sprintf("%s.created on no issue with the post as %s", post.kind, field), columnValues{"type": post.kind + ".created", "payload": payload}, post.source), storedFirst)
		}
	}
	excused(event("a reply with the first words of its message", columnValues{"type": "message.answered", "payload": columnValues{"id": unstoredRowID(31), "in_reply_to": unstoredID, "reply_body": "words"}}, "messages"), storedFirst)
	excused(event("child.added", columnValues{"issue_key": "KXA-1", "type": "child.added", "payload": columnValues{"child_key": unstoredIssue}}, "issues"), storedFirst)
	event("child.added without its parent", columnValues{"issue_key": unstoredIssue, "type": "child.added", "payload": columnValues{"child_key": "KXA-1"}}, "issues")
	for _, kind := range []string{"step.recorded", "plan.recorded", "check_in.reminded", milestoneRecordType} {
		excused(event(kind, columnValues{"type": kind, "payload": columnValues{"issue": unstoredIssue}}, "issues"), storedFirst)
	}
	for _, kind := range []string{"result.recorded", "result.retracted"} {
		excused(event(kind, columnValues{"issue_key": "KXA-1", "type": kind, "payload": columnValues{"issue": unstoredIssue}}, "issues"), storedFirst)
	}
	for at, field := range []string{"result_id", "supersedes"} {
		payload := columnValues{"result_id": unstoredRowID(95), "supersedes": unstoredRowID(95)}
		payload[field] = unstoredID
		excused(event("result.superseded with "+[]string{"the later", "the earlier"}[at]+" result", columnValues{"issue_key": "KXA-1", "type": "result.superseded", "payload": payload}, "check_results"), storedFirst)
	}
	excused(event("a document", columnValues{"type": "artifact.updated", "artifact_id": unstoredID}, "artifacts"), heldByKey)
	excused(event("references.published", columnValues{"type": "references.published", "payload": columnValues{"artifact_id": unstoredRowID(2), "version": 7}}, "artifact_versions"), storedFirst)
	event("user_agent_state.updated", columnValues{"type": "user_agent_state.updated", "payload": columnValues{"session_id": unstoredAgent, "login": unstoredLogin}}, "agent_sessions")
	missingMessageDelivery := excused(event("message.delivery without its delivery", columnValues{"type": "message.delivery", "payload": columnValues{"message_id": unstoredRowID(31), "attempt": 9}}, "messages"), storedFirst)
	missingMessageDelivery.source = tableRow{"message_deliveries", columnValues{"message_id": unstoredRowID(31), "attempt": 9, "error": "words", "error_author": agentOf("sb")}}
	missingCommentDelivery := excused(event("comment.delivery without its delivery", columnValues{"issue_key": "KXA-1", "type": "comment.delivery",
		"payload": columnValues{"comment_id": unstoredRowID(11), "attempt": 9, "target": "session:sb"}}, "comments"), storedFirst)
	missingCommentDelivery.source = tableRow{"comment_deliveries", columnValues{"comment_id": unstoredRowID(11), "target": "session:sb", "attempt": 9, "error": "words", "error_author": agentOf("sb")}}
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
	excused(add("messages", "the message that it quotes", columnValues{"body": "words", "in_reply_to": unstoredID, "replies_to_quote": "words", "target": "session:sa"}, "messages"), heldByKey)
	add("messages", "the question that it rewrites", columnValues{"author": columnValues{"kind": "system", "id": "dispatch-reviewer"}, "body": "Ask " + unstoredID + " again, so that", "target": "session:sa"}, "asks")
	for name, values := range map[string]columnValues{
		"the agent of its conversation":              {"direct_session_id": unstoredAgent},
		"its writer, to a known agent":               {"author": agentOf(unstoredAgent), "direct_session_id": "sa"},
		"the agent that a person acts through":       {"author": personThroughAgent(), "direct_session_id": "sa"},
		"the conversation of a known agent's answer": {"author": agentOf("sa"), "direct_session_id": unstoredAgent},
	} {
		add("comments", name, with(columnValues{"body": "words"}, values), "agent_sessions")
	}
	add("comments", "the post that it answers", columnValues{"body": "words", "answers": unstoredID, "direct_session_id": "sa"}, "comments")
	excused(add("comments", "the post that it quotes", columnValues{"body": "words", "answers": unstoredID, "replies_to_quote": "words", "direct_session_id": "sa"}, "comments"), heldByKey)
	add("comments", "the question that it rewrites", columnValues{"author": columnValues{"kind": "system", "id": "dispatch-reviewer"}, "body": "Ask " + unstoredID + " again, so that", "direct_session_id": "sa"}, "asks")
	for table, values := range map[string]columnValues{
		"message_deliveries": {"message_id": unstoredRowID(31), "attempt": 3},
		"comment_deliveries": {"comment_id": unstoredRowID(11), "target": "session:sa", "attempt": 3},
	} {
		add(table, "the author of its error", with(values, columnValues{"error": "words", "error_author": agentOf(unstoredAgent)}), "agent_sessions")
	}
	recipient := columnValues{"id": unstoredID, "issue_key": "KXB-1", "body": "late", "broadcast_id": unstoredRowID(77)}
	broadcast := add("broadcasts", "its messages", columnValues{"id": unstoredRowID(77), "body": "words"}, "messages")
	broadcast.source.values, broadcast.follows = recipient, true
	postedCopy := add("broadcasts", "its comments", columnValues{"id": unstoredRowID(78), "body": "words"}, "comments")
	postedCopy.source.values, postedCopy.follows = columnValues{"id": unstoredID, "direct_session_id": "sb", "body": "late", "broadcast_id": unstoredRowID(78)}, true
	add("broadcasts", "its writer", columnValues{"body": "words", "author": agentOf(unstoredAgent)}, "agent_sessions")

	file := columnValues{"slug": "file", "name": "words", "kind": "file"}
	add("artifacts", "the agent of its conversation", with(file, columnValues{"session_id": unstoredAgent}), "agent_sessions")
	add("artifacts", "its writer in a known agent's conversation", with(file, columnValues{"session_id": "sa", "created_by": agentOf(unstoredAgent)}), "agent_sessions")
	add("artifacts", "the conversation of a known agent's file", with(file, columnValues{"session_id": unstoredAgent, "created_by": agentOf("sa")}), "agent_sessions")
	excused(add("artifacts", "a project", with(file, columnValues{"project_key": "KXC"}), "projects"), heldByKey)
	versioned := add("artifacts", "its newest version", with(file, columnValues{"id": unstoredRowID(79), "slug": "versioned", "session_id": "sa"}), "artifact_versions")
	versioned.source.values, versioned.follows = columnValues{"artifact_id": unstoredRowID(79), "number": 1, "authors": []columnValues{agentOf("sb")}}, true
	knownFile := tableRow{"artifacts", with(file, columnValues{"id": unstoredRowID(61), "session_id": "sa"})}
	unknownFile := tableRow{"artifacts", with(file, columnValues{"id": unstoredRowID(62), "slug": "other", "session_id": unstoredAgent})}
	add("artifact_versions", "its writer in a known agent's conversation", columnValues{"artifact_id": unstoredRowID(61), "number": 1, "authors": []columnValues{agentOf(unstoredAgent)}}, "agent_sessions").before = []tableRow{knownFile}
	add("artifact_versions", "the agent of its conversation", columnValues{"artifact_id": unstoredRowID(62), "number": 1}, "agent_sessions").before = []tableRow{unknownFile}
	add("artifact_reviews", "its writer", columnValues{"artifact_id": unstoredRowID(61), "actor": agentOf(unstoredAgent)}, "agent_sessions").before = []tableRow{knownFile}
	for table, values := range map[string]columnValues{
		"artifact_versions": {"number": 1}, "artifact_reviews": {}, "decision_keeps": {"kept_by": unstoredLogin}, "agreements": {"login": unstoredLogin},
		"user_document_reads": {"login": unstoredLogin}, "definitions": {"person": unstoredLogin},
	} {
		excused(add(table, "a document", with(values, columnValues{"artifact_id": unstoredID}), "artifacts"), heldByKey)
	}
	excused(add("agreements", "a question", columnValues{"ask_id": unstoredID, "login": unstoredLogin}, "asks"), heldByKey)
	add("definitions", "a question", columnValues{"ask_id": unstoredID, "person": unstoredLogin}, "asks")
	add("definitions", "the agent that answered", columnValues{"person": unstoredLogin, "agent_answer": "words", "writer": agentOf(unstoredAgent)}, "agent_sessions")
	add("session_titles", "its agent", columnValues{"session_id": unstoredAgent, "title": "words", "writer_actor": agentOf(unstoredAgent)}, "agent_sessions")

	for _, post := range []struct{ kind, source string }{{"ask", "asks"}, {"comment", "comments"}, {"message", "messages"}} {
		for _, project := range []any{nil, "KXA"} {
			excused(add("user_threads", fmt.Sprintf("a %s, with project %v", post.kind, project), columnValues{"login": unstoredLogin, "kind": post.kind, "thread_id": unstoredID, "project_key": project}, post.source), "the triggers of the three posts run after the insert, and RecordMentions is queued behind it")
		}
	}
	for _, question := range []struct {
		name, source, why string
		values            columnValues
	}{
		{"a definition", "definitions", "RecordDefineUse is the only writer, in the transaction that has stored the definition", columnValues{"source": "define", "text_key": "define:" + unstoredID}},
		{"an event", "events", "nothing writes a row about an event", columnValues{"source": "event", "event_id": 999, "text_key": "words"}},
	} {
		add("word_questions", question.name, question.values, question.source)
		excused(add("word_questions", question.name+", with a project", with(question.values, columnValues{"project": "KXA"}), question.source), question.why)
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
		{"result", unstoredID, "check_results"}, {"component", "KXB/comp9", "components"}, {"handoff", unstoredID, "handoffs"}, {"project", "KXC", "projects"}, {"session", unstoredAgent, "agent_sessions"}, {"lens", unstoredID, "graph_nodes"},
	} {
		suggested := add("write_suggestions", "suggested "+item.kind+" "+item.id, with(suggestion, columnValues{"suggested_kind": item.kind, "suggested_id": item.id}), item.source)
		if item.kind != "session" {
			excused(suggested, "the server stores what its search has just found")
		}
	}
	add("write_suggestions", "the issue of a suggested comment", with(suggestion, columnValues{"suggested_kind": "comment", "suggested_id": unstoredRowID(11), "suggested_issue_key": unstoredIssue}), "issues")

	for _, item := range []struct{ kind, id, source string }{{"issue", unstoredIssue, "issues"}, {"document", unstoredID, "artifacts"}, {"comment", unstoredID, "comments"}, {"ask", unstoredID, "asks"}, {"message", unstoredID, "messages"}} {
		add("search_items", "its "+item.kind, columnValues{"kind": item.kind, "id": item.id}, item.source)
		add("going_request_sources", "its "+item.kind, columnValues{"request_id": unstoredRowID(51), "kind": item.kind, "item_id": item.id}, item.source)
		add("going_events", "the "+item.kind+" that it shows", columnValues{"request_id": unstoredRowID(51), "name": "item", "data": columnValues{"kind": item.kind, "id": item.id}}, item.source)
	}
	add("going_request_sources", "its session", columnValues{"request_id": unstoredRowID(51), "kind": "session", "item_id": unstoredAgent}, "agent_sessions").closedBeforeSource = true
	add("going_request_sources", "its project", columnValues{"request_id": unstoredRowID(51), "kind": "project", "item_id": "KXC"}, "projects").closedBeforeSource = true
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
	excused(add("going_requests", "a project", columnValues{"project": "KXC", "words": "words"}, "projects"), ownQuestion)
	add("going_requests", "its writer", columnValues{"author": agentOf(unstoredAgent), "words": "words"}, "agent_sessions")
	posted := add("going_requests", "its posts", request, "comments")
	posted.source, posted.follows = tableRow{"going_request_posts", columnValues{"request_id": unstoredRowID(78), "comment_id": unstoredRowID(12)}}, true
	sourced := add("going_requests", "its sources", request, "issues")
	sourced.source, sourced.follows = tableRow{"going_request_sources", columnValues{"request_id": unstoredRowID(78), "kind": "issue", "item_id": "KXB-1"}}, true
	run := columnValues{"author_login": unstoredLogin, "words": "words"}
	excused(add("going_runs", "the page's issue", with(run, columnValues{"context": columnValues{"issue": unstoredIssue}}), "issues"), ownQuestion)
	excused(add("going_runs", "the page's issue beside a project", with(run, columnValues{"context": columnValues{"issue": unstoredIssue, "project": "KXA"}}), "issues"), ownQuestion)
	excused(add("going_runs", "the page's project", with(run, columnValues{"context": columnValues{"project": "KXC"}}), "projects"), ownQuestion)
	excused(add("going_runs", "a copied issue", with(run, columnValues{"context": columnValues{"project": "KXA"}, "issues": []string{unstoredIssue}}), "issues"), "no code writes this column")
	add("going_run_events", "its plan", columnValues{"run_id": unstoredRowID(42), "name": "plan", "data": columnValues{"plan": 9}}, "going_plans")
	add("going_plan_rows", "its plan", columnValues{"run_id": unstoredRowID(42), "plan": 9, "row": 1}, "going_plans")
	add("going_plan_landings", "its row", columnValues{"run_id": unstoredRowID(42), "plan": 1, "row": 9}, "going_plan_rows")
	for _, table := range []string{"document_block_texts", "document_indexed_versions"} {
		add(table, "its version", columnValues{"artifact_id": unstoredRowID(2), "version": 7}, "artifact_versions")
	}

	result := columnValues{"check_artifact_id": unstoredRowID(1), "check_block_id": "b1", "verdict": "pass"}
	carried := excused(add("check_results", "the pass that it carries", with(result, columnValues{"issue_key": "KXA-1", "commit_sha": "c2", "carried_from": "c1", "event_seq": 20}), "check_results"), "the server reads the earlier pass before it stores the copy")
	carried.source.values = with(result, columnValues{"id": unstoredID, "issue_key": "KXB-1", "commit_sha": "c1", "event_seq": 10})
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
		{"a written state", "issues", columnValues{"answer": columnValues{"issue": columnValues{"key": unstoredIssue}}}}, {"an admission", "issues", columnValues{"admission_issue": unstoredIssue}},
		{"an issue that a write of the state changed", "issues", columnValues{"answer": columnValues{"changed": []columnValues{{"key": unstoredIssue}}}}},
		{"an answer's issue", "issues", columnValues{"answer": columnValues{"issue": unstoredIssue}}}, {"an answer's project", "projects", columnValues{"answer": columnValues{"project": "KXC"}}},
		{"a report", "workflow_run_reports", columnValues{"receipt": unstoredID}},
	} {
		excused(add("request_keys", "bound to "+bound.name, with(key, columnValues{"recovery": bound.recovery}), bound.source), "the server binds the key after it has stored the item")
	}
	add("request_keys", "bound to a document's version", with(key, columnValues{"recovery": columnValues{"artifact_id": unstoredRowID(2), "version": 7}}), "artifact_versions")
	sentLater := excused(add("request_keys", "bound to a broadcast before its messages", with(key, columnValues{"recovery": columnValues{"broadcast_id": unstoredRowID(77)}}), "messages"),
		"the server binds the key after it has stored the messages; a key that an earlier build bound before them expires within 24 hours")
	sentLater.source.values, sentLater.before = recipient, []tableRow{{"broadcasts", columnValues{"id": unstoredRowID(77), "body": "words"}}}
	for _, source := range []string{"messages", "comments", "asks", "broadcasts", "artifacts", "definitions", "issues", "projects", "check_results", "handoffs", "going_requests", "going_runs"} {
		item := unstoredItems[source]
		named := item["id"]
		if named == nil {
			named = item["key"]
		}
		excused(add("request_keys", "the source "+source, with(key, columnValues{"source_relation": source, "source_id": named}), source), "no code writes these two columns")
	}
	stepped := add("request_keys", "its steps", key, "issues")
	stepped.source, stepped.follows = tableRow{"request_key_steps", columnValues{"login": unstoredLogin, "idempotency_key": "key", "entry": columnValues{"key": "KXB-1"}}}, true
	add("request_key_steps", "its issue", columnValues{"login": unstoredLogin, "idempotency_key": "key", "entry": columnValues{"key": unstoredIssue}}, "issues")

	rows = append(rows, unstoredRelationshipSources()...)

	named := map[string]bool{}
	for _, row := range rows {
		for column, value := range row.row.values {
			named[fmt.Sprint(row.row.table, ".", column, "=", value)] = true
		}
	}
	for _, table := range tables {
		for _, edge := range RowSecurityClasses[table].edges() {
			if slices.ContainsFunc(rows, func(row unstoredSource) bool {
				return row.follows && row.row.table == table && row.source.table == edge.Table
			}) {
				continue
			}
			columns := columnAlone.FindStringSubmatch(edge.On)
			if columns == nil {
				continue
			}
			value, found := unstoredItems[edge.Table][columns[1]]
			if at := fmt.Sprint(table, ".", columns[2], "=", value); found && !named[at] {
				named[at] = true
				source := add(table, columns[2], with(homesOf[table], columnValues{columns[2]: value}), edge.Table)
				switch table + "." + columns[2] {
				case "events.project_key", "going_runs.continues":
					source.reason = heldByKey
				case "user_threads.project_key":
					source.reason = storedFirst
				}
			}
		}
	}
	slices.SortStableFunc(rows, func(a, b unstoredSource) int { return strings.Compare(a.name, b.name) })
	return rows
}

type sourceTrial struct {
	columns map[string][]trialColumn
	made    int
}

type trialColumn struct {
	name, kind string
	primary    bool
}

type trialReading struct {
	complete bool
	keys     string
	found    []int64
}

func (r trialReading) finished() bool {
	return r.complete && !strings.Contains(r.keys, `"`+NobodyTarget+`"`)
}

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
			exists (select from pg_constraint k where k.conrelid = c.oid and k.contype = 'p' and a.attnum = any(k.conkey))
		from pg_class c join pg_attribute a on a.attrelid = c.oid
		where c.relnamespace = 'public'::regnamespace and c.relkind in ('r', 'p') and a.attnum > 0 and not a.attisdropped and a.attgenerated = ''`)
	if err != nil {
		t.Fatal(err)
	}
	var table string
	var column trialColumn
	if _, err := pgx.ForEachRow(rows, []any{&table, &column.name, &column.kind, &column.primary}, func() error {
		trial.columns[table] = append(trial.columns[table], column)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return trial
}

func (s *sourceTrial) store(ctx context.Context, db pgx.Tx, row tableRow) (string, error) {
	values, key := maps.Clone(row.values), []string{}
	for _, column := range s.columns[row.table] {
		if column.primary {
			key = append(key, column.name)
		}
		if _, given := values[column.name]; given {
			continue
		}
		if column.primary {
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

func (s *sourceTrial) read(ctx context.Context, db pgx.Tx, table, row string) (trialReading, error) {
	class := RowSecurityClasses[table]
	complete := sourceRuleKeyCheck(class)
	if !class.SourceRule || class.Class != RowSecurityServer {
		metadata, err := RowSecurityMetadataFor(RowSecurityClasses, table)
		if err != nil {
			return trialReading{}, err
		}
		complete = metadata.Complete
	}
	var counts []string
	for _, edge := range class.edges() {
		counts = append(counts, "(select count(*) from public."+edge.Table+" p where "+edge.On+")")
	}
	var reading trialReading
	err := db.QueryRow(ctx, `select (`+complete+`) is true,
		(select jsonb_object_agg(held.key, held.value) from jsonb_each(to_jsonb(t)) held where held.key = any($2))::text, array[`+strings.Join(counts, ", ")+`]::bigint[]
		from public.`+pgx.Identifier{table}.Sanitize()+` t where to_jsonb(t) @> $1::jsonb`,
		row, []string{class.KeyColumn(), class.OwnerColumn(), class.PartiesColumn(), class.TargetColumn(), "target_owner_required", "target_parties"}).Scan(&reading.complete, &reading.keys, &reading.found)
	if err != nil {
		return trialReading{}, fmt.Errorf("read %s: %w", table, err)
	}
	return reading, nil
}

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
			if trial.settleClaims {
				if _, err := tx.Exec(ctx, `
					alter table pull_request_heads enable trigger pull_request_heads_item_claims_insert;
					alter table delivery_pull_requests enable trigger delivery_pull_requests_item_claims_insert;
					alter table issues enable trigger issues_item_claims_insert`); err != nil {
					return err
				}
			}
			store := func(row tableRow) (string, error) {
				var identity string
				if trial.settleClaims && row.table == "pull_request_items" {
					encoded, err := json.Marshal(row.values)
					if err != nil {
						return "", err
					}
					identity = string(encoded)
				} else {
					var err error
					identity, err = s.store(ctx, tx, row)
					if err != nil {
						return "", err
					}
				}
				if trial.settleClaims {
					if _, err := tx.Exec(ctx, `select public.settle_pull_request_item_claim_marks($1, $2)`, unstoredRepository, unstoredPullRequestNumber); err != nil {
						return "", err
					}
				}
				return identity, nil
			}
			for _, row := range trial.before {
				if _, err := store(row); err != nil {
					return err
				}
			}
			if _, err := tx.Exec(ctx, `insert into key_fills (table_name, started_at) select unnest($1::text[]), now()`, begun); err != nil {
				return err
			}
			if sourceFirst {
				if _, err := store(trial.source); err != nil {
					return err
				}
			}
			row, err := store(trial.row)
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
			if _, err := store(trial.source); err != nil {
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

const missingSourceParts = 4

func TestARowWithoutItsSourceIsNotFinished1(t *testing.T) {
	t.Parallel()
	requireRowsWithoutTheirSource(t, 0)
}

func TestARowWithoutItsSourceIsNotFinished2(t *testing.T) {
	t.Parallel()
	requireRowsWithoutTheirSource(t, 1)
}

func TestARowWithoutItsSourceIsNotFinished3(t *testing.T) {
	t.Parallel()
	requireRowsWithoutTheirSource(t, 2)
}

func TestARowWithoutItsSourceIsNotFinished4(t *testing.T) {
	t.Parallel()
	requireRowsWithoutTheirSource(t, 3)
}

// requireRowsWithoutTheirSource stores a row for each source that a stamp reads, before that source is stored. The
// row waits, is closed, or gets the right keys once the source comes; else the case says why no writer stores it so.
// After the fill of a table has begun, a row of an agent that is not stored is finished: by then each agent is stored
// before its first row. A source that names a stored session without a project is closed. A new edge of a class is red
// here until it has a row. Each stamped table belongs to one of the missingSourceParts parts, and the first part also has
// what belongs to no table.
func requireRowsWithoutTheirSource(t *testing.T, part int) {
	t.Helper()
	database := openTestStore(t)
	changeRow(t, database, `delete from key_fills`)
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

	found := map[string]bool{}
	for _, source := range unstoredSources(stamped) {
		place := slices.Index(stamped, source.row.table)
		if place < 0 && part == 0 {
			t.Errorf("%s: the table has no stamp", source.name)
		}
		if place < 0 || place%missingSourceParts != part {
			continue
		}
		reasonUsed := false
		for _, begun := range [][]string{{}, stamped} {
			got, err := trial.judge(t.Context(), database, source, begun)
			if err != nil {
				t.Errorf("%s: %v", source.name, err)
				continue
			}
			if source.closedBeforeSource && !strings.Contains(got.first.keys, `"`+NobodyTarget+`"`) {
				t.Errorf("%s: missing source has keys %s; want the closed mark (fill begun: %t)", source.name, got.first.keys, len(begun) != 0)
			}
			for at, edge := range RowSecurityClasses[source.row.table].edges() {
				if got.wanted.found[at] > got.first.found[at] {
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
			case source.reason != "":
				reasonUsed = true
			default:
				t.Errorf("%s: finished without it as %s, and as %s once it is stored; want %s (fill begun: %t)", source.name, got.first.keys, got.later.keys, got.wanted.keys, len(begun) != 0)
			}
		}
		if source.reason != "" && !reasonUsed {
			t.Errorf("%s needs no reason for a finished row", source.name)
		}
	}
	if part == 0 {
		requireUnplacedSessionCloses(t, database, trial, stamped)
	}
	for place, table := range stamped {
		if place%missingSourceParts != part {
			continue
		}
		for _, edge := range RowSecurityClasses[table].edges() {
			if name := table + ": " + edge.Table + " by " + edge.On; !found[name] {
				found[name] = true
				t.Errorf("no row has this source missing: %s", name)
			}
		}
	}
}

func requireUnplacedSessionCloses(t *testing.T, database *Store, trial *sourceTrial, stamped []string) {
	t.Helper()
	for _, started := range []bool{false, true} {
		tx, err := database.Pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(t.Context())
		begun := []string{}
		if started {
			begun = stamped
		}
		if _, err := tx.Exec(t.Context(), `insert into key_fills (table_name, started_at) select unnest($1::text[]), now()`, begun); err != nil {
			t.Fatal(err)
		}
		if _, err := trial.store(t.Context(), tx, tableRow{"agent_sessions", columnValues{"id": "s-unplaced"}}); err != nil {
			t.Fatal(err)
		}
		row, err := trial.store(t.Context(), tx, tableRow{"going_request_sources", columnValues{"request_id": unstoredRowID(51), "kind": "session", "item_id": "s-unplaced"}})
		if err != nil {
			t.Fatal(err)
		}
		got, err := trial.read(t.Context(), tx, "going_request_sources", row)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(got.keys, `"`+NobodyTarget+`"`) {
			t.Errorf("a source that names a session without a project has the keys %s; want the closed mark (fill begun: %t)", got.keys, started)
		}
		if err := tx.Rollback(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
}
