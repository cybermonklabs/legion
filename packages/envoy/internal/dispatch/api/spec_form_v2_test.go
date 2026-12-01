package api

// spec_form_v2_test.go holds the form of The Spec on /api/v2 to what /api/v1 answers of it (R6 and
// R11 of dispatch://INFRA-6278/spec). GET /api/v2/artifacts/{id}/spec-form answers the body GET
// /api/v1/artifacts/{id}/spec-form answers, and refuses what it refuses, since both read the form
// through one core (readSpecForm). POST /api/v2/artifacts/{id}/approval-requests answers the
// spec_form POST /api/v1/artifacts/{id}/approval-requests answers: both routes run requestApproval,
// so a request of a document in the form's scope answers the same summary on each version, and a
// request of a document out of the scope answers none on either.

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// mountedV2Route is the row of the table that mounts method pattern, an /api/v2 route.
func mountedV2Route(t *testing.T, method, pattern string) apiRoute {
	t.Helper()
	for _, mounted := range (&server{}).routes() {
		if mounted.Method == method && mounted.Pattern == pattern {
			return mounted
		}
	}
	t.Fatalf("the table mounts no %s %s", method, pattern)
	return apiRoute{}
}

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
	route := mountedV2Route(t, http.MethodPost, "/api/v2/artifacts/{id}/approval-requests")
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

// specFormPattern is the /api/v2 route of the read of the form of The Spec.
const specFormPattern = "/api/v2/artifacts/{id}/spec-form"

// specFormTarget is the read of the form of artifactID on version with query ("" for none).
func specFormTarget(version apiVersion, artifactID, query string) string {
	target := versionPrefix(version) + "/artifacts/" + artifactID + "/spec-form"
	if query != "" {
		target += "?" + query
	}
	return target
}

// specFormAnswer is the read of the form of artifactID on version with query, as alice reads it.
func specFormAnswer(t *testing.T, handler http.Handler, version apiVersion, artifactID, query string) *httptest.ResponseRecorder {
	t.Helper()
	return dispatchRequest(t, handler, http.MethodGet, specFormTarget(version, artifactID, query), nil, "alice")
}

// TestTheV2SpecFormReadAnswersTheV1Read is c-spec-form (dispatch://INFRA-6278's verification
// document): under a root where two approved specs define lease, so the one that moved in later
// defines it a second time, and where an approved document's version is one Dispatch cannot read,
// GET /api/v2/artifacts/{id}/spec-form answers for a version that breaks the form of The Spec, and
// for one that keeps it, the body GET /api/v1/artifacts/{id}/spec-form answers for the same id and
// version: every member and its value, findings_total, finding_lines, terms with each term's issue,
// and unread included. Each version is read by its number and as the latest settled version, and
// each /api/v2 answer holds to the committed /api/v2 document.
func TestTheV2SpecFormReadAnswersTheV1Read(t *testing.T) {
	t.Parallel()
	tree := newSpecFormTree(t, testServerOptions{specRoots: "ACME-1"})
	first := createFormIssue(t, tree.handler, tree.root, "Defines lease first", specWithTerms(termLine("lease", leaseDefinition)))
	approveFormDocument(t, tree.handler, first.PrimaryArtifactID)
	second := createFormIssue(t, tree.handler, tree.outside, "Defines lease again", specWithTerms(termLine("lease", otherLease)))
	approveFormDocument(t, tree.handler, second.PrimaryArtifactID)
	reparentFormIssue(t, tree.handler, second.Key, tree.root)
	unreadable := createFormIssue(t, tree.handler, tree.root, "Approved, then unreadable", "# Spec\n\n"+formRequirement("kept", "Dispatch keeps each record."))
	approveFormDocument(t, tree.handler, unreadable.PrimaryArtifactID)
	clean := createFormIssue(t, tree.handler, tree.root, "Keeps the form", "# Spec\n\n"+formRequirement("shown", "Dispatch shows each record."))
	awaitSettled(t, tree.database, first.PrimaryArtifactID, second.PrimaryArtifactID, unreadable.PrimaryArtifactID, clean.PrimaryArtifactID)
	storeUnreadableVersion(t, tree.database, unreadable.PrimaryArtifactID, 1)
	contract := newTourContract(t)
	route := mountedV2Route(t, http.MethodGet, specFormPattern)

	for _, test := range []struct {
		name   string
		issue  formIssue
		breaks bool
	}{
		{"a version that breaks the form", second, true},
		{"a version that keeps the form", clean, false},
	} {
		for _, query := range []string{"version=1", ""} {
			t.Run(test.name+" ("+query+")", func(t *testing.T) {
				v1 := specFormAnswer(t, tree.handler, apiV1, test.issue.PrimaryArtifactID, query)
				v2 := specFormAnswer(t, tree.handler, apiV2, test.issue.PrimaryArtifactID, query)
				if v1.Code != http.StatusOK || v2.Code != http.StatusOK {
					t.Fatalf("/api/v1 answered %d %s and /api/v2 %d %s; want 200 on both", v1.Code, v1.Body.String(), v2.Code, v2.Body.String())
				}
				read := decodeBody[specFormRead](t, v1)
				lease := slices.IndexFunc(read.Terms, func(term specFormTerm) bool { return term.Term == "lease" })
				namesUnreadable := slices.ContainsFunc(read.Unread, func(unread specFormUnread) bool {
					return unread.ArtifactID == unreadable.PrimaryArtifactID && unread.Issue == unreadable.Key
				})
				if read.Version != 1 || (read.FindingsTotal > 0) != test.breaks || (len(read.FindingLines) > 0) != test.breaks ||
					read.RefusesApproval != test.breaks || lease < 0 || read.Terms[lease].Issue != first.Key || !namesUnreadable {
					t.Fatalf("setup: /api/v1 answered %s; want version 1, findings and their lines when the version breaks the form (%v), lease of %s among the terms, and %s's version 1 in unread",
						v1.Body.String(), test.breaks, first.Key, unreadable.Key)
				}
				if want, got := decodeBody[map[string]any](t, v1), decodeBody[map[string]any](t, v2); !reflect.DeepEqual(got, want) {
					t.Errorf("/api/v2 answered\n%s\nwant the /api/v1 body\n%s", v2.Body.String(), v1.Body.String())
				}
				contract.hold(t, route, v2)
			})
		}
	}
}

// TestTheV2SpecFormReadRefusesAsTheV1ReadRefuses is the refusals of c-spec-form: each refusal GET
// /api/v1/artifacts/{id}/spec-form answers, GET /api/v2/artifacts/{id}/spec-form answers at the same
// status and with a code its operation lists - an id no artifact has, a file, a version the
// document does not have, a version below 1, a version above 2147483647, and a document left with
// no version - while a query key the route does not declare is 400 QUERY_KEY_UNKNOWN on /api/v2
// alone, and a person's read-only token reads the form on both. 2147483647 is the largest number
// the store's version column holds: it names a version like any other, one the document does not
// have, and a number above it names none, so it is refused as version 0 is and never reaches the
// store, which would fail on it.
func TestTheV2SpecFormReadRefusesAsTheV1ReadRefuses(t *testing.T) {
	t.Parallel()
	tree := newSpecFormTree(t, testServerOptions{specRoots: "ACME-1"})
	spec := createFormIssue(t, tree.handler, tree.root, "A spec the reads refuse around", "# Spec\n\n"+formRequirement("shown", "Dispatch shows each record."))
	uploaded := multipartRequest(t, tree.handler, "/api/v1/agents/session-spec-form-file/artifacts", map[string]string{"name": "report.txt"},
		"report.txt", "text/plain", []byte("A report, which holds no text of The Spec.\n"), "alice")
	if uploaded.Code != http.StatusCreated {
		t.Fatalf("upload a file: status=%d body=%s", uploaded.Code, uploaded.Body.String())
	}
	file := decodeBody[uploadedArtifact](t, uploaded).Artifact
	unversioned := uploadFormDocument(t, tree.handler, tree.outside, "notes.md", "# Notes\n\nNo version of these notes is left.\n")
	awaitSettled(t, tree.database, spec.PrimaryArtifactID, unversioned.ID)
	// No route leaves a document with no version: its versions are taken out from under it once
	// the document service has closed its rooms, so nothing settles what is no longer there.
	if err := tree.deps.Docs.Quiesce(context.Background()); err != nil {
		t.Fatalf("quiesce the documents: %v", err)
	}
	seedExec(t, tree.database, "the notes' versions out", `delete from artifact_versions where artifact_id = $1`, unversioned.ID)
	seedExec(t, tree.database, "the notes' updates out", `delete from doc_updates where artifact_id = $1`, unversioned.ID)
	reader := mintPersonalToken(t, tree.handler, "alice", "spec-form reader", []string{model.ScopeRead}).Token
	contract := newTourContract(t)
	route := mountedV2Route(t, http.MethodGet, specFormPattern)

	for _, test := range []struct {
		name  string
		id    string
		query string
		// token is the bearer token the read is sent under, "" for alice's cookie.
		token string
		// v1 and v2 are the code each version refuses the read with, the zero Code for a 200.
		v1, v2 apicode.Code
	}{
		{name: "an id no artifact has", id: uuid.NewString(), v1: apicode.ArtifactNotFound, v2: apicode.ArtifactNotFound},
		{name: "a file", id: file.ID, v1: apicode.NotDocument, v2: apicode.NotDocument},
		{name: "a version the document does not have", id: spec.PrimaryArtifactID, query: "version=999", v1: apicode.VersionNotFound, v2: apicode.VersionNotFound},
		{name: "the largest version the store holds", id: spec.PrimaryArtifactID, query: "version=2147483647", v1: apicode.VersionNotFound, v2: apicode.VersionNotFound},
		{name: "version 0", id: spec.PrimaryArtifactID, query: "version=0", v1: apicode.InvalidQuery, v2: apicode.InvalidQuery},
		{name: "a version above the largest the store holds", id: spec.PrimaryArtifactID, query: "version=2147483648", v1: apicode.InvalidQuery, v2: apicode.InvalidQuery},
		{name: "a document with no settled version", id: unversioned.ID, v1: apicode.NoVersion, v2: apicode.NoVersion},
		{name: "a query key the route does not declare", id: spec.PrimaryArtifactID, query: "zz_undeclared=1", v2: apicode.QueryKeyUnknown},
		{name: "a person's read-only token", id: spec.PrimaryArtifactID, query: "version=1", token: reader},
	} {
		t.Run(test.name, func(t *testing.T) {
			for _, version := range []apiVersion{apiV1, apiV2} {
				want := map[apiVersion]apicode.Code{apiV1: test.v1, apiV2: test.v2}[version]
				var response *httptest.ResponseRecorder
				if test.token == "" {
					response = specFormAnswer(t, tree.handler, version, test.id, test.query)
				} else {
					response = agentRequest(t, tree.handler, http.MethodGet, specFormTarget(version, test.id, test.query), nil, test.token)
				}
				if want.IsZero() {
					if response.Code != http.StatusOK {
						t.Fatalf("%s answered %d %s, want 200", versionPrefix(version), response.Code, response.Body.String())
					}
					if version == apiV2 {
						contract.hold(t, route, response)
					}
					continue
				}
				name, status, _ := codePair(version, want)
				if code, _ := refusalOf(t, response); response.Code != status || code != name {
					t.Fatalf("%s answered %d %s, want %d %s", versionPrefix(version), response.Code, response.Body.String(), status, name)
				}
				if version == apiV2 {
					contract.holdRefusalAnswer(t, route, response, want)
				}
			}
		})
	}
}
