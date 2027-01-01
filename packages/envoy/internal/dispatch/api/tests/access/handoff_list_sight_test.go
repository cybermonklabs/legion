//go:build testhooks

package access_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

func TestAHandoffListForATokenIsAnsweredAlikeAtBothAddresses(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	other := rig.Issue(t, apitest.PrivateTestProject, "An issue of another project", nil)
	apitest.RecordedHandoff(t, rig.Handler, other, "plan", `{}`)
	read := func() (old, final *httptest.ResponseRecorder) {
		return rig.Send(t, apitest.ScopedToken, http.MethodGet, "/api/v2/issues/"+other+"/handoffs", nil),
			rig.Send(t, apitest.ScopedToken, http.MethodGet, "/api/v2/handoffs?issue="+other, nil)
	}
	type list struct {
		Items json.RawMessage `json:"items"`
		Total int             `json:"total"`
	}
	old, final := read()
	want := apitest.DecodeBody[list](t, apitest.WantStatus(t, "the list at the issue's address", old, http.StatusOK))
	if got := apitest.DecodeBody[list](t, apitest.WantStatus(t, "the list at /handoffs", final, http.StatusOK)); want.Total != 1 || got.Total != want.Total || string(got.Items) != string(want.Items) {
		t.Errorf("/handoffs lists %s of %d, want the one handoff of the issue's address, %s of %d", got.Items, got.Total, want.Items, want.Total)
	}
	rig.MakePrivate(t)
	old, final = read()
	requireOneHandoffAnswer(t, "a token lists the handoffs of an issue outside its project", old, final, http.StatusNotFound, "ISSUE_NOT_FOUND")
}

func TestTheHandoffsOfAnIssueHiddenFromAPersonAnswerAsThoseOfAMissingOne(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	testserver.SeedMember(t, rig.Database, rig.Deps, apitest.UnlistedPerson, "full", "")
	testserver.SeedMember(t, rig.Database, rig.Deps, apitest.ListedPerson, "full", apitest.PrivateTestProject)
	testserver.SeedMember(t, rig.Database, rig.Deps, "restricted@example.com", "restricted", apitest.BrokerTestProject)
	hidden := rig.Issue(t, apitest.PrivateTestProject, "A hidden issue", nil)
	id := apitest.RecordedHandoff(t, rig.Handler, hidden, "plan", `{"note":"hidden"}`).ID
	rig.MakePrivate(t)
	missing := apitest.PrivateTestProject + "-999"
	for _, person := range []string{apitest.UnlistedPerson, "restricted@example.com"} {
		read := func(path string) *httptest.ResponseRecorder {
			return apitest.DispatchRequest(t, rig.Handler, http.MethodGet, path, nil, person)
		}
		for _, query := range []string{"", "&include=body", "&phase=plan", "&limit=0", "&ids=" + id} {
			requireOneHandoffAnswer(t, person+" lists a hidden issue's handoffs with "+query,
				read("/api/v2/issues/"+hidden+"/handoffs"), read("/api/v2/handoffs?issue="+hidden+query), http.StatusNotFound, "ISSUE_NOT_FOUND")
			for _, difference := range apitest.AnswerDifferences(read("/api/v2/handoffs?issue="+hidden+query), read("/api/v2/handoffs?issue="+missing+query), strings.NewReplacer(missing, hidden)) {
				t.Errorf("%s, a hidden issue's handoffs with %q: %s", person, query, difference)
			}
		}
	}
	if shown := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, "/api/v2/handoffs?issue="+hidden, nil, apitest.ListedPerson); shown.Code != http.StatusOK || !strings.Contains(shown.Body.String(), id) {
		t.Errorf("a listed person reads %d %s, want the handoff %s", shown.Code, shown.Body.String(), id)
	}
}
