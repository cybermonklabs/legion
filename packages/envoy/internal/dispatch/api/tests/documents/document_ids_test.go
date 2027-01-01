//go:build testhooks

package documents_test

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/files/filestest"
)

func TestADocumentIDIsFoundByItsOwnerAndSlug(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Files: filestest.NewMemory()})
	first := apitest.CreateArtifactIssue(t, handler)
	second := apitest.TitleIssue(t, handler, "Another issue with notes")
	upload := func(owner, name string) string {
		t.Helper()
		return apitest.UploadDocument(t, handler, owner, name, "# "+owner+"\n").Artifact.ID
	}
	want := map[string]string{
		"the first issue's notes":  upload("/api/v1/issues/"+first.Key, "notes.md"),
		"the second issue's notes": upload("/api/v1/issues/"+second.Key, "notes.md"),
		"the project's notes":      upload("/api/v1/projects/TEST", "notes.md"),
	}
	removed := apitest.EmptyDocument(t, handler, first.Key, "Removed plan")
	apitest.MarkDeleted(t, database, removed.ID, 1)
	want["the removed plan"] = removed.ID
	file := func(session string) string {
		t.Helper()
		response := apitest.MultipartRequest(t, handler, "/api/v1/agents/"+session+"/artifacts",
			map[string]string{"name": "shot.png"}, "shot.png", "image/png", apitest.PngBytes(session), "alice")
		return apitest.DecodeBody[apitest.Uploaded](t, response).Artifact.ID
	}
	const otherSession = "01a1058e-f14f-7684-87eb-3dc885955552"
	want["one conversation's file"], want["another conversation's file"] = file(apitest.AgentSession), file(otherSession)

	for what, got := range map[string]string{
		"the first issue's notes":     apitest.IssueDocumentID(t, handler, first.Key, "notes-md"),
		"the second issue's notes":    apitest.IssueDocumentID(t, handler, second.Key, "notes.md"),
		"the project's notes":         apitest.ProjectDocumentID(t, handler, "TEST", "notes-md"),
		"the removed plan":            apitest.IssueDocumentID(t, handler, first.Key, removed.Slug),
		"one conversation's file":     apitest.ConversationFileID(t, handler, apitest.AgentSession, "shot-png"),
		"another conversation's file": apitest.ConversationFileID(t, handler, otherSession, "shot-png"),
	} {
		if got != want[what] {
			t.Errorf("%s: id %s, want %s", what, got, want[what])
		}
	}
	if got := apitest.IssueDocumentID(t, handler, first.Key, "spec"); got != first.PrimaryArtifactID {
		t.Errorf("the first issue's spec: id %s, want %s", got, first.PrimaryArtifactID)
	}
}
