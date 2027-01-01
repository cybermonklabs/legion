//go:build testhooks

package delivery_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const (
	deploysRouteRefusal = "this request's credential is a deploys token, which may call only the routes Dispatch's deploys list names (" +
		"POST /api/v1/deploys, GET /api/v1/whoami, POST /api/v2/deploys, GET /api/v2/me) and the caller-introspection routes (" +
		"POST /api/v2/me/capability-checks, GET /api/v2/me/invocations/{id}, GET /api/v2/openapi): nothing ran"
)

func requireDeploysTokenRefusal(t *testing.T, method, path string, response *httptest.ResponseRecorder, message string) {
	t.Helper()
	if why := apitest.NotTheGatesRefusal(response, apicode.DeploysOnlyToken.Name(), ""); why != "" {
		t.Errorf("%s %s; want 403 %s", path, why, apicode.DeploysOnlyToken.Name())
	}
	if got := apitest.GateRefusalOf(response).Error; got != message {
		t.Errorf("%s refusal message = %q, want %q", path, got, message)
	}
	if !testserver.RefusesInProblems(apptest.ReadOnlyTable(), method, path) {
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
	for _, route := range []core.ApiRouteForTest{
		{Method: http.MethodPost},
		{Method: http.MethodPost, DeploysScope: true},
		{Method: http.MethodPost, CallerIntrospection: true},
	} {
		req := httptest.NewRequest(route.Method, "/api/v2/probe", nil)
		req = core.AdmitCallerForTest(req, *core.NewResolvedCallerForTest(core.ResolvedCallerFieldsForTest{
			Actor: model.Actor{Credential: &model.Credential{DeploysOnly: true, ProjectScope: ciphertoken.ProjectScopeDeploys}},
		}))
		res := httptest.NewRecorder()
		api.ServerWriteNeedsASignedInPersonForTest(s, route, func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusNoContent)
		})(res, req)
		if route.DeploysScope || route.CallerIntrospection {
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
		Kind:    "a deploys token",
		Answer:  apitest.DeploysOnlyToken,
		Listed:  func(route core.ApiRouteForTest) bool { return route.DeploysScope || route.CallerIntrospection },
		Refusal: apicode.DeploysOnlyToken.Name(),
		ListAnswers: map[string]apitest.LimitedAnswer{
			v1Deploy:                        {Status: http.StatusBadRequest, Code: "DEPLOY_INPUT"},
			v2Deploy:                        {Status: http.StatusBadRequest, Code: "DEPLOY_INPUT"},
			whoami:                          {Status: http.StatusOK, Code: ""},
			me:                              {Status: http.StatusOK, Code: ""},
			apitest.IntrospectionDocument:   {Status: http.StatusOK, Code: ""},
			apitest.IntrospectionCheck:      {Status: http.StatusOK, Code: ""},
			apitest.IntrospectionInvocation: {Status: http.StatusOK, Code: ""},
		},
	}
}

func TestEveryRowTheDeploysListDoesNotNameRefusesADeploysTokenBeforeItsHandler(t *testing.T) {
	t.Parallel()
	var declared []string
	for _, route := range apptest.ReadOnlyTable() {
		if route.DeploysScope {
			declared = append(declared, route.Method+" "+route.Pattern)
		}
	}
	slices.Sort(declared)
	want := []string{
		"GET /api/v1/whoami",
		"GET /api/v2/me",
		"POST /api/v1/deploys",
		"POST /api/v2/deploys",
	}
	if !slices.Equal(declared, want) {
		t.Fatalf("declared deploy operation inventory = %v, want %v; caller introspection must not add DeploysScope", declared, want)
	}
	testserver.WalkEveryChainWith(t, deploysLimitedToken(), apptest.RegisterModules, apptest.ReadOnlyTable())
}

func TestTheMountedServerServesADeploysTokenOnTheDeploysListAlone(t *testing.T) {
	t.Parallel()
	testserver.WalkTheMountedServerWith(t, deploysLimitedToken(), apptest.RegisterModules, apptest.ReadOnlyTable())
}

func TestDeployRecorderPolicyRefusesInvalidAndDuplicateRows(t *testing.T) {
	for _, value := range []string{
		"workflow==acme/widgets=worker",
		"workflow=session=widgets=worker",
		"workflow=session=acme/widgets=*",
		"one=session=Acme/Widgets=worker two=other=acme/widgets=worker",
	} {
		if _, err := delivery.ParseDeployRecorderRows(value); err == nil {
			t.Errorf("accepted invalid deploy policy %q", value)
		}
	}
	empty := testserver.MustDeployRecorderRows(t, "")
	service := "workflow"
	if core.DeployRecorderRowsAllowsForTest(empty, model.Actor{Proven: true, Service: &service, ID: "session"}, "acme/widgets", "worker") {
		t.Fatal("an unset policy admitted a recorder")
	}
}

func TestDeployRecorderPolicyRefusesTheProgramTheDeliveryTimelineWrites(t *testing.T) {
	t.Parallel()
	for _, value := range []string{
		"workflow=session=acme/widgets=delivery",
		"workflow=session=acme/widgets=worker workflow=session=acme/gadgets=delivery",
	} {
		if rows, err := delivery.ParseDeployRecorderRows(value); err == nil || !strings.Contains(err.Error(), "program delivery") {
			t.Errorf("ParseDeployRecorderRows(%q) = %v, %v; want a refusal naming the program delivery", value, rows, err)
		}
	}
	for _, program := range []string{"worker", "delivery-api", "deliveryx"} {
		rows, err := delivery.ParseDeployRecorderRows("workflow=session=acme/widgets=" + program)
		owner, found := rows[core.DeployRecorderRow{Repo: "acme/widgets", Program: program}]
		if err != nil || len(rows) != 1 || !found || owner != (core.DeployRecorderOwner{Service: "workflow", Session: "session"}) {
			t.Errorf("ParseDeployRecorderRows of program %s = %v, %v; want its one row, owned by workflow and session", program, rows, err)
		}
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

func TestDeployJudgeSharesRecorderGrantWithTheMountedWrite(t *testing.T) {
	t.Parallel()
	const (
		repo         = "acme/widgets"
		grantMessage = "the deploy token cannot record this repository and program"
		buildMessage = "program must be 1 to 64 lowercase letters, digits or hyphens, and commit must be 40 lowercase hex characters, or 64 for a SHA-256 repository"
		wrongService = "acme/widgets/.github/workflows/other.yaml@refs/heads/main"
		wrongSession = "another-deploy-session"
	)
	options, github := testserver.ResultsGitHubCountedOptions(t, map[string]bool{repo: true}, map[string]bool{apitest.AfterMergeC1: true}, "main",
		func(string, string) (int, string) { return http.StatusOK, "ahead" })
	clock := clocktest.New(time.Date(2026, time.November, 29, 12, 0, 0, 0, time.UTC))
	options.Clock = clock
	options.DeployRecorderRows = testserver.MustDeployRecorderRows(t, apitest.DeploysTokenService+"="+apitest.DeploysTokenSession+"="+repo+"=worker")
	rig := testserver.NewBrokerTokenRigOn(t, options)
	presenter := testserver.NewBrokerCaller(t)
	for _, identity := range []struct{ token, service, session string }{
		{"granted", apitest.DeploysTokenService, apitest.DeploysTokenSession},
		{"wrong-service", wrongService, apitest.DeploysTokenSession},
		{"wrong-session", apitest.DeploysTokenService, wrongSession},
	} {
		answer := apitest.DeploysOnlyToken(presenter.Jkt)
		answer.Service, answer.Session = identity.service, identity.session
		rig.Broker.Says(identity.token, answer)
	}
	var route *core.ApiRouteForTest
	for _, mounted := range api.ServerRoutesForTest(rig.Served) {
		if mounted.Method == http.MethodPost && mounted.Pattern == "/api/v2/deploys" {
			route = &mounted
			break
		}
	}
	if route == nil {
		t.Fatal("POST /api/v2/deploys is not mounted")
	}
	contract, checksRoute := testserver.NewTourContract(t), testserver.TableRoute(t, "POST /api/v2/me/capability-checks")
	countRows := func() int {
		t.Helper()
		var count int
		if err := rig.Database.Pool.QueryRow(t.Context(), `select count(*) from deploys`).Scan(&count); err != nil {
			t.Fatal(err)
		}
		return count
	}
	for _, each := range []struct {
		name, token, service, session string
		fields                        map[string]any
		status                        int
		code, message                 string
		mountedAdvice                 bool
	}{
		{name: "ungranted-program", fields: map[string]any{"program": "scheduler"}, status: http.StatusForbidden,
			code: "DEPLOYS_ONLY_TOKEN", message: grantMessage, mountedAdvice: true},
		{name: "ungranted-repository", fields: map[string]any{"repo": "acme/other"}, status: http.StatusForbidden,
			code: "DEPLOYS_ONLY_TOKEN", message: grantMessage},
		{name: "wrong-service", token: "wrong-service", service: wrongService, status: http.StatusForbidden,
			code: "DEPLOYS_ONLY_TOKEN", message: grantMessage},
		{name: "wrong-session", token: "wrong-session", session: wrongSession, status: http.StatusForbidden,
			code: "DEPLOYS_ONLY_TOKEN", message: grantMessage},
		{name: "repository-before-build-and-grant", fields: map[string]any{"repo": "not-a-repository", "program": "Worker", "commit": "bad"},
			status: http.StatusBadRequest, code: "DEPLOY_INPUT", message: "repo must be owner/repo"},
		{name: "program-before-grant", fields: map[string]any{"program": "Worker"}, status: http.StatusBadRequest,
			code: "DEPLOY_INPUT", message: buildMessage},
		{name: "commit-before-grant", fields: map[string]any{"program": "scheduler", "commit": "bad"}, status: http.StatusBadRequest,
			code: "DEPLOY_INPUT", message: buildMessage},
		{name: "grant-before-later-inputs", fields: map[string]any{"program": "scheduler", "generation": 0, "image_digest": "bad",
			"config_fingerprint": "", "deployed_at": clock.Now().Add(time.Hour)}, status: http.StatusForbidden,
			code: "DEPLOYS_ONLY_TOKEN", message: grantMessage},
		{name: "generation-before-image", fields: map[string]any{"generation": 0, "image_digest": "bad"}, status: http.StatusBadRequest,
			code: "DEPLOY_INPUT", message: "generation must be an integer of 1 or more"},
		{name: "image-before-fingerprint", fields: map[string]any{"image_digest": "bad", "config_fingerprint": ""}, status: http.StatusBadRequest,
			code: "DEPLOY_INPUT", message: "image_digest must be sha256: and 64 lowercase hexadecimal characters"},
		{name: "fingerprint-before-time", fields: map[string]any{"config_fingerprint": "", "deployed_at": clock.Now().Add(time.Hour)},
			status: http.StatusBadRequest, code: "DEPLOY_INPUT", message: "config_fingerprint must be 1 to 128 characters"},
		{name: "future-time-before-github", fields: map[string]any{"deployed_at": clock.Now().Add(5*time.Minute + time.Microsecond)},
			status: http.StatusBadRequest, code: "DEPLOY_INPUT", message: "deployed_at must not be more than five minutes in the future"},
		{name: "granted-normalized-repository", fields: map[string]any{"repo": "Acme/Widgets"}, status: http.StatusCreated, mountedAdvice: true},
	} {
		t.Run(each.name, func(t *testing.T) {
			token, service, session := each.token, each.service, each.session
			if token == "" {
				token = "granted"
			}
			if service == "" {
				service = apitest.DeploysTokenService
			}
			if session == "" {
				session = apitest.DeploysTokenSession
			}
			body := apitest.DeployBody("worker", apitest.AfterMergeC1)
			for key, value := range each.fields {
				body[key] = value
			}
			beforeRows, beforeGitHub := countRows(), len(github.Requests())
			var mounted *core.CapabilityStepAnswerForTest
			if each.mountedAdvice {
				response := rig.Serve(presenter.Presenting(t, http.MethodPost, apitest.CapabilityChecksPath, token,
					requestkit.CapabilityCheckRequestForTest{Command: "dispatch_deploy", Policy: apitest.GoingArguments(t, body)}))
				if response.Code != http.StatusOK {
					t.Fatalf("mounted capability advice = %d %s, want 200", response.Code, response.Body)
				}
				contract.Hold(t, checksRoute, response)
				answer := apitest.DecodeBody[requestkit.CapabilityCheckAnswerForTest](t, response)
				if len(answer.Steps) != 1 {
					t.Fatalf("%s: %d steps, want one: %+v", each.name, len(answer.Steps), answer)
				}
				step := answer.Steps[0]
				wantDecision := "denied"
				if each.status == http.StatusCreated {
					wantDecision = "at-call"
				}
				if answer.Decision != wantDecision || len(answer.Gaps) != 0 ||
					step.Method != http.MethodPost || step.Route != "/api/v2/deploys" || step.Path != "/api/v2/deploys" {
					t.Errorf("mounted capability advice = %+v, want %s on POST /api/v2/deploys with no gap", answer, wantDecision)
				}
				mounted = &step
			}
			request := presenter.Presenting(t, http.MethodPost, apitest.CapabilityChecksPath, token, nil)
			api.WithAPIVersionForTest(core.ApiV2ForTest, func(_ http.ResponseWriter, versioned *http.Request) { request = versioned })(httptest.NewRecorder(), request)
			advice := func() core.CapabilityStepAnswerForTest {
				tx, err := rig.Database.Pool.BeginTx(t.Context(), pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = tx.Rollback(t.Context()) }()
				caller, err := testserver.CheckCaller(rig.Served, request)
				if err != nil {
					t.Fatal(err)
				}
				if !core.RuleCallerBrokerForTest(&caller) || !core.RuleCallerActorForTest(&caller).Proven || core.RuleCallerActorForTest(&caller).Kind != "session" || core.RuleCallerActorForTest(&caller).ID != session ||
					core.RuleCallerActorForTest(&caller).Service == nil || *core.RuleCallerActorForTest(&caller).Service != service || core.RuleCallerCredentialForTest(&caller) == nil || !core.RuleCallerCredentialForTest(&caller).DeploysOnly {
					t.Fatalf("resolved caller = %+v, want verified deploy recorder %s for %s", caller, session, service)
				}
				caller, err = core.RuleCallerWithViewerForTest(caller, t.Context(), tx)
				if err != nil {
					t.Fatal(err)
				}
				encoded, err := json.Marshal(body)
				if err != nil {
					t.Fatal(err)
				}
				judged, err := api.ServerJudgeStepForTest(rig.Served, t.Context(), tx, request, caller,
					*requestkit.NewPlannedStepForTest(requestkit.PlannedStepFieldsForTest{Route: route, Path: route.Pattern, Values: core.StepPathForTest{}, Body: encoded}), core.JudgedRouteJudgeOfForTest(core.JudgedRoutesForTest[route.Method+" "+route.Pattern]))
				if err != nil {
					t.Fatal(err)
				}
				return judged
			}()
			if mounted != nil && (mounted.Verdict != advice.Verdict || mounted.Reason != advice.Reason ||
				mounted.Code != advice.Code || mounted.Message != advice.Message) {
				t.Errorf("mounted advice %+v differs from the shared-predicate judgment %+v", *mounted, advice)
			}
			if countRows() != beforeRows || len(github.Requests()) != beforeGitHub {
				t.Fatal("step advice wrote a deploy or looked up GitHub")
			}
			if each.status == http.StatusCreated {
				if advice.Verdict != "at-call" || advice.Reason != "RULE_AT_CALL" || advice.Code != "DEPLOY_COMMIT_UNKNOWN" ||
					advice.Message != "GitHub answers whether the repository holds the commit, which only the call asks" {
					t.Errorf("step advice = %+v, want GitHub-only at-call DEPLOY_COMMIT_UNKNOWN", advice)
				}
			} else if advice.Verdict != "denied" || advice.Reason != "" || advice.Code != each.code || advice.Message != each.message {
				t.Errorf("step advice = %+v, want denied %s %q before GitHub", advice, each.code, each.message)
			}
			response := rig.Serve(presenter.Presenting(t, http.MethodPost, "/api/v2/deploys", token, body))
			if response.Code != each.status {
				t.Fatalf("mounted deploy write = %d %s, want %d", response.Code, response.Body, each.status)
			}
			contract.HoldStatusOrDefault(t, *route, response)
			if each.status != http.StatusCreated {
				refusal := apitest.DecodeBody[core.ErrorBodyForTest](t, response)
				if refusal.Code != each.code || refusal.Error != each.message {
					t.Errorf("mounted deploy refusal = %+v, want %s %q", refusal, each.code, each.message)
				}
				if mounted != nil {
					if mounted.Code != refusal.Code || mounted.Message != refusal.Error || mounted.Message == *api.ServerDeploysRefusalForTest(rig.Served) {
						t.Errorf("mounted advice %+v, twin write %s; want the distinct recorder refusal", *mounted, response.Body)
					}
				}
				if countRows() != beforeRows || len(github.Requests()) != beforeGitHub {
					t.Fatal("refused deploy wrote a row or looked up GitHub")
				}
				return
			}
			deploy := apitest.DecodeBody[model.Deploy](t, response)
			if deploy.Repo != repo || deploy.Program != "worker" || deploy.Commit != apitest.AfterMergeC1 ||
				deploy.RecordedBy.Kind != "session" || deploy.RecordedBy.ID != session || deploy.RecordedBy.Service == nil ||
				*deploy.RecordedBy.Service != service || countRows() != beforeRows+1 {
				t.Fatalf("mounted deploy = %+v, want one deploy bound to recorder %s for %s", deploy, session, service)
			}
			commitReads := 0
			for _, read := range github.Requests()[beforeGitHub:] {
				if read.Method == http.MethodGet && read.Path == "/repos/acme/widgets/commits/"+apitest.AfterMergeC1 {
					commitReads++
				}
			}
			if commitReads != 1 {
				t.Fatalf("granted write made %d commit lookups, want one real GitHub lookup; requests = %+v", commitReads, github.Requests()[beforeGitHub:])
			}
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
		writer := apitest.DecodeBody[delivery.DeployResponseForTest](t, recorded).Deploy.RecordedBy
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
		{"an issue read", http.MethodGet, "/api/v2/issues/" + issue.Key, nil},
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
