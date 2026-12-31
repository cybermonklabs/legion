//go:build testhooks

package documents_test

import (
	"net/http"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/files/filestest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func forEachFileStore(t *testing.T, check func(t *testing.T, handler http.Handler, database *store.Store, issueKey string, memory *filestest.Memory)) {
	t.Helper()
	for _, withStore := range []bool{false, true} {
		name := "in its row"
		if withStore {
			name = "in a file store"
		}
		t.Run(name, func(t *testing.T) {
			options := testserver.TestServerOptions{Settle: time.Hour}
			var memory *filestest.Memory
			if withStore {
				memory = filestest.NewMemory()
				options.Files = memory
			}
			handler, database, _ := testserver.NewTestServer(t, options)
			apitest.CreateReferenceAPIProject(t, handler, "CORE")
			issue := apitest.CreateSpecIssue(t, handler, "CORE", "A spec.\n")
			check(t, handler, database, issue.Key, memory)
		})
	}
}

func TestAFileUploadUnderARetiredDocumentsNameIsRefusedAsRetiredWithOrWithoutAFileStore(t *testing.T) {
	t.Parallel()
	forEachFileStore(t, func(t *testing.T, handler http.Handler, database *store.Store, issueKey string, memory *filestest.Memory) {
		notes := testserver.UploadIssueDocument(t, handler, issueKey, "notes.md", "Notes on the census.\n")
		apitest.RetireTestDocument(t, database, notes.ID)

		refused := apitest.MultipartRequest(t, handler, "/api/v1/issues/"+issueKey+"/artifacts",
			map[string]string{"name": "notes.md"}, "notes.md", "text/plain", []byte("plain text\n"), "alice")
		if refused.Code != http.StatusConflict || apitest.ResponseCode(t, refused) != "DOCUMENT_RETIRED" {
			t.Errorf("a file upload under the name of the retired notes.md: status=%d body=%s, want 409 DOCUMENT_RETIRED, as the upload route's words say",
				refused.Code, refused.Body.String())
		}
		if memory != nil && memory.Len() != 0 {
			t.Errorf("the file store holds %d objects after the refused upload, want none", memory.Len())
		}
	})
}

// before its object is written (refuseUploadBeforeItsObject), so no object is left that no row
func TestAFileNamedDecisionsMdOnAnIssueIsRefusedBeforeItsObjectIsWritten(t *testing.T) {
	t.Parallel()
	forEachFileStore(t, func(t *testing.T, handler http.Handler, _ *store.Store, issueKey string, memory *filestest.Memory) {
		refused := apitest.MultipartRequest(t, handler, "/api/v1/issues/"+issueKey+"/artifacts",
			map[string]string{"name": "decisions.md"}, "decisions.md", "text/plain", []byte("We chose Postgres.\n"), "alice")
		if refused.Code != http.StatusConflict || apitest.ResponseCode(t, refused) != apicode.DecisionsAreNodes.V1Name() {
			t.Errorf("a file upload named decisions.md on %s: status=%d body=%s, want 409 %s",
				issueKey, refused.Code, refused.Body.String(), apicode.DecisionsAreNodes.V1Name())
		}
		if memory != nil && memory.Len() != 0 {
			t.Errorf("the file store holds %d objects after the refused upload of decisions.md, want none: no row names them", memory.Len())
		}
	})
}
