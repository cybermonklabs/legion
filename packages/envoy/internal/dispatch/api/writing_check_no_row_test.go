package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// replyTarget is one delivery reply mount, with how a test delivers a new attempt to checkWriter.
type replyTarget struct {
	route, target string
	deliver       func(attempt int)
}

// replyTargets are the four delivery reply mounts, each on a text of its own.
func (rig *writingCheckRig) replyTargets() []replyTarget {
	f := rig.fixture
	return []replyTarget{
		{"POST /api/v1/comments/{id}/reply", "/api/v1/comments/" + f.comment + "/reply", func(attempt int) { rig.deliverComment(f.comment, checkWriter, attempt) }},
		{"POST /api/v1/messages/{id}/reply", "/api/v1/messages/" + f.message + "/reply", func(attempt int) { rig.deliverMessage(f.message, checkWriter, attempt) }},
		{"POST /api/v2/comments/{id}/replies", "/api/v2/comments/" + f.commentV2 + "/replies", func(attempt int) { rig.deliverComment(f.commentV2, checkWriter, attempt) }},
		{"POST /api/v2/messages/{id}/replies", "/api/v2/messages/" + f.messageV2 + "/replies", func(attempt int) { rig.deliverMessage(f.messageV2, checkWriter, attempt) }},
	}
}

// TestTheWritingCheckRecordsNoRowForAReplyThatWritesNothing: a reply mount answers 2xx for a call
// that writes nothing - a reply to an attempt already answered, which is its replay, an error
// report on such an attempt, and an error report repeated on an attempt already failed - and such a
// call records no row, while the reply and the report it repeats record one each.
func TestTheWritingCheckRecordsNoRowForAReplyThatWritesNothing(t *testing.T) {
	t.Parallel()
	rig := newWritingCheckRig(t)
	for _, target := range rig.replyTargets() {
		target.deliver(2)
		for _, call := range []struct {
			what   string
			body   map[string]any
			status int
			rows   int
		}{
			{"a reply to attempt 1", map[string]any{"body": badProse, "attempt": 1}, http.StatusCreated, 1},
			{"the reply's replay", map[string]any{"body": badProse, "attempt": 1}, http.StatusOK, 0},
			{"an error report on the answered attempt 1", map[string]any{"error": badProse, "attempt": 1}, http.StatusOK, 0},
			{"an error report on attempt 2", map[string]any{"error": badProse, "attempt": 2}, http.StatusOK, 1},
			{"the error report repeated", map[string]any{"error": badProse, "attempt": 2}, http.StatusOK, 0},
		} {
			rig.clearEvents()
			if response := rig.asSession(http.MethodPost, target.target, call.body); response.Code != call.status {
				t.Fatalf("%s on %s: %d %s, want %d", call.what, target.route, response.Code, response.Body.String(), call.status)
			}
			rig.wantRows(call.what+" on "+target.route, call.rows)
		}
	}
}

// TestTheWritingCheckRecordsNoRowForADocumentCallThatWritesNothing: a call a route answers 2xx
// having written none of the words the check read records no row, while the write beside it that
// does write them records one: an edit batch that leaves the document as it was, on each edit
// route; an approval request that keeps the open request's summary, and one on a document already
// approved at its version; a comment body PUT of the body the comment holds; a result's
// retraction of a result already retracted by the same words; and an ask's state PUT that repeats
// the answer, the resolution or the decline the ask holds.
func TestTheWritingCheckRecordsNoRowForADocumentCallThatWritesNothing(t *testing.T) {
	t.Parallel()
	rig := newWritingCheckRig(t)
	f := rig.fixture
	// write sends request and holds the call to its status and to the rows it recorded.
	write := func(what string, request writingCheckRequest, status, rows int) {
		t.Helper()
		rig.clearEvents()
		if response := rig.send(request); response.Code != status {
			t.Fatalf("%s: %d %s, want %d", what, response.Code, response.Body.String(), status)
		}
		rig.wantRows(what, rows)
	}
	session := func(method, target string, body map[string]any) writingCheckRequest {
		return rig.sessionWrite(checkWriter, method, target, body)
	}
	replace := func(find, with string) map[string]any {
		return map[string]any{"ops": []map[string]any{{"op": "replace", "find": find, "with": with}}}
	}
	for _, target := range []string{
		"/api/v1/artifacts/" + f.editOneID + "/edits",
		"/api/v1/issues/" + f.issue + "/artifacts/" + f.editTwoSlug + "/edits",
		"/api/v1/projects/WCK/artifacts/" + f.projectDocSlug + "/edits",
		"/api/v2/artifacts/" + f.editThreeID + "/edits",
	} {
		write("an edit that changes the document on "+target, session(http.MethodPost, target, replace("Seed paragraph here.", badProse)), http.StatusOK, 1)
		write("an edit that leaves it as it was on "+target, session(http.MethodPost, target, replace(badProse, badProse)), http.StatusOK, 0)
	}

	approvals := "/api/v1/artifacts/" + f.notesID + "/approval-requests"
	write("an approval request that opens one", session(http.MethodPost, approvals, map[string]any{"summary": badProse}), http.StatusCreated, 1)
	rig.clearEvents()
	if response := rig.asSession(http.MethodPost, approvals, map[string]any{"summary": badProse}); response.Code < 200 || response.Code >= 300 {
		t.Fatalf("an approval request that keeps the open one's summary: %d %s, want it taken", response.Code, response.Body.String())
	}
	rig.wantRows("an approval request that keeps the open one's summary", 0)
	// Simulate an older stored question whose summary still holds CRLF. The normalized retry
	// must leave both the question and the writing-check log untouched.
	var approvalID, question string
	if err := rig.database.Pool.QueryRow(t.Context(), `
		select a.id::text, a.question from asks a
		where a.kind = 'approval' and a.state = 'open' and `+docs.ApprovalDocumentsJSONPath+` ? $1
	`, f.notesID).Scan(&approvalID, &question); err != nil {
		t.Fatal(err)
	}
	question += "\r\nThe disk is full."
	if _, err := rig.database.Pool.Exec(t.Context(), `update asks set question = $2 where id = $1`, approvalID, question); err != nil {
		t.Fatal(err)
	}
	askEventCount := func() int {
		t.Helper()
		var count int
		if err := rig.database.Pool.QueryRow(t.Context(), `
			select count(*) from events where type like 'ask.%' and payload->>'id' = $1
		`, approvalID).Scan(&count); err != nil {
			t.Fatal(err)
		}
		return count
	}
	beforeRetry := askEventCount()
	write("a CRLF-equivalent approval renewal", session(http.MethodPost, approvals, map[string]any{"summary": badProse + "\nThe disk is full."}), http.StatusOK, 0)
	var afterQuestion string
	if err := rig.database.Pool.QueryRow(t.Context(), `select question from asks where id = $1`, approvalID).Scan(&afterQuestion); err != nil {
		t.Fatal(err)
	}
	if afterQuestion != question || askEventCount() != beforeRetry {
		t.Fatal("the CRLF-equivalent renewal changed the stored question or appended an event")
	}
	reviewDocument(t, rig.handler, f.notesID, "alice", "approved", "")
	write("an approval request on the document approved at its version", session(http.MethodPost, approvals, map[string]any{"summary": badProse}), http.StatusOK, 0)

	write("a comment body PUT of a new body", rig.commentBodyPut(f.commentBody, badProse), http.StatusOK, 1)
	write("a comment body PUT of the body the comment holds", rig.commentBodyPut(f.commentBody, badProse), http.StatusOK, 0)

	retract := session(http.MethodPut, "/api/v2/results/"+f.resultV2+"/state", map[string]any{"state": "retracted", "reason": badProse})
	write("a result's retraction", retract, http.StatusOK, 1)
	write("the same retraction of the result retracted already", retract, http.StatusOK, 0)

	// alice's token acting for checkWriter answers and declines, as both need a person's
	// credential, and checkWriter resolves, so each repeat is by the writer the ask records.
	state := "/api/v2/asks/%s/state"
	answer := rig.tokenWrite(checkWriter, http.MethodPut, fmt.Sprintf(state, f.askStateV2),
		map[string]any{"state": "answered", "text": badProse, "expected_edited_at": nil})
	write("an ask's answer", answer, http.StatusOK, 1)
	write("the same answer of the ask answered already", answer, http.StatusOK, 0)
	resolve := session(http.MethodPut, fmt.Sprintf(state, f.askResolve), map[string]any{"state": "resolved", "reason": badProse})
	write("an ask's resolution", resolve, http.StatusOK, 1)
	write("the same resolution of the ask resolved already", resolve, http.StatusOK, 0)
	decline := rig.tokenWrite(checkWriter, http.MethodPut, fmt.Sprintf(state, f.askDecline), map[string]any{"state": "declined", "reason": badProse})
	write("an ask's decline", decline, http.StatusOK, 1)
	write("the same decline of the ask declined already", decline, http.StatusOK, 0)
}

// TestTheWritingCheckRecordsNoRowForAnExternalIssueRaceItLoses: a create naming a GitHub issue that
// another write links first, after the create's own read of the link and before its insert, is
// answered 200 with the issue that holds the link and stores none of its words, so it records no
// row, while an external create that stores its words records one. The other write's link is held
// uncommitted while the create reads, so the read does not see it and the create's insert waits on
// it; its commit is the race.
func TestTheWritingCheckRecordsNoRowForAnExternalIssueRaceItLoses(t *testing.T) {
	t.Parallel()
	rig := newWritingCheckRig(t)
	for _, version := range []string{"/api/v1", "/api/v2"} {
		t.Run(version, func(t *testing.T) {
			rig.t = t
			rig.clearEvents()
			control := rig.asSession(http.MethodPost, version+"/issues", map[string]any{
				"project": "WCK", "external": "owner/control#" + version[len(version)-1:], "title": badProse,
			})
			if control.Code != http.StatusCreated {
				t.Fatalf("create an external issue: %d %s", control.Code, control.Body.String())
			}
			rig.wantRows("an external create that stores its words", 1)

			ctx := context.Background()
			other, err := rig.database.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer other.Rollback(context.Background())
			external := "owner/raced#" + version[len(version)-1:]
			repo, number, err := externalRef(external)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := other.Exec(ctx, `
				insert into issue_external_links (issue_key, url, kind) values ($1, $2, 'github_issue')
			`, rig.fixture.issue, externalURL(repo, number)); err != nil {
				t.Fatal(err)
			}
			rig.clearEvents()
			answered := make(chan *httptest.ResponseRecorder, 1)
			request := rig.sessionWrite(checkWriter, http.MethodPost, version+"/issues", map[string]any{
				"project": "WCK", "external": external, "title": badProse,
			})
			go func() { answered <- rig.send(request) }()
			waitForLockWait(t, rig.database, "%insert into issue_external_links%", answered)
			if err := other.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			response := awaitResponse(t, answered)
			if response.Code != http.StatusOK {
				t.Fatalf("the losing external create: %d %s", response.Code, response.Body.String())
			}
			if got := decodeBody[model.Issue](t, response); got.Key != rig.fixture.issue || got.Title == badProse {
				t.Fatalf("the losing external create answered %+v, want the existing issue without its new words", got)
			}
			rig.wantRows("an external create that lost the unique-index race", 0)
		})
	}
}

// TestAKeyedWriteWithNoProseSendsNoStatementOnTheCheckTable: the keyed commit step sends the
// writing check's rows only when the write has some, because their insert takes
// writing_check_events' lock whatever it inserts. A keyed write that carries no prose (an issue's
// priority) runs no statement that names that table, while a keyed comment still commits its row
// in the statement that marks its key.
func TestAKeyedWriteWithNoProseSendsNoStatementOnTheCheckTable(t *testing.T) {
	t.Parallel()
	statements := &backendStatements{}
	rig := newWritingCheckRig(t, statements)
	// send makes one keyed write and answers the marking statements and the statements naming
	// writing_check_events that it ran.
	send := func(what string, request writingCheckRequest, status int) (marks, checkTable []string) {
		t.Helper()
		before := len(statements.statements())
		if response := rig.send(request, contracts.IdempotencyKeyHeader, uuid.NewString()); response.Code != status {
			t.Fatalf("%s: %d %s, want %d", what, response.Code, response.Body.String(), status)
		}
		for _, statement := range statements.statements()[before:] {
			if strings.Contains(statement.sql, "update request_keys set committed_at") {
				marks = append(marks, statement.sql)
			}
			if strings.Contains(statement.sql, "writing_check_events") {
				checkTable = append(checkTable, statement.sql)
			}
		}
		if len(marks) == 0 {
			t.Fatalf("%s ran no statement that marks its key committed", what)
		}
		return marks, checkTable
	}

	issue := "/api/v1/issues/" + rig.fixture.issue
	if _, checkTable := send("a keyed priority change",
		rig.sessionWrite(checkWriter, http.MethodPatch, issue, map[string]any{"priority": 1}), http.StatusOK); len(checkTable) != 0 {
		t.Errorf("a keyed priority change ran %d statements naming writing_check_events, want none: %q", len(checkTable), checkTable)
	}
	rig.wantRows("a keyed priority change", 0)

	marks, _ := send("a keyed comment",
		rig.sessionWrite(checkWriter, http.MethodPost, issue+"/comments", map[string]any{"body": badProse}), http.StatusCreated)
	if !slices.ContainsFunc(marks, func(sql string) bool { return strings.Contains(sql, "insert into writing_check_events") }) {
		t.Errorf("none of a keyed comment's %d marking statements inserts its row", len(marks))
	}
	rig.wantRows("a keyed comment", 1)
}
