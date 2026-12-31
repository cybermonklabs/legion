//go:build !race && testhooks

package plain_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"
	"github.com/reearth/ygo/encoding"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

//nolint:paralleltest // the room and the edit's fork each hold a history of a million items.
func TestAnEditPastTheDecodeCapAnswersOverHTTP(t *testing.T) {
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{DocumentSocket: true, Settle: time.Hour})
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Edit past the decode cap", "Spec paragraph.\n")
	artifact := testserver.UploadIssueDocument(t, handler, issue.Key, "notes.md", "Seed paragraph.\n")
	const beforeText, afterText = "Editable paragraph.", "Revised paragraph."
	history := docstest.HistoryBelowDecodeCap(t, "Kept paragraph.\n\n"+beforeText, uint64(docs.MaxUpdateItems()))
	if _, err := docs.NewPgVersioned(database).AppendUpdate(t.Context(), artifact.ID, history); err != nil {
		t.Fatalf("append the history just below the decode cap: %v", err)
	}

	service := deps.Docs.(*docs.Service)
	sockets := &apitest.ServedSockets{Finished: make(map[string]chan struct{})}
	server := httptest.NewServer(sockets.Serve(service.ServeHTTP))
	testcleanup.Add(t, server.Close)
	const socketID = "edit-decode-cap"
	url := "ws" + strings.TrimPrefix(server.URL, "http") + "/ws/doc/" + artifact.ID + "?schema_version=" + strconv.Itoa(pmdoc.SchemaVersion())
	socket, response, err := apitest.DialLive(t, gws.DefaultDialer, url, http.Header{
		"X-Dispatch-User":    {"alice"},
		apitest.SocketHeader: {socketID},
	})
	if err != nil {
		t.Fatalf("open the document's room: response=%v error=%v", response, err)
	}
	testcleanup.Add(t, func() { _ = socket.Close() })
	const messagePing = 9
	ping := encoding.EncodeBytes(func(message *encoding.Encoder) {
		message.WriteVarString(artifact.ID)
		message.WriteVarUint(messagePing)
	})
	if err := socket.WriteMessage(gws.BinaryMessage, ping); err != nil {
		t.Fatalf("send the room a liveness check: %v", err)
	}

	path := "/api/v2/artifacts/" + artifact.ID
	read := func() core.ArtifactTextForTest {
		t.Helper()
		response := apitest.DispatchRequest(t, handler, http.MethodGet, path+"?include=text", nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("read the document: status=%d body=%.400s", response.Code, response.Body.String())
		}
		return apitest.DecodeBody[core.ArtifactTextForTest](t, response)
	}
	before := read()
	if !strings.Contains(before.Markdown, beforeText) || before.Token == "" {
		t.Fatalf("the document reads %.200q with token %q, want %q and a token", before.Markdown, before.Token, beforeText)
	}

	body := map[string]any{"ops": []model.EditOp{{
		Op: "replace", Find: beforeText, With: afterText + "\n\n" + strings.Repeat("z\n\n", 8192),
	}}}
	refused := apitest.DispatchRequest(t, handler, http.MethodPost, path+"/edits", body, "alice")
	if refused.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("edit with the room open: status=%d body=%.400s, want 413", refused.Code, refused.Body.String())
	}
	members, _, err := apirefusal.SplitProblem(refused.Code, refused.Body.Bytes())
	if err != nil {
		t.Fatalf("edit with the room open: body=%s is no problem: %v", refused.Body.String(), err)
	}
	var refusal map[string]string
	if err := json.Unmarshal(members, &refusal); err != nil {
		t.Fatalf("decode the refusal %s: %v", members, err)
	}
	const closeThenEdit = "Close it in every browser, then edit again after two minutes"
	if len(refusal) != 2 || refusal["code"] != "REQUEST_TOO_LARGE" || !strings.Contains(refusal["error"], closeThenEdit) {
		t.Fatalf("edit with the room open: body=%s, want only code REQUEST_TOO_LARGE and an error naming %q", refused.Body.String(), closeThenEdit)
	}
	if still := read(); still.Markdown != before.Markdown || still.Token != before.Token {
		t.Fatalf("the refused edit left the document reading %.200q with token %q, want it as it was, with token %q", still.Markdown, still.Token, before.Token)
	}

	if err := socket.Close(); err != nil {
		t.Fatalf("close the browser's connection: %v", err)
	}
	testwait.Receive(t, "the document server to let go of the closed connection", sockets.Done(socketID))
	if err := service.Evict(t.Context(), artifact.ID); err != nil {
		t.Fatalf("evict the document's room: %v", err)
	}

	body["precondition"] = map[string]string{"document": before.Token}
	accepted := apitest.DispatchRequest(t, handler, http.MethodPost, path+"/edits", body, "alice")
	if accepted.Code != http.StatusOK {
		t.Fatalf("edit with no room open: status=%d body=%.400s, want 200", accepted.Code, accepted.Body.String())
	}
	edit := apitest.DecodeBody[core.EditArtifactResponseForTest](t, accepted)
	if edit.Applied != 1 || !edit.Changed || len(edit.LostOps) != 0 || len(edit.UnchangedOps) != 0 || edit.Token == "" || edit.Version == nil || !strings.Contains(edit.Written, afterText) {
		t.Fatalf("edit with no room open: body=%.2400s, want one applied edit, no lost or unchanged operation, a token, a version, and %q in written", accepted.Body.String(), afterText)
	}
	if after := read(); !strings.Contains(after.Markdown, afterText) || strings.Contains(after.Markdown, beforeText) || after.Token == before.Token {
		t.Fatalf("after the edit the document reads %.200q with token %q, want %q in place of %q and a token other than %q", after.Markdown, after.Token, afterText, beforeText, before.Token)
	}
}
