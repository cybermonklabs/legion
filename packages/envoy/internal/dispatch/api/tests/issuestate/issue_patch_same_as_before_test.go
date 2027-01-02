//go:build testhooks

package issuestate_test

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
)

func TestAChangeOfAnIssueStoresWhatItsOldAddressStores(t *testing.T) {
	t.Parallel()
	w := newIssuePatchWorld(t)
	person := w.person(apitest.BrokerTestPerson, "a person on the project", apitest.PrivateTestProject)
	for _, write := range issuePatchCases() {
		t.Run(write.name, func(t *testing.T) {
			old, patched := w.issue(t, person.project, write), w.issue(t, person.project, write)
			before := ofNoIssue(w.stored(t, old), old)
			oldBody, _ := write.body(apitest.ReadMarkedIssueState(t, w.Database, old).LastSeq)
			_, patchBody := write.body(apitest.ReadMarkedIssueState(t, w.Database, patched).LastSeq)

			was, _ := w.sent(t, person.request(t, write.method, "/api/v2/issues/"+old+write.path, oldBody))
			apitest.WantStatus(t, "the write at the old address", was, http.StatusOK)
			is, _ := w.sent(t, person.request(t, http.MethodPatch, "/api/v2/issues/"+patched, patchBody))
			apitest.WantStatus(t, "the change", is, http.StatusOK)

			want := ofNoIssue(w.stored(t, old), old)
			if want == before {
				t.Fatalf("the write at the old address stored nothing: %s", want)
			}
			if got := ofNoIssue(w.stored(t, patched), patched); got != want {
				t.Errorf("the change stored\n%s\nand the old address\n%s", got, want)
			}
		})
	}
}
