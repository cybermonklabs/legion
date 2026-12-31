//go:build testhooks

package rest_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/internal/cipher/judge"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/testwait"
)

const judgedPermission = "The release job may read SHARED_KEY."

type judgeOutcomeProbe struct {
	judgeHandoffProbe
	granted chan string
}

func (p judgeOutcomeProbe) ApplyJudgeDecision(_ context.Context, record, _ string, _ map[string]any, _ string) (requests.Decision, error) {
	p.granted <- record
	return requests.Decision{}, nil
}

func permittingModel(t *testing.T) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		data, verdict := judgedData(t, body), judge.Deny
		if data.Issue != nil && strings.Contains(data.Issue.Spec, judgedPermission) ||
			data.Ask != nil && strings.Contains(data.Ask.Question, "SHARED_KEY") && slices.Equal(data.Ask.Selected, []string{"Yes"}) {
			verdict = judge.Grant
		}
		content, _ := json.Marshal(fmt.Sprintf(`{"verdict":%q,"reason":"what Dispatch holds"}`, verdict))
		w.Header().Set("Content-Type", "text/event-stream")
		for _, chunk := range []string{
			`{"index":0,"delta":{"role":"assistant","content":` + string(content) + `},"finish_reason":null}`,
			`{"index":0,"delta":{},"finish_reason":"stop"}`,
		} {
			_, _ = fmt.Fprintf(w, "event: chunk\ndata: {\"id\":\"chatcmpl-1\",\"object\":\"chat.completion.chunk\",\"created\":1,\"model\":\"test-model\",\"choices\":[%s]}\n\n", chunk)
		}
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
	}))
	t.Cleanup(server.Close)
	return server
}

func TestTheJudgeDecidesOnTheSpecAndTheAskOfADispatchWithoutTheOldRoutes(t *testing.T) {
	t.Parallel()
	f := newJudgeDispatchFixture(t)
	f.ended.Store(true)
	f.expectStatus(t, f.judge, http.MethodGet, "/api/v1/issues/"+apitest.BrokerTestProject+"-1", http.StatusGone)
	issue := func(title string, fields map[string]any) string {
		return f.rig.Issue(t, apitest.BrokerTestProject, title, fields)
	}
	permits := issue("A spec that permits", map[string]any{"spec": "# Release\n\n## Requirements\n\n" + judgedPermission})
	silent := issue("A spec that permits nothing", map[string]any{"spec": "# Release\n\n## Requirements\n\nShip it."})
	bare := issue("No spec", nil)
	renamed := issue("Another document named spec", nil)
	uploaded := f.rig.AsPerson(t, http.MethodPost, "/api/v2/issues/"+renamed+"/artifacts", map[string]string{"name": "notes.md", "content": judgedPermission})
	apitest.RequireTaken(t, "a document", uploaded, http.StatusCreated)
	apitest.SeedExec(t, f.rig.Database, "name the document spec", `update artifacts set name = 'spec' where id = $1`,
		apitest.DecodeBody[struct{ Artifact struct{ ID string } }](t, uploaded).Artifact.ID)
	allowed := f.answeredAsk(t, bare, "May the release job read SHARED_KEY?")
	other := f.answeredAsk(t, bare, "May the release job ship?")

	broker := testserver.NewContractRig(t)
	broker.RequestMachine.Projects = f.projectAccess(t)
	enrollment := broker.NewSession(t, apitest.BrokerTestPerson)
	const key = "SHARED_KEY"
	current := policytest.Current(t, memory.New(policytest.Judged(
		policytest.Secret(key, policy.OwnerShared, policy.TierHuman, "fixture-value"), 900, "Read the cited decision.")))
	probe := judgeOutcomeProbe{
		judgeHandoffProbe: judgeHandoffProbe{Machine: broker.RequestMachine, set: current.Get(), handoffs: make(chan map[string]any, 1)},
		granted:           make(chan string, 1),
	}
	runner := judge.New(t.Context(), judge.Options{
		Policy: current, Dispatch: f.dispatch, Requests: probe,
		Model: judge.Model{ID: "test-model", Endpoint: agentloop.Endpoint{
			Kind: agentloop.OpenAIChat, BaseURL: permittingModel(t).URL,
			Token: func(context.Context) (string, error) { return "fixture-model-token", nil },
		}},
	})
	for _, tc := range []struct {
		name, reason string
		granted      bool
	}{
		{"a spec that permits it", "Release for " + permits, true},
		{"a spec that permits nothing", "Release for " + silent, false},
		{"an issue with no spec", "Release for " + bare, false},
		{"a document named spec under another slug", "Release for " + renamed, false},
		{"an answered ask that permits it", "Approved at dispatch://" + bare + "/ask/" + allowed, true},
		{"an answered ask on something else", "Approved at dispatch://" + bare + "/ask/" + other, false},
	} {
		runner.Consider(requests.PendingRequest{RecordID: tc.name, EnrollmentID: enrollment.EnrollmentID,
			Secrets: []string{key}, Decided: []string{key}, LifetimeSeconds: new(600), Approver: apitest.ContractApprover, Reason: tc.reason})
		if tc.granted {
			if record := testwait.Receive(t, tc.name+" to be granted", probe.granted); record != tc.name {
				t.Errorf("%s granted the record %q", tc.name, record)
			}
			continue
		}
		if row := testwait.Receive(t, tc.name+" to go to a person", probe.handoffs); row["asked"] != true {
			t.Errorf("%s was handed over as %v, want the model to have judged it", tc.name, row)
		}
	}
	if len(probe.granted) != 0 || len(probe.handoffs) != 0 {
		t.Errorf("%d grants and %d handovers more than the requests", len(probe.granted), len(probe.handoffs))
	}
}

func (f judgeDispatchFixture) projectAccess(t *testing.T) *projectaccess.Client {
	t.Helper()
	return projectaccess.New(f.dispatch.BaseURL, ciphertoken.NewAccountToken("BROKER_PROJECT_ACCESS_TOKEN_FILE",
		apitest.AccountTokenFile(t, f.issuer.MintMethod(t, apitest.ServiceTokenAudience))), nil)
}

func TestTheProjectReadsOfTheBrokerAnswerAsTheOldRoutesDid(t *testing.T) {
	t.Parallel()
	f := newJudgeDispatchFixture(t)
	const restricted, stranger = "restricted-reader@example.com", "nobody-here@example.com"
	f.rig.MakePrivate(t)
	apitest.SeedExec(t, f.rig.Database, "add a restricted member", `insert into people (email, member_kind) values ($1, 'restricted')`, restricted)
	account := f.issuer.MintMethod(t, apitest.ServiceTokenAudience)
	answer := func(path string) (int, map[string]any) {
		response := apitest.AgentRequest(t, f.rig.Handler, http.MethodGet, path, nil, account)
		body := apitest.DecodeBody[map[string]any](t, response)
		if response.Code != http.StatusOK {
			return response.Code, map[string]any{"code": body["code"]}
		}
		delete(body, "as_of")
		return response.Code, body
	}
	people := []string{apitest.BrokerTestPerson, restricted, stranger}
	var paths []string
	for _, person := range people {
		paths = append(paths, "/access/person?person="+person)
		for _, project := range []string{apitest.BrokerTestProject, apitest.PrivateTestProject, "NOSUCH"} {
			paths = append(paths, "/projects/"+project+"/membership?person="+person)
		}
	}
	for _, path := range append(paths, "/projects/"+apitest.PrivateTestProject+"/membership") {
		oldStatus, old := answer("/api/v1" + path)
		newStatus, now := answer("/api/v2" + path)
		if oldStatus != newStatus || !reflect.DeepEqual(old, now) {
			t.Errorf("GET %s answers %d %v on /api/v2, want %d %v as on /api/v1", path, newStatus, now, oldStatus, old)
		}
	}

	f.ended.Store(true)
	access := f.projectAccess(t)
	for _, tc := range []struct {
		person, kind            string
		seesPublic, seesPrivate bool
	}{
		{f.privateOwner(t), projectaccess.MemberFull, true, true},
		{"another-member@example.com", projectaccess.MemberFull, true, false},
		{restricted, projectaccess.MemberRestricted, false, false},
		{stranger, projectaccess.MemberNone, true, false},
	} {
		if tc.kind == projectaccess.MemberFull {
			apitest.SeedExec(t, f.rig.Database, "add a member", `insert into people (email, member_kind) values ($1, 'full') on conflict (email) do nothing`, tc.person)
		}
		if kind, err := access.MemberKind(t.Context(), tc.person); err != nil || kind != tc.kind {
			t.Errorf("the kind of %s = %q, %v; want %q", tc.person, kind, err, tc.kind)
		}
		for project, visible := range map[string]bool{apitest.BrokerTestProject: tc.seesPublic, apitest.PrivateTestProject: tc.seesPrivate} {
			if got, err := access.Access(t.Context(), project, tc.person); err != nil || got.Visible != visible || got.Private() != (project == apitest.PrivateTestProject) {
				t.Errorf("%s of %s = %+v, %v; want visible %t", project, tc.person, got, err, visible)
			}
		}
	}
	if _, err := access.Access(t.Context(), "NOSUCH", apitest.BrokerTestPerson); !errors.Is(err, projectaccess.ErrProjectNotFound) {
		t.Errorf("a project Dispatch does not hold = %v; want ErrProjectNotFound", err)
	}
}

func (f judgeDispatchFixture) privateOwner(t *testing.T) string {
	t.Helper()
	answer, err := f.projectAccess(t).Access(t.Context(), apitest.PrivateTestProject, "")
	if err != nil || answer.Owner == "" {
		t.Fatalf("the private project = %+v, %v; want its owner", answer, err)
	}
	return answer.Owner
}
