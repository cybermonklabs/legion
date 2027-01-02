//go:build testhooks

package writes_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	"github.com/sjawhar/envoy/internal/dispatch/app"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

func judgeFixtureRead[T any](t *testing.T, f judgeDispatchFixture, client *http.Client, path string) T {
	t.Helper()
	response, err := client.Get(f.url + path)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	var body T
	if err := json.NewDecoder(response.Body).Decode(&body); err != nil || response.StatusCode != http.StatusOK {
		t.Fatalf("GET %s: got %d (%v), want %d and a JSON body", path, response.StatusCode, err, http.StatusOK)
	}
	return body
}

func TestTheJudgeReadsAnIssueItsSpecAndAnAskOnV2(t *testing.T) {
	t.Parallel()
	f := newJudgeDispatchFixture(t)
	const title, spec, question = "Judge v2 reads", "# Judge v2\n\nThe model may read this.", "May the judge read this on v2?"
	issue := f.rig.Issue(t, apitest.BrokerTestProject, title, map[string]any{"spec": spec, "assignee": apitest.BrokerTestPerson})
	ask := f.answeredAsk(t, issue, question)

	for _, query := range []string{"", "?exclude=artifacts", "?%65xclude=artifact%73"} {
		row := judgeFixtureRead[struct{ Key, Title, Status, Assignee string }](t, f, f.judge, "/api/v2/issues/"+issue+query)
		if row.Key != issue || row.Title != title || row.Status == "" || row.Assignee != apitest.BrokerTestPerson {
			t.Errorf("the issue read with %q answered %+v, want its key, title, status and assignee", query, row)
		}
	}
	for _, query := range []string{"?slug=spec&include=text", "?include=text&slug=spec", "?%73lug=sp%65c&include=te%78t"} {
		page := judgeFixtureRead[struct {
			Items []struct{ Slug, Markdown string }
			Total int
		}](t, f, f.judge, "/api/v2/issues/"+issue+"/artifacts"+query)
		if len(page.Items) != 1 || page.Total != 1 || page.Items[0].Slug != "spec" || strings.TrimSpace(page.Items[0].Markdown) != spec {
			t.Errorf("the spec read with %q answered %+v, want the one document spec with its text", query, page)
		}
	}
	answered := judgeFixtureRead[struct {
		ID       string
		IssueKey string `json:"issue_key"`
		State    string
		Question string
		Options  []struct{ Label string }
		Answer   struct {
			User     string
			Selected []string
		}
	}](t, f, f.judge, "/api/v2/asks/"+ask)
	if answered.ID != ask || answered.IssueKey != issue || answered.State != "answered" || answered.Question != question ||
		len(answered.Options) == 0 || answered.Answer.User != apitest.BrokerTestPerson || !slices.Equal(answered.Answer.Selected, []string{"Yes"}) {
		t.Errorf("the ask read answered %+v, want the issue's question with its options and its answer", answered)
	}
}

// TestTheJudgeSendsItsOwnQueriesAloneWhereHumaReads: the judge's credential is held to the queries of the
// policy before Huma reads the request, and any other caller to what the operation takes.
func TestTheJudgeSendsItsOwnQueriesAloneWhereHumaReads(t *testing.T) {
	t.Parallel()
	f := newJudgeDispatchFixture(t)
	type input struct {
		Include []string `query:"include" enum:"text,body"`
	}
	type output struct{ Body []string }
	operation := routing.Declare(routing.NewSet("scratch", routing.Policy{}), routing.Operation[input, output]{
		Huma: huma.Operation{Method: http.MethodGet, Path: "/scratch/judged", Description: "Answer what the query includes."},
		Policy: routing.Policy{
			Versions: routing.OnlyV2, Caller: routing.Caller{Kind: routing.CallerSignedIn}, Sight: routing.SightDeployment,
			Judge: &routing.JudgeAdmission{Queries: []url.Values{{}, {"include": {"text", "body"}}}},
			Read:  routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfNoHistory},
		},
	})
	mux := http.NewServeMux()
	module := apptest.Serving("scratch", routing.Bind(operation, func(_ context.Context, in *input) (*output, error) { return &output{Body: in.Include}, nil }, routing.Hooks{}))
	testcleanup.Add(t, app.Build(append(app.Modules(), module), f.rig.Deps).Mount(mux, t.Context()).Wait)
	person := func(_ *testing.T, method, path string, _ any) *http.Request {
		return apitest.WithPerson(httptest.NewRequest(method, path, nil), apitest.BrokerTestPerson)
	}
	for _, sent := range []struct {
		query         string
		judge, others int
	}{
		{"", http.StatusOK, http.StatusOK},
		{"?include=text,body", http.StatusOK, http.StatusOK},
		{"?include=text", http.StatusUnauthorized, http.StatusOK},
		{"?include=text,body&limit=1", http.StatusUnauthorized, http.StatusBadRequest},
	} {
		for _, caller := range []struct {
			name    string
			request func(*testing.T, string, string, any) *http.Request
			want    int
		}{{"the judge", f.Class(judgeFixtureService).Request, sent.judge}, {"a person", person, sent.others}} {
			answer := httptest.NewRecorder()
			mux.ServeHTTP(answer, caller.request(t, http.MethodGet, "/api/v2/scratch/judged"+sent.query, nil))
			if answer.Code != caller.want {
				t.Errorf("%s with the query %q is answered %d %s, want %d", caller.name, sent.query, answer.Code, answer.Body, caller.want)
			}
		}
	}
}

func TestTheJudgeReadsNoOtherDocumentNamedSpecOnV2(t *testing.T) {
	t.Parallel()
	f := newJudgeDispatchFixture(t)
	issue := f.rig.Issue(t, apitest.BrokerTestProject, "Judge v2 names", map[string]any{"spec": "# Spec"})
	uploaded := f.rig.AsPerson(t, http.MethodPost, "/api/v2/issues/"+issue+"/artifacts", map[string]string{"name": "notes.md", "content": "# Notes"})
	apitest.RequireTaken(t, "a second document", uploaded, http.StatusCreated)
	notes := apitest.DecodeBody[struct{ Artifact struct{ ID string } }](t, uploaded).Artifact.ID
	apitest.SeedExec(t, f.rig.Database, "name the second document spec", `update artifacts set name = 'spec' where id = $1`, notes)
	for _, reader := range []struct {
		name   string
		client *http.Client
		slugs  []string
	}{{"another reader", f.other, []string{"spec", "notes-md"}}, {"the judge", f.judge, []string{"spec"}}} {
		page := judgeFixtureRead[struct {
			Items []struct{ Slug string }
			Total int
		}](t, f, reader.client, "/api/v2/issues/"+issue+"/artifacts?slug=spec&include=text")
		var slugs []string
		for _, item := range page.Items {
			slugs = append(slugs, item.Slug)
		}
		if !slices.Equal(slugs, reader.slugs) || page.Total != len(reader.slugs) {
			t.Errorf("slug=spec answered %s the documents %q and total %d, want the documents %q", reader.name, slugs, page.Total, reader.slugs)
		}
	}
}

func TestTheJudgeReadsNoMemberOfAnIssueOnV2ThatV1LeavesOut(t *testing.T) {
	t.Parallel()
	f := newJudgeDispatchFixture(t)
	issue := f.rig.Issue(t, apitest.BrokerTestProject, "Judge v2 members", map[string]any{"spec": "# Spec"})
	onV1 := judgeFixtureRead[map[string]json.RawMessage](t, f, f.judge, "/api/v1/issues/"+issue)
	addedFor := func(client *http.Client) []string {
		var added []string
		for member := range judgeFixtureRead[map[string]json.RawMessage](t, f, client, "/api/v2/issues/"+issue) {
			if _, answered := onV1[member]; !answered {
				added = append(added, member)
			}
		}
		slices.Sort(added)
		return added
	}
	if added := addedFor(f.other); !slices.Contains(added, "unmet_blockers") || !slices.Contains(added, "eligible") {
		t.Errorf("/api/v2 adds %q to another reader's issue, want eligible and unmet_blockers among them", added)
	}
	if added := addedFor(f.judge); len(added) != 0 {
		t.Errorf("/api/v2 adds %q to the judge's issue, want nothing that /api/v1 leaves out", added)
	}
}

func TestTheJudgeReadsNoNameOfAProjectDocumentInItsAskOnV2(t *testing.T) {
	t.Parallel()
	f := newJudgeDispatchFixture(t)
	uploaded := f.rig.AsPerson(t, http.MethodPost, "/api/v2/projects/"+apitest.BrokerTestProject+"/artifacts", map[string]string{"name": "handbook.md", "content": "# Contents"})
	apitest.RequireTaken(t, "a project document", uploaded, http.StatusCreated)
	document := apitest.DecodeBody[struct{ Artifact struct{ ID string } }](t, uploaded).Artifact.ID
	asked := f.rig.AsPerson(t, http.MethodPost, "/api/v2/artifacts/"+document+"/asks", map[string]any{
		"question": "May this go out?", "options": []map[string]string{{"label": "Yes"}, {"label": "No"}},
	})
	apitest.RequireTaken(t, "an ask on the project document", asked, http.StatusCreated)
	ask := apitest.DecodeBody[struct{ ID string }](t, asked).ID
	for _, read := range []struct {
		name, path string
		client     *http.Client
		names      bool
	}{
		{"the judge on /api/v1", "/api/v1/asks/" + ask, f.judge, false},
		{"another reader on /api/v2", "/api/v2/asks/" + ask, f.other, true},
		{"the judge on /api/v2", "/api/v2/asks/" + ask, f.judge, false},
	} {
		body := string(judgeFixtureRead[json.RawMessage](t, f, read.client, read.path))
		if !strings.Contains(body, "May this go out?") || strings.Contains(body, "handbook") != read.names {
			t.Errorf("%s reads %s, want the question and names the document %t", read.name, body, read.names)
		}
	}
}

func TestTheJudgeIsRefusedEveryOtherQueryOfItsV2Reads(t *testing.T) {
	t.Parallel()
	f := newJudgeDispatchFixture(t)
	issue := f.rig.Issue(t, apitest.BrokerTestProject, "Judge v2 queries", map[string]any{"spec": "# Spec"})
	apitest.RequireTaken(t, "a second document", f.rig.AsPerson(t, http.MethodPost, "/api/v2/issues/"+issue+"/artifacts",
		map[string]string{"name": "notes.md", "content": "# Notes"}), http.StatusCreated)
	ask := f.answeredAsk(t, issue, "Which queries answer this token?")
	issuePath, artifactsPath, askPath := "/api/v2/issues/"+issue, "/api/v2/issues/"+issue+"/artifacts", "/api/v2/asks/"+ask
	want := serviceTokenRefusal(t, f.rig.Served, judgeFixtureService)
	const served, malformed = http.StatusOK, http.StatusBadRequest
	refused := func(target string) {
		t.Helper()
		response := f.rig.Serve(f.Class(judgeFixtureService).Request(t, http.MethodGet, target, nil))
		refusal := apitest.GateRefusalOf(response)
		if got := (*requestkit.NewHandlerRefusalForTest(requestkit.HandlerRefusalFieldsForTest{Status: response.Code, Code: refusal.Code, Message: refusal.Error})); got != want {
			t.Errorf("GET %s answered the judge %+v, want %+v", target, got, want)
		}
	}
	for _, row := range []struct {
		path, query string
		reader      int
	}{
		{artifactsPath, "", served},
		{artifactsPath, "?include=text", served},
		{artifactsPath, "?slug=spec", served},
		{artifactsPath, "?slug=&include=text", served},
		{artifactsPath, "?slug=notes-md&include=text", served},
		{artifactsPath, "?slug=notes.md&include=text", served},
		{artifactsPath, "?slug=spec.md&include=text", served},
		{artifactsPath, "?slug=spec%20&include=text", served},
		{artifactsPath, "?slug=spec,notes-md&include=text", served},
		{artifactsPath, "?slug=SPEC&include=text", served},
		{artifactsPath, "?slug=spec&slug=notes-md&include=text", malformed},
		{artifactsPath, "?slug=notes-md&slug=spec&include=text", malformed},
		{artifactsPath, "?slug=spec&slug=spec&include=text", malformed},
		{artifactsPath, "?slug=spec&%73lug=notes-md&include=text", malformed},
		{artifactsPath, "?Slug=spec&include=text", malformed},
		{artifactsPath, "?slug=spec&Slug=notes-md&include=text", malformed},
		{artifactsPath, "?slug%20=spec&include=text", malformed},
		{artifactsPath, "?slug[]=spec&include=text", malformed},
		{artifactsPath, "?slug=spec;slug=notes-md&include=text", malformed},
		{artifactsPath, "?slug=spec&include=text&x=%zz", malformed},
		{artifactsPath, "?slug=spec&include=text,blocks", served},
		{artifactsPath, "?slug=spec&include=text&include=blocks", served},
		{artifactsPath, "?slug=spec&include=text&include_deleted=true", served},
		{artifactsPath, "?slug=spec&include=text&limit=1", served},
		{artifactsPath, "?slug=spec&include=text&offset=1", served},
		{artifactsPath, "?slug=spec&include=text&as_of=2026-01-01T00:00:00Z", malformed},
		{artifactsPath, "?slug=spec&include=text&session=example-reader", served},
		{issuePath, "?slug=spec&include=text", malformed},
		{issuePath, "?session=example-reader", served},
		{issuePath, "?exclude=artifacts&include=legion", served},
		{issuePath, "?exclude=artifacts&%69nclude=legion", served},
		{issuePath, "?include=", malformed},
		{issuePath, "?as_of=2026-01-01T00:00:00Z", http.StatusNotFound},
		{issuePath, "?as_of=no-time", malformed},
		{askPath, "?session=example-reader", served},
		{askPath, "?include=thread,mark", http.StatusForbidden},
		{askPath, "?as_of=2026-01-01T00:00:00Z", malformed},
		{askPath, "?as_of=no-time", malformed},
	} {
		target := row.path + row.query
		f.expectStatus(t, f.other, http.MethodGet, target, row.reader)
		refused(target)
	}
	table := apptest.ReadOnlyTable()
	for _, row := range []struct{ route, target string }{
		{"GET /api/v2/issues/{key}", issuePath + "?include="},
		{"GET /api/v2/issues/{key}/artifacts", artifactsPath + "?include="},
		{"GET /api/v2/issues/{key}/artifacts", artifactsPath + "?slug=spec&include=text,"},
		{"GET /api/v2/asks/{id}", askPath + "?include="},
	} {
		include, declared := reflect.TypeOf(testserver.IntrospectionRoute(t, table, row.route).Query).FieldByName("Include")
		if !declared {
			t.Fatalf("%s declares no include", row.route)
		}
		for value := range strings.SplitSeq(include.Tag.Get("enum"), ",") {
			refused(row.target + value)
		}
	}
	for name, path := range judgeReads(issue, ask) {
		if !strings.HasPrefix(name, "GET /api/v2/") {
			continue
		}
		f.expectStatus(t, f.other, http.MethodHead, path, http.StatusOK)
		f.expectStatus(t, f.judge, http.MethodHead, path, http.StatusUnauthorized)
	}
}

// GET /asks/{id}/rewrite reads as GET /asks/{id} reads, in JSON and as a stream, save for the judge:
// its credential reads the ask, and the rewrite as the ask carries it, and is answered 401 at the
// rewrite's own address in both forms, as at the stream that address replaces.
func TestARewriteReadsAsItsAskReadsSaveToTheJudge(t *testing.T) {
	t.Parallel()
	f := newJudgeDispatchFixture(t)
	ask := "/api/v2/asks/" + f.answeredAsk(t, f.rig.Issue(t, apitest.BrokerTestProject, "A rewrite's readers", nil), "Who reads the rewrite?")
	asPerson := func(t *testing.T, method, path string, body any) *http.Request {
		t.Helper()
		return apitest.NewDispatchRequest(t, method, path, body, apitest.BrokerTestPerson)
	}
	for _, row := range []struct {
		name    string
		request func(t *testing.T, method, path string, body any) *http.Request
		rewrite int
	}{
		{"a person", asPerson, http.StatusOK},
		{"the judge", f.Class(judgeFixtureService).Request, http.StatusUnauthorized},
	} {
		for _, read := range []struct {
			path, accept string
			want         int
		}{
			{ask, "", http.StatusOK},
			{ask + "/rewrite", "", row.rewrite},
			{ask + "/rewrite", apitest.EventStream, row.rewrite},
			{ask + "/rewrites/stream", apitest.EventStream, row.rewrite},
		} {
			response := f.rig.Serve(apitest.Accepting(read.accept, row.request(t, http.MethodGet, read.path, nil)))
			if response.Code != read.want {
				t.Errorf("%s's GET %s accepting %q: %d %s, want %d", row.name, read.path, read.accept, response.Code, response.Body, read.want)
			}
		}
	}
}
