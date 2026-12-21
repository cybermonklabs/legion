package api

import (
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/files/filestest"
)

// A refusal of an upload past what Dispatch takes says what to do with the file (INFRA-9261 R6,
// c-refusal), on /api/v1 and on /api/v2, on each path such an upload is refused by:
//   - a file one byte past 25 MiB, which the upload's own length test refuses;
//   - a body past the route's limit with no Idempotency-Key, which the handler's own reader of
//     the body refuses (the drain then has nothing left to read);
//   - the same body under an Idempotency-Key, as the CLI sends every upload: the keyed layer
//     refuses it on its Content-Length without reading it, and the drain, which then reads the
//     rest and finds it past the limit, writes the 413 in place of the keyed layer's.
//
// Where the deployment names a place for larger files (DISPATCH_LARGE_FILE_STORAGE), the refusal
// names it; where it names none, the refusal tells the agent to split the file or keep it outside
// Dispatch. A refused upload leaves no artifact, no version and no object in the file store, and
// a file of exactly 25 MiB is stored.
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
			refused := ""
			for _, version := range []struct{ prefix, code string }{
				{"/api/v1", "CAP_EXCEEDED"},
				{"/api/v2", "REQUEST_TOO_LARGE"},
			} {
				target := version.prefix + "/issues/" + issue.Key + "/artifacts"
				for _, upload := range []struct {
					name  string
					size  int
					keyed bool
				}{
					{"a file one byte past 25 MiB", maxArtifactBlobSize + 1, false},
					{"a body past the route's limit", maxArtifactBlobSize + (1 << 20) + 1, false},
					{"a keyed body past the route's limit, as the CLI sends it", maxArtifactBlobSize + (1 << 20) + 1, true},
				} {
					before := issueArtifactCount(t, database, issue.Key)
					response := oversizeUpload(t, handler, target, upload.size, upload.keyed)
					body := decodeBody[struct{ Code, Error string }](t, response)
					refused = body.Error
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
			// The limit set names the cap and this server's own words for a file past it, so a client
			// refuses such a file before it sends it; /api/v1/limits keeps the members it had.
			limitSet := getAs(t, handler, "/api/v2/limit-set")
			set := decodeBody[struct {
				FileBytes    *int64  `json:"file_bytes"`
				FileTooLarge *string `json:"file_too_large"`
			}](t, limitSet)
			if limitSet.Code != http.StatusOK || set.FileBytes == nil || *set.FileBytes != maxArtifactBlobSize || set.FileTooLarge == nil || *set.FileTooLarge != refused {
				t.Errorf("GET /api/v2/limit-set: status=%d body=%s, want 200 with file_bytes %d and file_too_large %q", limitSet.Code, limitSet.Body.String(), maxArtifactBlobSize, refused)
			}
			limits := decodeBody[map[string]json.RawMessage](t, getAs(t, handler, "/api/v1/limits"))
			if got := slices.Sorted(maps.Keys(limits)); !slices.Equal(got, []string{"ask_options", "ask_units", "block_units", "document_bytes", "event_body_units", "handoff_bytes", "item_blocks", "request_bytes"}) {
				t.Errorf("GET /api/v1/limits answers the members %v, want the eight it answered before the limit set named the file cap", got)
			}
		})
	}
}

// oversizeUpload posts a multipart upload of size zero bytes to target as alice, with its
// Content-Length, and under a fresh Idempotency-Key where keyed, as the CLI sends an upload.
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

// getAs is a GET of target as alice.
func getAs(t *testing.T, handler http.Handler, target string) *httptest.ResponseRecorder {
	t.Helper()
	request := httptest.NewRequest(http.MethodGet, target, nil)
	request.Header.Set("X-Dispatch-User", "alice")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return response
}
