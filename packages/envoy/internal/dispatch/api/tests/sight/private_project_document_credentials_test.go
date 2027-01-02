//go:build testhooks

package sight_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/cipheroauth"
	"github.com/sjawhar/envoy/ciphertoken"
	"github.com/sjawhar/envoy/internal/contracts"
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

// (withinProjectScope), 403 PROJECT_SCOPE, byte for byte as the same write to a document that does
func TestATokenNamingAPrivateProjectWritesOnlyWhatItsPersonReads(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateDocumentRig(t, testserver.TestServerOptions{})
	holding := func(name, token string) apitest.DocumentCaller {
		return apitest.DocumentCaller{Name: name, Present: rig.Presenting(t, token)}
	}
	unlisted := holding("the unlisted person's token naming the private project", rig.NamingTokenOf(apitest.UnlistedPerson))
	listed := holding("the listed person's token naming the private project", rig.NamingTokenOf(apitest.ListedPerson))
	owner := holding("the owner's token naming the private project", apitest.NamingToken)
	inBrowser := apitest.DocumentCaller{Name: "the unlisted person in a browser", Present: func(r *http.Request) { r.Header.Set("X-Dispatch-User", apitest.UnlistedPerson) }}
	const note = `{"body":"A note on the handbook."}`
	comments := func(document string) string { return "/api/v1/artifacts/" + document + "/comments" }
	const misshapen = `{"summary":7,"version":"one","spec_version":"one"}`
	request := func(document string) string { return "/api/v2/artifacts/" + document + "/approval-requests" }
	planReview := func(document string) string { return "/api/v2/artifacts/" + document + "/plan-reviews" }
	read := func(document string) string { return "/api/v2/artifacts/" + document }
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
		{"sends the private project's document a misshapen approval request as a missing one", unlisted, http.MethodPost,
			request(rig.Private.Document), misshapen, http.StatusForbidden, request(apitest.MissingDocument)},
		{"sends the private project's document a misshapen approval request as a missing one", inBrowser, http.MethodPost,
			request(rig.Private.Document), misshapen, http.StatusNotFound, request(apitest.MissingDocument)},
		{"sends the private project's document a misshapen plan review as a missing one", unlisted, http.MethodPost,
			planReview(rig.Private.Document), misshapen, http.StatusForbidden, planReview(apitest.MissingDocument)},
		{"sends the private project's document a misshapen plan review as a missing one", inBrowser, http.MethodPost,
			planReview(rig.Private.Document), misshapen, http.StatusNotFound, planReview(apitest.MissingDocument)},
		{"sends the private project's issue a misshapen parent's approval", unlisted, http.MethodPost,
			"/api/v2/issues/" + rig.Private.Issue + "/parent-approvals", misshapen, http.StatusForbidden, ""},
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
			answer := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, "/api/v2/artifacts/"+id, nil, c.login)
			if answer.Code != c.status {
				t.Errorf("GET /api/v2/artifacts/%s by %s: answered %d %s, want %d",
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

func TestATokenWritesNothingIntoAPrivateProjectItsPersonDoesNotSee(t *testing.T) {
	t.Parallel()
	reads := &projectReads{}
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{Tracer: reads})
	testserver.SeedMember(t, rig.Database, rig.Deps, apitest.UnlistedPerson, "full", "")
	const title = "Written by no token of the unlisted person"
	hidden := apitest.ProjectFixture{Key: apitest.PrivateTestProject, Issue: rig.Issue(t, apitest.PrivateTestProject, title,
		map[string]any{"spec": "# Spec\n\nA passage."})}
	hidden.Ask = testserver.SeededID(t, rig.BrokerTokenRig, "ask", "/api/v1/issues/"+hidden.Issue+"/asks", map[string]any{"question": "Which way?"})
	hidden.Comment = testserver.SeededID(t, rig.BrokerTokenRig, "comment", "/api/v1/issues/"+hidden.Issue+"/comments", map[string]any{"body": "A remark."})
	hidden = testserver.SeedCheckResult(t, rig.BrokerTokenRig, hidden)
	unlisted := rig.NamingTokenOf(apitest.UnlistedPerson)
	message := map[string]any{"body": "Posted while the project is public."}
	keyed := func(token, method, path string, body any, key string) *httptest.ResponseRecorder {
		request := rig.Caller.Presenting(t, method, path, token, body)
		request.Header.Set(contracts.IdempotencyKeyHeader, key)
		return rig.Serve(request)
	}
	const saved = "posted-while-public"
	messages := "/api/v1/issues/" + hidden.Issue + "/messages"
	posted := keyed(unlisted, http.MethodPost, messages, message, saved)
	apitest.RequireTaken(t, "the token's message on the issue while its project is public", posted, http.StatusCreated)
	hidden.Message = apitest.DecodeBody[struct {
		ID string `json:"id"`
	}](t, posted).ID
	open := rig.Issue(t, apitest.BrokerTestProject, "In a public project", nil)
	linked := rig.Issue(t, apitest.BrokerTestProject, "Beside the private project", map[string]any{"blocked_by": []string{hidden.Issue}})
	child := rig.Issue(t, apitest.PrivateTestProject, title+", below a public issue", map[string]any{"parent": linked})
	apitest.SeedExec(t, rig.Database, "the private issue heads the public one and gives it its priority",
		`update issues set parent_key = $2, priority = null where key = $1`, linked, hidden.Issue)
	apitest.SeedExec(t, rig.Database, "the private issue's own priority", `update issues set priority = 1 where key = $1`, hidden.Issue)
	rig.MakePrivate(t)
	for _, write := range []struct {
		method, path string
		body         map[string]any
	}{
		{http.MethodPatch, "/api/v1/issues/" + linked, map[string]any{"title": "Retitled beside the private project"}},
		{http.MethodPatch, "/api/v2/issues/" + linked, map[string]any{"title": "Retitled again beside the private project"}},
		{http.MethodPatch, "/api/v1/issues/" + linked, map[string]any{"labels": []string{"beside"}}},
		{http.MethodPost, "/api/v1/issues/" + linked + "/status-change", map[string]any{"status": "todo"}},
		{http.MethodPost, "/api/v1/issues/" + linked + "/claim", map[string]any{}},
	} {
		answer := rig.Send(t, unlisted, write.method, write.path, write.body)
		if answer.Code != http.StatusOK {
			t.Errorf("%s %s by the unlisted person's token: %d %s, want 200", write.method, write.path, answer.Code, strings.TrimSpace(answer.Body.String()))
		}
		for _, word := range []string{hidden.Issue, child, title} {
			if strings.Contains(answer.Body.String(), word) {
				t.Errorf("%s %s by the unlisted person's token names %q of the private project: %s", write.method, write.path, word, strings.TrimSpace(answer.Body.String()))
			}
		}
	}
	written := rig.Written(t, hidden.Issue, open)
	refused := func(name string, answer *httptest.ResponseRecorder, status int, code apicode.Code) {
		t.Helper()
		if got, _ := testserver.RefusalOf(t, answer); answer.Code != status || got != code.V1Name() {
			t.Errorf("%s by the unlisted person's token naming the private project: %d %s, want %d %s",
				name, answer.Code, strings.TrimSpace(answer.Body.String()), status, code.V1Name())
		}
		for _, word := range []string{title, "A passage", "A remark", "Which way?", "Posted while"} {
			if strings.Contains(answer.Body.String(), word) {
				t.Errorf("%s: the refusal holds %q of the private project: %s", name, word, strings.TrimSpace(answer.Body.String()))
			}
		}
	}
	issue, project := "/api/v1/issues/"+hidden.Issue, "/projects/"+apitest.PrivateTestProject
	result := apitest.ResultBody("k1", "pass", apitest.HeadCommit, nil)
	const nobodysIssue, nobodysID = apitest.PrivateTestProject + "-9999", "6c1d2e3f-4a5b-4c6d-8e7f-9a0b1c2d3e4f"
	nobodys := strings.NewReplacer(hidden.Issue, nobodysIssue, "/projects/"+apitest.PrivateTestProject+"/", "/projects/NOBODY/",
		hidden.Message, nobodysID, hidden.Ask, nobodysID, hidden.Comment, nobodysID, hidden.Result, nobodysID)
	for _, write := range []struct {
		route, path string
		body        any
	}{
		{"PATCH /api/v1/issues/{key}", issue, map[string]any{"title": "Retitled by a token whose person does not read it"}},
		{"POST /api/v1/issues/{key}/status-change", issue + "/status-change", map[string]any{"status": "in_progress"}},
		{"POST /api/v1/issues/{key}/messages", messages, map[string]any{"body": "Posted by a token whose person does not read it."}},
		{"POST /api/v1/issues/{key}/comments", issue + "/comments", map[string]any{"body": "Noted by a token whose person does not read it."}},
		{"POST /api/v1/issues/{key}/results", issue + "/results", result},
		{"POST /api/v1/issues/{key}/results/dry-run", issue + "/results/dry-run", result},
		{"PATCH /api/v1/messages/{id}", "/api/v1/messages/" + hidden.Message, map[string]any{"body": "Edited by a token whose person does not read it."}},
		{"POST /api/v1/asks/{id}/resolve", "/api/v1/asks/" + hidden.Ask + "/resolve", map[string]any{"kind": "resolved", "reason": "Answered elsewhere."}},
		{"POST /api/v1/comments/{id}/resolve", "/api/v1/comments/" + hidden.Comment + "/resolve", map[string]any{}},
		{"POST /api/v1/results/{id}/retract", "/api/v1/results/" + hidden.Result + "/retract", map[string]any{"reason": "The run was against the wrong commit."}},
		{"POST /api/v2/projects/{key}/delivery-rank", "/api/v2" + project + "/delivery-rank", map[string]any{"returned": []string{}, "starting": []string{hidden.Issue}}},
		{"POST /api/v2/projects/{key}/related-searches", "/api/v2" + project + "/related-searches", map[string]any{"title": "A passage"}},
		{"PUT /api/v1/projects/{key}/gated-steps", "/api/v1" + project + "/gated-steps", map[string]any{"steps": []string{"spec"}}},
		{"DELETE /api/v2/issues/{key}/subscribers/{session_id}", "/api/v2/issues/" + hidden.Issue + "/subscribers/session-other", map[string]any{"actor": map[string]string{"kind": "session", "id": "session-other"}}},
	} {
		method, _, _ := strings.Cut(write.route, " ")
		chained, ran, _ := throughChain(t, rig.Served, reads, write.route, rig.Caller.Presenting(t, method, write.path, unlisted, write.body))
		if ran != 0 {
			t.Errorf("%s: its chain ran the handler %d times, want none", write.route, ran)
		}
		if chained.Code != http.StatusForbidden {
			t.Errorf("%s through its chain: %d %s, want 403", write.route, chained.Code, strings.TrimSpace(chained.Body.String()))
		}
		sendTo := func(path string) func() *httptest.ResponseRecorder {
			return func() *httptest.ResponseRecorder { return rig.Send(t, unlisted, method, path, write.body) }
		}
		t.Run(write.route, func(t *testing.T) {
			rig.RefusedAsMissing(t, []string{hidden.Issue, open}, http.StatusForbidden, apicode.ProjectScope.V1Name(), hidden.Issue, nobodysIssue,
				sendTo(write.path), sendTo(nobodys.Replace(write.path)))
		})
	}
	refused("a repeat of the message it posted while the project was public", keyed(unlisted, http.MethodPost, messages, message, saved),
		http.StatusForbidden, apicode.ProjectScope)
	refused("a new issue", rig.Send(t, unlisted, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": apitest.PrivateTestProject, "title": "Filed by a token whose person does not read it", "force": true}),
		http.StatusNotFound, apicode.NotFound)
	ask := func(project string) *httptest.ResponseRecorder {
		return rig.Send(t, unlisted, http.MethodPost, "/api/v2/going-requests", map[string]any{"words": "What is open?", "project": project})
	}
	if got, want := ask(apitest.PrivateTestProject), ask("NOBODY"); got.Code != http.StatusNotFound || got.Code != want.Code ||
		strings.ReplaceAll(got.Body.String(), apitest.PrivateTestProject, "NOBODY") != want.Body.String() {
		t.Errorf("a question about the hidden project: %d %s, want the 404 of a project nobody has: %d %s",
			got.Code, strings.TrimSpace(got.Body.String()), want.Code, strings.TrimSpace(want.Body.String()))
	}
	for name, link := range map[string]map[string]any{"parent": {"parent": hidden.Issue}, "blocker": {"blocked_by": []string{hidden.Issue}}} {
		missing := map[string]any{}
		for field := range link {
			missing[field] = "PRIV-9999"
			if field == "blocked_by" {
				missing[field] = []string{"PRIV-9999"}
			}
		}
		path := "/api/v1/issues/" + open
		got, want := rig.Send(t, unlisted, http.MethodPatch, path, link), rig.Send(t, unlisted, http.MethodPatch, path, missing)
		if got.Code < http.StatusBadRequest || got.Code != want.Code ||
			strings.ReplaceAll(got.Body.String(), hidden.Issue, "PRIV-9999") != want.Body.String() {
			t.Errorf("the hidden issue as the %s of a public one: %d %s, want the refusal of a missing issue: %d %s",
				name, got.Code, strings.TrimSpace(got.Body.String()), want.Code, strings.TrimSpace(want.Body.String()))
		}
	}
	if now := rig.Written(t, hidden.Issue, open); now != written {
		t.Errorf("the refused writes changed what is stored:\n%s\nwant\n%s", now, written)
	}
	taken := rig.Send(t, apitest.NamingToken, http.MethodPatch, issue, map[string]any{"title": "Retitled by a member's token"})
	apitest.RequireTaken(t, "the same write by the token of a person who sees the project", taken, http.StatusOK)
}

func TestAParentApprovalConfirmsNoHiddenParentToAnUnlistedPersonsToken(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	testserver.SeedMember(t, rig.Database, rig.Deps, apitest.UnlistedPerson, "full", "")
	parent := rig.Issue(t, apitest.PrivateTestProject, "A parent in the private project", nil)
	child := rig.Issue(t, apitest.BrokerTestProject, "A child in a public project", map[string]any{"parent": parent, "spec": "# Spec\n\nA passage."})
	apitest.SeedExec(t, rig.Database, "the token's session is the parent's architect", `
		insert into issue_role_session_holders (issue_key, role, session, claim, daemon_proven)
		values ($1, 'architect', $2, $3, true)`, parent, apitest.BrokerTestSession, testserver.ClaimTokenOf(parent, "architect"))
	unlisted := rig.NamingTokenOf(apitest.UnlistedPerson)
	approve := func(what, token string, status int, code apicode.Code) {
		t.Helper()
		answer := rig.Send(t, token, http.MethodPost, "/api/v2/issues/"+child+"/parent-approvals",
			map[string]any{"spec_version": 1, "divides": map[string]string{"block": "dispatch://" + parent + "/spec#b-block"}})
		if got, _ := testserver.RefusalOf(t, answer); answer.Code != status || got != code.Name() {
			t.Errorf("%s: %d %s, want %d %s", what, answer.Code, strings.TrimSpace(answer.Body.String()), status, code.Name())
		}
	}
	approve("the unlisted person's token while the parent is public", unlisted, http.StatusConflict, apicode.ParentApprovalNeedsPerson)
	rig.MakePrivate(t)
	approve("the unlisted person's token while the parent is private", unlisted, http.StatusForbidden, apicode.ParentApproverRequired)
	const personForm = "the unlisted person's token in the person form"
	answer := apitest.PersonScopedTokenAnswer(rig.Caller.Jkt)
	answer.Person = apitest.UnlistedPerson
	rig.Broker.Says(personForm, answer)
	approve(personForm+" while the parent is private", personForm, http.StatusForbidden, apicode.ParentApproverRequired)
	approve("a member's token while the parent is private", apitest.NamingToken, http.StatusConflict, apicode.ParentApprovalNeedsPerson)
}

func TestAResultsTokenOfAPrivateProjectWritesItsResultsByItsList(t *testing.T) {
	t.Parallel()
	rig := testserver.NewSpecResultsRigOn(t, testserver.TestServerOptions{})
	const limited = "limited@example.com"
	testserver.SeedMember(t, rig.Database, rig.Deps, limited, "restricted", "")
	ofALimitedMember := rig.Token(func(answer *ciphertoken.Introspection) { answer.Person = limited })
	apitest.Stored201(t, rig.Post(t, apitest.SpecResultsProject, ofALimitedMember, apitest.PassOf(apitest.ProbeCheck)))
	apitest.AccessWrite(t, rig.Database, "make "+apitest.SpecResultsProject+" private", func(tx pgx.Tx) error {
		_, _, err := access.SetVisibility(context.Background(), tx, rig.Deps.Events, apitest.SpecResultsProject, model.ProjectPrivate,
			model.Actor{Kind: "user", ID: apitest.BrokerTestPerson})
		return err
	})
	for _, token := range []string{rig.Token(nil), ofALimitedMember} {
		apitest.Stored201(t, rig.Post(t, apitest.SpecResultsProject, token, apitest.PassOf(apitest.ProbeCheck)))
	}
}

func TestAPrivateProjectsDaemonWritesInItForAPersonWhoDoesNotSeeIt(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateDocumentRig(t, testserver.TestServerOptions{})
	const daemon = "the private project's daemon's token, acting for the unlisted person"
	answer := testserver.LiveDaemonTokenOf(rig.Caller.Jkt, apitest.PrivateTestProject)
	answer.Person = apitest.UnlistedPerson
	rig.Broker.Says(daemon, answer)
	for _, write := range []struct {
		name, method, path string
		body               map[string]any
		status             int
	}{
		{"an issue's title", http.MethodPatch, "/api/v1/issues/" + rig.Private.Issue, map[string]any{"title": "Retitled by the daemon"}, http.StatusOK},
		{"a question about the project", http.MethodPost, "/api/v2/going-requests", map[string]any{"words": "What is open?", "project": apitest.PrivateTestProject}, http.StatusCreated},
		{"the project's delivery rank", http.MethodPost, "/api/v2/projects/" + apitest.PrivateTestProject + "/delivery-rank",
			map[string]any{"returned": []string{}, "starting": []string{rig.Private.Issue}}, http.StatusOK},
		{"a comment on a document by its id", http.MethodPost, "/api/v1/artifacts/" + rig.Private.Document + "/comments", map[string]any{"body": "A note by the daemon."}, http.StatusCreated},
	} {
		if sent := rig.Send(t, daemon, write.method, write.path, write.body); sent.Code != write.status {
			t.Errorf("%s by the daemon's token: %d %s, want %d", write.name, sent.Code, strings.TrimSpace(sent.Body.String()), write.status)
		}
	}
}

// The daemon sees its project whoever its person is, and an agent sees what its person sees, so the repeat of each goes by that.
func TestAPrivateProjectsDaemonRepeatsItsQuestionAndAnAgentItsIssueByItsPerson(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateDocumentRig(t, testserver.TestServerOptions{})
	const (
		own     = "the private project's daemon, acting for the unlisted person"
		another = "the public project's daemon, acting for the same person"
		listed  = "an agent that names the private project, acting for the listed person"
	)
	for _, daemon := range []struct{ token, project, person string }{
		{own, apitest.PrivateTestProject, apitest.UnlistedPerson},
		{another, apitest.BrokerTestProject, apitest.UnlistedPerson},
	} {
		answer := testserver.LiveDaemonTokenOf(rig.Caller.Jkt, daemon.project)
		answer.Person = daemon.person
		rig.Broker.Says(daemon.token, answer)
	}
	agent := apitest.LiveNamedToken(rig.Caller.Jkt)
	agent.Person, agent.Projects, agent.Scope = apitest.ListedPerson, []string{apitest.PrivateTestProject}, cipheroauth.ScopeIssueCreate
	rig.Broker.Says(listed, agent)
	send := func(token, path, key string, body map[string]any) *httptest.ResponseRecorder {
		t.Helper()
		request := rig.Caller.Presenting(t, http.MethodPost, path, token, body)
		request.Header.Set(contracts.IdempotencyKeyHeader, key)
		return rig.Serve(request)
	}

	const questions, issues = "/api/v2/going-requests", "/api/v2/issues"
	asks, question := uuid.NewString(), map[string]any{"words": "What is open?", "project": apitest.PrivateTestProject}
	first := send(own, questions, asks, question)
	apitest.RequireTaken(t, own+" asks", first, http.StatusCreated)
	id := apitest.DecodeBody[struct{ ID string }](t, first).ID
	if again := send(own, questions, asks, question); again.Code != http.StatusCreated || !apitest.Replayed(again) || again.Body.String() != first.Body.String() {
		t.Errorf("%s asks again: %d (replayed %t) %s, want the kept answer %s", own, again.Code, apitest.Replayed(again), again.Body, first.Body)
	}
	if again := send(another, questions, asks, question); again.Code != http.StatusNotFound || strings.Contains(again.Body.String(), id) {
		t.Errorf("%s asks again: %d %s, want 404", another, again.Code, again.Body)
	}

	files, issue := uuid.NewString(), map[string]any{"project": apitest.PrivateTestProject, "title": "Filed by the daemon", "force": true}
	filed := send(listed, issues, files, issue)
	apitest.RequireTaken(t, listed+" files an issue", filed, http.StatusCreated)
	made := apitest.DecodeBody[struct{ Key string }](t, filed).Key
	apitest.SeedExec(t, rig.Database, "the listed person loses the project", `delete from project_access where project_key = $1 and principal = $2`,
		apitest.PrivateTestProject, apitest.ListedPerson)
	for what, key := range map[string]string{"files it again": files, "files it anew": uuid.NewString()} {
		if refused := send(listed, issues, key, issue); refused.Code != http.StatusNotFound || strings.Contains(refused.Body.String(), made) {
			t.Errorf("%s, who has lost the project, %s: %d %s, want 404", listed, what, refused.Code, refused.Body)
		}
	}
}

func TestADaemonPutsAPublicIssueUnderAParentThatItsPersonDoesNotSee(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateDocumentRig(t, testserver.TestServerOptions{})
	const daemon = "the private project's daemon's token, acting for the unlisted person"
	answer := testserver.LiveDaemonTokenOf(rig.Caller.Jkt, apitest.PrivateTestProject)
	answer.Person = apitest.UnlistedPerson
	rig.Broker.Says(daemon, answer)
	apitest.RequireTaken(t, "the daemon puts the public issue under the private parent",
		rig.Send(t, daemon, http.MethodPatch, "/api/v2/issues/"+rig.Public.Issue, map[string]any{"parent": rig.Private.Issue}), http.StatusOK)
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
			{http.MethodPost, "/api/v2/projects/" + apitest.PrivateTestProject + "/delivery-rank",
				map[string]any{"returned": []string{}, "starting": []string{rig.Private.Issue}}, http.StatusOK},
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
