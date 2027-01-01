//go:build testhooks

package documents_test

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/files/filestest"
)

func TestAnUploadPastTheSizeLimitIsRefusedInEachForm(t *testing.T) {
	t.Parallel()
	memory := filestest.NewMemory()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Files: memory})
	issue := apitest.CreateArtifactIssue(t, handler)
	const limit = 25 << 20
	before := issueArtifactCount(t, database, issue.Key)
	for _, query := range []string{"issue=" + issue.Key, "project=TEST", "agent=" + artifactsSession, "dry_run=true", "dry_run=true&issue=" + issue.Key} {
		one, old := "/api/v2/artifacts?"+query, "/api/v2/issues/"+issue.Key+"/artifacts"
		for _, size := range []int{limit + 1, limit + 1<<20 + 1} {
			answer, was := oversizeUpload(t, handler, one, size, false), oversizeUpload(t, handler, old, size, false)
			if answer.Code != http.StatusRequestEntityTooLarge || answer.Body.String() != was.Body.String() {
				t.Errorf("a file of %d bytes by %s: answered %d %.300s\nthe old address %d %.300s", size, query, answer.Code, answer.Body.String(), was.Code, was.Body.String())
			}
		}
		body := map[string]any{"name": "large.md", "content": strings.Repeat("a", limit+1<<20)}
		answer, was := apitest.DispatchRequest(t, handler, http.MethodPost, one, body, "alice"), apitest.DispatchRequest(t, handler, http.MethodPost, old, body, "alice")
		if answer.Code != http.StatusRequestEntityTooLarge || answer.Body.String() != was.Body.String() {
			t.Errorf("a text past the limit by %s: answered %d %.300s\nthe old address %d %.300s", query, answer.Code, answer.Body.String(), was.Code, was.Body.String())
		}
	}
	if after := issueArtifactCount(t, database, issue.Key); after != before || memory.Len() != 0 {
		t.Errorf("after the refusals the issue holds %d artifacts and the file store %d objects, want %d and none", after, memory.Len(), before)
	}
	if whole := apitest.MultipartRequest(t, handler, fmt.Sprintf("/api/v2/artifacts?issue=%s", issue.Key), map[string]string{"name": "whole.bin"},
		"whole.bin", "application/octet-stream", make([]byte, limit), "alice"); whole.Code != http.StatusCreated {
		t.Errorf("a file of exactly the limit: answered %d %.300s, want 201", whole.Code, whole.Body.String())
	}
}
