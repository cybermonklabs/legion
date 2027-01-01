//go:build !race && testhooks

package plain_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

//nolint:paralleltest // the fixture loads a million unmergeable structs; TestAnUndecodableHistoryLoadsAsDocumentUnloadable measures the same shape at 543 MB of HeapInuse without the race detector.
func TestAnAgentsOverCapCatchUpReturnsDocumentUnloadableWithoutAnAppend(t *testing.T) {
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: time.Hour, TestHooks: true, DocumentTestHooks: true})
	documents := deps.Docs.(*docs.Service)
	artifactID := apitest.CreateInteractionIssue(t, handler, "TEST", "Over-cap catch-up", "before\n").PrimaryArtifactID
	if err := documents.Evict(context.Background(), artifactID); err != nil {
		t.Fatalf("close the document before the preload: %v", err)
	}
	if err := documents.ArmLiveWritePause(artifactID, docs.PauseBeforeLock); err != nil {
		t.Fatal(err)
	}
	testcleanup.Add(t, func() { _, _ = documents.ReleaseLiveWritePause(artifactID, docs.PauseBeforeLock) })
	edited := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		edited <- apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+artifactID+"/edits", map[string]any{
			"actor": apitest.SessionActor(), "ops": []model.EditOp{{Op: "replace", Find: "before", With: "after"}},
		})
	}()
	if err := documents.AwaitLiveWriteParked(testwait.Context(t), artifactID, docs.PauseBeforeLock); err != nil {
		t.Fatalf("the edit did not pause after its preload: %v", err)
	}
	writer := crdt.New()
	array := writer.GetArray("over-cap")
	persist := docs.NewPgVersioned(database)
	for range 11 {
		before := writer.StateVector()
		writer.Transact(func(txn *crdt.Transaction) {
			for range 100_000 {
				array.Insert(txn, 0, []any{1})
			}
		})
		if _, err := persist.AppendUpdate(context.Background(), artifactID, crdt.EncodeStateAsUpdateV1(writer, before)); err != nil {
			t.Fatalf("append the history past the decode cap: %v", err)
		}
	}
	readHistory := func() (rows, head, bytes int64) {
		t.Helper()
		if err := database.Pool.QueryRow(context.Background(), `select count(*), max(version), sum(octet_length(update)) from doc_updates where artifact_id = $1`, artifactID).Scan(&rows, &head, &bytes); err != nil {
			t.Fatal(err)
		}
		return rows, head, bytes
	}
	rows, head, bytes := readHistory()
	if _, err := documents.ReleaseLiveWritePause(artifactID, docs.PauseBeforeLock); err != nil {
		t.Fatal(err)
	}
	response := testwait.Receive(t, "the edit after the over-cap append to answer", edited)
	if code, _ := testserver.RefusalOf(t, response); response.Code != http.StatusConflict || code != "DOCUMENT_UNLOADABLE" {
		t.Fatalf("the edit after an over-cap catch-up answered %d %s, want 409 DOCUMENT_UNLOADABLE", response.Code, response.Body.String())
	}
	if nowRows, nowHead, nowBytes := readHistory(); nowRows != rows || nowHead != head || nowBytes != bytes {
		t.Fatalf("the refused edit changed history from (%d,%d,%d) to (%d,%d,%d)", rows, head, bytes, nowRows, nowHead, nowBytes)
	}
}
