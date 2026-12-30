//go:build testhooks

package access_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type countedRequestKey struct{}

type projectReads struct {
	count atomic.Int64
}

func (reads *projectReads) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if ctx.Value(countedRequestKey{}) != nil && strings.Contains(data.SQL, access.Marker+"VisibleProjectsSQL") {
		reads.count.Add(1)
	}
	return ctx
}

func (*projectReads) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (*projectReads) counted(handler http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		handler.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), countedRequestKey{}, true)))
	})
}

func (reads *projectReads) Take() int64 {
	return reads.count.Swap(0)
}

func TestATokenNamingAPrivateProjectWritesOnlyWhatItsPersonReads(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateDocumentRig(t, testserver.TestServerOptions{})
	holding := func(name, token string) apitest.DocumentCaller {
		return apitest.DocumentCaller{Name: name, Present: rig.Presenting(t, token)}
	}
	unlisted := holding("the unlisted person's token naming the private project", rig.NamingTokenOf(apitest.UnlistedPerson))
	listed := holding("the listed person's token naming the private project", rig.NamingTokenOf(apitest.ListedPerson))
	owner := holding("the owner's token naming the private project", apitest.NamingToken)
	const note = `{"body":"A note on the handbook."}`
	comments := func(document string) string { return "/api/v1/artifacts/" + document + "/comments" }
	read := func(document string) string { return "/api/v1/artifacts/" + document }
	for _, row := range []struct {
		name                 string
		caller               apitest.DocumentCaller
		method, target, body string
		status               int
		missing              string
	}{
		{"writes the private project's document as a missing one", unlisted, http.MethodPost, comments(rig.Private.Document), note,
			http.StatusForbidden, comments(apitest.MissingDocument)},
		{"writes the public project's document", unlisted, http.MethodPost, comments(rig.Public.Document), note, http.StatusCreated, ""},
		{"reads the public project's document", unlisted, http.MethodGet, read(rig.Public.Document), "", http.StatusOK, ""},
		{"reads the private project's document as a missing one", unlisted, http.MethodGet, read(rig.Private.Document), "",
			http.StatusNotFound, read(apitest.MissingDocument)},
		{"writes the private project's document", listed, http.MethodPost, comments(rig.Private.Document), note, http.StatusCreated, ""},
		{"writes the private project's document", owner, http.MethodPost, comments(rig.Private.Document), note, http.StatusCreated, ""},
	} {
		name := row.method + " " + row.target + ", " + row.caller.Name + " " + row.name
		answer := rig.Answer(row.caller, row.method, row.target, row.body, "")
		if answer.Code != row.status {
			t.Errorf("%s: answered %d %s, want %d", name, answer.Code, strings.TrimSpace(answer.Body.String()), row.status)
		}
		if row.missing == "" {
			continue
		}
		missing := rig.Answer(row.caller, row.method, row.missing, row.body, "")
		if differences := apitest.AnswerDifferences(answer, missing, strings.NewReplacer(apitest.MissingDocument, rig.Private.Document)); len(differences) > 0 {
			t.Errorf("%s: %s", name, strings.Join(differences, "; "))
		}
	}
}

func TestARequestByAShortDocumentIDReadsItsCallersProjectsOnce(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateDocumentRig(t, testserver.TestServerOptions{})
	for _, c := range []struct {
		who, login string
		place      testserver.DocumentPlace
		status     int
	}{
		{"the owner, of the private project's document", apitest.BrokerTestPerson, rig.Private, http.StatusOK},
		{"the unlisted person, of the public project's document", apitest.UnlistedPerson, rig.Public, http.StatusOK},
		{"the unlisted person, of the private project's document", apitest.UnlistedPerson, rig.Private, http.StatusNotFound},
	} {
		for _, id := range []string{c.place.Document, shortDocumentID(c.place.Document)} {
			answer := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, "/api/v1/artifacts/"+id, nil, c.login)
			if answer.Code != c.status {
				t.Errorf("GET /api/v1/artifacts/%s by %s: answered %d %s, want %d",
					id, c.who, answer.Code, strings.TrimSpace(answer.Body.String()), c.status)
			}
		}
	}
}

func TestAnAgentCredentialReadsAPrivateProjectsDocumentWhereItsListCoversIt(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateDocumentRig(t, testserver.TestServerOptions{})
	ownerToken := apitest.MintPersonalToken(t, rig.Handler, apitest.BrokerTestPerson, "owner", nil).Token
	listedToken := apitest.MintPersonalToken(t, rig.Handler, apitest.ListedPerson, "listed", nil).Token
	type credential struct {
		name         string
		send         func(path string) *httptest.ResponseRecorder
		readsPrivate bool
	}
	credentials := []credential{
		{"a broker token listing the private project", func(path string) *httptest.ResponseRecorder {
			return rig.Send(t, apitest.NamingToken, http.MethodGet, path, nil)
		}, true},
		{"a broker token listing another project", func(path string) *httptest.ResponseRecorder {
			return rig.Send(t, apitest.ScopedToken, http.MethodGet, path, nil)
		}, false},
		{"the owner's personal token", func(path string) *httptest.ResponseRecorder {
			return apitest.AgentRequest(t, rig.Handler, http.MethodGet, path, nil, ownerToken)
		}, false},
		{"the listed person's personal token", func(path string) *httptest.ResponseRecorder {
			return apitest.AgentRequest(t, rig.Handler, http.MethodGet, path, nil, listedToken)
		}, false},
	}
	for _, pattern := range []string{"/api/v1/artifacts/{id}", "/api/v1/artifacts/{id}/text", "/api/v2/artifacts/{id}?include=text",
		"/api/v1/projects/{key}/artifacts/{slug}/text", "/api/v2/projects/{key}/artifacts"} {
		for _, credential := range credentials {
			if public := credential.send(rig.Public.Path(pattern)); public.Code != http.StatusOK {
				t.Errorf("%s: %s reads the public project's document %d %s, want 200", pattern, credential.name, public.Code, public.Body.String())
			}
			private := credential.send(rig.Private.Path(pattern))
			switch {
			case credential.readsPrivate && private.Code != http.StatusOK:
				t.Errorf("%s: %s reads the private project's document %d %s, want 200", pattern, credential.name, private.Code, private.Body.String())
			case !credential.readsPrivate:
				missing := credential.send(testserver.MissingPlace.Path(pattern))
				want := strings.NewReplacer(apitest.MissingDocument, rig.Private.Document, apitest.MissingProject, rig.Private.Project).Replace(missing.Body.String())
				if private.Code != http.StatusNotFound || private.Code != missing.Code || private.Body.String() != want {
					t.Errorf("%s: %s reads the private project's document %d %s, and a missing one %d %s, want one 404",
						pattern, credential.name, private.Code, private.Body.String(), missing.Code, missing.Body.String())
				}
			}
		}
	}
}

func throughChain(t *testing.T, served *api.ServerForTest, reads *projectReads, name string, request *http.Request) (answer *httptest.ResponseRecorder, ran int, read int64) {
	t.Helper()
	route := testserver.TableRoute(t, name)
	route.Handler = func(w http.ResponseWriter, _ *http.Request) {
		ran++
		w.WriteHeader(http.StatusNoContent)
	}
	mux := http.NewServeMux()
	mux.Handle(name, api.ServerRouteHandlerForTest(served, route))
	reads.Take()
	answer = httptest.NewRecorder()
	reads.counted(mux).ServeHTTP(answer, request)
	return answer, ran, reads.Take()
}

func TestATokenNamingAPrivateProjectWritesNothingThereWhereItsPersonReadsNoneOfIt(t *testing.T) {
	t.Parallel()
	reads := &projectReads{}
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{Tracer: reads})
	testserver.SeedMember(t, rig.Database, rig.Deps, apitest.UnlistedPerson, "full", "")
	hidden := apitest.ProjectFixture{Key: apitest.PrivateTestProject, Issue: rig.Issue(t, apitest.PrivateTestProject, "Written by no token of the unlisted person",
		map[string]any{"spec": "# Spec\n\nA passage."})}
	hidden.Ask = testserver.SeededID(t, rig.BrokerTokenRig, "ask", "/api/v1/issues/"+hidden.Issue+"/asks", map[string]any{"question": "Which way?"})
	hidden.Comment = testserver.SeededID(t, rig.BrokerTokenRig, "comment", "/api/v1/issues/"+hidden.Issue+"/comments", map[string]any{"body": "A remark."})
	hidden = testserver.SeedCheckResult(t, rig.BrokerTokenRig, hidden)
	unlisted := rig.NamingTokenOf(apitest.UnlistedPerson)
	posted := rig.Send(t, unlisted, http.MethodPost, "/api/v1/issues/"+hidden.Issue+"/messages", map[string]any{"body": "Posted while the project is public."})
	apitest.RequireTaken(t, "the token's message on the issue while its project is public", posted, http.StatusCreated)
	hidden.Message = apitest.DecodeBody[struct {
		ID string `json:"id"`
	}](t, posted).ID
	rig.MakePrivate(t)
	missing := apitest.ProjectFixture{Key: apitest.MissingProject, Issue: apitest.MissingIssue, Ask: uuid.NewString(),
		Comment: uuid.NewString(), Message: uuid.NewString(), Result: uuid.NewString()}
	asHidden := strings.NewReplacer(missing.Issue, hidden.Issue, missing.Key, hidden.Key, missing.Ask, hidden.Ask,
		missing.Comment, hidden.Comment, missing.Message, hidden.Message, missing.Result, hidden.Result)
	for _, write := range []struct {
		route, path string
		body        any
	}{
		{"PATCH /api/v1/issues/{key}", "/api/v1/issues/{issue}", map[string]any{"title": "Retitled by a token whose person does not read it"}},
		{"POST /api/v1/issues/{key}/messages", "/api/v1/issues/{issue}/messages", map[string]any{"body": "Posted by a token whose person does not read it."}},
		{"PATCH /api/v1/messages/{id}", "/api/v1/messages/{message}", map[string]any{"body": "Edited by a token whose person does not read it."}},
		{"POST /api/v1/asks/{id}/resolve", "/api/v1/asks/{ask}/resolve", map[string]any{"kind": "resolved", "reason": "Answered elsewhere."}},
		{"POST /api/v1/comments/{id}/resolve", "/api/v1/comments/{comment}/resolve", map[string]any{}},
		{"POST /api/v1/results/{id}/retract", "/api/v1/results/{result}/retract", map[string]any{"reason": "The run was against the wrong commit."}},
		{"POST /api/v2/projects/{key}/delivery-rank", "/api/v2/projects/{key}/delivery-rank", map[string]any{"returned": []string{}, "starting": []string{hidden.Issue}}},
		{"POST /api/v2/projects/{key}/related-searches", "/api/v2/projects/{key}/related-searches", map[string]any{"title": "A passage"}},
		{"PUT /api/v1/projects/{key}/gated-steps", "/api/v1/projects/{key}/gated-steps", map[string]any{"steps": []string{"spec"}}},
	} {
		method, _, _ := strings.Cut(write.route, " ")
		path := hidden.Fill(write.path)
		chained, ran, _ := throughChain(t, rig.Served, reads, write.route, rig.Caller.Presenting(t, method, path, unlisted, write.body))
		if code, _ := testserver.RefusalOf(t, chained); chained.Code != http.StatusForbidden || code != apicode.ProjectScope.V1Name() || ran != 0 {
			t.Errorf("%s %s by the unlisted person's token naming the private project: its chain answered %d %s and ran the handler %d times, want 403 %s and no handler",
				method, path, chained.Code, strings.TrimSpace(chained.Body.String()), ran, apicode.ProjectScope.V1Name())
		}
		answer, absent := rig.Send(t, unlisted, method, path, write.body), rig.Send(t, unlisted, method, missing.Fill(write.path), write.body)
		if differences := apitest.AnswerDifferences(answer, absent, asHidden); len(differences) != 0 {
			t.Errorf("%s %s by the unlisted person's token naming the private project %s", method, path, strings.Join(differences, "; "))
		}
	}
}

func TestAResultsTokenWritesItsPrivateProjectsResultsOnceItsPersonIsListed(t *testing.T) {
	t.Parallel()
	rig := testserver.NewSpecResultsRigOn(t, testserver.TestServerOptions{})
	testserver.MakeProjectPrivate(t, rig.Database, rig.Deps, apitest.SpecResultsProject)
	token := rig.Token(nil)
	pass := apitest.PassOf(apitest.ProbeCheck)
	refused, missing := rig.Post(t, apitest.SpecResultsProject, token, pass), rig.Post(t, apitest.MissingProject, token, pass)
	if code, _ := testserver.RefusalOf(t, refused); refused.Code != http.StatusForbidden || code != apicode.ProjectScope.V1Name() {
		t.Errorf("a results token whose person is not on the private project's list: %d %s, want 403 %s", refused.Code, strings.TrimSpace(refused.Body.String()), apicode.ProjectScope.V1Name())
	}
	if differences := apitest.AnswerDifferences(refused, missing, strings.NewReplacer(apitest.MissingProject, apitest.SpecResultsProject)); len(differences) != 0 {
		t.Errorf("a result for the private project by a results token whose person is not on its list %s", strings.Join(differences, "; "))
	}
	if stored := apitest.CountRows(t, rig.Database, `select count(*) from spec_check_results where project_key = $1`, apitest.SpecResultsProject); stored != 0 {
		t.Errorf("the refused write stored %d results, want none", stored)
	}
	testserver.SeedMember(t, rig.Database, rig.Deps, apitest.ResultsOnlyToken("", "").Person, "full", apitest.SpecResultsProject)
	apitest.Stored201(t, rig.Post(t, apitest.SpecResultsProject, token, pass))
}

func TestAJobsTokenNamingAPrivateProjectWritesItsDocumentByIDAndItsIssue(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateDocumentRig(t, testserver.TestServerOptions{})
	named := apitest.LiveJobNamedToken(rig.Caller.Jkt)
	named.Projects = []string{apitest.PrivateTestProject}
	for _, job := range []struct {
		name   string
		answer ciphertoken.Introspection
		writes bool
	}{
		{"a named token of the private project", named, true},
		{"a public token that lists the private project", apitest.LiveJobPublicToken(rig.Caller.Jkt, apitest.PrivateTestProject), true},
		{"a public token that lists no project", apitest.LiveJobPublicToken(rig.Caller.Jkt), false},
	} {
		rig.Broker.Says(job.name, job.answer)
		for _, write := range []struct {
			method, path string
			body         any
			status       int
		}{
			{http.MethodPost, "/api/v1/artifacts/" + rig.Private.Document + "/comments", map[string]any{"body": "A note by a job."}, http.StatusCreated},
			{http.MethodPatch, "/api/v1/issues/" + rig.Private.Issue, map[string]any{"title": "Retitled by a job"}, http.StatusOK},
		} {
			want := write.status
			if !job.writes {
				want = http.StatusNotFound
			}
			if taken := rig.Send(t, job.name, write.method, write.path, write.body); taken.Code != want {
				t.Errorf("%s %s by %s: %d %s, want %d",
					write.method, write.path, job.name, taken.Code, strings.TrimSpace(taken.Body.String()), want)
			}
		}
	}
}

func TestARequestCarriesTheProjectsOfOneCaller(t *testing.T) {
	t.Parallel()
	_, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	alice := model.BrowserActor(apitest.BrokerTestPerson)
	carried := core.WithRequestViewerForTest(context.Background(), alice)
	if viewer, err := api.ServerRequestViewerForTest(served, carried); err != nil || viewer.Person != apitest.BrokerTestPerson {
		t.Fatalf("the projects the context carries read %+v, %v, want %s's", viewer, err, apitest.BrokerTestPerson)
	}
	other := core.WithRequestViewerForTest(carried, model.BrowserActor(apitest.UnlistedPerson))
	viewer, err := api.ServerRequestViewerForTest(served, other)
	if err == nil {
		t.Fatalf("a context that carries %s's projects answered %s's call with %+v, want a refusal", apitest.BrokerTestPerson, apitest.UnlistedPerson, viewer)
	}
	response := httptest.NewRecorder()
	api.ServerWriteHandlerErrorForTest(served, response, httptest.NewRequest(http.MethodGet, "/", nil), err)
	if response.Code != http.StatusInternalServerError {
		t.Errorf("the refused read answers %d %s, want 500", response.Code, strings.TrimSpace(response.Body.String()))
	}
}
