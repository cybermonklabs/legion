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
		{"document", document, "dismissed", "dismissed is a member of thread and message marks alone", version, false},
		{"document", document, "pinned", "pinned is a member of issue and agent marks alone", version, true},
		{"issue", issue, "read_version", "read_version is a member of document marks alone", pin, 1},
	} {
		fields := maps.Clone(sent.takes)
		fields["a_newer_page"], fields[sent.member] = true, sent.value
		for _, route := range []string{"one mark", "a list"} {
			apitest.ExpectRefusal(t, route+" of a "+sent.kind+" with "+sent.member, send(route, sent.kind, sent.id, fields), http.StatusBadRequest, "INVALID_QUERY",
				"the "+sent.kind+" mark on "+sent.id+": "+sent.text)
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
			seenMark("document", document, map[string]any{"read_version": 1}),
		}})
	}
	apitest.RequireTaken(t, "three marks by a member of the private project", send(hidden), http.StatusOK)
	rig.revoke(t)
	for _, table := range []string{"user_issue_state", "user_document_reads"} {
		apitest.SeedExec(t, rig.database, "forget the reader's marks", `delete from `+table+` where login = $1`, seenReader)
	}
	before, missing := rig.storedMarks(t), uuid.NewString()
	refused, absent := send(hidden), send(missing)
	apitest.ExpectRefusal(t, "three marks with one on a hidden thread", refused, http.StatusNotFound, "THREAD_NOT_FOUND", hidden)
	for _, difference := range apitest.AnswerDifferences(refused, absent, strings.NewReplacer(missing, hidden)) {
		t.Errorf("a hidden thread among three marks against a missing one: %s", difference)
	}
	if after := rig.storedMarks(t); !maps.Equal(after, before) {
		t.Errorf("the refused lists changed the reader's rows from %v to %v", before, after)
	}
}
