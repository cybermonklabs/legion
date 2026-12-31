//go:build testhooks

package artifacts_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/documentstest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

func TestRepairingUploadNeedsNoToken(t *testing.T) {
	t.Parallel()
	for _, test := range documentstest.OutsideSchemaCorruptions {
		t.Run(test.Name, func(t *testing.T) {
			handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: apitest.PastTheRun})
			issue := apitest.CreateArtifactIssue(t, handler)
			artifact := testserver.CreateCorruptedDocument(t, handler, database, deps, issue.Key, "repair.md", test.Corrupt)

			repaired := apitest.MultipartRequest(t, handler, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]string{"name": "repair.md"},
				"repair.md", "text/markdown", []byte("repaired\n"), "alice")
			if repaired.Code != http.StatusCreated {
				t.Fatalf("a repairing upload naming no base = %d (want 201), body=%s", repaired.Code, repaired.Body.String())
			}
			text := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+artifact.ID+"/text", nil, "alice")
			if text.Code != http.StatusOK || !strings.Contains(text.Body.String(), `"markdown":"repaired\n"`) {
				t.Fatalf("read the repaired document: status=%d body=%s", text.Code, text.Body.String())
			}
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestRepairingUploadNamingABaseIsRefused(t *testing.T) {
	t.Parallel()
	for _, test := range documentstest.OutsideSchemaCorruptions {
		t.Run(test.Name, func(t *testing.T) {
			handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: apitest.PastTheRun})
			issue := apitest.CreateArtifactIssue(t, handler)
			artifact := testserver.CreateCorruptedDocument(t, handler, database, deps, issue.Key, "repair.md", test.Corrupt)
			versionsBefore := apitest.UploadedVersionCount(t, database, artifact.ID)

			refused := apitest.MultipartRequest(t, handler, "/api/v1/issues/"+issue.Key+"/artifacts",
				map[string]string{"name": "repair.md", "precondition": `{"document":"sha256:` + strings.Repeat("a", 64) + `"}`},
				"repair.md", "text/markdown", []byte("repaired\n"), "alice")
			if refused.Code != http.StatusConflict {
				t.Fatalf("a repairing upload naming a base = %d (want 409), body=%s", refused.Code, refused.Body.String())
			}
			conflict := apitest.DecodeBody[apitest.UploadPreconditionConflict](t, refused)
			if conflict.Code != "PRECONDITION_FAILED" {
				t.Fatalf("the refusal's code = %q, want PRECONDITION_FAILED: %s", conflict.Code, refused.Body.String())
			}
			if !strings.Contains(conflict.Error, "send it again naming no token") {
				t.Fatalf("the refusal reads %q, want it to say the document has no token and the repair names none", conflict.Error)
			}
			if strings.Contains(conflict.Error, "dispatch doc-read") {
				t.Fatalf("the refusal reads %q, want it not to send the caller after a token no document has", conflict.Error)
			}
			if after := apitest.UploadedVersionCount(t, database, artifact.ID); after != versionsBefore {
				t.Fatalf("the refused repair wrote: %d versions, want the %d standing before it", after, versionsBefore)
			}
			repaired := apitest.MultipartRequest(t, handler, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]string{"name": "repair.md"},
				"repair.md", "text/markdown", []byte("repaired\n"), "alice")
			if repaired.Code != http.StatusCreated {
				t.Fatalf("the repair naming no base after the refusal = %d (want 201), body=%s", repaired.Code, repaired.Body.String())
			}
		})
	}
}
