package api

import (
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
)

func TestZZTesterEmitBrokenStreamLine(t *testing.T) {
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{})
	keys := seedSmallStreamIssues(t, database, "CLM2", 6)
	if _, err := database.Pool.Exec(t.Context(),
		`update issues set claimed_by = '[]'::jsonb, claimed_at = now() where key = $1`, keys[4]); err != nil {
		t.Fatalf("write malformed claim: %v", err)
	}
	setIssueStreamBlockSize(served, 2)
	logged := captureLog(t)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/issues?project=CLM2", nil)
	req.Header.Set("X-Dispatch-User", "alice")
	line, panicked := serveWith(t, handler, logged, rec, req)
	t.Logf("panicked=%v status=%d body_bytes=%d", panicked, rec.Code, rec.Body.Len())
	t.Logf("emitted_line=%s", line)
	outPath := os.Getenv("ZZ_BROKEN_LINE_OUT")
	if outPath == "" {
		t.Fatal("ZZ_BROKEN_LINE_OUT is required")
	}
	if err := os.WriteFile(outPath, []byte(line+"\n"), 0o644); err != nil {
		t.Fatalf("write %s: %v", outPath, err)
	}
}
