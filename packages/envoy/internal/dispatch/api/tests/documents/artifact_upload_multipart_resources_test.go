//go:build testhooks

package documents_test

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/documentkit"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/documents"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/apirefusal"
)

func TestArtifactMultipartEligibilityDoesNotRetainFilePayload(t *testing.T) {
	if os.Getenv(artifactMultipartEligibilityChild) != "payload-memory" {
		t.Parallel()
		setting := artifactMultipartRaisedCounts
		runArtifactMultipartEligibilityProcess(t, "payload-memory", &setting)
		return
	}
	spool := t.TempDir()
	blocked := filepath.Join(spool, "not-a-directory")
	if err := os.WriteFile(blocked, []byte("no upload spool"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TMPDIR", blocked)
	const boundary = "payload-memory"
	prefix := "--" + boundary + "\r\nContent-Disposition: form-data; name=\"file\"; filename=\"large.bin\"\r\n\r\n"
	suffix := "\r\n--" + boundary + "\r\nContent-Disposition: form-data; name=\"actor\"\r\n\r\n" + artifactMultipartEligibilityActor + "\r\n--" + boundary + "--\r\n"
	request := func(size int64) (*http.Request, *apitest.CountingBody) {
		file := &apitest.CountingBody{Reader: io.LimitReader(apitest.RepeatedByte('a'), size)}
		r := httptest.NewRequest(http.MethodPost, "/api/v2/agents/"+apitest.AgentSession+"/artifacts",
			io.MultiReader(strings.NewReader(prefix), file, strings.NewReader(suffix)))
		r.Header.Set("Content-Type", "multipart/form-data; boundary="+boundary)
		return r, file
	}
	warm, _ := request(4096)
	if _, err := documents.RepeatedUploadActorForTest(warm, documentkit.ArtifactUploadMediaTypeForTest(warm)); err != nil {
		t.Fatalf("warm upload inspection: %v", err)
	}
	for _, size := range []int64{256 << 10, 20 << 20} {
		r, file := request(size)
		media := documentkit.ArtifactUploadMediaTypeForTest(r)
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		actor, err := documents.RepeatedUploadActorForTest(r, media)
		runtime.ReadMemStats(&after)
		if err != nil || actor == nil || actor.Kind != "session" || actor.ID != apitest.AgentSession {
			t.Fatalf("inspect %d-byte file: actor=%+v err=%v", size, actor, err)
		}
		if file.ReadField.Load() != size {
			t.Errorf("read %d file bytes, want %d before the actor", file.ReadField.Load(), size)
		}
		if allocated := after.TotalAlloc - before.TotalAlloc; allocated > 1<<20 {
			t.Errorf("inspect %d-byte file allocated %d bytes, want at most %d without retaining payload", size, allocated, 1<<20)
		}
	}
	entries, err := os.ReadDir(spool)
	if err != nil || len(entries) != 1 || entries[0].Name() != "not-a-directory" {
		t.Errorf("upload spool entries=%v err=%v, want only the unchanged no-spool sentinel", entries, err)
	}
	if held, err := os.ReadFile(blocked); err != nil || string(held) != "no upload spool" {
		t.Errorf("upload spool sentinel=%q err=%v", held, err)
	}
}

func TestArtifactMultipartEligibilityStopsAtOrdinaryMetadataBudget(t *testing.T) {
	t.Parallel()
	const boundary = "metadata-budget"
	readers := []io.Reader{strings.NewReader("--" + boundary + "\r\nContent-Disposition: form-data; name=\"actor\"\r\n\r\n" + artifactMultipartEligibilityActor + "\r\n")}
	for range 24 {
		readers = append(readers,
			strings.NewReader("--"+boundary+"\r\nContent-Disposition: form-data; name=\"file\"; filename=\"empty.bin\"\r\nX-Metadata: "),
			io.LimitReader(apitest.RepeatedByte('h'), 512<<10),
			strings.NewReader("\r\n\r\n\r\n"))
	}
	readers = append(readers, strings.NewReader("--"+boundary+"--\r\n"))
	body := &apitest.CountingBody{Reader: io.MultiReader(readers...)}
	r := httptest.NewRequest(http.MethodPost, "/api/v2/agents/"+apitest.AgentSession+"/artifacts", body)
	r.Header.Set("Content-Type", "multipart/form-data; boundary="+boundary)
	_, err := documents.RepeatedUploadActorForTest(r, documentkit.ArtifactUploadMediaTypeForTest(r))
	var refusal *apicode.Refused
	if !errors.As(err, &refusal) {
		t.Fatalf("metadata inspection error=%v, want an ordinary parser refusal", err)
	}
	code, status, _ := apirefusal.VersionPair(apirefusal.V1, refusal.Code)
	if status != http.StatusRequestEntityTooLarge || code != "CAP_EXCEEDED" {
		t.Errorf("metadata inspection=%d %s, want 413 CAP_EXCEEDED", status, code)
	}
	if consumed := body.ReadField.Load(); consumed > 12<<20 {
		t.Errorf("metadata inspection consumed %d bytes before refusal, want at most %d including the current header", consumed, 12<<20)
	}
}
