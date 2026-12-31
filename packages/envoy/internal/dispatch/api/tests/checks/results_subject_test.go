//go:build testhooks

package checks_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/checkstest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

const subjectChecks = ":::check{#k5 when=\"after_merge\" subject=\"production\" program=\"dispatch\"}\n" +
	"Production answers at the deploy's commit.\n" +
	":::\n\n" +
	":::check{#k6 when=\"default_branch\" subject=\"graph\"}\n" +
	"The graph answers at the default branch.\n" +
	":::\n\n" +
	":::check{#k1}\n" +
	"The server builds.\n" +
	":::\n"

func TestACheckBlockServesItsSubjectAndProgram(t *testing.T) {
	t.Parallel()
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := apitest.CreateInteractionIssue(t, handler, "RESSP", "Subject and program", "A spec\n")
	owner := "/api/v1/issues/" + issue.Key

	apitest.UploadDocument(t, handler, owner, "verification.md", subjectChecks)
	staging := apitest.DispatchRequest(t, handler, http.MethodPost, owner+"/artifacts", map[string]any{
		"name": "staging.md", "content": ":::check{#k7 subject=\"staging\"}\nA subject outside the three.\n:::\n",
	}, "alice")
	requireMarkdownRefused(t, staging, "a subject outside the three")

	checks := checkstest.ServedCheckMembers(t, handler, issue.Key)
	checkstest.RequireCheckMember(t, checks, "k5", "subject", `"production"`)
	checkstest.RequireCheckMember(t, checks, "k5", "program", `"dispatch"`)
	checkstest.RequireCheckMember(t, checks, "k6", "subject", `"graph"`)
	checkstest.RequireCheckMember(t, checks, "k6", "program", "")
	checkstest.RequireCheckMember(t, checks, "k1", "subject", "")
	checkstest.RequireCheckMember(t, checks, "k1", "program", "")
}

func TestAnAuthorWritesACheckSubjectAndProgram(t *testing.T) {
	t.Parallel()
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := apitest.CreateInteractionIssue(t, handler, "RESAW", "An author's marks", apitest.TwoRequirements)
	owner := "/api/v1/issues/" + issue.Key
	opening := `:::check{#k8 serves="dispatch://` + issue.Key + `/spec#b-r1" surface="cli"` +
		` run="go test ./internal/dispatch/api" when="after_merge" negative_control="Stop the server and watch the read fail."`
	words := "\nProduction answers the results read at the deploy's commit.\n:::\n"
	apitest.UploadDocument(t, handler, owner, "verification.md", opening+"}"+words)
	kept := []struct{ name, want string }{
		{"serves", `["dispatch://` + issue.Key + `/spec#b-r1"]`},
		{"surface", `"cli"`},
		{"run", `"go test ./internal/dispatch/api"`},
		{"when", `"after_merge"`},
		{"negative_control", `"Stop the server and watch the read fail."`},
	}
	before := checkstest.ServedCheckMembers(t, handler, issue.Key)
	checkstest.RequireCheckMember(t, before, "k8", "subject", "")
	checkstest.RequireCheckMember(t, before, "k8", "program", "")
	for _, member := range kept {
		checkstest.RequireCheckMember(t, before, "k8", member.name, member.want)
	}

	pass := testserver.RecordStored(t, handler, issue.Key, "k8", apitest.MergeCommit)
	apitest.UploadDocument(t, handler, owner, "verification.md", opening+` subject="production" program="dispatch"}`+words)

	after := checkstest.ServedCheckMembers(t, handler, issue.Key)
	checkstest.RequireCheckMember(t, after, "k8", "subject", `"production"`)
	checkstest.RequireCheckMember(t, after, "k8", "program", `"dispatch"`)
	for _, member := range kept {
		checkstest.RequireCheckMember(t, after, "k8", member.name, member.want)
	}
	switch moved := apitest.ResultRead(t, apitest.ReadResults(t, handler, issue.Key), "k8", pass.ID).CheckWordsMoved; {
	case moved == nil:
		t.Errorf("the pass recorded at k8's version %d carries no check_words_moved after the edit, want true", pass.CheckVersion)
	case !*moved:
		t.Errorf("the pass recorded at k8's version %d reads check_words_moved false after the edit, want true: a check's digest covers its opening line",
			pass.CheckVersion)
	}
}

func requireMarkdownRefused(t *testing.T, response *httptest.ResponseRecorder, what string) {
	t.Helper()
	answer := apitest.DecodeBody[struct {
		Code string `json:"code"`
	}](t, response)
	if response.Code != http.StatusBadRequest || answer.Code != "INVALID_MARKDOWN" {
		t.Errorf("%s: status=%d body=%s, want 400 INVALID_MARKDOWN", what, response.Code, response.Body.String())
	}
}
