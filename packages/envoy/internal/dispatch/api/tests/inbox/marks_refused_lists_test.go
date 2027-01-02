//go:build testhooks

package inbox_test

import (
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

// TestAMarkIsRefusedWithAMemberThatOnlyAnotherKindTakes sends such a member to the list of marks, before a mark that could
// be written, and to the route of one mark, each time beside a member that no kind declares. That one is ignored.
func TestAMarkIsRefusedWithAMemberThatOnlyAnotherKindTakes(t *testing.T) {
	t.Parallel()
	rig := newSeenRig(t)
	issue, document := rig.issue(t, countsPublicProject), rig.document(t, countsPublicProject)
	thread := rig.comments(t, "/api/v1/issues/"+issue+"/comments", "paperlantern", map[string]any{})
	read := map[string]any{"read_through": time.Now().UTC().Format(time.RFC3339Nano)}
	version, pin := map[string]any{"read_version": 1}, map[string]any{"pinned": true}
	send := func(route, kind, id string, fields map[string]any) *httptest.ResponseRecorder {
		t.Helper()
		if route == "one mark" {
			return rig.send(t, http.MethodPatch, "/api/v2/me/marks/"+kind+"/"+id, fields)
		}
		return rig.send(t, http.MethodPatch, "/api/v2/me/marks", map[string]any{"items": []map[string]any{
			seenMark(kind, id, fields), seenMark("agent", seenSessions[countsPublicProject], pin)}})
	}
	before := rig.storedMarks(t)
	for _, sent := range []struct {
		kind, id, member, text string
		takes                  map[string]any
		value                  any
	}{
		{"thread", thread, "agreed", "agreed is a member of answer marks alone", read, true},
		{"thread", thread, "Agreed", "agreed is a member of answer marks alone", read, true},
		{"thread", thread, "agreed", "agreed is a member of answer marks alone", read, nil},
		{"artifact", document, "dismissed", "dismissed is a member of thread and message marks alone", version, false},
		{"artifact", document, "pinned", "pinned is a member of issue and agent marks alone", version, true},
		{"issue", issue, "read_version", "read_version is a member of artifact marks alone", pin, 1},
	} {
		fields := maps.Clone(sent.takes)
		fields["a_newer_page"], fields[sent.member] = true, sent.value
		for _, route := range []string{"one mark", "a list"} {
			t.Run(route+" of a "+sent.kind+" with "+sent.member, func(t *testing.T) {
				apitest.RequireRefused(t, send(route, sent.kind, sent.id, fields), http.StatusBadRequest, "INVALID_INPUT",
					"the "+sent.kind+" mark on "+sent.id+": "+sent.text)
			})
		}
	}
	if after := rig.storedMarks(t); !maps.Equal(after, before) {
		t.Errorf("the refused marks changed the reader's rows from %v to %v", before, after)
	}
	taken := maps.Clone(read)
	taken["a_newer_page"] = true
	for _, route := range []string{"one mark", "a list"} {
		apitest.RequireTaken(t, route+" with a member that no kind declares", send(route, "thread", thread, taken), http.StatusOK)
	}
}

// TestThreeMarksWithOneOnAHiddenThreadWriteNone names, between two marks that could be written, a thread of the private
// project and then one that is not there.
func TestThreeMarksWithOneOnAHiddenThreadWriteNone(t *testing.T) {
	t.Parallel()
	rig := newSeenRig(t)
	issue, document := rig.issue(t, countsPublicProject), rig.document(t, countsPublicProject)
	hidden := rig.comments(t, "/api/v1/issues/"+rig.issue(t, countsPrivateProject)+"/comments", "cobaltlantern", map[string]any{})
	rig.makePrivate(t)
	send := func(thread string) *httptest.ResponseRecorder {
		t.Helper()
		return rig.send(t, http.MethodPatch, "/api/v2/me/marks", map[string]any{"items": []map[string]any{
			seenMark("issue", issue, map[string]any{"pinned": true}),
			seenMark("thread", thread, map[string]any{"read_through": time.Now().UTC().Format(time.RFC3339Nano)}),
			seenMark("artifact", document, map[string]any{"read_version": 1}),
		}})
	}
	apitest.RequireTaken(t, "three marks by a member of the private project", send(hidden), http.StatusOK)
	rig.revoke(t)
	for _, table := range []string{"user_issue_state", "user_document_reads"} {
		apitest.SeedExec(t, rig.database, "forget the reader's marks", `delete from `+table+` where login = $1`, seenReader)
	}
	before, missing := rig.storedMarks(t), uuid.NewString()
	refused, absent := send(hidden), send(missing)
	apitest.RequireRefused(t, refused, http.StatusNotFound, "THREAD_NOT_FOUND", hidden)
	for _, difference := range apitest.AnswerDifferences(refused, absent, strings.NewReplacer(missing, hidden)) {
		t.Errorf("a hidden thread among three marks against a missing one: %s", difference)
	}
	if after := rig.storedMarks(t); !maps.Equal(after, before) {
		t.Errorf("the refused lists changed the reader's rows from %v to %v", before, after)
	}
}

// TestAListNamesATargetThatIsGoneByTheKindAndTheIDThatWereSent names, between two marks that could be written, a target of each
// kind that is not there, its id in capitals where the id is a UUID, and a deleted document in both forms of its id.
func TestAListNamesATargetThatIsGoneByTheKindAndTheIDThatWereSent(t *testing.T) {
	t.Parallel()
	rig := newSeenRig(t)
	issue, document := rig.issue(t, countsPublicProject), rig.document(t, countsPublicProject)
	deleted := testserver.CreateIssueDocument(t, rig.handler, issue, "Plan", "# Plan\n\nStep one.\n").ID
	apitest.MarkDeleted(t, rig.database, deleted, 1)
	version, missing := map[string]any{"read_version": 1}, strings.ToUpper(uuid.NewString())
	before := rig.storedMarks(t)
	for _, gone := range []struct {
		kind, id string
		takes    map[string]any
		status   int
		code     string
		text     string
	}{
		{"issue", countsPublicProject + "-9999", map[string]any{"pinned": true}, http.StatusNotFound, "ISSUE_NOT_FOUND", "no issue " + countsPublicProject + "-9999"},
		{"artifact", missing, version, http.StatusNotFound, "ARTIFACT_NOT_FOUND", "no artifact has the id " + missing},
		{"artifact", "no-id", version, http.StatusNotFound, "ARTIFACT_NOT_FOUND", "no artifact has the id no-id"},
		{"artifact", deleted, version, http.StatusGone, "ARTIFACT_DELETED", "the artifact with the id " + deleted + " was deleted"},
		{"artifact", strings.ToUpper(deleted), version, http.StatusGone, "ARTIFACT_DELETED", "the artifact with the id " + strings.ToUpper(deleted) + " was deleted"},
		{"thread", missing, map[string]any{"read_through": time.Now().UTC().Format(time.RFC3339Nano)}, http.StatusNotFound, "THREAD_NOT_FOUND",
			"no ask, root comment or root message has the id " + missing},
		{"message", missing, map[string]any{"dismissed": false}, http.StatusNotFound, "MESSAGE_NOT_FOUND", "no message has the id " + missing},
		{"ask", missing, map[string]any{"snoozed_until": nil}, http.StatusNotFound, "ASK_NOT_FOUND", "no ask has the id " + missing},
		{"answer", missing, map[string]any{"agreed": true}, http.StatusNotFound, "ANSWER_NOT_FOUND", "no answer has the id " + missing},
	} {
		response := rig.send(t, http.MethodPatch, "/api/v2/me/marks", map[string]any{"items": []map[string]any{
			seenMark("issue", issue, map[string]any{"pinned": true}), seenMark(gone.kind, gone.id, gone.takes), seenMark("artifact", document, version)}})
		if code, text := testserver.RefusalOf(t, response); response.Code != gone.status || code != gone.code || text != gone.text {
			t.Errorf("a list with the %s %s: %d %s %q, want %d %s %q", gone.kind, gone.id, response.Code, code, text, gone.status, gone.code, gone.text)
		}
	}
	if after := rig.storedMarks(t); !maps.Equal(after, before) {
		t.Errorf("the refused lists changed the reader's rows from %v to %v", before, after)
	}
}

// TestAnItemThatNamesNoIDIsRefusedByItsPlaceInTheList leaves the id of one item out, and then sends it empty, between two
// marks that could be written. An agent of the reader gets the same answer: an item with no id names no other session.
func TestAnItemThatNamesNoIDIsRefusedByItsPlaceInTheList(t *testing.T) {
	t.Parallel()
	rig := newSeenRig(t)
	issue, document := rig.issue(t, countsPublicProject), rig.document(t, countsPublicProject)
	before := rig.storedMarks(t)
	for kind, takes := range map[string]map[string]any{
		"issue": {"pinned": true}, "agent": {"pinned": true}, "artifact": {"read_version": 1}, "thread": {"read_through": time.Now().UTC().Format(time.RFC3339Nano)},
		"message": {"dismissed": false}, "ask": {"snoozed_until": nil}, "answer": {"agreed": true},
	} {
		absent := seenMark(kind, "", takes)
		delete(absent, "id")
		for form, item := range map[string]map[string]any{"absent": absent, "empty": seenMark(kind, "", takes)} {
			list := map[string]any{"items": []map[string]any{seenMark("issue", issue, map[string]any{"pinned": true}), item, seenMark("artifact", document, map[string]any{"read_version": 1})}}
			t.Run("a list with the id of the "+kind+" "+form, func(t *testing.T) {
				apitest.RequireRefused(t, rig.send(t, http.MethodPatch, "/api/v2/me/marks", list),
					http.StatusBadRequest, "INVALID_INPUT", "items[1].id is required: the id of the "+kind)
			})
		}
	}
	apitest.RequireRefused(t, rig.agent(t).send(t, http.MethodPatch, "/api/v2/me/marks", map[string]any{"items": []map[string]any{{"kind": "agent", "pinned": true}}}),
		http.StatusBadRequest, "INVALID_INPUT", "items[0].id is required: the id of the agent")
	if after := rig.storedMarks(t); !maps.Equal(after, before) {
		t.Errorf("the refused lists changed the reader's rows from %v to %v", before, after)
	}
}
