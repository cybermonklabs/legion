//go:build testhooks

package conversations_test

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type changedComment struct {
	handler  http.Handler
	database *store.Store
	issue    string
}

func newChangedComment(t *testing.T) changedComment {
	t.Helper()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Register: apptest.RegisterModules})
	return changedComment{handler: handler, database: database,
		issue: apitest.CreateInteractionIssue(t, handler, "TEST", "A comment that is changed", "before").Key}
}

func (f changedComment) comment(t *testing.T, input map[string]any) string {
	t.Helper()
	return apitest.CreateThreadComment(t, f.handler, f.issue, input, "alice").ID
}

func (f changedComment) edit(t *testing.T, id string, body map[string]any, login string) *httptest.ResponseRecorder {
	t.Helper()
	return apitest.DispatchRequest(t, f.handler, http.MethodPatch, "/api/v2/comments/"+id, body, login)
}

// change sends body, and none at all where it is nil.
func (f changedComment) change(t *testing.T, method, version, id, key string, body map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	var sent any
	if body != nil {
		sent = body
	}
	if key == "" {
		return apitest.DispatchRequest(t, f.handler, method, version+"/comments/"+id, sent, "alice")
	}
	return apitest.KeyedRequest(t, f.handler, method, version+"/comments/"+id, sent, "alice", key)
}

func (f changedComment) remove(t *testing.T, version, id, login string) *httptest.ResponseRecorder {
	t.Helper()
	return apitest.DispatchRequest(t, f.handler, http.MethodDelete, version+"/comments/"+id, nil, login)
}

func (f changedComment) edited(t *testing.T, what, id string, body map[string]any) map[string]any {
	t.Helper()
	return apitest.DecodeBody[map[string]any](t, apitest.WantStatus(t, what, f.edit(t, id, body, "alice"), http.StatusOK))
}

func (f changedComment) read(t *testing.T, query, id string) string {
	t.Helper()
	var held string
	if err := f.database.Pool.QueryRow(context.Background(), query, id).Scan(&held); err != nil {
		t.Fatalf("read what comment %s holds: %v", id, err)
	}
	return held
}

func (f changedComment) written(t *testing.T, id string) string {
	t.Helper()
	return f.read(t, `
		select concat_ws(' ', c.body, c.edited_at, c.resolved, c.resolved_at, c.deleted_at,
			'revision', (select revision from comment_block_state where comment_id = c.id),
			'events', (select count(*) from events where issue_key = c.issue_key))
		from comments c where c.id = $1::uuid`, id)
}

func (f changedComment) stored(t *testing.T, id string) string {
	t.Helper()
	return f.read(t, `
		select concat_ws(' ', c.body, c.edited_at is null, c.resolved, c.deleted_at is null, c.deleted_by,
			'revision', (select revision from comment_block_state where comment_id = c.id),
			'events', (select string_agg(type, ',' order by id) from events where payload->>'id' = c.id::text))
		from comments c where c.id = $1::uuid`, id)
}

func (f changedComment) refused(t *testing.T, what, id string, body map[string]any, login string, code apicode.Code, member string) map[string]any {
	t.Helper()
	before := f.written(t, id)
	response := f.edit(t, id, body, login)
	if got, text := testserver.RefusalOf(t, response); response.Code != code.Status() || got != code.Name() {
		t.Errorf("%s: %d %s %q, want %d %s", what, response.Code, got, text, code.Status(), code.Name())
	}
	if after := f.written(t, id); after != before {
		t.Errorf("%s: the refused edit moved the comment from %q to %q", what, before, after)
	}
	answer := apitest.DecodeBody[map[string]any](t, response)
	if text, _ := answer["error"].(string); member != "" && answer["input"] != member && !strings.Contains(text, member) {
		t.Errorf("%s: the refusal %v names no member %s", what, answer, member)
	}
	return answer
}

func currentRevision(refusal map[string]any) any {
	current, _ := refusal["current"].(map[string]any)
	if len(current) != 1 {
		return current
	}
	return current["words_revision"]
}

// TestAChangeOfACommentIsTheOneThatTheOlderAddressMakes sends each change to a comment of its own, once at /api/v1 and once at
// the new address, and compares the answers and what the two comments hold.
func TestAChangeOfACommentIsTheOneThatTheOlderAddressMakes(t *testing.T) {
	t.Parallel()
	f := newChangedComment(t)
	varies := []string{"id", "edited_at", "created_at", "deleted_at", "write_recipients"}
	for _, row := range []struct {
		what, method string
		old, now     map[string]any
		added        []string
	}{
		{"a new text", http.MethodPatch, map[string]any{"body": "Second text."}, map[string]any{"body": "Second text.", "words_revision": nil}, nil},
		{"a new text over the one that was read", http.MethodPatch, map[string]any{"body": "Second text.", "words_revision": "1"}, map[string]any{"body": "Second text.", "words_revision": "1"}, nil},
		{"a delete", http.MethodDelete, nil, nil, []string{"words_revision"}},
	} {
		first, second := f.comment(t, map[string]any{"body": "First text."}), f.comment(t, map[string]any{"body": "First text."})
		send := func(version, id string, body map[string]any) map[string]any {
			return apitest.DecodeBody[map[string]any](t, apitest.WantStatus(t, row.what+" at "+version,
				f.change(t, row.method, version, id, "", body), http.StatusOK))
		}
		old, now := send("/api/v1", first, row.old), formerOf(send("/api/v2", second, row.now))
		for _, name := range row.added {
			if _, held := now[name]; !held {
				t.Errorf("%s: the answer has no %s", row.what, name)
			}
			delete(now, name)
		}
		for _, answer := range []map[string]any{old, now} {
			for _, name := range varies {
				if _, held := answer[name]; held {
					answer[name] = answer[name] != nil
				}
			}
		}
		if got, want := slices.Sorted(maps.Keys(now)), slices.Sorted(maps.Keys(old)); !slices.Equal(got, want) {
			t.Errorf("%s: the answer has the members\n\t%v\nand the older address's\n\t%v", row.what, got, want)
		}
		for name, want := range old {
			got, _ := json.Marshal(now[name])
			if encoded, _ := json.Marshal(want); string(got) != string(encoded) {
				t.Errorf("%s: %s is %s, and %s at the older address", row.what, name, got, encoded)
			}
		}
		if got, want := f.stored(t, second), f.stored(t, first); got != want {
			t.Errorf("%s: the comment holds %q, and %q after the older address", row.what, got, want)
		}
	}
}

func TestAnEditChangesTheTextThatWasRead(t *testing.T) {
	t.Parallel()
	f := newChangedComment(t)
	id := f.comment(t, map[string]any{"body": "First text."})

	first := f.edited(t, "a text over whatever stands there", id, map[string]any{"body": "Second text.", "words_revision": nil})
	for member, want := range map[string]any{
		"id": id, "issue_key": f.issue, "artifact_id": nil, "body": "Second text.", "reply_to": nil, "ask_id": nil,
		"state": "open", "resolved_by": nil, "resolved_at": nil, "deleted_at": nil, "words_revision": "2",
	} {
		if got, held := first[member]; !held || got != want {
			t.Errorf("the edited comment has %s %v (held %v), want %v", member, got, held, want)
		}
	}
	if author, _ := first["author"].(map[string]any); author["kind"] != "user" || author["id"] != "alice" || first["edited_at"] == nil {
		t.Errorf("the edited comment is by %v, edited at %v, want alice and a time", first["author"], first["edited_at"])
	}
	if deliveries, held := first["deliveries"].([]any); !held || len(deliveries) != 0 {
		t.Errorf("the edited comment has deliveries %v, want an empty list", first["deliveries"])
	}
	wantWriteRecipients(t, "the edit", first)

	if second := f.edited(t, "a text over the revision that was read", id, map[string]any{"body": "Third text.", "words_revision": "2"}); second["words_revision"] != "3" || second["body"] != "Third text." {
		t.Errorf("the text over revision 2 answers %v at %v, want the third text at 3", second["body"], second["words_revision"])
	}
	stale := f.refused(t, "a text over an old revision", id, map[string]any{"body": "Lost text.", "words_revision": "2"}, "alice", apicode.PreconditionFailed, "")
	if now := currentRevision(stale); now != "3" {
		t.Errorf("the refusal gives the present state %v, want words_revision 3 alone", now)
	}
}

func TestAnEditSendsToWhoeverTheNewTextNames(t *testing.T) {
	t.Parallel()
	f := newChangedComment(t)
	id := f.comment(t, map[string]any{"body": "First text."})
	answer := f.edited(t, "a text that names an agent", id, map[string]any{"body": "Second text, for [alpha](dispatch://agent/" + apitest.ActingSession + ").", "words_revision": "1"})
	deliveries, _ := answer["deliveries"].([]any)
	if len(deliveries) != 1 {
		t.Fatalf("the edited comment has deliveries %v, want the one to the agent", answer["deliveries"])
	}
	delivery := deliveries[0].(map[string]any)
	if attempts, _ := delivery["attempts"].([]any); delivery["target"] != "session:"+apitest.ActingSession || len(attempts) != 1 {
		t.Errorf("the delivery is %v, want the first try to the agent", delivery)
	}
}

func TestAnEditWithBlocksKeepsTheirIDs(t *testing.T) {
	t.Parallel()
	f := newChangedComment(t)
	id := f.comment(t, map[string]any{"body": "Alpha.\n\nBeta.\n\nGamma."})
	moved := map[string]any{"body": "Alpha.\n\nGamma.\n\nBeta, said otherwise.", "blocks": apitest.CarriedBlocks("b1", 0, "b3", 8, "b2", 16)}

	f.refused(t, "blocks without a revision", id, moved, "alice", apicode.PreconditionRequired, "base_revision")
	f.refused(t, "blocks over words_revision", id, map[string]any{"body": moved["body"], "blocks": moved["blocks"], "words_revision": "1"}, "alice", apicode.PreconditionRequired, "base_revision")
	f.refused(t, "blocks over whatever stands there", id, map[string]any{"body": moved["body"], "blocks": moved["blocks"], "base_revision": nil}, "alice", apicode.PreconditionRequired, "base_revision")
	moved["base_revision"] = 1
	if answer := f.edited(t, "blocks over the revision they were read at", id, moved); answer["words_revision"] != "2" {
		t.Errorf("the edit answers words_revision %v, want 2", answer["words_revision"])
	}
	apitest.RequireCommentBlocks(t, f.database, id, "the edit", "b1@1 b3@1 b2@2", 2)
	if now := currentRevision(f.refused(t, "blocks over an old revision", id, moved, "alice", apicode.PreconditionFailed, "")); now != "2" {
		t.Errorf("the refusal gives the present state %v, want words_revision 2", now)
	}
	f.refused(t, "a block that the comment does not have", id,
		map[string]any{"body": "Alpha.", "base_revision": 2, "blocks": apitest.CarriedBlocks("b9", 0)}, "alice", apicode.InvalidInput, "blocks")
	f.refused(t, "two revisions of one text", id,
		map[string]any{"body": "Alpha.", "base_revision": 2, "words_revision": "1"}, "alice", apicode.InvalidInput, "base_revision")
}

func TestTheSameTextAgainWritesNothing(t *testing.T) {
	t.Parallel()
	f := newChangedComment(t)
	id := f.comment(t, map[string]any{"body": "First text."})
	f.edited(t, "the new text", id, map[string]any{"body": "Second text.", "words_revision": "1"})
	before := f.written(t, id)
	for what, body := range map[string]map[string]any{
		"over whatever stands there":   {"body": "Second text.", "words_revision": nil},
		"over its revision":            {"body": "Second text.", "words_revision": "2"},
		"over its revision, as number": {"body": "Second text.", "base_revision": 2},
		"with the blocks that it has":  {"body": "Second text.", "base_revision": 2, "blocks": apitest.CarriedBlocks("b1", 0)},
	} {
		if answer := f.edited(t, "the same text "+what, id, body); answer["body"] != "Second text." || answer["words_revision"] != "2" {
			t.Errorf("the same text %s answers %v at %v, want the second text at 2", what, answer["body"], answer["words_revision"])
		}
		if after := f.written(t, id); after != before {
			t.Errorf("the same text %s moved the comment from %q to %q", what, before, after)
		}
	}
	f.refused(t, "the same text over an old revision", id, map[string]any{"body": "Second text.", "words_revision": "1"}, "alice", apicode.PreconditionFailed, "")
	f.refused(t, "the same text from somebody else", id, map[string]any{"body": "Second text.", "words_revision": "2"}, "bob", apicode.NotAuthor, "")
}

func TestAnEditRefusesWhatItDoesNotTake(t *testing.T) {
	t.Parallel()
	f := newChangedComment(t)
	id := f.comment(t, map[string]any{"body": "First text."})
	for _, row := range []struct {
		what, member string
		body         map[string]any
		code         apicode.Code
	}{
		{"no text", "body", map[string]any{"words_revision": "1"}, apicode.InvalidInput},
		{"a state alone", "body", map[string]any{"state": "resolved"}, apicode.InvalidInput},
		{"an empty text", "body", map[string]any{"body": " \n", "words_revision": "1"}, apicode.InvalidInput},
		{"a number as the text", "body", map[string]any{"body": 7, "words_revision": "1"}, apicode.InvalidInput},
		{"a text past its bound", "", map[string]any{"body": strings.Repeat("a", contracts.DispatchBlockUnits+1), "words_revision": "1"}, apicode.CapExceeded},
		{"a question in the text", "body", map[string]any{"body": apitest.TheDecisionBlock, "words_revision": "1"}, apicode.InvalidInput},
		{"a text that names no revision", "words_revision", map[string]any{"body": "Other."}, apicode.PreconditionRequired},
	} {
		f.refused(t, row.what, id, row.body, "alice", row.code, row.member)
	}
	f.refused(t, "a text from somebody else", id, map[string]any{"body": "Other.", "words_revision": "1"}, "bob", apicode.NotAuthor, "")
}

func TestAChangeOfACommentWhoseDocumentIsMissingNamesTheDocument(t *testing.T) {
	t.Parallel()
	f := newChangedComment(t)
	id := f.comment(t, map[string]any{"body": "First text."})
	apitest.SeedExec(t, f.database, "anchor the comment to a document that has no row", `
		update comments set anchor = jsonb_build_object('artifact_id', $2::text, 'mark_id', 'mark-of-no-document', 'quote', 'First text.', 'version', 1, 'orphaned', false)
		where id = $1::uuid`, id, uuid.NewString())
	f.refused(t, "a new text", id, map[string]any{"body": "Second text.", "words_revision": "1"}, "alice", apicode.ArtifactNotFound, "")
	before := f.written(t, id)
	if code, _ := testserver.RefusalOf(t, f.remove(t, "/api/v2", id, "alice")); code != apicode.ArtifactNotFound.Name() {
		t.Errorf("the delete answers %s, want ARTIFACT_NOT_FOUND", code)
	}
	if after := f.written(t, id); after != before {
		t.Errorf("the refused delete moved the comment from %q to %q", before, after)
	}
}

func TestACommentUnderAQuestionHasNoState(t *testing.T) {
	t.Parallel()
	f := newChangedComment(t)
	ask := testserver.CreatedID(t, apitest.DispatchRequest(t, f.handler, http.MethodPost, "/api/v2/issues/"+f.issue+"/asks",
		map[string]any{"question": "Which colour?", "options": []map[string]any{{"label": "Green"}, {"label": "Blue"}}}, "alice"))
	id := f.comment(t, map[string]any{"body": "Green, I think.", "ask_id": ask})
	if answer := f.edited(t, "a text under a question", id, map[string]any{"body": "Blue, I think.", "words_revision": "1"}); answer["ask_id"] != ask || answer["state"] != nil {
		t.Errorf("the comment under question %s answers ask_id %v and state %v, want the question and no state", ask, answer["ask_id"], answer["state"])
	}
}

func TestAnEditOfADeletedCommentIsGone(t *testing.T) {
	t.Parallel()
	f := newChangedComment(t)
	id := f.comment(t, map[string]any{"body": "First text."})
	apitest.WantStatus(t, "the delete", f.remove(t, "/api/v2", id, "alice"), http.StatusOK)
	f.refused(t, "a text for a deleted comment", id, map[string]any{"body": "Other.", "words_revision": nil}, "alice", apicode.CommentDeleted, "")
	f.refused(t, "the text that it has now", id, map[string]any{"body": "First text.", "words_revision": nil}, "alice", apicode.CommentDeleted, "")
	f.refused(t, "a text for a deleted comment, by somebody else", id, map[string]any{"body": "Other.", "words_revision": nil}, "bob", apicode.NotAuthor, "")
}

func TestAClosedIssuesCommentIsStillChanged(t *testing.T) {
	t.Parallel()
	f := newChangedComment(t)
	id := f.comment(t, map[string]any{"body": "First text."})
	apitest.WantStatus(t, "close the issue", apitest.DispatchRequest(t, f.handler, http.MethodPatch, "/api/v2/issues/"+f.issue, map[string]any{"status": "done"}, "alice"), http.StatusOK)
	if answer := f.edited(t, "a text on a closed issue", id, map[string]any{"body": "Second text.", "words_revision": "1"}); answer["body"] != "Second text." {
		t.Errorf("the text on a closed issue answers %v, want the second text", answer["body"])
	}
	apitest.WantStatus(t, "a delete on a closed issue", f.remove(t, "/api/v2", id, "alice"), http.StatusOK)
}

func TestAChangeNamesACommentThatDoesNotExistAsMissing(t *testing.T) {
	t.Parallel()
	f := newChangedComment(t)
	for _, id := range []string{uuid.NewString(), "not-an-id", "00000000"} {
		answers := map[string]*httptest.ResponseRecorder{"a delete": f.remove(t, "/api/v2", id, "alice")}
		for what, body := range map[string]map[string]any{
			"a text": {"body": "Other.", "words_revision": nil}, "a text without a revision": {"body": "Other."}, "no text": {}, "an empty text": {"body": " "},
		} {
			answers[what] = f.edit(t, id, body, "alice")
		}
		for what, response := range answers {
			if code, _ := testserver.RefusalOf(t, response); response.Code != http.StatusNotFound || code != "COMMENT_NOT_FOUND" {
				t.Errorf("%s for %s: %d %s, want 404 COMMENT_NOT_FOUND before every rule over the request", what, id, response.Code, response.Body)
			}
		}
	}
}

// TestAChangeAnswersItsKeyAgainWithTheCommentAsItIs repeats an edit and a delete under their keys, after a later change too.
func TestAChangeAnswersItsKeyAgainWithTheCommentAsItIs(t *testing.T) {
	t.Parallel()
	f := newChangedComment(t)
	id, key, last := f.comment(t, map[string]any{"body": "First text."}), uuid.NewString(), uuid.NewString()
	send := func(method, key string, body map[string]any) *httptest.ResponseRecorder {
		return f.change(t, method, "/api/v2", id, key, body)
	}
	repeated := func(what, method, key string, body map[string]any, text string) map[string]any {
		t.Helper()
		before := f.written(t, id)
		response := apitest.WantStatus(t, what, send(method, key, body), http.StatusOK)
		answer := apitest.DecodeBody[map[string]any](t, response)
		if response.Header().Get(contracts.IdempotencyReplayedHeader) == "" || answer["id"] != id || answer["body"] != text {
			t.Errorf("%s answers %v (%s %q), want the comment as it is now with the text %q", what, answer,
				contracts.IdempotencyReplayedHeader, response.Header().Get(contracts.IdempotencyReplayedHeader), text)
		}
		wantWriteRecipients(t, what, answer)
		if after := f.written(t, id); after != before {
			t.Errorf("%s moved the comment from %q to %q", what, before, after)
		}
		return answer
	}
	edit := map[string]any{"body": "Second text.", "words_revision": "1"}
	apitest.WantStatus(t, "the edit", send(http.MethodPatch, key, edit), http.StatusOK)
	repeated("the edit again", http.MethodPatch, key, edit, "Second text.")
	f.edited(t, "a later text", id, map[string]any{"body": "Third text.", "words_revision": nil})
	repeated("the edit again after a later one", http.MethodPatch, key, edit, "Third text.")
	other := send(http.MethodPatch, key, map[string]any{"body": "Fourth text.", "words_revision": nil})
	if code, _ := testserver.RefusalOf(t, other); other.Code != http.StatusUnprocessableEntity || code != "KEY_REUSED" {
		t.Errorf("the key with another text answers %d %s, want 422 KEY_REUSED", other.Code, other.Body)
	}

	first := apitest.DecodeBody[map[string]any](t, apitest.WantStatus(t, "the delete", send(http.MethodDelete, last, nil), http.StatusOK))
	if again := repeated("the delete again", http.MethodDelete, last, nil, ""); again["deleted_at"] == nil || again["deleted_at"] != first["deleted_at"] {
		t.Errorf("the repeated delete says deleted at %v, want %v", again["deleted_at"], first["deleted_at"])
	}
	if again := repeated("the edit again after the delete", http.MethodPatch, key, edit, ""); again["deleted_at"] == nil {
		t.Errorf("the edit repeated after the delete answers %v, want the comment deleted", again)
	}
}

// TestAKeyFromBeforeTheOperationsIsAnsweredInTheFormOfItsFirstAnswer keeps under the key of a change what the handler of /api/v1
// answers, as /api/v2 did before its two addresses were operations, and repeats the change.
func TestAKeyFromBeforeTheOperationsIsAnsweredInTheFormOfItsFirstAnswer(t *testing.T) {
	t.Parallel()
	f := newChangedComment(t)
	for _, row := range []struct {
		method, text string
		body, older  map[string]any
	}{
		{http.MethodPatch, "Third text.", map[string]any{"body": "Second text.", "words_revision": "1"}, map[string]any{"body": "Second text."}},
		{http.MethodDelete, "", nil, nil},
	} {
		id, twin, key := f.comment(t, map[string]any{"body": "First text."}), f.comment(t, map[string]any{"body": "First text."}), uuid.NewString()
		send := func() *httptest.ResponseRecorder {
			return apitest.WantStatus(t, "the "+row.method, f.change(t, row.method, "/api/v2", id, key, row.body), http.StatusOK)
		}
		send()
		older := apitest.WantStatus(t, "the older "+row.method, f.change(t, row.method, "/api/v1", twin, "", row.older), http.StatusOK)
		kept := strings.ReplaceAll(older.Body.String(), twin, id)
		if stored, err := f.database.Pool.Exec(context.Background(), `update request_keys set response = $2 where idempotency_key = $1`, key, []byte(kept)); err != nil || stored.RowsAffected() != 1 {
			t.Fatalf("keep the older answer under the key of the %s: %v, %v", row.method, stored, err)
		}
		if row.method == http.MethodPatch {
			f.edited(t, "a later text", id, map[string]any{"body": row.text, "words_revision": nil})
		}
		var first map[string]any
		if err := json.Unmarshal([]byte(kept), &first); err != nil {
			t.Fatal(err)
		}
		again := apitest.DecodeBody[map[string]any](t, send())
		if got, want := slices.Sorted(maps.Keys(again)), slices.Sorted(maps.Keys(first)); !slices.Equal(got, want) {
			t.Errorf("the repeated %s has the members\n\t%v\nand its first answer\n\t%v", row.method, got, want)
		}
		if again["id"] != id || again["body"] != row.text || again["resolved"] != false {
			t.Errorf("the repeated %s answers %v, want the comment as it is now with the text %q, not resolved", row.method, again, row.text)
		}
	}
}

func TestASecondDeleteSucceedsAndWritesNothing(t *testing.T) {
	t.Parallel()
	f := newChangedComment(t)
	id := f.comment(t, map[string]any{"body": "First text."})
	first := apitest.DecodeBody[map[string]any](t, apitest.WantStatus(t, "the delete", f.remove(t, "/api/v2", id, "alice"), http.StatusOK))
	wantWriteRecipients(t, "the delete", first)
	before := f.written(t, id)
	second := apitest.DecodeBody[map[string]any](t, apitest.WantStatus(t, "the second delete", f.remove(t, "/api/v2", id, "alice"), http.StatusOK))
	if second["id"] != id || second["body"] != "" || second["deleted_at"] == nil || second["deleted_at"] != first["deleted_at"] {
		t.Errorf("the second delete answers %v, want the comment as the first left it", second)
	}
	for _, row := range []struct{ version, login, code string }{{"/api/v2", "bob", "NOT_AUTHOR"}, {"/api/v1", "alice", "POST_DELETED"}} {
		if code, _ := testserver.RefusalOf(t, f.remove(t, row.version, id, row.login)); code != row.code {
			t.Errorf("the delete of a deleted comment at %s by %s answers %s, want %s", row.version, row.login, code, row.code)
		}
	}
	if after := f.written(t, id); after != before {
		t.Errorf("the repeats moved the comment from %q to %q", before, after)
	}
}

func TestARefusedEditSaysWhereItsRevisionIs(t *testing.T) {
	t.Parallel()
	f := newChangedComment(t)
	id := f.comment(t, map[string]any{"body": "First text."})
	_, text := testserver.RefusalOf(t, f.edit(t, id, map[string]any{"body": "Second text."}, "alice"))
	address := regexp.MustCompile(`GET (/\S+?)[,;]? `).FindStringSubmatch(text)
	if address == nil {
		t.Fatalf("the refusal %q names no address to read the revision at", text)
	}
	revision := func() int {
		t.Helper()
		read := apitest.WantStatus(t, "the read that the refusal names", apitest.DispatchRequest(t, f.handler, http.MethodGet,
			strings.ReplaceAll(address[1], "{id}", id), nil, "alice"), http.StatusOK)
		return apitest.DecodeBody[struct {
			Blocks struct {
				Revision int `json:"revision"`
			} `json:"blocks"`
		}](t, read).Blocks.Revision
	}
	f.edited(t, "a text over base_revision, as it was read", id, map[string]any{"body": "Second text.", "base_revision": revision()})
	f.edited(t, "a text over words_revision, as it was read", id, map[string]any{"body": "Third text.", "words_revision": strconv.Itoa(revision())})
	f.edited(t, "a text over whatever stands there, by base_revision", id, map[string]any{"body": "Fourth text.", "base_revision": nil})
}
