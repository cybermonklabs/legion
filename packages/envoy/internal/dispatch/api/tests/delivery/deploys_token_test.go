//go:build testhooks

package delivery_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const (
	deploysRouteRefusal = "this request's credential is a deploys token, which may call only the routes Dispatch's deploys list names (" +
		"POST /api/v1/deploys, GET /api/v1/whoami, POST /api/v2/deploys, GET /api/v2/me)"
)

func requireDeploysTokenRefusal(t *testing.T, method, path string, response *httptest.ResponseRecorder, message string) {
	t.Helper()
	if why := apitest.NotTheGatesRefusal(response, apicode.DeploysOnlyToken.Name(), ""); why != "" {
		t.Errorf("%s %s; want 403 %s", path, why, apicode.DeploysOnlyToken.Name())
	}
	if got := apitest.GateRefusalOf(response).Error; got != message {
		t.Errorf("%s refusal message = %q, want %q", path, got, message)
	}
	if !testserver.RefusesInProblems(method, path) {
		if got := response.Header().Get("Content-Type"); got != "application/json" {
			t.Errorf("%s refusal Content-Type = %q, want application/json", path, got)
		}
		return
	}
	if got := response.Header().Get("Content-Type"); got != apirefusal.ProblemContentType {
		t.Errorf("%s refusal Content-Type = %q, want %s", path, got, apirefusal.ProblemContentType)
	}
	decoder := json.NewDecoder(bytes.NewReader(response.Body.Bytes()))
	decoder.DisallowUnknownFields()
	var problem dispatchwire.Problem
	if err := decoder.Decode(&problem); err != nil {
		t.Errorf("%s refusal %s is no problem: %v", path, response.Body.String(), err)
		return
	}
	if problem.Status != response.Code || problem.Code != apicode.DeploysOnlyToken.Name() || problem.Detail != problem.Error {
		t.Errorf("%s refusal %s names status %d, code %s and detail %q, want %d, %s and its error",
			path, response.Body.String(), problem.Status, problem.Code, problem.Detail, response.Code, apicode.DeploysOnlyToken.Name())
	}
}

func TestDeploysOnlyWriteWithoutLimitedTokenGate(t *testing.T) {
	s := api.NewServerForTest(core.ServerFieldsForTest{DeploysRefusal: "deploy token cannot use this route"})
	for _, allowed := range []bool{false, true} {
		route := core.ApiRouteForTest{Method: http.MethodPost, DeploysScope: allowed}
		req := httptest.NewRequest(route.Method, "/api/v2/deploys", nil)
		req = core.AdmitCallerForTest(req, *core.NewResolvedCallerForTest(core.ResolvedCallerFieldsForTest{
			Actor: model.Actor{Credential: &model.Credential{DeploysOnly: true, ProjectScope: ciphertoken.ProjectScopeDeploys}},
		}))
		res := httptest.NewRecorder()
		api.ServerWriteNeedsASignedInPersonForTest(s, route, func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusNoContent)
		})(res, req)
		if allowed {
			if res.Code != http.StatusNoContent {
				t.Fatalf("marked route answered %d, want 204", res.Code)
			}
			continue
		}
		if res.Code != http.StatusForbidden {
			t.Fatalf("unmarked route answered %d, want 403 DEPLOYS_ONLY_TOKEN", res.Code)
		}
		if got := apitest.GateRefusalOf(res).Code; got != apicode.DeploysOnlyToken.Name() {
			t.Fatalf("unmarked route answered %s, want DEPLOYS_ONLY_TOKEN", got)
		}
	}
}

func deploysLimitedToken() testserver.LimitedToken {
	const (
		v1Deploy = "POST /api/v1/deploys"
		v2Deploy = "POST /api/v2/deploys"
		whoami   = "GET /api/v1/whoami"
		me       = "GET /api/v2/me"
	)
	return testserver.LimitedToken{
		Kind:   "a deploys token",
		Answer: apitest.DeploysOnlyToken,
		Listed: func(route core.ApiRouteForTest) bool {
			switch route.Method + " " + route.Pattern {
			case v1Deploy, v2Deploy, whoami, me:
				return true
			}
			return false
		},
		Refusal: apicode.DeploysOnlyToken.Name(),
		ListAnswers: map[string]apitest.LimitedAnswer{
			v1Deploy: {Status: http.StatusBadRequest, Code: "DEPLOY_INPUT"},
			v2Deploy: {Status: http.StatusBadRequest, Code: "DEPLOY_INPUT"},
			whoami:   {Status: http.StatusOK, Code: ""},
			me:       {Status: http.StatusOK, Code: ""},
		},
	}
}

// Dispatch lets a deploys token reach only POST /api/v1/deploys, POST /api/v2/deploys,
// GET /api/v1/whoami and GET /api/v2/me. Neither socket admits it.
func TestEveryRowTheDeploysListDoesNotNameRefusesADeploysTokenBeforeItsHandler(t *testing.T) {
	t.Parallel()
	testserver.WalkEveryChainWith(t, deploysLimitedToken())
}

// TestTheMountedServerServesADeploysTokenOnTheDeploysListAlone: the mounted server answers a
// deploys token 403 DEPLOYS_ONLY_TOKEN on every row but POST /api/v1/deploys,
// POST /api/v2/deploys, GET /api/v1/whoami and GET /api/v2/me.
func TestTheMountedServerServesADeploysTokenOnTheDeploysListAlone(t *testing.T) {
	t.Parallel()
	testserver.WalkTheMountedServerWith(t, deploysLimitedToken())
}

func TestDeployRecorderPolicyRefusesInvalidAndDuplicateRows(t *testing.T) {
	for _, value := range []string{
		"workflow==acme/widgets=worker",
		"workflow=session=widgets=worker",
		"workflow=session=acme/widgets=*",
		"one=session=Acme/Widgets=worker two=other=acme/widgets=worker",
	} {
		if _, err := api.ParseDeployRecorderRows(value); err == nil {
			t.Errorf("accepted invalid deploy policy %q", value)
		}
	}
	empty := testserver.MustDeployRecorderRows(t, "")
	service := "workflow"
	if core.DeployRecorderRowsAllowsForTest(empty, model.Actor{Proven: true, Service: &service, ID: "session"}, "acme/widgets", "worker") {
		t.Fatal("an unset policy admitted a recorder")
	}
}

func TestDeployRecorderOwnsOnlyItsConfiguredRows(t *testing.T) {
	const (
		repo            = "example-org/deployment"
		frontend        = repo + "/.github/workflows/frontend.yaml@refs/heads/main"
		database        = repo + "/.github/workflows/database.yaml@refs/heads/main"
		frontendSession = "frontend-workflow-deploys"
		databaseSession = "database-workflow-deploys"
		frontendProgram = "frontend"
		databaseProgram = "database"
	)
	for _, planted := range []bool{true, false} {
		name := "declared ownership"
		if planted {
			name = "planted wrong owner"
		}
		t.Run(name, func(t *testing.T) {
			databaseOwner, session := database, databaseSession
			if planted {
				databaseOwner, session = frontend, frontendSession
			}
			policy := frontend + "=" + frontendSession + "=" + repo + "=" + frontendProgram + " " +
				databaseOwner + "=" + session + "=" + repo + "=" + databaseProgram
			rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{DeployRecorderRows: testserver.MustDeployRecorderRows(t, policy)})
			caller := testserver.NewBrokerCaller(t)
			for _, id := range []struct{ service, session string }{
				{frontend, frontendSession}, {database, databaseSession}, {frontend, "wrong-session"},
			} {
				answer := apitest.DeploysOnlyToken(caller.Jkt)
				answer.Service, answer.Session = id.service, id.session
				rig.Broker.Says(id.session, answer)
			}
			post := func(path, session, targetRepo, program string, want int) {
				t.Helper()
				body := apitest.DeployBody(program, apitest.AfterMergeC1)
				body["repo"] = targetRepo
				res := rig.Serve(caller.Presenting(t, http.MethodPost, path, session, body))
				if res.Code != want || (want == http.StatusForbidden && apitest.GateRefusalOf(res).Code != apicode.DeploysOnlyToken.Name()) {
					t.Fatalf("%s %s %s/%s: got %d %s; want %d", path, session, targetRepo, program, res.Code, res.Body.String(), want)
				}
			}
			const v1, v2 = "/api/v1/deploys", "/api/v2/deploys"
			if planted {
				post(v2, frontendSession, repo, databaseProgram, http.StatusCreated)
				return
			}
			post(v2, frontendSession, repo, databaseProgram, http.StatusForbidden)
			post(v1, databaseSession, repo, frontendProgram, http.StatusForbidden)
			post(v2, frontendSession, repo, "unlisted", http.StatusForbidden)
			post(v2, frontendSession, "acme/widgets", frontendProgram, http.StatusForbidden)
			post(v1, "wrong-session", repo, frontendProgram, http.StatusForbidden)
			var rows int
			if err := rig.Database.Pool.QueryRow(t.Context(), `select count(*) from deploys`).Scan(&rows); err != nil || rows != 0 {
				t.Fatalf("refused writes left %d rows: %v", rows, err)
			}
			post(v1, frontendSession, repo, frontendProgram, http.StatusCreated)
			post(v2, databaseSession, repo, databaseProgram, http.StatusCreated)
			post(v2, frontendSession, repo, databaseProgram, http.StatusForbidden)
		})
	}
}

func TestADeploysTokenRecordsADeployAndWritesNothingElse(t *testing.T) {
	t.Parallel()
	policy := apitest.DeploysTokenService + "=" + apitest.DeploysTokenSession + "=acme/widgets="
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{
		DeployRecorderRows: testserver.MustDeployRecorderRows(t, policy+"worker "+policy+"scheduler"),
	})
	caller := testserver.NewBrokerCaller(t)
	const token, public = "the-deploy-records-token", "the-job-token-it-replaces"
	rig.Broker.Says(token, apitest.DeploysOnlyToken(caller.Jkt))
	publicAnswer := apitest.DeploysOnlyToken(caller.Jkt)
	publicAnswer.ProjectScope, publicAnswer.Scope = ciphertoken.ProjectScopePublic, ""
	rig.Broker.Says(public, publicAnswer)

	issue := apitest.CreateInteractionIssue(t, rig.Handler, "DEPL", "A public project's issue", "A document to approve.\n")
	control := rig.Serve(caller.Presenting(t, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", public, map[string]any{"body": "a job token's comment"}))
	if control.Code != http.StatusCreated {
		t.Fatalf("the public job token's comment = %d %s; want 201, so each refusal below is the deploys token's own", control.Code, control.Body.String())
	}

	for _, path := range []string{"/api/v1/whoami", "/api/v2/me"} {
		identity := rig.Serve(caller.Presenting(t, http.MethodGet, path, token, nil))
		if identity.Code != http.StatusOK {
			t.Errorf("the deploys token's own identity at %s = %d %s; want 200", path, identity.Code, identity.Body.String())
			continue
		}
		got := apitest.DecodeBody[struct {
			Session      string
			Service      string
			ProjectScope string `json:"project_scope"`
			Person       *string
			Owner        *string
			Project      *string
			Scopes       []string
		}](t, identity)
		if got.Session != apitest.DeploysTokenSession || got.Service != apitest.DeploysTokenService || got.ProjectScope != "deploys" ||
			got.Person != nil || got.Owner != nil || got.Project != nil || len(got.Scopes) != 1 || got.Scopes[0] != "deploys" {
			t.Errorf("the deploys token's identity at %s = %s; want workflow session and service, deploys scope, and no person or project", path, identity.Body.String())
		}
	}

	for _, version := range []struct{ path, program string }{{"/api/v1/deploys", "worker"}, {"/api/v2/deploys", "scheduler"}} {
		recorded := rig.Serve(caller.Presenting(t, http.MethodPost, version.path, token, apitest.DeployBody(version.program, apitest.AfterMergeC1)))
		if recorded.Code != http.StatusCreated {
			t.Fatalf("the deploys token's deploy record at %s = %d %s; want 201", version.path, recorded.Code, recorded.Body.String())
		}
		if version.path != "/api/v1/deploys" {
			continue
		}
		writer := apitest.DecodeBody[api.DeployResponseForTest](t, recorded).Deploy.RecordedBy
		if writer.Kind != "session" || writer.ID != apitest.DeploysTokenSession || writer.Service == nil || *writer.Service != apitest.DeploysTokenService || writer.Owner != nil {
			t.Fatalf("the deploy's writer = %+v; want the session %s for the service %s and no person", writer, apitest.DeploysTokenSession, apitest.DeploysTokenService)
		}
	}
	var v2Writer string
	if err := rig.Database.Pool.QueryRow(t.Context(), `select recorded_by->>'id' from deploys where program = 'scheduler'`).Scan(&v2Writer); err != nil {
		t.Fatal(err)
	}
	if v2Writer != apitest.DeploysTokenSession {
		t.Fatalf("the /api/v2 deploy's writer is %q, want the session %s", v2Writer, apitest.DeploysTokenSession)
	}

	const comment, question, broadcast = "a deploys token's comment", "May a deploys token ask this?", "a deploys token's broadcast"
	ask := map[string]any{"question": question, "options": []map[string]string{{"label": "Yes"}, {"label": "No"}}}
	send := map[string]any{"body": broadcast, "delivery": "btw", "session_ids": []string{"planner"}}
	if created := rig.AsPerson(t, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks", map[string]any{
		"question": "An authorized question", "options": ask["options"],
	}); created.Code != http.StatusCreated {
		t.Fatalf("the authorized ask = %d %s; want 201", created.Code, created.Body.String())
	}

	for _, write := range []struct {
		name, method, path string
		body               any
	}{
		{"a comment", http.MethodPost, "/api/v1/issues/" + issue.Key + "/comments", map[string]any{"body": comment}},
		{"a comment on /api/v2", http.MethodPost, "/api/v2/issues/" + issue.Key + "/comments", map[string]any{"body": comment}},
		{"an ask", http.MethodPost, "/api/v1/issues/" + issue.Key + "/asks", ask},
		{"an ask on /api/v2", http.MethodPost, "/api/v2/issues/" + issue.Key + "/asks", ask},
		{"an approval", http.MethodPost, "/api/v1/artifacts/" + issue.PrimaryArtifactID + "/reviews", map[string]any{"state": "approved"}},
		{"an approval on /api/v2", http.MethodPost, "/api/v2/artifacts/" + issue.PrimaryArtifactID + "/reviews", map[string]any{"state": "approved"}},
		{"a broadcast", http.MethodPost, "/api/v1/broadcasts", send},
		{"a broadcast on /api/v2", http.MethodPost, "/api/v2/broadcasts", send},
		{"an issue read", http.MethodGet, "/api/v1/issues/" + issue.Key, nil},
	} {
		t.Run(write.name, func(t *testing.T) {
			refused := rig.Serve(caller.Presenting(t, write.method, write.path, token, write.body))
			requireDeploysTokenRefusal(t, write.method, write.path, refused, deploysRouteRefusal)
		})
	}
	for _, key := range []string{"", "not a key"} {
		request := caller.Presenting(t, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", token, map[string]any{"body": comment})
		request.Header.Set(contracts.IdempotencyKeyHeader, key)
		if key == "" {
			request.Header.Del(contracts.IdempotencyKeyHeader)
		}
		refused := rig.Serve(request)
		requireDeploysTokenRefusal(t, request.Method, request.URL.Path, refused, deploysRouteRefusal)
	}
	var comments, asks, reviews, broadcasts int
	for _, count := range []struct {
		query string
		arg   any
		into  *int
	}{
		{`select count(*) from comments where body = $1`, comment, &comments},
		{`select count(*) from asks where question = $1`, question, &asks},
		{`select count(*) from artifact_reviews where artifact_id = $1`, issue.PrimaryArtifactID, &reviews},
		{`select count(*) from broadcasts where body = $1`, broadcast, &broadcasts},
	} {
		if err := rig.Database.Pool.QueryRow(t.Context(), count.query, count.arg).Scan(count.into); err != nil {
			t.Fatal(err)
		}
	}
	if comments != 0 || asks != 0 || reviews != 0 || broadcasts != 0 {
		t.Fatalf("the refused writes recorded %d comments, %d asks, %d reviews and %d broadcasts; want none", comments, asks, reviews, broadcasts)
	}
}
