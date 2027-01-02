//go:build testhooks

package artifacts_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/files/filestest"
)

// If this test fails because it is brittle, delete it.
func TestUploadTooLargeSaysWhatToDo(t *testing.T) {
	t.Parallel()
	const place = "gs://example-results/<ISSUE-KEY>/"
	type oversize struct {
		name  string
		size  int
		keyed bool
	}
	oversizes := []oversize{
		{"a file one byte past 25 MiB", core.MaxArtifactBlobSizeForTest + 1, false},
		{"a body past the route's limit", core.MaxArtifactBlobSizeForTest + (1 << 20) + 1, false},
		{"a keyed body past the route's limit, as the CLI sends it", core.MaxArtifactBlobSizeForTest + (1 << 20) + 1, true},
	}
	for _, setting := range []struct {
		name, value, want string
		uploads           []oversize
	}{
		{"a place set", place, "artifact blob exceeds 25 MB; put a larger file in " + place + ", and link it from the issue", oversizes},
		{"no place set", "", "artifact blob exceeds 25 MB; split the file into parts of at most 25 MiB, or keep it outside Dispatch and link it from the issue", oversizes[:1]},
	} {
		t.Run(setting.name, func(t *testing.T) {
			t.Parallel()
			memory := filestest.NewMemory()
			handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Files: memory, LargeFileStorage: setting.value})
			issue := apitest.CreateArtifactIssue(t, handler)
			for _, route := range []struct{ target, code string }{
				{"/api/v1/issues/" + issue.Key + "/artifacts", "CAP_EXCEEDED"},
				{"/api/v2/issues/" + issue.Key + "/artifacts", "REQUEST_TOO_LARGE"},
				{"/api/v2/projects/TEST/artifacts", "REQUEST_TOO_LARGE"},
				{"/api/v2/agents/" + apitest.AgentSession + "/artifacts", "REQUEST_TOO_LARGE"},
				{"/api/v2/artifacts?issue=" + issue.Key, "REQUEST_TOO_LARGE"},
				{"/api/v2/artifacts?project=TEST", "REQUEST_TOO_LARGE"},
				{"/api/v2/artifacts?agent=" + apitest.AgentSession, "REQUEST_TOO_LARGE"},
			} {
				for _, upload := range setting.uploads {
					before := issueArtifactCount(t, database, issue.Key)
					response := oversizeUpload(t, handler, route.target, upload.size, upload.keyed)
					body := apitest.DecodeBody[struct{ Code, Error string }](t, response)
					if response.Code != http.StatusRequestEntityTooLarge || body.Code != route.code || body.Error != setting.want {
						t.Errorf("%s, %s: status=%d code=%q error=%q, want 413 %s %q", route.target, upload.name, response.Code, body.Code, body.Error, route.code, setting.want)
					}
					if after := issueArtifactCount(t, database, issue.Key); after != before {
						t.Errorf("%s, %s: the issue holds %d artifacts after the refusal, want %d", route.target, upload.name, after, before)
					}
					if objects := memory.Len(); objects != 0 {
						t.Errorf("%s, %s: the file store holds %d objects after the refusal, want 0", route.target, upload.name, objects)
					}
				}
			}
			if setting.value != "" {
				stored := apitest.MultipartRequest(t, handler, "/api/v2/issues/"+issue.Key+"/artifacts", map[string]string{"name": "whole.bin"}, "whole.bin", "application/octet-stream", make([]byte, core.MaxArtifactBlobSizeForTest), "alice")
				if stored.Code != http.StatusCreated {
					t.Fatalf("a file of exactly 25 MiB: status=%d body=%.300s, want 201", stored.Code, stored.Body.String())
				}
			}
			schema := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/schema", nil, "alice")
			set := apitest.DecodeBody[struct {
				Limits struct {
					FileBytes    *int64  `json:"file_bytes"`
					FileTooLarge *string `json:"file_too_large"`
				} `json:"limits"`
			}](t, schema).Limits
			if schema.Code != http.StatusOK || set.FileBytes == nil || *set.FileBytes != core.MaxArtifactBlobSizeForTest || set.FileTooLarge == nil || *set.FileTooLarge != setting.want {
				t.Errorf("GET /api/v2/schema: status=%d body=%s, want 200 with limits of file_bytes %d and file_too_large %q", schema.Code, schema.Body.String(), core.MaxArtifactBlobSizeForTest, setting.want)
			}
			limits := apitest.DecodeBody[map[string]json.RawMessage](t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/limits", nil, "alice"))
			for _, member := range []string{"file_bytes", "file_too_large"} {
				if _, named := limits[member]; named {
					t.Errorf("GET /api/v1/limits answers %s, which the limits of /api/v2 alone name", member)
				}
			}
		})
	}
}

func oversizeUpload(t *testing.T, handler http.Handler, target string, size int, keyed bool) *httptest.ResponseRecorder {
	t.Helper()
	body, bodyType, err := apitest.MultipartUpload(map[string]string{"name": "big.bin"}, "big.bin", "application/octet-stream", make([]byte, size))
	if err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodPost, target, body)
	request.Header.Set("Content-Type", bodyType)
	request.Header.Set("X-Dispatch-User", "alice")
	if keyed {
		request.Header.Set("Idempotency-Key", uuid.NewString())
	}
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return response
}
