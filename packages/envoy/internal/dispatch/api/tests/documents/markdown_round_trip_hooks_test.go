//go:build testhooks

package documents_test

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/graph"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
)

//nolint:paralleltest // it stages a block in pmdoc's schema manifest for the whole process (pmdoc.UseStagedBlockForTest).
func TestMarkdownRoundTripWithoutNewDocumentAnswersTheRenderingOfAnElementThisBuildCannotCreate(t *testing.T) {
	restore, err := pmdoc.UseStagedBlockForTest("staged", false)
	if err != nil {
		t.Fatalf("stage a typed block this build reads and may not create: %v", err)
	}
	testcleanup.Add(t, restore)
	handler, database, broken := testserver.NewBrokenTestServer(t)
	issue := apitest.CreateArtifactIssue(t, handler)
	const kept = "before\n\n:::staged{#staged-1}\nBody.\n:::\n"
	artifactID := testserver.SeedUploadedDocument(t, handler, issue.Key, "staged.md", "before\n")
	if _, err := database.Pool.Exec(context.Background(), `update artifact_versions set markdown = $2 where artifact_id = $1`, artifactID, kept); err != nil {
		t.Fatalf("store the latest version: %v", err)
	}
	broken.FailNextLoad(artifactID)
	if rebuilt := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/artifacts/"+artifactID+"/rebuilds", map[string]any{}, "alice"); rebuilt.Code != http.StatusOK {
		t.Fatalf("rebuild from the version holding the staged block: status=%d body=%s", rebuilt.Code, rebuilt.Body.String())
	}
	if held := testserver.DocumentMarkdown(t, handler, artifactID); held != kept {
		t.Fatalf("the rebuilt document holds %q, want %q", held, kept)
	}

	for index, test := range []struct{ name, text, rendering string }{
		{"a text the store keeps as written", kept, kept},
		{"a text the store respells", strings.Replace(kept, "Body.", "* a", 1), strings.Replace(kept, "Body.", "- a", 1)},
	} {
		t.Run(test.name, func(t *testing.T) {
			asked := apitest.RoundTripOf(t, handler, "inline", test.text, true)
			code, message := testserver.RefusalOf(t, asked)
			if asked.Code != http.StatusBadRequest || code != "INVALID_MARKDOWN" || !strings.Contains(message, "cannot write it yet") ||
				asked.Header().Get(contracts.TextRefusalHeader) != graph.TextRefusalMarkForTest {
				t.Fatalf("the round trip with new_document: status=%d %s=%q body=%.300s, want 400 INVALID_MARKDOWN naming the staged block, marked %q",
					asked.Code, contracts.TextRefusalHeader, asked.Header().Get(contracts.TextRefusalHeader), asked.Body.String(), graph.TextRefusalMarkForTest)
			}
			asNew := apitest.PostUpload(t, handler, issue.Key, map[string]any{"name": fmt.Sprintf("new-%d.md", index), "content": test.text})
			if newCode, newMessage := testserver.RefusalOf(t, asNew); asNew.Code != asked.Code || newCode != code || newMessage != message {
				t.Fatalf("the upload as a new document answers %d %s %q, want the round trip's %d %s %q",
					asNew.Code, newCode, newMessage, asked.Code, code, message)
			}

			unasked := apitest.RoundTripOf(t, handler, "inline", test.text, false)
			if unasked.Code != http.StatusOK || unasked.Header().Get(contracts.TextRefusalHeader) != "" {
				t.Fatalf("the round trip without new_document: status=%d headers=%v body=%.300s, want 200 and no mark",
					unasked.Code, unasked.Header(), unasked.Body.String())
			}
			if answered := apitest.DecodeBody[graph.MarkdownRoundTripResponseForTest](t, unasked).Markdown; answered != test.rendering {
				t.Fatalf("the round trip without new_document answers %q, want its rendering %q", answered, test.rendering)
			}
			replaced := apitest.PostUpload(t, handler, issue.Key, map[string]any{
				"name": "staged.md", "content": test.text, "precondition": apitest.UploadBase(t, handler, artifactID),
			})
			if replaced.Code != http.StatusCreated {
				t.Fatalf("the replacement over the staged block: status=%d body=%s", replaced.Code, replaced.Body.String())
			}
			if held := testserver.DocumentMarkdown(t, handler, artifactID); held != test.rendering {
				t.Fatalf("the store holds %q after the replacement, want the round trip's answer %q", held, test.rendering)
			}
		})
	}
}
