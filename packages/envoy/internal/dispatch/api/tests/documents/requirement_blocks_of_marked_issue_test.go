//go:build testhooks

package documents_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest/schemapage"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	addedRequirement = ":::requirement{#r9}\nKeep the order.\n:::\n"
	addedCheck       = ":::check{#c9 when=\"before_merge\"}\nRead the order back.\n:::\n"
)

func markIssue(t *testing.T, handler http.Handler, key string) {
	t.Helper()
	response := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodPost, "/api/v2/issues/"+key+"/requirements-as-nodes", nil)
	request.Header.Set("X-Dispatch-User", "alice")
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("alice marks %s: status=%d body=%s", key, response.Code, response.Body.String())
	}
}

// The issue's documents already hold a block, which the route refuses to mark, so the mark is
// written as INFRA-8078's conversion or issue creation would write it.
func markIssueHoldingBlocks(t *testing.T, database *store.Store, key string) {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if err := graphstore.Write(ctx, tx, nil, []graphstore.Tuple{{
		FromKind: graphstore.KindIssue, FromID: key, Attribute: graphstore.AttributeRequirementsAsNodes,
		ToKind: graphstore.KindValue, ToID: "true", At: time.Now(), Who: model.Actor{Kind: "user", ID: "alice"},
		SourceEvent: graphstore.NoEvent, Asserted: true,
	}}); err != nil {
		t.Fatalf("mark %s: %v", key, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
}

func rebuildFromMarkdown(t *testing.T, handler http.Handler, broken *apitest.InvalidLoadOnceStore, id, markdown string) *httptest.ResponseRecorder {
	t.Helper()
	broken.FailNextLoad(id)
	return apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+id+"/rebuild", map[string]any{"markdown": markdown}, "alice")
}

func replaceDocument(t *testing.T, handler http.Handler, key, name, markdown string) *httptest.ResponseRecorder {
	t.Helper()
	artifacts := "/api/v1/issues/" + key + "/artifacts"
	return apitest.DispatchRequest(t, handler, http.MethodPost, artifacts, map[string]any{
		"name": name, "content": markdown, "precondition": apitest.UploadBaseNamed(t, handler, artifacts, name),
	}, "alice")
}

func requireWritten(t *testing.T, what string, response *httptest.ResponseRecorder) {
	t.Helper()
	if response.Code != http.StatusOK && response.Code != http.StatusCreated {
		t.Fatalf("%s: status=%d body=%s, want it written", what, response.Code, response.Body.String())
	}
}

// On a marked issue a doc-edit, an upload of a whole document, new or replacing one, and a rebuild
// from markdown that add a requirement or a check block are refused 400 REQUIREMENT_IS_A_NODE, which
// names the command that writes the node, and nothing is written. On an issue without the mark each
// of them is written.
func TestAMarkedIssueRefusesEveryDocumentWriteThatAddsARequirementOrCheckBlock(t *testing.T) {
	t.Parallel()
	handler, _, broken := testserver.NewBrokenTestServer(t)
	for _, block := range []struct {
		name, markdown, command string
	}{
		{"a requirement", addedRequirement, "dispatch requirement --issue %s --under"},
		{"a check", addedCheck, "dispatch check --issue %s --serves"},
	} {
		t.Run(block.name, func(t *testing.T) {
			project := map[string]string{"a requirement": "RQM", "a check": "CKM"}[block.name]
			marked := apitest.CreateInteractionIssue(t, handler, project, "Marked", "A spec with no typed block.\n")
			markIssue(t, handler, marked.Key)
			notes := apitest.UploadDocument(t, handler, "/api/v1/issues/"+marked.Key, "notes.md", "Notes.\n").Artifact.ID
			before := testserver.DocumentMarkdown(t, handler, notes)
			command := strings.Replace(block.command, "%s", marked.Key, 1)
			for _, refused := range []struct {
				what     string
				response *httptest.ResponseRecorder
			}{
				{"a doc-edit inserting it", apitest.ApplyOp(t, handler, notes, map[string]any{"op": "insert", "after": "end", "markdown": block.markdown})},
				{"an upload of a new document holding it", apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+marked.Key+"/artifacts",
					map[string]any{"name": "other.md", "content": block.markdown}, "alice")},
				{"an upload replacing the document with it added", replaceDocument(t, handler, marked.Key, "notes.md", before+"\n"+block.markdown)},
				{"a rebuild from markdown adding it", rebuildFromMarkdown(t, handler, broken, notes, before+"\n"+block.markdown)},
			} {
				t.Run(refused.what, func(t *testing.T) {
					apitest.RequireRefused(t, refused.response, http.StatusBadRequest, "REQUIREMENT_IS_A_NODE", command)
				})
			}
			if after := testserver.DocumentMarkdown(t, handler, notes); after != before {
				t.Fatalf("notes.md after the refused writes = %q, want %q", after, before)
			}
			if id := apitest.ArtifactIDNamed(t, handler, "/api/v1/issues/"+marked.Key+"/artifacts", "other.md"); id != "" {
				t.Fatalf("the refused upload left other.md %s", id)
			}

			unmarked := apitest.CreateInteractionIssue(t, handler, project+"U", "Not marked", "A spec with no typed block.\n")
			owner := "/api/v1/issues/" + unmarked.Key
			edited := apitest.UploadDocument(t, handler, owner, "edited.md", "Notes.\n").Artifact.ID
			replaced := apitest.UploadDocument(t, handler, owner, "replaced.md", "Notes.\n").Artifact.ID
			rebuilt := apitest.UploadDocument(t, handler, owner, "rebuilt.md", "Notes.\n").Artifact.ID
			requireWritten(t, "a doc-edit inserting it on an issue without the mark",
				apitest.ApplyOp(t, handler, edited, map[string]any{"op": "insert", "after": "end", "markdown": block.markdown}))
			requireWritten(t, "an upload of a new document holding it on an issue without the mark",
				apitest.DispatchRequest(t, handler, http.MethodPost, owner+"/artifacts", map[string]any{"name": "other.md", "content": block.markdown}, "alice"))
			requireWritten(t, "an upload replacing a document with it added on an issue without the mark",
				replaceDocument(t, handler, unmarked.Key, "replaced.md", "Notes.\n\n"+block.markdown))
			requireWritten(t, "a rebuild from markdown adding it on an issue without the mark",
				rebuildFromMarkdown(t, handler, broken, rebuilt, "Notes.\n\n"+block.markdown))
			for _, id := range []string{edited, replaced, rebuilt} {
				if text := testserver.DocumentMarkdown(t, handler, id); !strings.Contains(text, strings.TrimSuffix(block.markdown, "\n")) {
					t.Errorf("document %s reads %q, want the block written", id, text)
				}
			}
		})
	}
}

// On a marked issue whose document already holds a requirement block, a doc-edit, an upload and a
// rebuild that keep that block, its words changed or not, are written.
func TestAWriteThatKeepsARequirementBlockOfAMarkedIssueIsWritten(t *testing.T) {
	t.Parallel()
	handler, database, broken := testserver.NewBrokenTestServer(t)
	issue := apitest.CreateInteractionIssue(t, handler, "KEEP", "Kept blocks", "Intro.\n\n:::requirement{#r1}\nKeep the order.\n:::\n")
	notes := apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "notes.md", "Notes.\n\n"+addedCheck).Artifact.ID
	markIssueHoldingBlocks(t, database, issue.Key)

	requireWritten(t, "a doc-edit of another paragraph", apitest.ApplyOp(t, handler, issue.PrimaryArtifactID,
		map[string]any{"op": "replace", "find": "Intro.", "with": "Intro, edited."}))
	requireWritten(t, "a doc-edit of the requirement's words", apitest.ApplyOp(t, handler, issue.PrimaryArtifactID,
		map[string]any{"op": "replace", "find": "Keep the order.", "with": "Keep the order of writes."}))
	requireWritten(t, "an upload replacing the document with its check kept", replaceDocument(t, handler, issue.Key, "notes.md", "Notes, edited.\n\n"+addedCheck))
	requireWritten(t, "a rebuild from markdown keeping the check", rebuildFromMarkdown(t, handler, broken, notes, "Notes, rebuilt.\n\n"+addedCheck))
	if text := testserver.DocumentMarkdown(t, handler, issue.PrimaryArtifactID); !strings.Contains(text, ":::requirement{#r1}\nKeep the order of writes.") {
		t.Fatalf("the spec reads %q, want r1 with its new words", text)
	}
	if text := testserver.DocumentMarkdown(t, handler, notes); !strings.HasPrefix(text, "Notes, rebuilt.") || !strings.Contains(text, ":::check{#c9") {
		t.Fatalf("notes.md reads %q, want the rebuilt text with c9", text)
	}
}

// In the browser editor a person adds a requirement and a check block to a marked issue's spec: the
// blocks stay as text, and the coverage read names each as a gap. An issue without the mark names none.
func TestABlockAddedInTheBrowserEditorOfAMarkedIssueStaysAndIsACoverageGap(t *testing.T) {
	t.Parallel()
	documentService, handler, _ := testserver.BrowserDocumentService(t)
	issue := apitest.CreateInteractionIssue(t, handler, "BRW", "Browser blocks", "Intro.\n")
	markIssue(t, handler, issue.Key)
	artifactID := issue.PrimaryArtifactID

	server := httptest.NewServer(http.HandlerFunc(documentService.ServeHTTP))
	testcleanup.Add(t, server.Close)
	peer := docstest.Dial(t, "ws"+strings.TrimPrefix(server.URL, "http")+"/ws/doc/"+artifactID+"?"+schemapage.Query(),
		http.Header{"X-Dispatch-User": []string{"alice"}}, artifactID, crdt.New())
	testwait.Receive(t, "the room's answer to the page's sync step 1", peer.Answers)
	if scope, err := peer.AwaitAuthentication(t, strconv.Itoa(pmdoc.SchemaVersion())); err != nil || scope != "read-write" {
		t.Fatalf("authenticate the page: scope %q, %v; want read-write", scope, err)
	}
	added, err := pmdoc.Parse(addedRequirement + "\n" + addedCheck)
	if err != nil {
		t.Fatal(err)
	}
	sendFromPeer(t, peer, func(txn *crdt.Transaction, fragment *crdt.YXmlFragment) error {
		tree, err := pmdoc.ReadInTransaction(txn, fragment)
		if err != nil {
			return err
		}
		tree.Children = append(tree.Children, added.Children...)
		return pmdoc.Update(txn, fragment, tree)
	})
	apitest.WaitForLiveText(t, documentService, artifactID, "Read the order back.")
	text := testserver.DocumentMarkdown(t, handler, artifactID)
	for _, block := range []string{strings.TrimSuffix(addedRequirement, "\n"), strings.TrimSuffix(addedCheck, "\n")} {
		if !strings.Contains(text, block) {
			t.Fatalf("the spec reads %q after the browser's write, want %q kept as text", text, block)
		}
	}
	gaps := coverageGaps(t, handler, issue.Key)
	for _, want := range []string{
		"dispatch://" + issue.Key + "/spec#b-r9 is a requirement block, not a node",
		"dispatch://" + issue.Key + "/spec#b-c9 is a check block, not a node",
	} {
		if !slices.Contains(gaps, want) {
			t.Errorf("the coverage of the marked issue names the gaps %q, want %q among them", gaps, want)
		}
	}

	unmarked := apitest.CreateInteractionIssue(t, handler, "BRWU", "Browser blocks, unmarked", "Intro.\n\n"+addedRequirement)
	for _, gap := range coverageGaps(t, handler, unmarked.Key) {
		if strings.Contains(gap, "not a node") {
			t.Errorf("the coverage of an issue without the mark names the gap %q", gap)
		}
	}
}

func coverageGaps(t *testing.T, handler http.Handler, key string) []string {
	t.Helper()
	response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/issues/"+key+"/coverage", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("read the coverage of %s: status=%d body=%s", key, response.Code, response.Body.String())
	}
	return apitest.DecodeBody[struct {
		Gaps []string `json:"gaps"`
	}](t, response).Gaps
}
