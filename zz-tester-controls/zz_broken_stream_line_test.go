package api

import (
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
)

// TestZZBrokenStreamLine is a tester's throwaway: the request line of a stream that breaks after its
// first write (a malformed claim on the 5th of 6 issues, block 2), written to ZZ_LINE_OUT for the
// access-log judge.
func TestZZBrokenStreamLine(t *testing.T) {
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{})
	keys := seedSmallStreamIssues(t, database, "ZZC", 6)
	if _, err := database.Pool.Exec(t.Context(),
		`update issues set claimed_by = '[]'::jsonb, claimed_at = now() where key = $1`, keys[4]); err != nil {
		t.Fatalf("write malformed claim: %v", err)
	}
	setIssueStreamBlockSize(served, 2)
	logged := captureLog(t)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/issues?project=ZZC", nil)
	req.Header.Set("X-Dispatch-User", "alice")
	line, panicked := serveWith(t, handler, logged, rec, req)
	t.Logf("ZZ-LINE panic=%v status=%d body_bytes=%d line=%s", panicked, rec.Code, rec.Body.Len(), line)
	if out := os.Getenv("ZZ_LINE_OUT"); out != "" {
		if err := os.WriteFile(out, []byte(line+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}
