//go:build testhooks

package documents_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/accesslog"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/files"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/files/filestest"
)

type clientClosingFileStore struct {
	*filestest.Memory
	closeClient context.CancelFunc
}

func (s *clientClosingFileStore) Put(ctx context.Context, sha, mime string, body []byte) error {
	if s.closeClient == nil {
		return s.Memory.Put(ctx, sha, mime, body)
	}
	return s.closed(ctx)
}

func (s *clientClosingFileStore) Get(ctx context.Context, sha string) (*files.Object, error) {
	if s.closeClient == nil {
		return s.Memory.Get(ctx, sha)
	}
	return nil, s.closed(ctx)
}

func (s *clientClosingFileStore) closed(ctx context.Context) error {
	s.closeClient()
	if err := ctx.Err(); err != nil {
		return err
	}
	return errors.New("the store call's context did not end with its client's")
}

func requireClosedByClient(t *testing.T, logged *apitest.LogBuffer, response *httptest.ResponseRecorder, method, route string) {
	t.Helper()
	if lines := apitest.RouteLines(t, logged, method, route); !apitest.OneLineReads(lines, accesslog.StatusClientClosed) {
		t.Errorf("request lines %q, want one with status %d", lines, accesslog.StatusClientClosed)
	}
	if faults := apitest.ErrorLines(logged); len(faults) != 0 {
		t.Errorf("a request its client closed wrote level=ERROR lines:\n%s", strings.Join(faults, "\n"))
	}
	if closed, _ := apitest.HandlerErrorLines(logged); len(closed) != 1 {
		t.Errorf("logged %q, want one debug line for a request its client closed", closed)
	}
	if response.Code != http.StatusBadGateway || apitest.ResponseCode(t, response) != "FILE_STORE_UNAVAILABLE" {
		t.Errorf("answered %d %s, want 502 FILE_STORE_UNAVAILABLE", response.Code, response.Body.String())
	}
}

//nolint:paralleltest // it swaps the default logger (captureDebugLog, logtest.SetDefault).
func TestAnUploadItsClientClosedIsLoggedAs499(t *testing.T) {
	store := &clientClosingFileStore{Memory: filestest.NewMemory()}
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Files: store})
	issue := testserver.FileIssue(t, handler)
	logged := apitest.CaptureDebugLog(t)

	ctx, closeClient := context.WithCancel(context.Background())
	defer closeClient()
	store.closeClient = closeClient
	body, bodyType, err := apitest.MultipartUpload(map[string]string{"name": "notes.bin"}, "notes.bin", "application/octet-stream", []byte("payload"))
	if err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequestWithContext(ctx, http.MethodPost, "/api/v2/issues/"+issue+"/artifacts", body)
	request.Header.Set("Content-Type", bodyType)
	request.Header.Set("X-Dispatch-User", "alice")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)

	requireClosedByClient(t, logged, response, http.MethodPost, "/api/v2/issues/{key}/artifacts")
	var artifacts int
	if err := database.Pool.QueryRow(context.Background(), `select count(*) from artifacts where issue_key = $1 and kind <> 'doc'`, issue).Scan(&artifacts); err != nil {
		t.Fatalf("count artifacts: %v", err)
	}
	if artifacts != 0 {
		t.Fatalf("%d file artifacts exist after an upload its client closed, want none", artifacts)
	}
}

//nolint:paralleltest // it swaps the default logger (captureDebugLog, logtest.SetDefault).
func TestAFileReadItsClientClosedIsLoggedAs499(t *testing.T) {
	store := &clientClosingFileStore{Memory: filestest.NewMemory()}
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Files: store})
	issue := testserver.FileIssue(t, handler)
	upload := apitest.MultipartRequest(t, handler, "/api/v2/issues/"+issue+"/artifacts", map[string]string{"name": "shot.bin"}, "shot.bin", "application/octet-stream", []byte("shot bytes"), "alice")
	if upload.Code != http.StatusCreated {
		t.Fatalf("upload: status=%d body=%s", upload.Code, upload.Body.String())
	}
	version := apitest.DecodeBody[apitest.Uploaded](t, upload)
	logged := apitest.CaptureDebugLog(t)

	ctx, closeClient := context.WithCancel(context.Background())
	defer closeClient()
	store.closeClient = closeClient
	request := httptest.NewRequestWithContext(ctx, http.MethodGet, "/api/v2/artifacts/"+version.Artifact.ID+"/versions/1", nil)
	request.Header.Set("X-Dispatch-User", "alice")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)

	requireClosedByClient(t, logged, response, http.MethodGet, "/api/v2/artifacts/{id}/versions/{number}")
}
