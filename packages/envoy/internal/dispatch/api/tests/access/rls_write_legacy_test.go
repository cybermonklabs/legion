//go:build testhooks

package access_test

import (
	"encoding/base64"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	dispatchenvoy "github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
)

func compatibilityLegacyExtraSetup(route core.ApiRouteForTest) func(*testing.T, *testserver.RouteTour) testserver.TourRequest {
	switch route.Method + " " + route.Pattern {
	case "POST /api/v1/projects/{key}/results":
		return func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
			project := tour.Project(t)
			compatibilityLegacySpecGitHub(tour.Github)
			apitest.RequireTaken(t, "set the results project's default repository", apitest.DispatchRequest(t, tour.Handler, http.MethodPut,
				"/api/v1/projects/"+project+"/default-repository", map[string]any{"repo": apitest.SpecResultsRepository}, "alice"), http.StatusOK)
			caller := testserver.NewBrokerCaller(t)
			token := "compatibility-results-" + project
			tour.BrokerSays(token, apitest.ResultsOnlyToken(caller.Jkt, project))
			return testserver.TourRequest{
				Path: map[string]string{"key": project},
				Body: apitest.PassOf(apitest.ProbeCheck),
				As:   testserver.TourCaller{Token: token, Broker: caller},
			}
		}
	case "POST /api/v1/issues/{key}/artifacts/{slug}/premortem-convert":
		return func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
			rig := compatibilityLegacyPremortem(t, tour)
			return testserver.TourRequest{
				Path: map[string]string{"key": rig.Issue, "slug": rig.Slug},
				Body: map[string]any{"prevented_by": rig.PremortemMap(), "dry_run": false},
				As:   testserver.TourPerson("alice"),
			}
		}
	case "POST /api/v1/issues/{key}/nodes/{id}/findings",
		"POST /api/v1/issues/{key}/nodes/{id}/pointers",
		"POST /api/v1/issues/{key}/nodes/{id}/settle",
		"POST /api/v1/issues/{key}/nodes/{id}/state",
		"POST /api/v1/issues/{key}/risks":
		return func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
			issue := tour.Issue(t)
			rig := testserver.ReasoningRig{T: t, Handler: tour.Handler, Database: tour.Database, Issue: issue.Key}
			kind := "trade-off"
			if strings.HasSuffix(route.Pattern, "/risks") {
				kind = graphstore.LensKindPreMortem
			}
			lens := rig.Invoke("dispatch://"+issue.Key+"/spec", kind, "alice", nil)
			path := map[string]string{"key": issue.Key}
			if strings.Contains(route.Pattern, "{id}") {
				path["id"] = "lens/" + lens.ID
			}
			sent := testserver.TourRequest{Path: path, As: testserver.TourPerson("alice")}
			switch {
			case strings.HasSuffix(route.Pattern, "/findings"):
				sent.Body = map[string]any{"text": "A second region doubles the cost."}
			case strings.HasSuffix(route.Pattern, "/pointers"):
				sent.Body = map[string]any{
					"kind": graphstore.TupleHasKind, "action": core.PointerRetargetForTest,
					"from": "trade-off", "to": "botec",
				}
			case strings.HasSuffix(route.Pattern, "/settle"):
				apitest.RequireTaken(t, "mark the lens proposed",
					apitest.WriteStateAs(t, tour.Handler, issue.Key, lens.Address, graphstore.StateProposed, "alice"),
					http.StatusOK)
				sent.Body = map[string]any{}
			case strings.HasSuffix(route.Pattern, "/state"):
				sent.Body = map[string]any{"state": graphstore.StateOvertaken}
			case strings.HasSuffix(route.Pattern, "/risks"):
				sent.Body = map[string]any{
					"lens":          lens.Address,
					"heading":       "The migration locks the table.",
					"early_warning": "Writes queue.",
					"prevention":    "Build the index concurrently.",
				}
			}
			return sent
		}
	case "POST /api/v2/session-moves", "POST /api/v2/session-moves/assign", "POST /api/v2/session-moves/consume":
		return func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
			reserved, session, sandbox := compatibilityLegacySessionMove(t, tour)
			if route.Pattern == "/api/v2/session-moves" {
				return reserved
			}
			body := map[string]string{"sandbox_uid": sandbox, "session_id": session, "person": "alice"}
			if strings.HasSuffix(route.Pattern, "/consume") {
				reserveRoute := tour.RequireMounted(t, http.MethodPost, "/session-moves")
				apitest.RequireTaken(t, "reserve the session move before consuming it", tour.Send(t, reserveRoute, reserved, ""), http.StatusCreated)
			} else {
				body["generation"] = "2026-12-21T14:25:00.123456789Z"
			}
			return testserver.TourRequest{Body: body, As: testserver.TourBearer(tour.ServiceTokens.MintAs(t, apitest.SessionMoveWatch))}
		}
	case "PUT /api/v1/settings/delivery", "PUT /api/v2/settings/delivery":
		return func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
			compatibilityLegacyDeliveryGitHub(tour.Github)
			return testserver.TourRequest{Body: map[string]any{
				"deploy_repo":             "acme/widgets",
				"deploy_workflow_path":    "deploy.yml",
				"production_job_names":    []string{"widgets-release / widgets-release"},
				"pr_checks_workflow_path": "pr-checks.yml",
				"population_authors":      []string{"octocat"},
			}, As: testserver.TourPerson("alice")}
		}
	case "PUT /api/v1/projects/{key}/legion/daemon", "PUT /api/v2/projects/{key}/legion/daemon",
		"DELETE /api/v1/projects/{key}/legion/daemon", "DELETE /api/v2/projects/{key}/legion/daemon":
		return func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
			project := tour.Project(t)
			body := map[string]any{"state_url": "http://legion.internal:13370"}
			if route.Method == http.MethodDelete {
				apitest.NameLegionDaemon(t, tour.Handler, project, body["state_url"].(string))
				body = nil
			}
			return testserver.TourRequest{Path: map[string]string{"key": project}, Body: body, As: testserver.TourPerson("alice")}
		}
	}
	return nil
}

func compatibilityLegacyGitHubJSON(status int, body any) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		core.WriteJSON(w, status, body)
	}
}

func compatibilityLegacySpecGitHub(github *apitest.TourGitHub) {
	base := "/repos/" + apitest.SpecResultsRepository
	github.Answer(http.MethodGet, base+"/installation", compatibilityLegacyGitHubJSON(http.StatusOK, map[string]any{
		"id": apitest.TourInstallation, "app_slug": "dispatch-test",
		"permissions": map[string]string{"contents": "read", "checks": "read"},
	}))
	github.Answer(http.MethodPost, fmt.Sprintf("/app/installations/%d/access_tokens", apitest.TourInstallation),
		compatibilityLegacyGitHubJSON(http.StatusCreated, map[string]any{
			"token": "ghs_tour", "expires_at": "2099-01-01T00:00:00Z",
		}))
	github.Answer(http.MethodGet, fmt.Sprintf("%s/check-runs/%d", base, apitest.SpecResultsCheckRun),
		compatibilityLegacyGitHubJSON(http.StatusOK, map[string]any{
			"id": apitest.SpecResultsCheckRun, "name": "go-checks", "head_sha": apitest.SpecResultsCommit, "status": "in_progress",
		}))
	entries := make([]map[string]any, 0, len(apitest.SpecResultsFiles))
	for name, content := range apitest.SpecResultsFiles {
		sha := "blob-" + apitest.SpecResultsCommit + "-" + name
		entries = append(entries, map[string]any{
			"path": name, "mode": "100644", "type": "blob", "sha": sha, "size": len(content),
		})
		github.Answer(http.MethodGet, base+"/git/blobs/"+sha, compatibilityLegacyGitHubJSON(http.StatusOK, map[string]string{
			"content": base64.StdEncoding.EncodeToString([]byte(content)), "encoding": "base64",
		}))
	}
	github.Answer(http.MethodGet, base+"/git/trees/"+apitest.SpecResultsCommit+":.dispatch/spec",
		compatibilityLegacyGitHubJSON(http.StatusOK, map[string]any{
			"sha": "tree-" + apitest.SpecResultsCommit, "truncated": false, "tree": entries,
		}))
	github.Answer(http.MethodGet, base+"/contents/"+apitest.SpecResultsWorkflowPath,
		compatibilityLegacyGitHubJSON(http.StatusOK, map[string]any{
			"type": "file", "path": apitest.SpecResultsWorkflowPath, "size": len(apitest.SpecResultsWorkflow),
			"encoding": "base64", "content": base64.StdEncoding.EncodeToString([]byte(apitest.SpecResultsWorkflow)),
		}))
}

func compatibilityLegacyDeliveryGitHub(github *apitest.TourGitHub) {
	const base = "/repos/acme/widgets"
	github.Answer(http.MethodGet, base+"/installation", compatibilityLegacyGitHubJSON(http.StatusOK, map[string]any{
		"id": apitest.TourInstallation, "app_slug": "dispatch-tour",
		"permissions": map[string]string{"contents": "read"},
	}))
	github.Answer(http.MethodPost, fmt.Sprintf("/app/installations/%d/access_tokens", apitest.TourInstallation),
		compatibilityLegacyGitHubJSON(http.StatusCreated, map[string]any{
			"token": "ghs_tour", "expires_at": "2099-01-01T00:00:00Z",
		}))
	github.Answer(http.MethodGet, base, compatibilityLegacyGitHubJSON(http.StatusOK, map[string]any{"default_branch": "main"}))
	github.Answer(http.MethodGet, base+"/actions/workflows/deploy.yml",
		compatibilityLegacyGitHubJSON(http.StatusOK, map[string]string{"path": ".github/workflows/deploy.yml"}))
	github.Answer(http.MethodGet, base+"/actions/workflows/pr-checks.yml",
		compatibilityLegacyGitHubJSON(http.StatusOK, map[string]string{"path": ".github/workflows/pr-checks.yml"}))
}

func compatibilityLegacyPremortem(t *testing.T, tour *testserver.RouteTour) testserver.PremortemRig {
	t.Helper()
	project := tour.Project(t)
	createIssue := func(spec string) apitest.TourIssue {
		created := apitest.DispatchRequest(t, tour.Handler, http.MethodPost, "/api/v1/issues", map[string]string{
			"project": project, "title": "Reasoned compatibility work", "spec": spec,
		}, "alice")
		apitest.RequireTaken(t, "create the reasoning issue", created, http.StatusCreated)
		issue := apitest.DecodeBody[apitest.TourIssue](t, created)
		testserver.AwaitSettled(t, tour.Database, issue.Document)
		return issue
	}
	issue := createIssue(":::requirement{#r1}\nEvery write is idempotent.\n:::\n")
	spec := "dispatch://" + issue.Key + "/spec"
	verification := apitest.UploadDocument(t, tour.Handler, "/api/v1/issues/"+issue.Key, "verification.md",
		apitest.CheckServing("k1", refs.BlockRef(spec, "r1"))+"\n"+apitest.CheckServing("k2", refs.BlockRef(spec, "r1")))
	other := createIssue(":::requirement{#r9}\nEvery node kind has a predicate.\n:::\n")
	otherVerification := apitest.UploadDocument(t, tour.Handler, "/api/v1/issues/"+other.Key, "verification.md",
		apitest.CheckServing("k9", refs.BlockRef("dispatch://"+other.Key+"/spec", "r9")))
	capture := apitest.ReadPremortemCapture(t)
	document := apitest.UploadDocument(t, tour.Handler, "/api/v1/issues/"+issue.Key, "graph-premortem.md", capture.Document.Markdown)
	testserver.AwaitSettled(t, tour.Database, verification.Artifact.ID, otherVerification.Artifact.ID, document.Artifact.ID)
	verificationAddress := "dispatch://" + issue.Key + "/artifact/" + verification.Artifact.Slug
	return testserver.PremortemRig{
		ReasoningRig: testserver.ReasoningRig{
			T: t, Handler: tour.Handler, Database: tour.Database, Issue: issue.Key, Spec: spec,
			Check:       refs.BlockRef(verificationAddress, "k1"),
			SecondCheck: refs.BlockRef(verificationAddress, "k2"),
		},
		Capture:         capture,
		Slug:            document.Artifact.Slug,
		OtherIssueCheck: refs.BlockRef("dispatch://"+other.Key+"/artifact/"+otherVerification.Artifact.Slug, "k9"),
	}
}

func compatibilityLegacySessionMove(t *testing.T, tour *testserver.RouteTour) (testserver.TourRequest, string, string) {
	t.Helper()
	testserver.AwaitBackgroundWrites(t, tour.Served)
	number := tour.Keys.Add(1)
	session := fmt.Sprintf("session-compatibility-move-%d", number)
	sandbox := fmt.Sprintf("019a0000-1234-7000-8000-%012d", number)
	caller := testserver.NewBrokerCaller(t)
	const proof = "compatibility-current-registration-proof"
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/v1/registry/"+session || r.URL.Query().Get("view") != "live-move-registration" {
			http.NotFound(w, r)
			return
		}
		core.WriteJSON(w, http.StatusOK, map[string]string{
			"session_id": session, "registration_principal": "person:alice",
			"proof_hash": apitest.MoveProofHash(proof), "key_thumbprint": caller.Jkt,
		})
	}))
	originalEnvoy, originalConsumers := api.ServerDepsForTest(tour.Served).Envoy, api.ServerDepsForTest(tour.Served).SessionMoveConsumers
	api.ServerDepsForTest(tour.Served).Envoy = dispatchenvoy.New(listener.URL)
	api.ServerDepsForTest(tour.Served).SessionMoveConsumers = []core.ServiceSubject{{Subject: apitest.SessionMoveWatch}}
	t.Cleanup(func() {
		testserver.AwaitBackgroundWrites(t, tour.Served)
		api.ServerDepsForTest(tour.Served).Envoy, api.ServerDepsForTest(tour.Served).SessionMoveConsumers = originalEnvoy, originalConsumers
		listener.Close()
	})
	answer := apitest.PersonScopedTokenAnswer(caller.Jkt)
	answer.Session, answer.Machine = session, "box@project.iam.gserviceaccount.com"
	token := "compatibility-box-" + session
	tour.BrokerSays(token, answer)
	return testserver.TourRequest{
		Body: map[string]string{"sandbox_uid": sandbox, "registration_proof": proof},
		As:   testserver.TourCaller{Token: token, Broker: caller},
	}, session, sandbox
}

func compatibilityCommandSignIn(tour *testserver.RouteTour) func() {
	previous := api.ServerDepsForTest(tour.Served).Identity
	people := peoplestore.NewPgPeopleStore(tour.Database.Pool, apitest.TestSigningKey, nil)
	sessions := peoplestore.NewPgSessionStore(tour.Database.Pool)
	api.ServerDepsForTest(tour.Served).Identity = identity.CookieIdentity{
		SigningKey: apitest.TestSigningKey, Sessions: sessions,
		Membership: &identity.Membership{People: people},
	}
	return func() { api.ServerDepsForTest(tour.Served).Identity = previous }
}

func compatibilityCommandRun(ended bool) func(*testing.T, *testserver.RouteTour) testserver.TourRequest {
	return func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
		t.Helper()
		issue := tour.Issue(t)
		testserver.AwaitBackgroundWrites(t, tour.Served)
		held, err := tour.Database.Pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer held.Rollback(t.Context())
		if _, err := held.Exec(t.Context(), `select id from going_runs where state in ('queued', 'working') for update`); err != nil {
			t.Fatalf("hold earlier command runs while leasing this fixture: %v", err)
		}
		restore := compatibilityCommandSignIn(tour)
		defer restore()
		person := fmt.Sprintf("compatibility-command-%d@example.com", tour.Keys.Add(1))
		people := peoplestore.NewPgPeopleStore(tour.Database.Pool, apitest.TestSigningKey, nil)
		if err := people.SignIn(t.Context(), person, "fixture-refresh-token", person); err != nil {
			t.Fatal(err)
		}
		sessions := peoplestore.NewPgSessionStore(tour.Database.Pool)
		generation, err := sessions.EnsureSession(t.Context(), person)
		if err != nil {
			t.Fatal(err)
		}
		cookie, err := http.ParseSetCookie(auth.IssueSessionCookie(person, generation, apitest.TestSigningKey, false))
		if err != nil {
			t.Fatal(err)
		}
		w := testserver.CommandWitness{
			Db: tour.Database, Handler: tour.Handler, Server: tour.Served, AliceCookie: cookie,
			Alice: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				r.AddCookie(cookie)
				tour.Handler.ServeHTTP(w, r.WithContext(t.Context()))
			}),
		}
		path, client := w.Propose(t, "Rename the issue on the tour", apitest.E4Rename(t, issue.Key, "Approved tour title"))
		plan := w.ReadPlan(t, path)
		ticked := true
		request := testserver.TourRequest{
			Path: map[string]string{"id": plan.Run},
			As:   testserver.TourCaller{Cookie: cookie},
			Body: api.GoingReviewInputForTest{Decision: "approve", Plan: plan.Number, Version: plan.Version,
				Rows: []goingplan.Tick{{Row: 0, Tick: &ticked}}},
		}
		if ended {
			approved := w.Review(t, path, plan, apitest.CommandTick{Row: 0, Tick: true})
			apitest.RequireCommandStatus(t, "approve the compatibility plan before reversal", approved, http.StatusOK)
			apitest.ApplyCommandRows(t, client, plan.Run, []int{0})
			apitest.E4IssueTitle(t, w.Alice, issue.Key, "", "Approved tour title")
			request.Body = nil
		}
		return request
	}
}
