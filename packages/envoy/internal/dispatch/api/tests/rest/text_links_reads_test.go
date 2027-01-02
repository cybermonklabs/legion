//go:build testhooks

package rest_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
)

// documentLinksRead is what each read that takes links from text_links says of the links of one document.
func documentLinksRead(t *testing.T, handler http.Handler, issue, login string) string {
	t.Helper()
	var read []string
	get := func(path string) *httptest.ResponseRecorder {
		t.Helper()
		return apitest.WantStatus(t, path, apitest.DispatchRequest(t, handler, http.MethodGet, path, nil, login), http.StatusOK)
	}
	plan := apitest.DecodeBody[displaymodel.IssueTreeRead](t, get("/api/v2/issues/"+issue+"/tree?view=plan"))
	for _, link := range plan.Tuples {
		if link.Kind == "needs" || link.Kind == "serves" {
			read = append(read, fmt.Sprintf("%s %s %s", strings.TrimPrefix(link.From.ID, issue+"/"), link.Kind, strings.TrimPrefix(link.To.ID, issue+"/")))
		}
	}
	for _, slug := range apitest.OwedSlugs(plan.IndexOwed) {
		read = append(read, "behind "+slug)
	}
	for _, requirement := range apitest.DecodeBody[displaymodel.IssueCoverage](t, get("/api/v1/issues/"+issue+"/coverage")).Requirements {
		if requirement.Checks+requirement.PlanTasks > 0 {
			read = append(read, fmt.Sprintf("%s has %d checks and %d tasks", requirement.BlockID, requirement.Checks, requirement.PlanTasks))
		}
	}
	decisions := apitest.DecodeBody[struct {
		Decisions []displaymodel.Decision `json:"decisions"`
	}](t, get("/api/v1/issues/"+issue+"/decisions")).Decisions
	for _, decision := range decisions {
		for _, link := range decision.Links {
			read = append(read, fmt.Sprintf("%s shaped %s since version %d", decision.BlockID, link.To.BlockID, link.CreatedVersion))
		}
	}
	slices.Sort(read)
	return strings.Join(read, "\n")
}

func TestTheReadsOfADocumentsLinksTakeThemFromTextLinks(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := apitest.CreateInteractionIssue(t, handler, "COV", "Links", apitest.TwoRequirements)
	requirement := "dispatch://" + issue.Key + "/spec#b-r1"
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "plan.md", apitest.PlanTaskServing("t1", requirement)+"\n"+apitest.CheckServing("k1", requirement)+
		"\n:::decision{#d1 shaped=\""+requirement+"\"}\nOne region.\n:::\n"+
		"\n:::plan_task{#t2 needs=\"dispatch://"+issue.Key+"/artifact/plan-md#b-t1\"}\nThen this.\n:::\n")
	want := func(when string, links ...string) {
		t.Helper()
		if read := documentLinksRead(t, handler, issue.Key, "alice"); read != strings.Join(links, "\n") {
			t.Errorf("%s, the reads say\n%s\nwant\n%s", when, read, strings.Join(links, "\n"))
		}
	}
	want("after a save", "d1 shaped r1 since version 1", "plan-md#t1 serves spec#r1", "plan-md#t2 needs plan-md#t1", "r1 has 1 checks and 1 tasks")

	for _, change := range []string{
		`delete from text_links where from_kind = 'artifact' and block_id in ('t1', 't2', 'k1')`,
		`update text_links set created_version = 9 where from_kind = 'artifact' and block_id = 'd1' and kind = 'shaped'`,
	} {
		if _, err := database.Pool.Exec(t.Context(), change); err != nil {
			t.Fatal(err)
		}
	}
	want("with the rows of text_links changed by hand", "d1 shaped r1 since version 9")
}

func TestTheLinksOfAPrivateProjectStayHiddenInTheReadsOfText(t *testing.T) {
	t.Parallel()
	f := testserver.NewAccessFixture(t, testserver.TestServerOptions{})
	f.Project(t, "OPEN")
	f.Project(t, "HIDDEN")
	file := func(project, parent string) string {
		t.Helper()
		issue := map[string]any{"project": project, "title": "Linked work of " + project, "spec": apitest.TwoRequirements}
		if parent != "" {
			issue["parent"] = parent
		}
		return apitest.CreatedIssue(t, "file the work of "+project, f.Send(t, http.MethodPost, "/api/v2/issues", issue, apitest.AccessOwner)).Key
	}
	above := file("HIDDEN", "")
	open := file("OPEN", above)
	below := file("HIDDEN", open)
	plan := func(issue, text string) {
		t.Helper()
		if saved := f.Send(t, http.MethodPost, "/api/v1/issues/"+issue+"/artifacts", map[string]any{"name": "plan.md", "content": text}, apitest.AccessOwner); saved.Code != http.StatusCreated {
			t.Fatalf("save the plan of %s: %d %s", issue, saved.Code, saved.Body.String())
		}
	}
	need := func(issue string) string { return "dispatch://" + issue + "/spec#b-r1" }
	plan(open, apitest.PlanTaskServing("t1", need(open)+" "+need(above))+"\n:::decision{#d1 shaped=\""+need(open)+"\"}\nOne region.\n:::\n")
	plan(below, apitest.PlanTaskServing("t1", need(open)))
	f.MakePrivate(t, "HIDDEN")

	own := []string{"d1 shaped r1 since version 1", "plan-md#t1 serves spec#r1"}
	for _, reader := range []struct {
		login string
		want  []string
	}{
		{apitest.AccessOwner, append([]string{below + "/plan-md#t1 serves spec#r1", "plan-md#t1 serves " + above + "/spec#r1", "r1 has 0 checks and 2 tasks"}, own...)},
		{apitest.AccessFull, append([]string{"r1 has 0 checks and 1 tasks"}, own...)},
	} {
		slices.Sort(reader.want)
		want := strings.Join(reader.want, "\n")
		if got := documentLinksRead(t, f.Handler, open, reader.login); got != want {
			t.Errorf("%s reads\n%s\nwant\n%s", reader.login, got, want)
		}
	}
}
