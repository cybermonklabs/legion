//go:build testhooks

package access_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
)

// A removed document leaves no row that its repeat could be held to. The answer goes to who removed it, by the key that
// they sent, and nobody else can tell a removed document from a hidden one or from one that nobody made. Nor can another
// token of the same person, although it shares the person's keys.
func TestARepeatedRemovalOfADocumentAnswersOnlyWhoRemovedIt(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateDocumentRig(t, testserver.TestServerOptions{Tracer: apitest.RequestTracer{}})
	const owner, member, outsider = apitest.BrokerTestPerson, apitest.ListedPerson, apitest.UnlistedPerson
	elsewhere := apitest.MintListingToken(t, rig.Handler, member, "the member's token for the public project", []string{apitest.BrokerTestProject})
	within := apitest.MintListingToken(t, rig.Handler, member, "the member's token for the private project", []string{apitest.PrivateTestProject})
	remove := func(caller, id, key string) (*httptest.ResponseRecorder, []string) {
		t.Helper()
		trace := &apitest.RequestTrace{}
		request := apitest.NewDispatchRequest(t, http.MethodDelete, "/api/v2/artifacts/"+id, nil, caller)
		if caller == elsewhere || caller == within {
			request.Header.Del("X-Dispatch-User")
			request.Header.Set("Authorization", "Bearer "+caller)
		}
		request.Header.Set(contracts.IdempotencyKeyHeader, key)
		response := rig.Serve(request.WithContext(context.WithValue(request.Context(), apitest.RequestTraceKey{}, trace)))
		var statements []string
		for _, statement := range trace.Read() {
			statements = append(statements, statement.Sql)
		}
		return response, statements
	}
	requireRemoved := func(what, login, id, key string, replayed bool) {
		t.Helper()
		if answer, _ := remove(login, id, key); answer.Code != http.StatusNoContent || apitest.Replayed(answer) != replayed {
			t.Errorf("%s: %d (replayed %t) %s, want 204 (replayed %t)", what, answer.Code, apitest.Replayed(answer), answer.Body, replayed)
		}
	}
	removed := apitest.EmptyDocument(t, rig.Handler, rig.Private.Issue, "removed.md").ID
	standing := testserver.CreateIssueDocument(t, rig.Handler, rig.Private.Issue, "standing.md", "# Standing\n").ID
	byToken := apitest.EmptyDocument(t, rig.Handler, rig.Private.Issue, "removed-by-a-token.md").ID
	marked := apitest.EmptyDocument(t, rig.Handler, rig.Private.Issue, "marked.md").ID
	apitest.MarkDeleted(t, rig.Database, marked, 1)
	madeUp := uuid.NewString()
	removal, tokensRemoval, refusal, nothingRemoved := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()

	// requireAlike sends one key for the document that is gone, for a hidden one and for one that nobody made.
	requireAlike := func(what, login, gone, key string) {
		t.Helper()
		remove(login, madeUp, uuid.NewString()) // The first use of a token is recorded, which would count as a statement more.
		var first string
		var asked []string
		for _, id := range []string{madeUp, standing, gone} {
			answer, statements := remove(login, id, key)
			body := strings.ReplaceAll(answer.Body.String(), id, "ID")
			if answer.Code != http.StatusNotFound || answer.Header().Get(contracts.IdempotencyKeyHeader) != "" || apitest.Replayed(answer) {
				t.Errorf("%s, for %s: %d %v %s, want 404 that names no key", what, id, answer.Code, answer.Header(), body)
			}
			if id == madeUp {
				first, asked = body, statements
				continue
			}
			if body != first || !slices.Equal(statements, asked) {
				t.Errorf("%s, for %s: %s after %d statements, want the answer and the statements for a made-up id: %s after %d:\n%s",
					what, id, body, len(statements), first, len(asked), strings.Join(statements, "\n"))
			}
		}
	}

	requireRemoved("a member removes a document", member, removed, removal, false)
	requireRemoved("the member, who sees every project, sends the removal again", member, removed, removal, true)
	requireAlike("another token of the member, under the key of the member's removal", elsewhere, removed, removal)
	requireRemoved("a token removes a document", within, byToken, tokensRemoval, false)
	requireRemoved("the token sends its removal again", within, byToken, tokensRemoval, true)
	requireRemoved("the token's person sends it again at their own sign-in", member, byToken, tokensRemoval, true)
	requireAlike("an outsider, under the key of the member's removal", outsider, removed, removal)
	requireAlike("an outsider, under a key of their own", outsider, removed, uuid.NewString())
	requireRemoved("a member removes a document that an earlier build marked deleted", member, marked, nothingRemoved, false)
	for what, key := range map[string]string{"under the key of the member's removal": removal, "under a key of their own": uuid.NewString()} {
		if answer, _ := remove(owner, removed, key); answer.Code != http.StatusNotFound {
			t.Errorf("another member removes the removed document %s: %d %s, want 404", what, answer.Code, answer.Body)
		}
	}
	if answer, _ := remove(member, removed, uuid.NewString()); answer.Code != http.StatusNotFound {
		t.Errorf("the member removes the removed document under a new key: %d %s, want 404", answer.Code, answer.Body)
	}

	kept, _ := remove(member, rig.Private.Document, refusal)
	if kept.Code < http.StatusBadRequest || kept.Code >= http.StatusInternalServerError || kept.Code == http.StatusNotFound {
		t.Fatalf("the member removes a document of the project itself: %d %s, want a refusal that is kept", kept.Code, kept.Body)
	}
	if again, _ := remove(member, rig.Private.Document, refusal); again.Code != kept.Code || !apitest.Replayed(again) {
		t.Fatalf("the member sends the refused removal again: %d (replayed %t) %s, want the kept refusal %d", again.Code, apitest.Replayed(again), again.Body, kept.Code)
	}
	apitest.SeedExec(t, rig.Database, "the member loses the project", `delete from project_access where project_key = $1 and principal = $2`,
		apitest.PrivateTestProject, member)

	missing, _ := remove(member, madeUp, uuid.NewString())
	for what, sent := range map[string]struct{ id, key string }{
		"their refused removal of a standing document":        {rig.Private.Document, refusal},
		"their removal of a document that was marked deleted": {marked, nothingRemoved},
	} {
		hidden, _ := remove(member, sent.id, sent.key)
		if hidden.Code != http.StatusNotFound || strings.ReplaceAll(hidden.Body.String(), sent.id, madeUp) != missing.Body.String() || apitest.Replayed(hidden) {
			t.Errorf("who lost the project sends %s again: %d (replayed %t) %s, want what a made-up id gets, and not the kept answer: %s",
				what, hidden.Code, apitest.Replayed(hidden), hidden.Body, missing.Body)
		}
	}
	// Chosen so: the answer holds no word, and they removed the document themselves.
	requireRemoved("who lost the project sends their own removal again", member, removed, removal, true)
	requireRemoved("who lost the project sends their token's removal again", member, byToken, tokensRemoval, true)
	requireRemoved("the token sends its removal again, once its person lost the project", within, byToken, tokensRemoval, true)
	requireAlike("who lost the project, under a new key", member, removed, uuid.NewString())
	for what, id := range map[string]string{"a hidden document": standing, "a made-up id": madeUp} {
		if answer, _ := remove(member, id, removal); answer.Code != http.StatusNotFound || strings.ReplaceAll(answer.Body.String(), id, madeUp) != missing.Body.String() {
			t.Errorf("who lost the project sends the key of their removal for %s: %d %s, want what a made-up id gets: %s", what, answer.Code, answer.Body, missing.Body)
		}
	}

	apitest.LoseAnswer(t, rig.Database, removal)
	lost, _ := remove(member, removed, removal)
	if code, _ := testserver.RefusalOf(t, lost); lost.Code != http.StatusConflict || code != apicode.KeyCommitted.Name() {
		t.Errorf("who removed the document sends it again after its answer was lost: %d %s, want 409 %s", lost.Code, lost.Body, apicode.KeyCommitted.Name())
	}
	requireAlike("another token of the member, once the answer was lost", elsewhere, removed, removal)
	requireAlike("an outsider, once the answer was lost", outsider, removed, removal)
	apitest.LoseAnswer(t, rig.Database, tokensRemoval)
	requireAlike("the token that removed a document, once its answer was lost", within, byToken, tokensRemoval)
}
