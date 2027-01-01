//go:build !race && testhooks

package plain_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs/docstest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

// A write past the decode cap replaces the document's history by one update. Sent again under its key, it stores nothing more.
// Each write loads a history of a million items, and one test may take 60 seconds under Bazel
// (docs/testing/running-tests-with-bazel.md), so these tests share the writes.
func keyedRebuildParts() []func(*testing.T) {
	return []func(*testing.T){
		TestAKeyedWritePastTheDecodeCapRebuildsTheDocumentOnce1,
		TestAKeyedWritePastTheDecodeCapRebuildsTheDocumentOnce2,
		TestAKeyedWritePastTheDecodeCapRebuildsTheDocumentOnce3,
		TestAKeyedWritePastTheDecodeCapRebuildsTheDocumentOnce4,
	}
}

type keyedRebuildWrite struct {
	route  string
	status int
	body   func(name, text string, base map[string]string) any
}

const keyedRebuildKept, keyedRebuildChanging = "Kept paragraph.", "Editable paragraph."

func keyedRebuildLong() string { return strings.Repeat("z\n\n", 8192) }

func keyedRebuildUpload(name, text string, base map[string]string) any {
	return map[string]any{"name": name, "content": keyedRebuildKept + "\n\n" + text + "\n\n" + keyedRebuildLong(), "precondition": base}
}

func keyedRebuildEdit(_, text string, _ map[string]string) any {
	return map[string]any{"ops": []model.EditOp{{Op: "replace", Find: keyedRebuildChanging, With: text + "\n\n" + keyedRebuildLong()}}}
}

func keyedRebuildWrites() []keyedRebuildWrite {
	return []keyedRebuildWrite{
		{"/api/v1/issues/{key}/artifacts", http.StatusCreated, keyedRebuildUpload},
		{"/api/v2/issues/{key}/artifacts", http.StatusCreated, keyedRebuildUpload},
		{"/api/v1/projects/{key}/artifacts", http.StatusCreated, keyedRebuildUpload},
		{"/api/v2/projects/{key}/artifacts", http.StatusCreated, keyedRebuildUpload},
		{"/api/v1/artifacts/{id}/edits", http.StatusOK, keyedRebuildEdit},
		{"/api/v2/artifacts/{id}/edits", http.StatusOK, keyedRebuildEdit},
		{"/api/v1/issues/{key}/artifacts/{slug}/edits", http.StatusOK, keyedRebuildEdit},
		{"/api/v1/projects/{key}/artifacts/{slug}/edits", http.StatusOK, keyedRebuildEdit},
	}
}

// keyedRebuildShare gives part 0 the first write, the write len(keyedRebuildParts()) places later, and so on.
func keyedRebuildShare(part int) []keyedRebuildWrite {
	var share []keyedRebuildWrite
	writes := keyedRebuildWrites()
	for at := part; at < len(writes); at += len(keyedRebuildParts()) {
		share = append(share, writes[at])
	}
	return share
}

func TestTheKeyedRebuildPartsRunEachWriteOnce(t *testing.T) {
	t.Parallel()
	runs := map[string]int{}
	for part, test := range keyedRebuildParts() {
		if name, want := apitest.TestName(test), fmt.Sprintf("TestAKeyedWritePastTheDecodeCapRebuildsTheDocumentOnce%d", part+1); name != want {
			t.Errorf("part %d is %s, want %s", part+1, name, want)
		}
		for _, write := range keyedRebuildShare(part) {
			runs[write.route]++
		}
	}
	for _, write := range keyedRebuildWrites() {
		if runs[write.route] != 1 {
			t.Errorf("the parts send POST %s %d times, want once", write.route, runs[write.route])
		}
	}
}

//nolint:paralleltest // it loads a history of a million items.
func TestAKeyedWritePastTheDecodeCapRebuildsTheDocumentOnce1(t *testing.T) {
	rebuildKeyedPart(t)
}

//nolint:paralleltest // it loads a history of a million items.
func TestAKeyedWritePastTheDecodeCapRebuildsTheDocumentOnce2(t *testing.T) {
	rebuildKeyedPart(t)
}

//nolint:paralleltest // it loads a history of a million items.
func TestAKeyedWritePastTheDecodeCapRebuildsTheDocumentOnce3(t *testing.T) {
	rebuildKeyedPart(t)
}

//nolint:paralleltest // it loads a history of a million items.
func TestAKeyedWritePastTheDecodeCapRebuildsTheDocumentOnce4(t *testing.T) {
	rebuildKeyedPart(t)
}

func rebuildKeyedPart(t *testing.T) {
	t.Helper()
	part := slices.IndexFunc(keyedRebuildParts(), func(test func(*testing.T)) bool { return apitest.TestName(test) == t.Name() })
	if part < 0 {
		t.Fatalf("keyedRebuildParts does not list %s, so no write is its own", t.Name())
	}
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: time.Hour})
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Keyed writes past the decode cap", "Spec paragraph.\n")
	history := docstest.HistoryBelowDecodeCap(t, keyedRebuildKept+"\n\n"+keyedRebuildChanging, uint64(docs.MaxUpdateItems()))
	for index, write := range keyedRebuildShare(part) {
		t.Run("POST "+write.route, func(t *testing.T) {
			key, name, request := issue.Key, fmt.Sprintf("notes-%d.md", index), fmt.Sprintf("keyed-rebuild-%d", index)
			var document model.Artifact
			if strings.Contains(write.route, "/projects/") {
				key, document = "TEST", testserver.CreateProjectDocument(t, handler, "TEST", name, "Seed paragraph.\n")
			} else {
				document = testserver.UploadIssueDocument(t, handler, issue.Key, name, "Seed paragraph.\n")
			}
			if _, err := docs.NewPgVersioned(database).AppendUpdate(t.Context(), document.ID, history); err != nil {
				t.Fatalf("append the history just below the decode cap: %v", err)
			}
			if err := deps.Docs.Evict(t.Context(), document.ID); err != nil {
				t.Fatalf("close the document's room: %v", err)
			}
			var base map[string]string
			if strings.HasSuffix(write.route, "/artifacts") {
				base = apitest.UploadBase(t, handler, document.ID)
			}
			target := strings.NewReplacer("{key}", key, "{id}", document.ID, "{slug}", document.Slug).Replace(write.route)
			send := func(text string) *httptest.ResponseRecorder {
				return apitest.KeyedRequest(t, handler, http.MethodPost, target, write.body(name, text, base), "alice", request)
			}
			stored := func() (versions, updates int, head int64) {
				if err := database.Pool.QueryRow(t.Context(), `
					select (select count(*) from artifact_versions where artifact_id = $1), count(*), max(version)
					from doc_updates where artifact_id = $1`, document.ID).Scan(&versions, &updates, &head); err != nil {
					t.Fatal(err)
				}
				return versions, updates, head
			}
			versions, updates, head := stored()
			if updates < 2 {
				t.Fatalf("the document holds %d updates before the write, want its first text and the history", updates)
			}
			first := send("Revised paragraph.")
			if first.Code != write.status {
				t.Fatalf("the write past the cap: %d %.400s, want %d", first.Code, first.Body.String(), write.status)
			}
			if nowVersions, nowUpdates, nowHead := stored(); nowVersions != versions+1 || nowUpdates != 1 || nowHead <= head {
				t.Fatalf("the write left %d versions and %d updates up to %d, want %d versions and one update after %d", nowVersions, nowUpdates, nowHead, versions+1, head)
			}
			testserver.AwaitRelayAndOutboxIdle(t, database)
			before := apitest.DatabaseFingerprint(t, database)
			if again := send("Revised paragraph."); again.Code != first.Code || !apitest.Replayed(again) || again.Body.String() != first.Body.String() {
				t.Errorf("the write sent again: %d replayed=%v, want the first answer %d again", again.Code, apitest.Replayed(again), first.Code)
			}
			if changed := send("Another paragraph."); changed.Code != http.StatusUnprocessableEntity {
				t.Errorf("another write under the key: %d %.400s, want 422 KEY_REUSED", changed.Code, changed.Body.String())
			} else if code, _ := testserver.RefusalOf(t, changed); code != "KEY_REUSED" {
				t.Errorf("another write under the key: %s, want KEY_REUSED", code)
			}
			testserver.AwaitRelayAndOutboxIdle(t, database)
			apitest.AssertUnchanged(t, "the write sent again", before, apitest.DatabaseFingerprint(t, database))
			if err := deps.Docs.Evict(t.Context(), document.ID); err != nil {
				t.Fatal(err)
			}
		})
	}
}
