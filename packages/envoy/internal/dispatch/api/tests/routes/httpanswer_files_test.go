//go:build testhooks

package routes_test

import (
	"bytes"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/accesslog/accesslogtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/httpanswer"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestHTTPAnswerArtifactVersionChoosesWholeOrDownload(t *testing.T) {
	t.Parallel()
	logged := &logtest.Buffer{}
	logger := slog.New(slog.NewTextHandler(logged, nil))
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Logger: logger})
	issue := testserver.FileIssue(t, handler)
	image := apitest.PngBytes("a file version")
	upload := apitest.MultipartRequest(t, handler, "/api/v1/issues/"+issue+"/artifacts", map[string]string{"name": "answer.png"}, "answer.png", "image/png", image, "alice")
	if upload.Code != http.StatusCreated {
		t.Fatalf("upload = %d %s", upload.Code, upload.Body.String())
	}
	file := apitest.DecodeBody[apitest.Uploaded](t, upload).Artifact
	document := testserver.CreateIssueDocument(t, handler, issue, "answer.md", "# Answer\n\nA stored answer.\n")
	testserver.AwaitSettledDocuments(t, database)
	server := httptest.NewServer(httpanswer.Wrap(handler, httpanswer.Options{Bounds: httpanswer.Bounds{Whole: 250 * time.Millisecond, Download: 500 * time.Millisecond}, Logger: logger}))
	defer server.Close()
	for _, row := range []struct {
		path     string
		download bool
		expected []byte
	}{
		{"/api/v2/artifacts/" + document.ID + "/versions/1", false, nil},
		{"/api/v2/artifacts/" + document.ID + "/versions/1?download=true", true, []byte("# Answer\n\nA stored answer.\n")},
		{"/api/v2/artifacts/" + file.ID + "/versions/1", true, image},
	} {
		before := len(accesslogtest.Lines(logged.String()))
		request, err := http.NewRequestWithContext(t.Context(), "GET", server.URL+row.path, nil)
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("X-Dispatch-User", "alice")
		response, err := server.Client().Do(request)
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(response.Body)
		_ = response.Body.Close()
		if err != nil || response.StatusCode != 200 || (row.expected != nil && !bytes.Equal(body, row.expected)) {
			t.Fatalf("%s = %d %q %v", row.path, response.StatusCode, body, err)
		}
		lines := waitHTTPAnswerRows(t, logged, before+1)
		line := lines[len(lines)-1]
		if strings.Contains(line, "write_ms=") == row.download {
			t.Fatalf("%s download=%t row=%s", row.path, row.download, line)
		}
		if row.download {
			tag := response.Header.Get("ETag")
			request, _ = http.NewRequestWithContext(t.Context(), "GET", server.URL+row.path, nil)
			request.Header.Set("X-Dispatch-User", "alice")
			request.Header.Set("If-None-Match", tag)
			notModified, err := server.Client().Do(request)
			if err != nil {
				t.Fatal(err)
			}
			_, _ = io.Copy(io.Discard, notModified.Body)
			_ = notModified.Body.Close()
			if notModified.StatusCode != 304 {
				t.Fatalf("%s conditional = %d", row.path, notModified.StatusCode)
			}
			lines = waitHTTPAnswerRows(t, logged, len(lines)+1)
			if !strings.Contains(lines[len(lines)-1], "write_ms=") {
				t.Fatalf("304 was declared a download: %s", lines[len(lines)-1])
			}
		}
	}
}

func waitHTTPAnswerRows(t *testing.T, logged *logtest.Buffer, count int) []string {
	t.Helper()
	return testwait.Until(t, "the completed artifact answer's access row", func() ([]string, bool) {
		lines := accesslogtest.Lines(logged.String())
		return lines, len(lines) >= count
	})
}
