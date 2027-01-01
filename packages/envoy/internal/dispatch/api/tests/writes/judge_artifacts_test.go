//go:build testhooks

package writes_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
)

// Of the lists and uploads at /api/v2/artifacts, the judge's credential reads an issue's spec with its
// text and its approval, as at the issue's own address, and is refused every other request there as it
// is at every route that does not admit it.
func TestTheJudgeReadsOnlyTheSpecOfAnIssueAmongTheArtifacts(t *testing.T) {
	t.Parallel()
	f := newJudgeDispatchFixture(t)
	issue := f.rig.Issue(t, apitest.BrokerTestProject, "Judge artifacts", map[string]any{"spec": "# Read by the judge"})
	apitest.RequireTaken(t, "a second document", f.rig.AsPerson(t, http.MethodPost, "/api/v2/issues/"+issue+"/artifacts",
		map[string]string{"name": "notes.md", "content": "# Notes"}), http.StatusCreated)
	private := f.rig.Issue(t, apitest.PrivateTestProject, "Hidden from the judge", map[string]any{"spec": "# Hidden"})
	var spec string
	if err := f.rig.Database.Pool.QueryRow(t.Context(), `select id::text from artifacts where issue_key = $1 and slug = 'spec'`, issue).Scan(&spec); err != nil {
		t.Fatalf("read the id of the spec: %v", err)
	}
	apitest.ReviewDocument(t, f.rig.Handler, spec, apitest.BrokerTestPerson, "approved", "")
	f.rig.MakePrivate(t)
	judge := f.Class(judgeFixtureService)
	atBoth := func(issue, query string) (old, one *httptest.ResponseRecorder) {
		t.Helper()
		return f.rig.Serve(judge.Request(t, http.MethodGet, "/api/v2/issues/"+issue+"/artifacts?"+query, nil)),
			f.rig.Serve(judge.Request(t, http.MethodGet, "/api/v2/artifacts?issue="+issue+"&"+query, nil))
	}
	type specRead struct {
		Items json.RawMessage
		Total int
	}
	old, one := atBoth(issue, "slug=spec&include=text")
	was, is := apitest.DecodeBody[specRead](t, old), apitest.DecodeBody[specRead](t, one)
	if old.Code != http.StatusOK || one.Code != http.StatusOK || was.Total != 1 || is.Total != 1 || !bytes.Equal(was.Items, is.Items) {
		t.Errorf("the judge at the approved spec: answered %d %s\nand at the old address %d %s", one.Code, one.Body.String(), old.Code, old.Body.String())
	}
	if !bytes.Contains(is.Items, []byte(`"approved"`)) {
		t.Errorf("the spec that the judge reads says nothing of its approval: %s", is.Items)
	}
	for _, query := range []string{"issue=" + issue + "&include=text&slug=spec", "slug=spec&issue=" + issue + "&include=text", "%69ssue=" + issue + "&slug=sp%65c&include=te%78t"} {
		answer := f.rig.Serve(judge.Request(t, http.MethodGet, "/api/v2/artifacts?"+query, nil))
		page := apitest.DecodeBody[struct {
			Items []struct{ Slug, Markdown string }
			Total int
		}](t, answer)
		if answer.Code != http.StatusOK || len(page.Items) != 1 || page.Total != 1 || page.Items[0].Slug != "spec" || strings.TrimSpace(page.Items[0].Markdown) != "# Read by the judge" {
			t.Errorf("the judge at ?%s: answered %d %s, want the spec with its text", query, answer.Code, answer.Body.String())
		}
	}
	old, one = atBoth(private, "include=text&slug=spec")
	if one.Code != http.StatusNotFound || one.Code != old.Code || one.Body.String() != old.Body.String() {
		t.Errorf("the judge at an issue of a private project: answered %d %s, and at the old address %d %s", one.Code, one.Body.String(), old.Code, old.Body.String())
	}
	for _, query := range []string{"", "include=text", "slug=spec", "slug=notes-md&include=text"} {
		old, one := atBoth(issue, query)
		if one.Code/100 != 4 || one.Code != old.Code || one.Body.String() != old.Body.String() {
			t.Errorf("the judge at %q: answered %d %s\nand at the old address %d %s", query, one.Code, one.Body.String(), old.Code, old.Body.String())
		}
	}
	want := serviceTokenRefusal(t, f.rig.Served, judgeFixtureService)
	for _, refused := range []struct{ method, query string }{
		{http.MethodGet, "issue=" + issue},
		{http.MethodGet, "issue=" + issue + "&include=text"},
		{http.MethodGet, "issue=" + issue + "&slug=spec"},
		{http.MethodGet, "issue=" + issue + "&slug=notes-md&include=text"},
		{http.MethodGet, "issue=" + issue + "&slug=spec&include=text,blocks"},
		{http.MethodGet, "issue=" + issue + "&slug=spec&include=text&include_deleted=true"},
		{http.MethodGet, "issue=" + issue + "&slug=spec&include=text&limit=1"},
		{http.MethodGet, "project=" + apitest.BrokerTestProject + "&slug=spec&include=text"},
		{http.MethodGet, "agent=session-1&slug=spec"},
		{http.MethodGet, "ids=6f1f9d5e-3c2a-4b7e-9d1a-0b5e2a9c7d11&include=text"},
		{http.MethodPost, "issue=" + issue},
		{http.MethodPost, "project=" + apitest.BrokerTestProject},
	} {
		var body any
		if refused.method == http.MethodPost {
			body = map[string]string{"name": "judged.md", "content": "# Judged"}
		}
		answer := f.rig.Serve(judge.Request(t, refused.method, "/api/v2/artifacts?"+refused.query, body))
		refusal := apitest.GateRefusalOf(answer)
		if got := (*requestkit.NewHandlerRefusalForTest(requestkit.HandlerRefusalFieldsForTest{Status: answer.Code, Code: refusal.Code, Message: refusal.Error})); got != want {
			t.Errorf("%s ?%s answered the judge %+v, want %+v", refused.method, refused.query, got, want)
		}
	}
}
