//go:build testhooks

package app_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/metrics"
)

type triedRemarkInput struct {
	Project string `path:"key"`
	DryRun  bool   `query:"dry_run"`
	Body    scratchRemark
}

type remarkTrial struct {
	WouldAdd string `json:"would_add"`
}

type remarkOrTrial struct {
	routing.JSONOf[scratchRemark]
	Status int
	Body   any
}

const mayOnlyCompute = "a-token-that-may-only-compute"

type triedRemarks struct {
	remarks
	caller *ciphertokentest.Caller
	tries  atomic.Int32
}

func newTriedRemarks(t *testing.T) *triedRemarks {
	t.Helper()
	served := &triedRemarks{caller: ciphertokentest.NewCaller(t)}
	served.database = storetest.Open(t)
	for _, statement := range []string{
		`insert into projects (key, name, default_assignee, visibility, owner) values
			('ACME', 'Acme', 'bob', 'public', null), ('BRONZE', 'Bronze', 'bob', 'public', null), ('HIDDEN', 'Hidden', 'bob', 'private', 'bob')`,
		`create table scratch_remarks (text text not null)`,
	} {
		if _, err := served.database.Pool.Exec(t.Context(), statement); err != nil {
			t.Fatal(err)
		}
	}
	broker := ciphertokentest.NewStubBroker(t)
	broker.Says(ofACME, ciphertoken.Introspection{
		Active: true, Session: "a-session", ExpiresAt: time.Now().Add(time.Hour).Unix(), ValidFor: new(int64(8)),
		ClientID: ciphertoken.ExchangeClientID, Thumbprint: served.caller.JKT(),
		Person: "alice@example.com", ProjectScope: ciphertoken.ProjectScopeNamed, Projects: []string{"ACME"}, Scope: "dispatch.write",
	})
	broker.SaysRaw(mayOnlyCompute, apitest.DelegationWireAnswer(t, served.caller.JKT(), "a-session"))

	set := routing.NewSet("scratch", routing.Policy{})
	policy := routing.Policy{
		Caller: routing.Caller{Kind: routing.CallerSignedIn}, Sight: routing.SightPath, Kind: routing.KindCollection,
		Scope: routing.ScopeProject, ProjectOf: routing.ProjectPathProject, Versions: routing.OnlyV2, DryRuns: true, RequiresRequestKey: true,
	}
	write := routing.Declare(set, routing.Operation[triedRemarkInput, remarkOrTrial]{
		Huma:    huma.Operation{Method: http.MethodPost, Path: "/projects/{key}/scratch-remarks", Description: "Add a remark to a project.", DefaultStatus: http.StatusCreated},
		Policy:  policy,
		Answers: routing.AnswerForm{Also: []routing.StatusBody{{Status: http.StatusOK, Body: remarkTrial{}}}},
	})
	policy.Kind, policy.DelegationRead, policy.DryRuns, policy.RequiresRequestKey = routing.KindComputation, true, false, false
	computation := routing.Declare(set, routing.Operation[remarkInput, remarkOutput]{
		Huma:   huma.Operation{Method: http.MethodPost, Path: "/projects/{key}/scratch-remark-trials", Description: "Say what a remark would add."},
		Policy: policy,
	})
	served.server = apptest.New(t, apptest.WithDatabase(served.database), apptest.WithBrokerTokens(brokerTokens(t, broker, served.database)),
		apptest.WithModule(apptest.Serving("scratch",
			routing.Bind(write, served.addOrTry, scratchHooks),
			routing.Bind(computation, func(_ context.Context, in *remarkInput) (*remarkOutput, error) {
				return &remarkOutput{Body: in.Body}, nil
			}, scratchHooks))))
	return served
}

func (served *triedRemarks) addOrTry(ctx context.Context, in *triedRemarkInput) (*remarkOrTrial, error) {
	if request, _ := routing.RequestOf(ctx); request.DryRun {
		served.tries.Add(1)
		return &remarkOrTrial{Status: http.StatusOK, Body: remarkTrial{WouldAdd: in.Body.Text}}, nil
	}
	added, err := served.add(ctx, &remarkInput{Project: in.Project, Body: in.Body})
	if err != nil {
		return nil, err
	}
	return &remarkOrTrial{Status: http.StatusCreated, Body: added.Body}, nil
}

func (served *triedRemarks) post(t *testing.T, token, path, query, body, key string) *httptest.ResponseRecorder {
	t.Helper()
	request := httptest.NewRequestWithContext(t.Context(), http.MethodPost, path+query, strings.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	if key != "" {
		request.Header.Set(contracts.IdempotencyKeyHeader, key)
	}
	if token == "" {
		request.Header.Set(identity.UserHeader, "alice")
	} else {
		signed := served.caller.Signed(t, http.MethodPost, scratchOrigin+path, token)
		request.Header.Set("Authorization", signed.Header.Get("Authorization"))
		request.Header.Set("DPoP", signed.Header.Get("DPoP"))
	}
	response := httptest.NewRecorder()
	served.server.Mux.ServeHTTP(response, request)
	return response
}

func (served *triedRemarks) ran(t *testing.T, why string, tries, writes int32, stored ...string) {
	t.Helper()
	if held := served.stored(t); served.tries.Load() != tries || served.runs.Load() != writes || !slices.Equal(held, stored) {
		t.Errorf("%s: %d dry runs and %d writes ran and stored %v, want %d, %d and %v", why, served.tries.Load(), served.runs.Load(), held, tries, writes, stored)
	}
}

const addsRemark, shortRemark = "/api/v2/projects/ACME/scratch-remarks", `{"text":"short"}`

func TestADryRunOfAnOperationKeepsNothingUnderItsKey(t *testing.T) {
	t.Parallel()
	for who, token := range map[string]string{"a person": "", "a session": ofACME} {
		served := newTriedRemarks(t)
		for range 2 {
			tried := served.post(t, token, addsRemark, "?dry_run=true", shortRemark, "a-remark")
			remarkAnswered(t, "the dry run of "+who, tried, http.StatusOK, `{"would_add":"short"}`, false)
			if strings.Contains(tried.Body.String(), routing.RecipientsMember) {
				t.Errorf("the dry run of %s names the recipients of a write: %s", who, tried.Body)
			}
		}
		if held := served.keys(t); len(held) != 0 {
			t.Errorf("the dry runs of %s left the keys of %v, want none", who, held)
		}
		served.ran(t, "two dry runs of "+who, 2, 0)
		remarkAnswered(t, "the write of "+who+" under the key of its dry runs",
			served.post(t, token, addsRemark, "", shortRemark, "a-remark"), http.StatusCreated, `"`+routing.RecipientsMember+`"`, false)
		remarkAnswered(t, "the write of "+who+" again", served.post(t, token, addsRemark, "", shortRemark, "a-remark"), http.StatusCreated, `"text":"short"`, true)
		remarkAnswered(t, "a dry run of "+who+" under the key of the write",
			served.post(t, token, addsRemark, "?dry_run=true", shortRemark, "a-remark"), http.StatusOK, `{"would_add":"short"}`, false)
		served.ran(t, "the write of "+who+" and a third dry run", 3, 1, "short")
	}
}

func TestADryRunNeedsNoKeyWhereItsWriteRequiresOne(t *testing.T) {
	t.Parallel()
	served := newTriedRemarks(t)
	remarkAnswered(t, "the write without a key", served.post(t, "", addsRemark, "", shortRemark, ""), http.StatusBadRequest, codeOf(apicode.KeyInvalid.Name()), false)
	remarkAnswered(t, "the dry run without a key", served.post(t, "", addsRemark, "?dry_run=true", shortRemark, ""), http.StatusOK, `{"would_add":"short"}`, false)
	served.ran(t, "a write and a dry run without a key", 1, 0)
}

// TestAnotherWordForADryRunNeitherWritesNorReachesATokenThatMayOnlyCompute sends each query as the
// holder of such a token, whose body is no JSON, so that a gate which let it pass would answer for the
// body; then another word as a person, under a key that the corrected request takes.
func TestAnotherWordForADryRunNeitherWritesNorReachesATokenThatMayOnlyCompute(t *testing.T) {
	t.Parallel()
	served := newTriedRemarks(t)
	onlyCompute := codeOf(apicode.DelegationOnlyToken.Name())
	for _, query := range []string{"", "?dry_run=false", "?dry_run=TRUE"} {
		remarkAnswered(t, "the token's query "+query, served.post(t, mayOnlyCompute, addsRemark, query, `{"text":`, ""), http.StatusForbidden, onlyCompute, false)
	}
	remarkAnswered(t, "the person's other word", served.post(t, "", addsRemark, "?dry_run=TRUE", shortRemark, "a-remark"), http.StatusBadRequest, `"code":"`, false)
	if held := served.keys(t); len(held) != 0 {
		t.Errorf("the refused requests left the keys of %v, want none", held)
	}
	served.ran(t, "the refused requests", 0, 0)
	remarkAnswered(t, "the person's write in the query's own word",
		served.post(t, "", addsRemark, "?dry_run=false", shortRemark, "a-remark"), http.StatusCreated, `"text":"short"`, false)
	served.ran(t, "the one write", 0, 1, "short")
}

// TestADryRunIsHeldToAProjectAsAComputationIs compares the dry run with a computation of the same
// policy, at the token's project, at another one that everybody reads and at one that its person does not.
func TestADryRunIsHeldToAProjectAsAComputationIs(t *testing.T) {
	t.Parallel()
	served := newTriedRemarks(t)
	admitted := 0
	for _, token := range []string{"", ofACME, mayOnlyCompute} {
		for _, project := range []string{"ACME", "BRONZE", "HIDDEN"} {
			at := "/api/v2/projects/" + project
			computed := served.post(t, token, at+"/scratch-remark-trials", "", shortRemark, "")
			tried := served.post(t, token, at+"/scratch-remarks", "?dry_run=true", shortRemark, "")
			if tried.Code != computed.Code || tried.Code != http.StatusOK && tried.Body.String() != strings.ReplaceAll(computed.Body.String(), "/scratch-remark-trials", "/scratch-remarks") {
				t.Errorf("the dry run of %q in %s is answered %d %s, want it as the computation: %d %s", token, project, tried.Code, tried.Body, computed.Code, computed.Body)
			}
			if tried.Code == http.StatusOK {
				admitted++
			}
			if token == mayOnlyCompute {
				remarkAnswered(t, "the write of a token that may only compute in "+project,
					served.post(t, token, at+"/scratch-remarks", "", shortRemark, ""), http.StatusForbidden, codeOf(apicode.DelegationOnlyToken.Name()), false)
			}
		}
	}
	if admitted < 3 || admitted == 9 {
		t.Errorf("%d of 9 dry runs were admitted, want each caller in ACME and not every one in HIDDEN", admitted)
	}
	if served.runs.Load() != 0 || len(served.stored(t)) != 0 {
		t.Errorf("%d writes ran beside the dry runs, want none", served.runs.Load())
	}
}

func TestADryRunIsTimedApartFromItsWrite(t *testing.T) {
	t.Parallel()
	served := newTriedRemarks(t)
	const route = "/api/v2/projects/{key}/scratch-remarks"
	for query, timedAs := range map[string]string{"": route, "?dry_run=true": route + accesslog.DryRunSuffix} {
		registry := metrics.New()
		request := apitest.JsonRequest(t, http.MethodPost, addsRemark+query, scratchRemark{Text: "short"}, nil)
		request.Header.Set(identity.UserHeader, "alice")
		request.Header.Set(contracts.IdempotencyKeyHeader, "a-remark")
		observer := accesslog.NewObserver(registry, []accesslog.TimedRoute{{Method: http.MethodPost}})
		served.server.Mux.ServeHTTP(httptest.NewRecorder(), request.WithContext(accesslog.WithObserver(request.Context(), observer)))
		if timed := string(registry.Text(accesslog.RequestDurationMetric)); !strings.Contains(timed, `route="`+timedAs+`"`) {
			t.Errorf("the request with the query %q is not timed as %s:\n%s", query, timedAs, timed)
		}
	}
}

func TestARefusedDryRunNamesNoStepsOfAnInvocation(t *testing.T) {
	t.Parallel()
	served := newTriedRemarks(t)
	send := func(query string, text any, key string) *httptest.ResponseRecorder {
		t.Helper()
		return apitest.InvocationRequest(t, served.server.Mux, http.MethodPost, addsRemark+query, map[string]any{"text": text},
			"alice", "an-invocation", strings.Repeat("a", 64), key)
	}
	remarkAnswered(t, "the first step", send("", "short", "first"), http.StatusCreated, `"text":"short"`, false)
	for query, named := range map[string]bool{"": true, "?dry_run=true": false} {
		refused := send(query, 5, "second")
		if refused.Code < http.StatusBadRequest || strings.Contains(refused.Body.String(), `"key":"first"`) != named {
			t.Errorf("the refused request with the query %q is answered %d %s, want the first step in it: %t", query, refused.Code, refused.Body, named)
		}
	}
}
