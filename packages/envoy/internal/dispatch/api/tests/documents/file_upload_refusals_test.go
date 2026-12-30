//go:build testhooks

package documents_test

import (
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/files/filestest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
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

// A picture upload whose expected_picture_ref names another address than the upload would create is refused
// 412 PRECONDITION_FAILED before its object is written (refuseUploadBeforeItsObject), both for a new file and for
// the next version of a stored one; an upload that names its own address is stored.
func TestAPictureUploadNamingAnotherAddressIsRefusedBeforeItsObjectIsWritten(t *testing.T) {
	t.Parallel()
	forEachFileStore(t, func(t *testing.T, handler http.Handler, _ *store.Store, issueKey string, memory *filestest.Memory) {
		objects := func() int {
			if memory == nil {
				return 0
			}
			return memory.Len()
		}
		address := "dispatch://" + issueKey + "/artifact/shot-png@v"
		for index, step := range []struct {
			name, expected string
			status         int
		}{
			{"a new file that names its second version", address + "2", http.StatusPreconditionFailed},
			{"a new file that names its first version", address + "1", http.StatusCreated},
			{"the next version that names the first", address + "1", http.StatusPreconditionFailed},
			{"the next version that names itself", address + "2", http.StatusCreated},
		} {
			before := objects()
			answered := apitest.MultipartRequest(t, handler, "/api/v1/issues/"+issueKey+"/artifacts",
				map[string]string{"name": "shot.png", "expected_picture_ref": step.expected}, "shot.png", "image/png",
				apitest.PngBytes(fmt.Sprintf("picture %d", index)), "alice")
			if answered.Code != step.status {
				t.Fatalf("%s: status=%d body=%s, want %d", step.name, answered.Code, answered.Body.String(), step.status)
			}
			switch {
			case step.status != http.StatusCreated:
				if code := apitest.ResponseCode(t, answered); code != apicode.PreconditionFailed.V1Name() {
					t.Errorf("%s: refused %s, want %s", step.name, code, apicode.PreconditionFailed.V1Name())
				}
				if after := objects(); after != before {
					t.Errorf("%s: the file store holds %d objects after the refusal, %d before; no row names the new one", step.name, after, before)
				}
			case memory != nil && objects() != before+1:
				t.Errorf("%s: the file store holds %d objects after the upload, want %d", step.name, objects(), before+1)
			}
		}
	})
}
