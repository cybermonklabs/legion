//go:build testhooks

package delivery_test

import (
	"net/http"
	"regexp"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
)

var versionsAddress = regexp.MustCompile(`/api/v1/artifacts/[0-9a-f-]+/versions(?:/[0-9]+)?`)

func TestTheRetiredDocumentRefusalNamesAReadableAddressOfItsVersions(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: time.Hour})
	apitest.CreateReferenceAPIProject(t, handler, "CORE")
	issue := apitest.CreateSpecIssue(t, handler, "CORE", "A spec.\n")
	notes := testserver.UploadIssueDocument(t, handler, issue.Key, "notes.md", "Notes on the census.\n")
	apitest.RetireTestDocument(t, database, notes.ID)

	refused := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+notes.ID+"/versions",
		map[string]any{"summary": "Named once the document was retired."}, "alice")
	if refused.Code != http.StatusConflict || apitest.ResponseCode(t, refused) != "DOCUMENT_RETIRED" {
		t.Fatalf("a named version of the retired notes.md: status=%d body=%s, want 409 DOCUMENT_RETIRED", refused.Code, refused.Body.String())
	}
	named := versionsAddress.FindString(refused.Body.String())
	if named == "" {
		t.Fatalf("the DOCUMENT_RETIRED refusal names no address of the document's versions: %s", refused.Body.String())
	}
	read := apitest.DispatchRequest(t, handler, http.MethodGet, named, nil, "alice")
	if read.Code != http.StatusOK {
		t.Errorf("GET %s, the address the DOCUMENT_RETIRED refusal names for the retired document's versions: status=%d body=%s, want 200",
			named, read.Code, read.Body.String())
	}
}
