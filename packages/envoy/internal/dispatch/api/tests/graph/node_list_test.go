//go:build testhooks

package graph_test

import (
	"net/http"
	"net/url"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

func TestANodeListIsAskedForInExactlyOneWay(t *testing.T) {
	t.Parallel()
	rig := testserver.NewReasoningRig(t)
	issue := "issue=" + rig.Issue
	refs, on, person := "ref="+url.QueryEscape(rig.Spec), "on="+url.QueryEscape(rig.Spec), "person=alice"
	for _, asked := range []struct {
		name, query, input string
	}{
		{"none of the four", "", "ref"},
		{"none of the four beside a limit", "limit=1", "ref"},
		{"ref and issue", refs + "&" + issue + "&kind=lens", "issue"},
		{"ref and on", refs + "&" + on, "on"},
		{"issue and person", issue + "&kind=lens&" + person, "person"},
		{"on and person", on + "&" + person, "person"},
		{"an issue with no kind and no state", issue, "kind"},
		{"an issue with a kind and a state", issue + "&kind=lens&state=proposed", "state"},
		{"an issue with a kind that it does not list", issue + "&kind=block", "kind"},
		{"a view beside another kind than decision", issue + "&kind=lens&view=spec-marks", "view"},
		{"a kind with no issue", on + "&kind=lens", "kind"},
		{"a state with no issue", person + "&state=proposed", "state"},
		{"a project with no person", issue + "&kind=lens&project=RSN", "project"},
		{"an offset with no person", issue + "&kind=lens&offset=1", "offset"},
	} {
		answer := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, "/api/v2/nodes?"+asked.query, nil, "alice")
		refusal := apitest.DecodeBody[struct {
			Code  string `json:"code"`
			Input string `json:"input"`
		}](t, answer)
		if answer.Code != http.StatusBadRequest || refusal.Code != "INVALID_INPUT" || refusal.Input != asked.input {
			t.Errorf("%s: status=%d body=%s, want 400 INVALID_INPUT that names %s", asked.name, answer.Code, answer.Body.String(), asked.input)
		}
	}
	for _, query := range []string{refs, issue + "&kind=constraint", issue + "&state=proposed", issue + "&kind=decision&view=spec-marks", on, person, person + "&project=RSN"} {
		if answer := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, "/api/v2/nodes?"+query, nil, "alice"); answer.Code != http.StatusOK {
			t.Errorf("GET /api/v2/nodes?%s: status=%d body=%s, want 200", query, answer.Code, answer.Body.String())
		}
	}
}
