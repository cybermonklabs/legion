//go:build testhooks

package documents_test

import (
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A history preview whose runs an install overtakes between its two versions' reads compares both versions
// under the last installed schema, as a preview made after the installs does, so a callout that only
// an install respells is not named as changed.
//
//nolint:paralleltest // it swaps pmdoc's block schema for the whole process and sets an environment variable to claim it (pmdoctest.UseBlockSchema, t.Setenv).
func TestAHistoryPreviewInstallsOvertakeComparesUnderOneSchema(t *testing.T) {
	before := versions.Stored{Text: ":::callout{#c1}\nInside the callout.\n:::\n\nA paragraph.\n"}
	after := versions.Stored{Text: ":::callout{#c1}\nInside the callout.\n:::\n\nA paragraph, changed.\n"}
	uncreatable := pmdoc.BuiltSchemaVersion() + 1
	for name, installs := range map[string][]int{"one install": {1}, "two installs": {1, uncreatable}} {
		t.Run(name, func(t *testing.T) {
			pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindCreatableSince(t, uncreatable))
			reads, made := 0, 0
			changes, err := api.CompareVersionsForTest(t.Context(), before, after, func(int) {
				if reads++; reads%2 == 1 && made < len(installs) {
					made++
					if err := pmdoc.Install(pmdoctest.CalloutKindCreatableSince(t, installs[made-1])); err != nil {
						t.Fatalf("install %d during the preview: %v", made, err)
					}
				}
			})
			if err != nil || made != len(installs) {
				t.Fatalf("the preview across %d installs answered %v after %d of them", len(installs), err, made)
			}
			want, err := api.CompareVersionsForTest(t.Context(), before, after, nil)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(changes, want) {
				t.Errorf("the preview across the installs answered\n  %+v\nwant the last schema's\n  %+v", changes, want)
			}
		})
	}
}

// The route parses both versions between its schema checks and calls nothing a test can pause, so
// the installs run beside it, one after the other, over texts whose parse outlasts many of them.
//
//nolint:paralleltest // it swaps pmdoc's block schema for the whole process and sets an environment variable to claim it (pmdoctest.UseBlockSchema, t.Setenv).
func TestAChangeSetReadTwoInstallsOvertakeAnswers503(t *testing.T) {
	pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1))
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: time.Hour})
	apitest.CreateReferenceAPIProject(t, handler, "CORE")
	issue := apitest.CreateReferenceAPIIssue(t, handler, "CORE")
	text := strings.Repeat("A paragraph that both versions hold.\n\n", 3000)
	notes := apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "notes.md", text)
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "notes.md", text+"A paragraph of the later version.\n")
	read := func() *httptest.ResponseRecorder {
		t.Helper()
		return apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/artifacts/"+notes.Artifact.ID+"/changes?version_from=1&version_to=2", nil, "alice")
	}
	schemas := []pmdoc.BlockSchema{
		pmdoctest.CalloutKindCreatableSince(t, 1), pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1),
	}
	halt, stopped := make(chan struct{}), make(chan error, 1)
	stop := sync.OnceFunc(func() { close(halt) })
	t.Cleanup(stop)
	go func() {
		for install := 0; ; install++ {
			select {
			case <-halt:
				stopped <- nil
				return
			default:
			}
			if err := pmdoc.Install(schemas[install%len(schemas)]); err != nil {
				stopped <- err
				return
			}
		}
	}()
	overtaken := testwait.Until(t, "a change-set read that two installs overtook", func() (*httptest.ResponseRecorder, bool) {
		response := read()
		return response, response.Code != http.StatusOK
	})
	stop()
	if err := testwait.Receive(t, "the installs to stop", stopped); err != nil {
		t.Fatalf("install beside the change-set read: %v", err)
	}
	apitest.RequireSchemaOvertook(t, "the change-set read", overtaken, docs.ErrSchemaChangedDuringRead)
	apitest.RequireTaken(t, "the same read with no install", read(), http.StatusOK)
}
