//go:build testhooks

package documents_test

import (
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/files/filestest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

// (RefuseUploadBeforeItsObject) reads a project's documents as it reads an issue's, so it reads the
func TestAProjectFileUploadUnderARetiredDocumentsNameIsRefusedAsRetiredWithOrWithoutAFileStore(t *testing.T) {
	t.Parallel()
	forEachFileStore(t, func(t *testing.T, handler http.Handler, database *store.Store, _ string, memory *filestest.Memory) {
		design := testserver.CreateProjectDocument(t, handler, "CORE", "design.md", "# Design\n")
		apitest.RetireTestDocument(t, database, design.ID)
		refused := apitest.MultipartRequest(t, handler, "/api/v2/projects/CORE/artifacts",
			map[string]string{"name": "design.md"}, "design.md", "text/plain", []byte("plain text\n"), "alice")
		if refused.Code != http.StatusConflict || apitest.ResponseCode(t, refused) != "DOCUMENT_RETIRED" {
			t.Errorf("a file upload to the project under the name of the retired design.md: status=%d body=%s, want 409 DOCUMENT_RETIRED",
				refused.Code, refused.Body.String())
		}
		if memory != nil && memory.Len() != 0 {
			t.Errorf("the file store holds %d objects after the refused upload, want none", memory.Len())
		}
	})
}
