//go:build testhooks

package artifacts_test

import (
	"context"
	"encoding/binary"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
)

// An edit with no operation, the name of a version, and the accept and the reject of a suggestion each
// read the document before they write. While the document service cannot load it, each says so at both
// addresses, and not that the server itself failed.
func TestAWriteThatFirstReadsItsDocumentNamesADocumentServiceThatIsDown(t *testing.T) {
	t.Parallel()
	requireEachWriteThatFirstReadsRefused(t, func(stored docs.VersionedStore) docs.VersionedStore {
		return apitest.FailingLoadStore{VersionedStore: stored}
	}, http.StatusServiceUnavailable, "DOC_SERVICE_UNAVAILABLE", "DOC_SERVICE_UNAVAILABLE", docs.ErrServiceUnavailable.Error())
}

// A document over the cap loads at no later time either, so each of those writes says that it is too
// large, and not that the document service is down, which asks the caller to try again. The step of the load
// that refused stands before those words: it differs while the room of the write before still closes.
func TestAWriteThatFirstReadsItsDocumentRefusesOneOverTheItemCap(t *testing.T) {
	t.Parallel()
	requireEachWriteThatFirstReadsRefused(t, func(stored docs.VersionedStore) docs.VersionedStore {
		return overTheItemCapStore{VersionedStore: stored}
	}, http.StatusRequestEntityTooLarge, "CAP_EXCEEDED", "REQUEST_TOO_LARGE",
		fmt.Sprintf("document too large to store: its %d items exceed the %d one document update can hold", docs.MaxUpdateItems()+1, docs.MaxUpdateItems()))
}

type overTheItemCapStore struct{ docs.VersionedStore }

func (store overTheItemCapStore) LoadRoom(ctx context.Context, room string) (docs.StoredLoad, error) {
	loaded, err := store.VersionedStore.LoadRoom(ctx, room)
	const clients = 1
	loaded.Update = binary.AppendUvarint([]byte{clients}, uint64(docs.MaxUpdateItems()+1))
	return loaded, err
}

func requireEachWriteThatFirstReadsRefused(t *testing.T, broken func(docs.VersionedStore) docs.VersionedStore, status int, old, current, words string) {
	t.Helper()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: apitest.PastTheRun})
	issue := apitest.CreateArtifactIssue(t, handler)
	document := testserver.CreateIssueDocument(t, handler, issue.Key, "notes.md", "Before.\n")
	suggestion := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{
		"body": "Say after.", "anchor": map[string]any{"artifact": document.ID, "quote": "Before."},
		"suggestion": map[string]string{"replace_with": "After."},
	}, "alice").ID
	reading := testserver.ReadingServer(t, database, broken(docs.NewPgVersioned(database)), nil)
	ask := func(method, path string, body any) func() *httptest.ResponseRecorder {
		return func() *httptest.ResponseRecorder {
			return apitest.DispatchRequest(t, reading, method, path, body, "alice")
		}
	}
	nothing, name := map[string]any{"ops": []any{}}, map[string]string{"summary": "A name"}
	rows := []answerRow{
		{name: "an edit with no operation at v1", send: ask(http.MethodPost, "/api/v1/artifacts/"+document.ID+"/edits", nothing)},
		{name: "an edit with no operation at v2", send: ask(http.MethodPost, "/api/v2/artifacts/"+document.ID+"/edits", nothing)},
		{name: "the name of a version at v1", send: ask(http.MethodPost, "/api/v1/artifacts/"+document.ID+"/versions", name)},
		{name: "the name of a version at v2", send: ask(http.MethodPost, "/api/v2/artifacts/"+document.ID+"/versions", name)},
		{name: "the accept of a suggestion at v1", send: ask(http.MethodPost, "/api/v1/comments/"+suggestion+"/accept", nil)},
		{name: "the accept of a suggestion at v2", send: ask(http.MethodPut, "/api/v2/comments/"+suggestion+"/state", map[string]string{"state": "accepted"})},
		{name: "the reject of a suggestion at v1", send: ask(http.MethodPost, "/api/v1/comments/"+suggestion+"/reject", nil)},
		{name: "the reject of a suggestion at v2", send: ask(http.MethodPut, "/api/v2/comments/"+suggestion+"/state", map[string]string{"state": "rejected"})},
	}
	for _, row := range rows {
		want := old
		if strings.HasSuffix(row.name, "v2") {
			want = current
		}
		response := row.send()
		code, said := testserver.RefusalOf(t, response)
		if response.Code != status || code != want || !strings.HasSuffix(said, words) {
			t.Errorf("%s answered %d %s %q, want %d %s and words that end in %q", row.name, response.Code, code, said, status, want, words)
		}
	}
}
