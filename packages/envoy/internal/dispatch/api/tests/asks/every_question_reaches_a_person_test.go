//go:build testhooks

package asks_test

import (
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/inbox"
)

func TestEveryQuestionReachesAPerson(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	held := apitest.CreateInteractionIssue(t, handler, "REACH", "An issue bob holds", "Context\n")
	if moved := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+held.Key,
		map[string]any{"assignee": "bob"}, "alice"); moved.Code != http.StatusOK {
		t.Fatalf("assign %s to bob: status=%d body=%s", held.Key, moved.Code, moved.Body.String())
	}
	loose := apitest.SpecIssue(t, handler, "REACH", "An issue nobody holds", "Context\n")
	document := testserver.CreateProjectDocument(t, handler, "REACH", "Design notes", "# Design notes\n")

	owners := []struct {
		name     string
		person   string
		issueKey string
		document string
		block    string
	}{
		{"an issue bob holds", "bob", held.Key, held.PrimaryArtifactID, "chain-held"},
		{"an issue nobody holds", "alice", loose.Key, loose.PrimaryArtifactID, "chain-loose"},
		{"a project document", "alice", "", document.ID, "chain-document"},
	}

	type question struct {
		id     string
		opened string
		owner  string
		person string
	}
	var questions []question
	open := func(owner int, id, opened string) {
		questions = append(questions, question{
			id: id, opened: opened, owner: owners[owner].name, person: owners[owner].person,
		})
	}

	for index, owner := range owners {
		if owner.issueKey != "" {
			open(index, apitest.CreateSnoozeAsk(t, handler, "/api/v2/issues/"+owner.issueKey+"/asks",
				"A question on "+owner.name), "POST /api/v2/issues/{key}/asks")
		} else {
			open(index, apitest.CreateSnoozeAsk(t, handler, "/api/v2/artifacts/"+owner.document+"/asks",
				"A question on "+owner.name), "POST /api/v2/artifacts/{id}/asks")
		}
		blockQuestion := "Which chain reaches a person on " + owner.name + "?"
		written := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+owner.document+"/edits", map[string]any{
			"actor": apitest.SessionActor(),
			"ops": []map[string]string{{
				"op": "insert", "after": "end",
				"markdown": ":::ask{#" + owner.block + " urgency=\"med\" multiple=\"false\"}\n" + blockQuestion + "\n:::\n",
			}},
		})
		if written.Code != http.StatusOK {
			t.Fatalf("write the %q ask block: status=%d body=%s", owner.block, written.Code, written.Body.String())
		}
		apitest.AwaitIndexedAskBlock(t, handler, owner.document, owner.block, blockQuestion)
		open(index, testserver.BlockAskOf(t, handler, owner.document, owner.block), "a `:::ask` block of a document write")
	}
	for index, owner := range owners {
		open(index, apitest.RequestApproval(t, handler, owner.document).ID,
			"POST /api/v1/artifacts/{id}/approval-requests")
	}

	rows := map[string]inbox.InboxAskForTest{}
	for _, row := range testserver.InboxFor(t, handler, "alice", "") {
		rows[row.ID] = row
	}
	for _, opened := range questions {
		row, listed := rows[opened.id]
		if !listed {
			t.Fatalf("the Inbox does not list the question %s opened on %s", opened.opened, opened.owner)
		}
		if row.WaitingOnPerson != opened.person {
			t.Fatalf("the question %s opened on %s reaches %q, want %q",
				opened.opened, opened.owner, row.WaitingOnPerson, opened.person)
		}
	}
	if len(questions) != len(rows) {
		t.Fatalf("the Inbox lists %d questions, want the %d these writes opened", len(rows), len(questions))
	}
	if nobodys := testserver.InboxFor(t, handler, "alice", "unassigned"); len(nobodys) != 0 {
		t.Fatalf("?assignee=unassigned holds %d questions, want none: %#v", len(nobodys), nobodys)
	}
}
