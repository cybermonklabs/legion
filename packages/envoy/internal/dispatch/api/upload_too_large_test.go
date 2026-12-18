package api

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/files/filestest"
)

// A refusal of an upload past what Dispatch takes says what to do with the file (INFRA-9261 R6,
// c-refusal): on /api/v1 and on /api/v2, for a file one byte past 25 MiB, which the upload's own
// length test refuses, and for a body past the route's limit, which the layers before the handler
// refuse. Where the deployment names a place for larger files (DISPATCH_LARGE_FILE_STORAGE), the
// refusal names it; where it names none, the refusal tells the agent to split the file or keep it
// outside Dispatch. A refused upload leaves no artifact, no version and no object in the file
// store, and a file of exactly 25 MiB is stored.
func TestUploadTooLargeSaysWhatToDo(t *testing.T) {
	t.Parallel()
	const place = "gs://example-results/<ISSUE-KEY>/"
	for _, setting := range []struct {
		name, value, want string
	}{
		{"a place set", place, "artifact blob exceeds 25 MB; put a larger file in " + place + ", and link it from the issue"},
		{"no place set", "", "artifact blob exceeds 25 MB; split the file into parts of at most 25 MiB, or keep it outside Dispatch and link it from the issue"},
	} {
		t.Run(setting.name, func(t *testing.T) {
			t.Parallel()
			memory := filestest.NewMemory()
			handler, database, _ := newTestServer(t, testServerOptions{files: memory, largeFileStorage: setting.value})
			issue := createArtifactIssue(t, handler)
			for _, version := range []struct{ prefix, code string }{
				{"/api/v1", "CAP_EXCEEDED"},
				{"/api/v2", "REQUEST_TOO_LARGE"},
			} {
				target := version.prefix + "/issues/" + issue.Key + "/artifacts"
				for _, upload := range []struct {
					name string
					size int
				}{
					{"a file one byte past 25 MiB", maxArtifactBlobSize + 1},
					{"a body past the route's limit", maxArtifactBlobSize + (1 << 20) + 1},
				} {
					before := issueArtifactCount(t, database, issue.Key)
					response := multipartRequest(t, handler, target, map[string]string{"name": "big.bin"}, "big.bin", "application/octet-stream", make([]byte, upload.size), "alice")
					body := decodeBody[struct{ Code, Error string }](t, response)
					if response.Code != http.StatusRequestEntityTooLarge || body.Code != version.code || body.Error != setting.want {
						t.Errorf("%s, %s: status=%d code=%q error=%q, want 413 %s %q", version.prefix, upload.name, response.Code, body.Code, body.Error, version.code, setting.want)
					}
					if after := issueArtifactCount(t, database, issue.Key); after != before {
						t.Errorf("%s, %s: the issue holds %d artifacts after the refusal, want %d", version.prefix, upload.name, after, before)
					}
					if objects := memory.Len(); objects != 0 {
						t.Errorf("%s, %s: the file store holds %d objects after the refusal, want 0", version.prefix, upload.name, objects)
					}
				}
			}
			stored := multipartRequest(t, handler, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]string{"name": "whole.bin"}, "whole.bin", "application/octet-stream", make([]byte, maxArtifactBlobSize), "alice")
			if stored.Code != http.StatusCreated {
				t.Fatalf("a file of exactly 25 MiB: status=%d body=%.300s, want 201", stored.Code, stored.Body.String())
			}
		})
	}
}
