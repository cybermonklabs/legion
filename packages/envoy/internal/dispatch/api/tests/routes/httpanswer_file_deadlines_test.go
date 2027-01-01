//go:build testhooks

package routes_test

import (
	"bufio"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/httpanswer"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
)

func TestHTTPAnswerRealArtifactVersionUsesSelectedBudget(t *testing.T) {
	t.Parallel()
	const whole = 120 * time.Millisecond
	const download = 3 * time.Second
	logged := &logtest.Buffer{}
	logger := slog.New(slog.NewTextHandler(logged, nil))
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Logger: logger})
	issue := testserver.FileIssue(t, handler)
	markdown := "# Transport\n\n" + strings.Repeat("a bounded answer has many ordinary words. ", 20000)
	document := testserver.CreateIssueDocument(t, handler, issue, "large.md", markdown)
	testserver.AwaitSettledDocuments(t, database)
	fileBytes := apitest.PngBytes(strings.Repeat("x", 8<<20))
	upload := apitest.MultipartRequest(t, handler, "/api/v1/issues/"+issue+"/artifacts", map[string]string{"name": "large.png"}, "large.png", "image/png", fileBytes, "alice")
	if upload.Code != http.StatusCreated {
		t.Fatalf("upload = %d %s", upload.Code, upload.Body.String())
	}
	file := apitest.DecodeBody[apitest.Uploaded](t, upload).Artifact
	for _, row := range []struct {
		path    string
		healthy bool
	}{
		{"/api/v2/artifacts/" + document.ID + "/versions/1", false},
		{"/api/v2/artifacts/" + file.ID + "/versions/1", true},
		{"/api/v2/artifacts/" + document.ID + "/versions/1?download=true", true},
	} {
		logStart := len(logged.String())
		server, closed := apitest.AnswerSocketServer(t, handler, httpanswer.Options{Bounds: httpanswer.Bounds{Whole: whole, Download: download}, Logger: logger})
		conn := apitest.SendAnswerRequest(t, server, row.path)
		if err := conn.SetReadBuffer(64 << 10); err != nil {
			t.Fatal(err)
		}
		response, err := http.ReadResponse(bufio.NewReader(conn), nil)
		if err != nil || response.StatusCode != 200 {
			t.Fatalf("%s = %v %v", row.path, response, err)
		}
		if row.healthy {
			until := time.Now().Add(3 * whole)
			pace := time.NewTicker(5 * time.Millisecond)
			buffer := make([]byte, 8<<10)
			for time.Now().Before(until) {
				if _, err := io.ReadFull(response.Body, buffer); err != nil {
					t.Fatalf("healthy selected file %s cut before three whole bounds: %v; remaining=%s; access log:\n%s", row.path, err, time.Until(until), logged.String()[logStart:])
				}
				<-pace.C
			}
			pace.Stop()
		}
		within := whole + time.Second
		if row.healthy {
			within = download + time.Second
		}
		expired := time.NewTimer(within)
		select {
		case <-closed:
		case <-expired.C:
			t.Fatalf("%s did not cut the blocked reader within %s", row.path, within)
		}
		expired.Stop()
		_ = conn.Close()
		server.Close()
		found := false
		for _, line := range strings.Split(logged.String()[logStart:], "\n") {
			path, _, _ := strings.Cut(row.path, "?")
			if strings.Contains(line, "path="+path+" ") && strings.Contains(line, "cut=write_deadline") {
				found = true
				if strings.Contains(line, "write_ms=") == row.healthy {
					t.Fatalf("selected budget disagrees with real transport: %s", line)
				}
			}
		}
		if !found {
			t.Fatalf("%s has no deadline cut row: %s", row.path, logged.String())
		}
	}
}
