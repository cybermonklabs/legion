package api

// spec_form_v2_test.go holds POST /api/v2/artifacts/{id}/approval-requests to the spec_form POST
// /api/v1/artifacts/{id}/approval-requests answers (R11 of dispatch://INFRA-6278/spec): both routes
// run requestApproval, so a request of a document in the form's scope answers the same summary on
// each version, and a request of a document out of the scope answers none on either.

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
)

// approvalSpecForm is what an approval request's answer says of the form: the version it names,
// its spec_form, and whether the answer carries the spec_form key at all.
type approvalSpecForm struct {
	version  int
	specForm *specFormSummary
	present  bool
}

// approvalSpecFormOf reads response, an approval request's answer that opened, handed back or
// left standing the request.
func approvalSpecFormOf(t *testing.T, what string, response *httptest.ResponseRecorder) approvalSpecForm {
	t.Helper()
	if response.Code != http.StatusCreated && response.Code != http.StatusOK {
		t.Fatalf("%s: status=%d body=%s, want 201 or 200", what, response.Code, response.Body.String())
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(response.Body.Bytes(), &fields); err != nil {
		t.Fatalf("decode %s's answer %s: %v", what, response.Body.String(), err)
	}
	var read approvalSpecForm
	if err := json.Unmarshal(fields["version"], &read.version); err != nil {
		t.Fatalf("decode %s's version in %s: %v", what, response.Body.String(), err)
	}
	raw, present := fields["spec_form"]
	if !present {
		return read
	}
	read.present = true
	if err := json.Unmarshal(raw, &read.specForm); err != nil {
		t.Fatalf("decode %s's spec_form %s: %v", what, raw, err)
	}
	return read
}

// TestTheV2ApprovalRequestAnswersTheSpecFormTheV1RequestAnswers is c-approval-spec-form
// (dispatch://INFRA-6278's verification document): under a root whose list of terms holds three
// terms, the approval request of a spec in the form's scope answers on /api/v2 the spec_form the
// /api/v1 request answers for the same document and version - the root, the texts read, 3 terms
// and nothing unread - and the request of a spec out of the scope answers no spec_form on either
// version. Each /api/v2 answer holds to the committed /api/v2 document.
func TestTheV2ApprovalRequestAnswersTheSpecFormTheV1RequestAnswers(t *testing.T) {
	t.Parallel()
	tree := newSpecFormTree(t, testServerOptions{specRoots: "ACME-1"})
	approveTermsMd(t, tree, tree.root, termsMd(
		termLine("session", sessionDefinition),
		termLine("lease", leaseDefinition),
		termLine("heartbeat", "The registration that a session sends again every 90 seconds."),
	))
	contract := newTourContract(t)
	const pattern = "/api/v2/artifacts/{id}/approval-requests"
	var route apiRoute
	for _, mounted := range (&server{}).routes() {
		if mounted.Method == http.MethodPost && mounted.Pattern == pattern {
			route = mounted
		}
	}
	if route.Pattern == "" {
		t.Fatalf("the table mounts no POST %s", pattern)
	}
	spec := "# Spec\n\n" + formRequirement("shown", "Dispatch shows each record.")

	for _, test := range []struct {
		name    string
		issue   formIssue
		inScope bool
	}{
		{"a spec in the form's scope", createFormIssue(t, tree.handler, tree.root, "A spec in the form's scope", spec), true},
		{"a spec out of the form's scope", createFormIssue(t, tree.handler, tree.outside, "A spec out of the form's scope", spec), false},
	} {
		t.Run(test.name, func(t *testing.T) {
			v1 := approvalSpecFormOf(t, "the /api/v1 request", requestFormApprovalOn(t, tree.handler, apiV1, test.issue.PrimaryArtifactID, nil))
			answer := requestFormApprovalOn(t, tree.handler, apiV2, test.issue.PrimaryArtifactID, nil)
			v2 := approvalSpecFormOf(t, "the /api/v2 request", answer)
			contract.hold(t, route, answer)
			if v2.version != v1.version {
				t.Fatalf("the /api/v2 request names version %d, the /api/v1 request version %d; want one version", v2.version, v1.version)
			}
			if !test.inScope {
				if v1.present || v2.present {
					t.Errorf("out of the form's scope, the /api/v1 request answered spec_form %#v (present=%v) and the /api/v2 request %#v (present=%v); want none on either",
						v1.specForm, v1.present, v2.specForm, v2.present)
				}
				return
			}
			if !v1.present || v1.specForm == nil || v1.specForm.Root != tree.root || len(v1.specForm.Texts) == 0 ||
				v1.specForm.Terms != 3 || len(v1.specForm.Unread) != 0 {
				t.Fatalf("the /api/v1 request answered spec_form %#v (present=%v); want root %s, the texts it read, 3 terms and nothing unread",
					v1.specForm, v1.present, tree.root)
			}
			if !v2.present || !reflect.DeepEqual(v2.specForm, v1.specForm) {
				t.Errorf("the /api/v2 request answered spec_form %#v (present=%v); want the /api/v1 request's %#v", v2.specForm, v2.present, v1.specForm)
			}
		})
	}
}
