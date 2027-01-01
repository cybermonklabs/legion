//go:build testhooks

package access_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/listenerwire"
)

// TestAWriterReadsItsRefusedSendToALegionRoleAsFailed has an outsider mention in a comment, and write a message to, the reviewer of
// HIDDEN-1, a Legion role of the private project that the outsider does not see, which a hidden agent holds, and the reviewer of
// NOSUCH-1, a role of a project that nobody made and nobody holds. Dispatch refuses the first before it asks who holds the role, and
// the listener answers the second that nobody holds it. After both are settled, the outsider and an agent of the outsider read each
// attempt as failed with the listener's no-holder text, and not as kept for the role: in the answer to the write sent again under its
// key, in each read of the two posts, and in the failed mention of the comment's node in the issue's conversation tree. The two roles
// read alike, byte for byte but for names, ids and times, in each of those answers. Control: a restricted member, another person who
// reads neither project, reads each attempt as kept for the role, with no reason, and no failed mention in the tree.
func TestAWriterReadsItsRefusedSendToALegionRoleAsFailed(t *testing.T) {
	t.Parallel()
	w := newRecipientWorld(t)
	const hiddenRole, noneRole = "legion-hidden-hidden-1-reviewer", "legion-nosuch-nosuch-1-reviewer"
	w.roles.Hold(hiddenRole, agentOfHidden)
	writer, writersAgent := personReader(t, apitest.SightOutsider), sessionReader(t, w.SightFixture, uuid.NewString(), w.Seen.Key)
	other := personReader(t, apitest.SightRestricted)
	unnamed := func(session any) bool { return session == nil || session == "" }

	type sent struct {
		issue, comment, message string
		recipients              map[string]model.WriteRecipients
	}
	send := func(role string) sent {
		t.Helper()
		key := apitest.CreatedIssue(t, "file an issue of its own", w.Rig.AsPerson(t, http.MethodPost, "/api/v1/issues",
			map[string]any{"project": w.Seen.Key, "title": "Who takes this?", "force": true})).Key
		onIssue := "/api/v1/issues/" + key
		mention := map[string]any{"body": "A word to who holds it.", "mentions": []map[string]any{{"target": "role:" + role}}, "delivery": "btw"}
		note := map[string]any{"body": "A word to who holds it.", "target": "role:" + role, "delivery": "btw"}
		ofMention, ofNote := uuid.NewString(), uuid.NewString()
		write := func(what, path, requestKey string, body map[string]any) *httptest.ResponseRecorder {
			t.Helper()
			response := apitest.KeyedRequest(t, w.Rig.Handler, http.MethodPost, path, body, apitest.SightOutsider, requestKey)
			apitest.RequireTaken(t, what+" to "+role, response, http.StatusCreated)
			return response
		}
		id := func(response *httptest.ResponseRecorder) string {
			return apitest.DecodeBody[struct {
				ID string `json:"id"`
			}](t, response).ID
		}
		posted := sent{issue: key}
		posted.comment = id(write("a comment", onIssue+"/comments", ofMention, mention))
		posted.message = id(write("a message", onIssue+"/messages", ofNote, note))
		testserver.RelaySeededIntents(t, w.Rig.Served, w.Rig.Database, posted.comment, posted.message)
		apitest.SeedExec(t, w.Rig.Database, "place the comment in the issue's conversation", `insert into graph_tuples
			(from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
			values ($1, $2, 'part_of', $3, $4, statement_timestamp(), $5::jsonb, 0, true)`,
			graphstore.KindComment, posted.comment, graphstore.KindIssue, key, `{"kind":"session","id":"conversation-agent"}`)
		testserver.SettleServed(t, w.Rig.Served)
		posted.recipients = map[string]model.WriteRecipients{
			"the comment sent again": recipientsOf(t, write("the comment again", onIssue+"/comments", ofMention, mention)),
			"the message sent again": recipientsOf(t, write("the message again", onIssue+"/messages", ofNote, note)),
		}
		return posted
	}
	reads := func(reader eventReader, posted sent) map[string]string {
		t.Helper()
		told := map[string]string{}
		for _, base := range []string{"/api/v1", "/api/v2"} {
			for name, path := range map[string]string{
				"the comment": "/comments/" + posted.comment, "the message": "/messages/" + posted.message,
				"the issue's comments": "/issues/" + posted.issue + "/comments", "the issue's messages": "/issues/" + posted.issue + "/messages",
			} {
				response := readEventList(t, w.SightFixture, base+path, reader)
				apitest.RequireTaken(t, "GET "+base+path+" as "+reader.name, response, http.StatusOK)
				told["GET "+base+" "+name] = response.Body.String()
			}
		}
		return told
	}
	tree := func(reader eventReader, posted sent) string {
		t.Helper()
		path := "/api/v2/issues/" + posted.issue + "/tree?view=conversation"
		response := readEventList(t, w.SightFixture, path, reader)
		apitest.RequireTaken(t, "GET "+path+" as "+reader.name, response, http.StatusOK)
		return response.Body.String()
	}

	told := map[string]map[string]string{}
	for _, role := range []string{hiddenRole, noneRole} {
		posted := send(role)
		target, refused := "role:"+role, listenerwire.NoRoleHolderError(role)
		for what, recipients := range posted.recipients {
			var attempts []model.WriteRecipientAttempt
			for _, item := range recipients.Items {
				if item.Kind == "role" && item.ID == role {
					attempts = append(attempts, item.Attempts...)
				}
			}
			if len(attempts) != 1 || attempts[0].State != model.DeliveryStateFailed || attempts[0].Kept || attempts[0].SessionID != nil {
				t.Errorf("%s to %s names the role's attempts %s, want one failed, not kept, with no session", what, target, asJSON(t, recipients))
			}
		}
		for _, reader := range []eventReader{writer, writersAgent} {
			for what, body := range reads(reader, posted) {
				attempts := answeredRoleAttempts(t, body, target)
				failed := len(attempts) > 0
				for _, attempt := range attempts {
					failed = failed && attempt["state"] == model.DeliveryStateFailed && attempt["error"] == refused && unnamed(attempt["session_id"])
				}
				if !failed {
					t.Errorf("%s as %s holds the attempts %v to %s, want each failed with %q and no session", what, reader.name, attempts, target, refused)
				}
			}
		}
		for what, body := range reads(other, posted) {
			attempts := answeredRoleAttempts(t, body, target)
			kept := len(attempts) > 0
			for _, attempt := range attempts {
				kept = kept && attempt["state"] == model.DeliveryStateQueued && attempt["error"] == nil && attempt["resolve_error"] == nil
			}
			if !kept || strings.Contains(body, refused) {
				t.Errorf("%s as %s holds the attempts %v to %s, want each kept for the role with no reason", what, other.name, attempts, target)
			}
		}
		ownTree, othersTree := tree(writer, posted), tree(other, posted)
		if !strings.Contains(ownTree, posted.comment) || !strings.Contains(othersTree, posted.comment) {
			t.Errorf("the conversation tree of %s lists the comment to %s to its writer: %t, and to %s: %t; want it to both",
				posted.issue, target, strings.Contains(ownTree, posted.comment), other.name, strings.Contains(othersTree, posted.comment))
		}
		if !strings.Contains(ownTree, refused) || strings.Contains(othersTree, refused) {
			t.Errorf("the conversation tree of %s names the failed mention of %s to its writer: %t, and to %s: %t; want it to the writer alone",
				posted.issue, target, strings.Contains(ownTree, refused), other.name, strings.Contains(othersTree, refused))
		}

		names := strings.NewReplacer(role, "the-role", posted.issue, "the-issue")
		alike := func(text string) string {
			return ownNumber.ReplaceAllString(ownOfEachAnswer.ReplaceAllString(rowID.ReplaceAllString(names.Replace(text), "an-id"), "..."), "a-number")
		}
		told[role] = map[string]string{"GET the conversation tree": alike(ownTree)}
		for what, body := range reads(writer, posted) {
			told[role][what] = alike(body)
		}
		for what, recipients := range posted.recipients {
			told[role][what] = alike(asJSON(t, recipients))
		}
	}
	for what, got := range told[hiddenRole] {
		if want := told[noneRole][what]; got != want {
			t.Errorf("the outsider reads %s to the role of the private project as\n%s\nwant what it reads to the role of a project that nobody made:\n%s", what, got, want)
		}
	}
}

// answeredRoleAttempts walks an answer and gives each delivery in it to target: each object with an attempt number whose target, or
// the target of the message that holds it, is target.
func answeredRoleAttempts(t *testing.T, body, target string) []map[string]any {
	t.Helper()
	var answer any
	if err := json.Unmarshal([]byte(body), &answer); err != nil {
		t.Fatalf("decode the answer %s: %v", body, err)
	}
	var found []map[string]any
	var walk func(any, any)
	walk = func(value, held any) {
		switch value := value.(type) {
		case map[string]any:
			if own, named := value["target"]; named {
				held = own
			}
			if _, numbered := value["attempt"].(float64); numbered && held == target {
				found = append(found, value)
			}
			for _, member := range value {
				walk(member, held)
			}
		case []any:
			for _, member := range value {
				walk(member, held)
			}
		}
	}
	walk(answer, nil)
	return found
}
