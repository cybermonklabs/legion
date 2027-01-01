//go:build testhooks

package access_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/hostedci"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
)

const (
	hostedCIAudience       = "https://dispatch.example.test/hosted-ci"
	hostedCIRepository     = "example-org/example-repo"
	hostedCISessions       = "example-org/example-sessions"
	hostedCIWorkflow       = ".github/workflows/envoy.yaml"
	hostedCIJobWorkflowRef = "example-org/example-repo/.github/workflows/envoy.yaml@refs/heads/main"
	hostedCIFactsPath      = "/api/v2/hosted-ci/facts"
	hostedCIRequestsPath   = "/api/v2/hosted-ci/census/requests"
	hostedCIRunID          = 30000101
)

const hostedCIGrants = `[{"name": "envoy", "principal": "example-principal/envoy", "repository_owner_id": "1000001",
	"repository_id": "2000001", "ref": "refs/heads/main", "job_workflow_ref": "` + hostedCIJobWorkflowRef + `", "environment": "",
	"events": ["push", "workflow_dispatch"], "read": ["` + hostedCIRepository + `", "` + hostedCISessions + `"],
	"census": [{"repository": "` + hostedCIRepository + `", "workflow": "` + hostedCIWorkflow + `"}]}]`

type hostedCIRig struct {
	handler  http.Handler
	database *store.Store
	issuer   *oidctest.Issuer
	signing  *oidctest.Key
	generic  *apitest.ServiceTokenIssuer
}

func hostedCIAdmission(t *testing.T, issuer *oidctest.Issuer) *hostedci.Admission {
	t.Helper()
	grants, err := hostedci.ParseGrants(hostedCIGrants)
	if err != nil {
		t.Fatalf("the example grants are refused: %v", err)
	}
	return hostedci.NewAdmission(oidc.NewLazyVerifier(issuer.URL(), hostedCIAudience), grants)
}

type hostedCIDeployment int

const (
	hostedCIGranted hostedCIDeployment = iota
	hostedCIUngranted
	hostedCIIssuerDown
)

func newHostedCIRig(t *testing.T, deployment hostedCIDeployment) hostedCIRig {
	t.Helper()
	issuer := oidctest.New(t)
	if deployment == hostedCIIssuerDown {
		issuer.FailDiscovery(http.StatusServiceUnavailable)
	}
	rig := hostedCIRig{issuer: issuer, signing: issuer.PublishKey(t, "hosted-ci"), generic: apitest.NewServiceTokenIssuer(t)}
	identity := testserver.IdentityTestOptions{Oidc: rig.generic.Verifier(t)}
	if deployment != hostedCIUngranted {
		identity.HostedCI = hostedCIAdmission(t, issuer)
	}
	rig.handler, rig.database, _ = testserver.NewTestServer(t, testserver.TestServerOptions{IdentityTestOptions: identity})
	return rig
}

func (rig hostedCIRig) mint(t *testing.T, event, runID string, change func(claims map[string]any)) string {
	t.Helper()
	claims := rig.issuer.Claims("repo:"+hostedCIRepository+":ref:refs/heads/main", hostedCIAudience)
	for name, value := range map[string]any{
		"repository": hostedCIRepository, "repository_owner_id": "1000001", "repository_id": "2000001",
		"ref": "refs/heads/main", "ref_protected": "true", "runner_environment": "github-hosted",
		"workflow_ref": hostedCIJobWorkflowRef, "job_workflow_ref": hostedCIJobWorkflowRef,
		"event_name": event, "run_id": runID, "run_attempt": "1",
	} {
		claims[name] = value
	}
	if change != nil {
		change(claims)
	}
	return rig.issuer.Mint(t, rig.signing, claims)
}

func (rig hostedCIRig) seedServedRun(t *testing.T) {
	t.Helper()
	apitest.SeedExec(t, rig.database, "the CI copy lane's position and coverage", `
		insert into ci_event_positions (durable, worker, last_applied_seq, last_applied_published_at, last_commit_at, fetched_seq,
			stream_epoch, coverage_since, coverage_commit_at)
		values ('dispatch-ci-copies', 0, 2, clock_timestamp(), now(), 2, 1, clock_timestamp() - interval '1 hour', now())`)
	apitest.SeedExec(t, rig.database, "a completed run the CI copy lane stored", `
		insert into ci_workflow_runs (run_id, run_attempt, check_suite_id, repo, head_sha, path, event, head_branch, status, conclusion,
			run_started_at, updated_at, first_stored_at, last_message_at, stream_seq, stream_epoch, delivery)
		values ($2, 1, 50000001, $1, '0123456789abcdef0123456789abcdef01234567', $3, 'push', 'main', 'completed', 'success',
			clock_timestamp() - interval '30 minutes', clock_timestamp() - interval '10 minutes', clock_timestamp() - interval '30 minutes',
			clock_timestamp() - interval '10 minutes', 2, 1, 'delivery-1')`,
		hostedCIRepository, hostedCIRunID, hostedCIWorkflow)
}

func hostedCIFacts(repository string) hostedci.FactsRequest {
	return hostedci.FactsRequest{Repository: repository, Workflow: hostedCIWorkflow, Ref: "refs/heads/main", RunID: hostedCIRunID, RunAttempt: 1}
}

func requireHostedCIRefusal(t *testing.T, what string, response *httptest.ResponseRecorder, status int, code, names string) {
	t.Helper()
	refusal := apitest.DecodeBody[apitest.RefusalAnswer](t, response)
	if response.Code != status || refusal.Code != code || !strings.Contains(refusal.Error, names) {
		t.Errorf("%s answered %d %s, want %d %s naming %q", what, response.Code, response.Body.String(), status, code, names)
	}
}

// A main job's Actions token reads a copied run's facts while Dispatch's own service-token issuer
// is another; the refusals name the failed rule and no claim value; a repository the grant reads
// but no run the CI copy lane stored names, and the job's own repository where its token names it in another
// case, are 409 HOSTED_CI_NOT_SERVED; and the service-token and broker-token deciders never judge
// these tokens: a service-account token the generic verifier admits is refused here, and the
// hosted token is refused on whoami.
func TestAHostedJobReadsACopiedRunsFactsUnderItsGrantAlone(t *testing.T) {
	t.Parallel()
	rig := newHostedCIRig(t, hostedCIGranted)
	rig.seedServedRun(t)
	token := rig.mint(t, "push", "30000001", nil)
	response := apitest.AgentRequest(t, rig.handler, http.MethodPost, hostedCIFactsPath, hostedCIFacts(hostedCIRepository), token)
	if response.Code != http.StatusOK {
		t.Fatalf("the facts read answered %d %s, want 200", response.Code, response.Body.String())
	}
	facts := apitest.DecodeBody[hostedci.Facts](t, response)
	if facts.State != hostedci.StateTerminal || facts.Run == nil || facts.Run.Conclusion != "success" || facts.Run.ID != hostedCIRunID || !facts.Coverage.Complete {
		t.Errorf("the facts are %s, want the completed run, terminal, inside the copy", response.Body.String())
	}
	other := hostedCIFacts("example-org/other-repo")
	requireHostedCIRefusal(t, "a repository outside the grant's read list",
		apitest.AgentRequest(t, rig.handler, http.MethodPost, hostedCIFactsPath, other, token), http.StatusForbidden, "HOSTED_CI_CALLER_REFUSED", "rule read")
	requireHostedCIRefusal(t, "a granted repository no stored run names",
		apitest.AgentRequest(t, rig.handler, http.MethodPost, hostedCIFactsPath, hostedCIFacts(hostedCISessions), token), http.StatusConflict, "HOSTED_CI_NOT_SERVED", "")
	otherCase := rig.mint(t, "push", "30000001", func(claims map[string]any) { claims["repository"] = "Example-Org/example-repo" })
	requireHostedCIRefusal(t, "a token naming its own repository in another case",
		apitest.AgentRequest(t, rig.handler, http.MethodPost, hostedCIFactsPath, hostedCIFacts(hostedCIRepository), otherCase), http.StatusConflict, "HOSTED_CI_NOT_SERVED", "")
	requireHostedCIRefusal(t, "a repository not in lower case",
		apitest.AgentRequest(t, rig.handler, http.MethodPost, hostedCIFactsPath, hostedCIFacts("Example-Org/example-repo"), token), http.StatusBadRequest, "HOSTED_CI_INPUT", "lower-case")
	requireHostedCIRefusal(t, "a service-account token the generic verifier admits",
		apitest.AgentRequest(t, rig.handler, http.MethodPost, hostedCIFactsPath, hostedCIFacts(hostedCIRepository), rig.generic.MintMethod(t, apitest.ServiceTokenAudience)),
		http.StatusUnauthorized, "OIDC_TOKEN_INVALID", "")
	if whoami := apitest.AgentRequest(t, rig.handler, http.MethodGet, "/api/v1/whoami", nil, token); whoami.Code != http.StatusUnauthorized {
		t.Errorf("the hosted token on whoami answered %d %s, want 401", whoami.Code, whoami.Body.String())
	}
}

// Each token admission refuses is refused before the route runs: one for another audience, one past
// its expiry and one under a key the issuer does not publish are 401 OIDC_TOKEN_INVALID; a
// pull_request token that names protected main is 403 naming the rule event_name and none of its
// claims; and a request with no bearer token, a bearer that is no JWT, or a JWT sent under DPoP is
// 401 UNAUTHORIZED.
func TestAHostedRouteRefusesEachTokenAdmissionRefuses(t *testing.T) {
	t.Parallel()
	rig := newHostedCIRig(t, hostedCIGranted)
	rig.seedServedRun(t)
	request := hostedCIFacts(hostedCIRepository)
	for _, refused := range []struct {
		name, token, code, names string
		status                   int
	}{
		{"another audience", rig.mint(t, "push", "30000001", func(claims map[string]any) {
			claims["aud"] = []string{"https://dispatch.example.test/other"}
		}), "OIDC_TOKEN_INVALID", "", http.StatusUnauthorized},
		{"past its expiry", rig.mint(t, "push", "30000001", func(claims map[string]any) {
			claims["iat"], claims["exp"] = time.Now().Add(-3*time.Hour).Unix(), time.Now().Add(-2*time.Hour).Unix()
		}), "OIDC_TOKEN_INVALID", "", http.StatusUnauthorized},
		{"an unpublished key", rig.issuer.Mint(t, oidctest.NewKey(t, "unpublished"), rig.issuer.Claims("repo:"+hostedCIRepository, hostedCIAudience)),
			"OIDC_TOKEN_INVALID", "", http.StatusUnauthorized},
		{"a pull_request token on protected main", rig.mint(t, "pull_request", "30000005", nil),
			"HOSTED_CI_CALLER_REFUSED", "rule event_name", http.StatusForbidden},
		{"a bearer that is no JWT", "dsp_example_personal_token", "UNAUTHORIZED", "", http.StatusUnauthorized},
	} {
		requireHostedCIRefusal(t, refused.name, apitest.AgentRequest(t, rig.handler, http.MethodPost, hostedCIFactsPath, request, refused.token),
			refused.status, refused.code, refused.names)
	}
	refusedRule := apitest.DecodeBody[apitest.RefusalAnswer](t, apitest.AgentRequest(t, rig.handler, http.MethodPost, hostedCIFactsPath, request,
		rig.mint(t, "pull_request", "30000005", nil)))
	if strings.Contains(refusedRule.Error, "pull_request") || strings.Contains(refusedRule.Error, "30000005") {
		t.Errorf("the rule refusal %q names a claim's value", refusedRule.Error)
	}
	body, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	for name, authorization := range map[string]string{
		"no Authorization header": "",
		"a JWT sent under DPoP":   "DPoP " + rig.mint(t, "push", "30000001", nil),
	} {
		sent := httptest.NewRequest(http.MethodPost, hostedCIFactsPath, strings.NewReader(string(body)))
		sent.Header.Set("Content-Type", "application/json")
		if authorization != "" {
			sent.Header.Set("Authorization", authorization)
		}
		response := httptest.NewRecorder()
		rig.handler.ServeHTTP(response, sent)
		requireHostedCIRefusal(t, name, response, http.StatusUnauthorized, "UNAUTHORIZED", "")
	}
	if control := apitest.AgentRequest(t, rig.handler, http.MethodPost, hostedCIFactsPath, request, rig.mint(t, "push", "30000001", nil)); control.Code != http.StatusOK {
		t.Errorf("control: the admitted token answered %d %s, want 200", control.Code, control.Body.String())
	}
}

// A deployment with no hosted CI grant refuses every hosted route 403 naming the rule configured,
// and an issuer Dispatch cannot reach is 503 OIDC_ISSUER_UNAVAILABLE, which refuses no token.
func TestAHostedRouteRefusesWithNoGrantAndWaitsOutAnIssuerItCannotReach(t *testing.T) {
	t.Parallel()
	unconfigured := newHostedCIRig(t, hostedCIUngranted)
	requireHostedCIRefusal(t, "a deployment with no grant",
		apitest.AgentRequest(t, unconfigured.handler, http.MethodPost, hostedCIFactsPath, hostedCIFacts(hostedCIRepository), unconfigured.mint(t, "push", "30000001", nil)),
		http.StatusForbidden, "HOSTED_CI_CALLER_REFUSED", "rule configured")
	down := newHostedCIRig(t, hostedCIIssuerDown)
	requireHostedCIRefusal(t, "an issuer Dispatch cannot reach",
		apitest.AgentRequest(t, down.handler, http.MethodPost, hostedCIFactsPath, hostedCIFacts(hostedCIRepository), down.mint(t, "push", "30000001", nil)),
		http.StatusServiceUnavailable, "OIDC_ISSUER_UNAVAILABLE", "")
}

func hostedCIScope(workflow string) map[string]any {
	return map[string]any{"repository": hostedCIRepository, "workflow": workflow, "branch": "main", "event": "workflow_dispatch"}
}

func hostedCIReceipt(censusID string, members []string) map[string]any {
	listings := map[string]any{}
	for _, name := range []string{"history", "requested", "pending", "queued", "waiting", "in_progress"} {
		listings[name] = map[string]any{"count": 0, "runs": []any{}}
	}
	return map[string]any{
		"version": 1, "census_id": censusID, "request_ids": members, "scope": hostedCIScope(hostedCIWorkflow),
		"started_at": "2026-12-30T10:00:00Z", "finished_at": "2026-12-30T10:00:05Z", "history_start": "2026-12-23T10:00:00Z",
		"listings": listings, "attempt_reads": []any{},
	}
}

func (rig hostedCIRig) register(t *testing.T, token string) string {
	t.Helper()
	response := apitest.AgentRequest(t, rig.handler, http.MethodPost, hostedCIRequestsPath, map[string]any{"version": 1, "scope": hostedCIScope(hostedCIWorkflow)}, token)
	if response.Code != http.StatusCreated {
		t.Fatalf("the registration answered %d %s, want 201", response.Code, response.Body.String())
	}
	registered := apitest.DecodeBody[struct {
		RequestID string `json:"request_id"`
	}](t, response)
	if len(registered.RequestID) != 32 {
		t.Fatalf("the registration answered the request id %q, want 32 hex characters", registered.RequestID)
	}
	return registered.RequestID
}

func (rig hostedCIRig) read(t *testing.T, token, requestID string) hostedci.Answer {
	t.Helper()
	response := apitest.AgentRequest(t, rig.handler, http.MethodGet, hostedCIRequestsPath+"/"+requestID, nil, token)
	if response.Code != http.StatusOK {
		t.Fatalf("the read of %s answered %d %s, want 200", requestID, response.Code, response.Body.String())
	}
	return apitest.DecodeBody[hostedci.Answer](t, response)
}

func receiptPath(censusID, requestID string) string {
	return "/api/v2/hosted-ci/census/" + censusID + "/receipt?request_id=" + requestID
}

// Two dispatched jobs of one workflow share one census: the first to read is elected producer of a
// census that binds both, the other waits on it, only the producer publishes, a receipt that breaks
// the contract is 400 and one not sent as JSON is 415, the first publication is 201, the same
// receipt again is 200 and another is 409, and the follower then reads the published receipt. A job
// reads no other job's request, a scope outside its grant is 403 naming the rule census, and a
// census past its deadline is 410.
func TestHostedJobsShareOneCensusThatOnlyItsProducerPublishes(t *testing.T) {
	t.Parallel()
	rig := newHostedCIRig(t, hostedCIGranted)
	producer, follower := rig.mint(t, "workflow_dispatch", "30000201", nil), rig.mint(t, "workflow_dispatch", "30000202", nil)
	first, second := rig.register(t, producer), rig.register(t, follower)
	produce := rig.read(t, producer, first)
	if produce.State != hostedci.StateProduce || produce.CensusID == "" || !slices.Equal(slices.Sorted(slices.Values(produce.RequestIDs)), slices.Sorted(slices.Values([]string{first, second}))) {
		t.Fatalf("the first read answered %+v, want produce binding both requests", produce)
	}
	census := produce.CensusID
	requireHostedCIRefusal(t, "a job reading another job's request",
		apitest.AgentRequest(t, rig.handler, http.MethodGet, hostedCIRequestsPath+"/"+first, nil, follower), http.StatusNotFound, "HOSTED_CI_CENSUS_NOT_FOUND", "")
	if pending := rig.read(t, follower, second); pending.State != hostedci.StatePending || pending.CensusID != census {
		t.Fatalf("the follower's read answered %+v, want pending on %s", pending, census)
	}
	receipt := hostedCIReceipt(census, []string{first, second})
	requireHostedCIRefusal(t, "the follower publishing",
		apitest.AgentRequest(t, rig.handler, http.MethodPut, receiptPath(census, second), receipt, follower), http.StatusForbidden, "HOSTED_CI_CALLER_REFUSED", "rule producer")
	requireHostedCIRefusal(t, "a receipt of another version",
		apitest.AgentRequest(t, rig.handler, http.MethodPut, receiptPath(census, first), map[string]any{"version": 2}, producer), http.StatusBadRequest, "HOSTED_CI_RECEIPT_INVALID", "version 1")
	requireHostedCIRefusal(t, "a census Dispatch does not hold",
		apitest.AgentRequest(t, rig.handler, http.MethodPut, receiptPath("0123456789abcdef0123456789abcdef", first), receipt, producer), http.StatusNotFound, "HOSTED_CI_CENSUS_NOT_FOUND", "")
	plain := apitest.NewAgentRequest(t, http.MethodPut, receiptPath(census, first), receipt, producer)
	plain.Header.Set("Content-Type", "text/plain")
	sentPlain := httptest.NewRecorder()
	rig.handler.ServeHTTP(sentPlain, plain)
	requireHostedCIRefusal(t, "a receipt that is not sent as JSON", sentPlain, http.StatusUnsupportedMediaType, "JSON_CONTENT_TYPE", "")
	for _, publish := range []struct {
		name    string
		status  int
		created bool
	}{{"the first publication", http.StatusCreated, true}, {"the same receipt again", http.StatusOK, false}} {
		response := apitest.AgentRequest(t, rig.handler, http.MethodPut, receiptPath(census, first), receipt, producer)
		answer := apitest.DecodeBody[struct {
			CensusID string `json:"census_id"`
			Created  bool   `json:"created"`
		}](t, response)
		if response.Code != publish.status || answer.CensusID != census || answer.Created != publish.created {
			t.Fatalf("%s answered %d %s, want %d created %t", publish.name, response.Code, response.Body.String(), publish.status, publish.created)
		}
	}
	changed := hostedCIReceipt(census, []string{first, second})
	changed["finished_at"] = "2026-12-30T10:00:06Z"
	requireHostedCIRefusal(t, "another receipt",
		apitest.AgentRequest(t, rig.handler, http.MethodPut, receiptPath(census, first), changed, producer), http.StatusConflict, "HOSTED_CI_RECEIPT_CONFLICT", "")
	complete := rig.read(t, follower, second)
	var published, sent any
	sentBytes, err := json.Marshal(receipt)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(complete.Receipt, &published); err != nil || json.Unmarshal(sentBytes, &sent) != nil || complete.State != hostedci.StateComplete || !reflect.DeepEqual(published, sent) {
		t.Fatalf("the follower's read after publication answered %+v (%v), want complete with the published receipt", complete, err)
	}
	outside := apitest.AgentRequest(t, rig.handler, http.MethodPost, hostedCIRequestsPath, map[string]any{"version": 1, "scope": hostedCIScope(".github/workflows/other.yaml")}, producer)
	requireHostedCIRefusal(t, "a scope outside the grant's census list", outside, http.StatusForbidden, "HOSTED_CI_CALLER_REFUSED", "rule census")
	requireHostedCIRefusal(t, "a registration of another version",
		apitest.AgentRequest(t, rig.handler, http.MethodPost, hostedCIRequestsPath, map[string]any{"version": 2, "scope": hostedCIScope(hostedCIWorkflow)}, producer),
		http.StatusBadRequest, "HOSTED_CI_INPUT", "")
	late := rig.mint(t, "workflow_dispatch", "30000203", nil)
	third := rig.register(t, late)
	again := rig.read(t, late, third)
	if again.State != hostedci.StateProduce || again.CensusID == census {
		t.Fatalf("a registration after publication answered %+v, want produce of a new census", again)
	}
	apitest.SeedExec(t, rig.database, "the census past its deadline",
		`update hosted_ci_censuses set deadline_at = created_at - interval '1 minute' where id = $1`, again.CensusID)
	requireHostedCIRefusal(t, "a census past its deadline",
		apitest.AgentRequest(t, rig.handler, http.MethodPut, receiptPath(again.CensusID, third), hostedCIReceipt(again.CensusID, []string{third}), late),
		http.StatusGone, "HOSTED_CI_CENSUS_EXPIRED", "")
}

// Each hosted CI route the /api/v2 rules bind is sent with an admitted token and input it serves,
// and its answer is held to the committed /api/v2 document for that operation and status. The walk
// fails naming each such route of the composition it did not send. TestV2RouteTour leaves these
// routes out of its coverage, since no tour step's credential is an Actions OIDC token, so a new
// hosted CI route is walked here or this test fails.
func TestEveryHostedCIRouteAnswersItsContract(t *testing.T) {
	t.Parallel()
	rig := newHostedCIRig(t, hostedCIGranted)
	rig.seedServedRun(t)
	contract := testserver.NewTourContract(t)
	hosted := func(route core.ApiRouteForTest) bool {
		return core.ApiRouteV2BoundForTest(route) && route.Caller.Kind == core.CallerHostedCI
	}
	visits := apptest.VisitsOf(t, true, hosted)
	routes := map[string]core.ApiRouteForTest{}
	for _, route := range apptest.Table(true) {
		if hosted(route) {
			routes[apptest.RouteName(route)] = route
		}
	}
	send := func(name, path string, body any, token string, status int) *httptest.ResponseRecorder {
		t.Helper()
		route, bound := routes[name]
		if !bound {
			t.Fatalf("the composition binds no hosted CI route %s", name)
		}
		response := apitest.AgentRequest(t, rig.handler, route.Method, path, body, token)
		visits.Add(route)
		if response.Code != status {
			t.Fatalf("%s at %s answered %d %s, want %d", name, path, response.Code, response.Body.String(), status)
		}
		contract.Hold(t, route, response)
		return response
	}
	send("POST "+hostedCIFactsPath, hostedCIFactsPath, hostedCIFacts(hostedCIRepository), rig.mint(t, "push", "30000001", nil), http.StatusOK)
	producer := rig.mint(t, "workflow_dispatch", "30000301", nil)
	registered := apitest.DecodeBody[struct {
		RequestID string `json:"request_id"`
	}](t, send("POST "+hostedCIRequestsPath, hostedCIRequestsPath, map[string]any{"version": 1, "scope": hostedCIScope(hostedCIWorkflow)}, producer, http.StatusCreated))
	answer := apitest.DecodeBody[hostedci.Answer](t,
		send("GET "+hostedCIRequestsPath+"/{request_id}", hostedCIRequestsPath+"/"+registered.RequestID, nil, producer, http.StatusOK))
	if answer.State != hostedci.StateProduce || answer.CensusID == "" {
		t.Fatalf("the read of the one registration answered %+v, want produce of a new census", answer)
	}
	send("PUT /api/v2/hosted-ci/census/{census_id}/receipt", receiptPath(answer.CensusID, registered.RequestID),
		hostedCIReceipt(answer.CensusID, []string{registered.RequestID}), producer, http.StatusCreated)
}

// lapsingHostedVerifier judges lapsed's token in place of the one presented, once lapsed holds one.
type lapsingHostedVerifier struct {
	hostedci.Verifier
	lapsed atomic.Pointer[string]
}

func (v *lapsingHostedVerifier) VerifyClaims(ctx context.Context, raw string, into ...any) (oidc.Claims, error) {
	if expired := v.lapsed.Load(); expired != nil {
		raw = *expired
	}
	return v.Verifier.VerifyClaims(ctx, raw, into...)
}

// lateHostedBody sends all of a body but its last byte, then runs meanwhile and sends that byte.
type lateHostedBody struct {
	head, tail *bytes.Reader
	meanwhile  func()
}

func (b *lateHostedBody) Read(p []byte) (int, error) {
	if b.head.Len() > 0 {
		return b.head.Read(p)
	}
	if b.meanwhile != nil {
		b.meanwhile()
		b.meanwhile = nil
	}
	return b.tail.Read(p)
}

// A hosted job's write whose body ends late is judged again by hosted CI admission, as a service
// account's write is by its verifier: a registration whose token admission still admits when its
// last byte comes is written, and one whose token expired meanwhile is refused as that token's next
// request is and stores nothing. The service and broker token paths, which know no Actions token,
// never judge it.
//
// Control: the same late registration under a token that is still valid is written (the first
// case), so the refusal is the expiry's and not the lateness's.
func TestAHostedJobsWriteWhoseBodyEndsLateIsJudgedAgainByAdmission(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(time.Now())
	issuer := oidctest.New(t)
	rig := hostedCIRig{issuer: issuer, signing: issuer.PublishKey(t, "hosted-ci"), generic: apitest.NewServiceTokenIssuer(t)}
	grants, err := hostedci.ParseGrants(hostedCIGrants)
	if err != nil {
		t.Fatalf("the example grants are refused: %v", err)
	}
	verifier := &lapsingHostedVerifier{Verifier: oidc.NewLazyVerifier(issuer.URL(), hostedCIAudience)}
	identity := testserver.IdentityTestOptions{Oidc: rig.generic.Verifier(t), HostedCI: hostedci.NewAdmission(verifier, grants)}
	rig.handler, rig.database, _ = testserver.NewTestServer(t, testserver.TestServerOptions{IdentityTestOptions: identity, Clock: fake})
	token := rig.mint(t, "push", "30000001", nil)
	expired := rig.mint(t, "push", "30000001", func(claims map[string]any) { claims["exp"] = time.Now().Add(-time.Hour).Unix() })
	register := func(meanwhile func()) *httptest.ResponseRecorder {
		t.Helper()
		sent, err := json.Marshal(map[string]any{"version": 1, "scope": hostedCIScope(hostedCIWorkflow)})
		if err != nil {
			t.Fatal(err)
		}
		at := len(sent) - 1
		request := httptest.NewRequest(http.MethodPost, hostedCIRequestsPath,
			&lateHostedBody{head: bytes.NewReader(sent[:at]), tail: bytes.NewReader(sent[at:]), meanwhile: meanwhile})
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("Authorization", "Bearer "+token)
		response := httptest.NewRecorder()
		rig.handler.ServeHTTP(response, request)
		return response
	}
	const registered = `select count(*) from hosted_ci_census_requests`
	live := register(func() { fake.Advance(2 * access.DefaultCredentialCheckForTest) })
	if live.Code != http.StatusCreated || apitest.CountRows(t, rig.database, registered) != 1 {
		t.Fatalf("the registration as late, its token valid, answered %d %s, want 201 and its row", live.Code, live.Body.String())
	}
	late := register(func() {
		verifier.lapsed.Store(&expired)
		fake.Advance(2 * access.DefaultCredentialCheckForTest)
	})
	requireHostedCIRefusal(t, "the registration whose token expired before its body ended", late, http.StatusUnauthorized, "OIDC_TOKEN_INVALID", "")
	if n := apitest.CountRows(t, rig.database, registered); n != 1 {
		t.Errorf("the registration whose token expired before its body ended left %d rows, want the first one alone", n)
	}
}
