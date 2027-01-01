//go:build testhooks

package rest_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os/exec"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/agentloop"
	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/judge"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/policy"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/policy/policytest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/projectaccess"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/requests"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secretstore/memory"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/wire"
	"github.com/cybermonklabs/legion/packages/envoy/internal/ciphertoken"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cmdtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/modeltest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

const judgedPermission = "The release job may read SHARED_KEY."

type judgeOutcome struct{ record, how string }

const (
	grantedByTheModel  = "granted"
	refusedByTheModel  = "refused by the model's verdict"
	refusedByItsChecks = "refused by a check"
)

type judgeOutcomeProbe struct {
	judgeHandoffProbe
	outcomes chan judgeOutcome
}

func (p judgeOutcomeProbe) ApplyJudgeDecision(_ context.Context, record, _ string, _ map[string]any, _ string) (requests.Decision, error) {
	p.outcomes <- judgeOutcome{record, grantedByTheModel}
	return requests.Decision{}, nil
}

func (p judgeOutcomeProbe) DenyJudged(_ context.Context, record, _ string, _ map[string]any, _, _ string, denial requests.JudgeDenial) (requests.Decision, error) {
	how := refusedByItsChecks
	if denial == requests.DeniedByVerdict {
		how = refusedByTheModel
	}
	p.outcomes <- judgeOutcome{record, how}
	return requests.Decision{}, nil
}

func (p judgeOutcomeProbe) LogJudged(_ context.Context, record, _ string, row map[string]any) (requests.JudgedLog, error) {
	p.outcomes <- judgeOutcome{record, fmt.Sprintf("handed to a person: %v", row)}
	return requests.JudgedLog{Write: requests.JudgedWritten}, nil
}

func permittingModel(t *testing.T) *modeltest.Model {
	t.Helper()
	permits := func(request modeltest.Request) bool {
		data := judgedData(t, request.Body)
		return data.Issue != nil && strings.Contains(data.Issue.Spec, judgedPermission) ||
			data.Ask != nil && strings.Contains(data.Ask.Question, "SHARED_KEY") && slices.Equal(data.Ask.Selected, []string{"Yes"})
	}
	verdict := func(word string) modeltest.Reply {
		return modeltest.Reply{Text: fmt.Sprintf(`{"verdict":%q,"reason":"what Dispatch holds"}`, word)}
	}
	return modeltest.New(t, modeltest.Rule{Match: permits, Reply: verdict(judge.Grant)}, modeltest.Rule{Reply: verdict(judge.Deny)})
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
	bare, unspecified := issue("An empty spec", nil), issue("No documents", nil)
	f.withoutSpec(t, unspecified)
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
		judgeHandoffProbe: judgeHandoffProbe{Machine: broker.RequestMachine, set: current.Get()},
		outcomes:          make(chan judgeOutcome, 1),
	}
	runner := judge.New(t.Context(), judge.Options{
		Policy: current, Dispatch: f.dispatch, Requests: probe,
		Model: judge.Model{ID: "test-model", Endpoint: agentloop.Endpoint{
			Kind: agentloop.OpenAIChat, BaseURL: permittingModel(t).URL,
			Token: func(context.Context) (string, error) { return "fixture-model-token", nil },
		}},
	})
	for _, tc := range []struct{ name, reason, want string }{
		{"a spec that permits it", "Release for " + permits, grantedByTheModel},
		{"a spec that permits nothing", "Release for " + silent, refusedByTheModel},
		{"an issue with an empty spec", "Release for " + bare, refusedByTheModel},
		{"an issue with no spec document", "Release for " + unspecified, refusedByTheModel},
		{"a document named spec under another slug", "Release for " + renamed, refusedByTheModel},
		{"an answered ask that permits it", "Approved at dispatch://" + bare + "/ask/" + allowed, grantedByTheModel},
		{"an answered ask on something else", "Approved at dispatch://" + bare + "/ask/" + other, refusedByTheModel},
	} {
		runner.Consider(requests.PendingRequest{RecordID: tc.name, EnrollmentID: enrollment.EnrollmentID,
			Secrets: []string{key}, Decided: []string{key}, LifetimeSeconds: new(600), Approver: apitest.ContractApprover, Reason: tc.reason})
		if got := testwait.Receive(t, tc.name+" to be judged", probe.outcomes); got != (judgeOutcome{tc.name, tc.want}) {
			t.Errorf("%s: the record %q is %s; want it %s", tc.name, got.record, got.how, tc.want)
		}
	}
	if len(probe.outcomes) != 0 {
		t.Errorf("%d outcomes more than the requests", len(probe.outcomes))
	}
}

func (f judgeDispatchFixture) withoutSpec(t *testing.T, issue string) {
	t.Helper()
	apitest.SeedExec(t, f.rig.Database, "take the issue's spec from its slug",
		`update artifacts set slug = 'notes', name = 'notes' where slug = 'spec' and issue_key = $1`, issue)
	if page := judgeFixtureRead[struct{ Items []any }](t, f, f.judge, judge.SpecPath(issue)); len(page.Items) != 0 {
		t.Fatalf("the spec read of %s answers %v; want no document", issue, page.Items)
	}
}

func TestTheBrokersProgramChecksTheJudgesReadsOfADispatchWithoutTheOldRoutes(t *testing.T) {
	t.Parallel()
	f := newJudgeDispatchFixture(t)
	decision := map[string]any{"spec": "# Decision\n\nShip it."}
	public := f.rig.Issue(t, apitest.BrokerTestProject, "A public decision", decision)
	private := f.rig.Issue(t, apitest.PrivateTestProject, "A private decision", decision)
	unspecified := f.rig.Issue(t, apitest.BrokerTestProject, "No documents", nil)
	f.withoutSpec(t, unspecified)
	publicAsk, privateAsk, unspecifiedAsk := f.answeredAsk(t, public, "Ship it?"), f.answeredAsk(t, private, "Ship it?"), f.answeredAsk(t, unspecified, "Ship it?")
	f.rig.MakePrivate(t)
	f.ended.Store(true)

	program := cmdtest.BuildCommand(t, cmdtest.Command{
		Name: "cipherd-test-time-unit", Dir: "../../../../../cmd/cipherd", Flags: []string{"-tags", "cipher_test_time_unit"},
	})
	end, bounded := testwait.GiveUpAt(t)
	env := []string{
		"BROKER_JUDGE_DISPATCH_URL=" + f.dispatch.BaseURL, "BROKER_JUDGE_DISPATCH_EXCHANGE_TOKEN_FILE=" + f.projected,
		"BROKER_PUBLIC_URL=" + f.broker, "BROKER_LISTEN_ADDR=" + strings.TrimPrefix(f.broker, "http://"),
		"BROKER_SECRETS_STORE=memory", "BROKER_TEST_GIVE_UP=" + clock.DeadlineAt(end.Add(wire.OAuthDeadline), bounded).String(),
	}
	line := regexp.MustCompile(`resource=(\S*) status=(\d+)`)
	for _, tc := range []struct {
		name, issue, ask string
		reads            []string
		exit             int
	}{
		{"a public issue with a spec and an answered ask", public, publicAsk, []string{"issue 200", "spec 200", "ask 200"}, 0},
		{"an issue the judge may not read", private, publicAsk, []string{"issue 404", "ask 200"}, 1},
		{"an ask the judge may not read", public, privateAsk, []string{"issue 200", "spec 200", "ask 404"}, 1},
		{"an issue with no spec document", unspecified, unspecifiedAsk, []string{"issue 200", "spec 200", "ask 200"}, 1},
	} {
		cmd := exec.CommandContext(testwait.Context(t), program, "judge-dispatch-check", "--issue", tc.issue, "--ask", tc.ask)
		cmd.Env = env
		output, err := cmd.CombinedOutput()
		var reads []string
		for _, read := range line.FindAllSubmatch(output, -1) {
			reads = append(reads, string(read[1])+" "+string(read[2]))
		}
		if cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != tc.exit || !slices.Equal(reads, tc.reads) {
			t.Errorf("%s: the program ended with %v and the reads %q; want exit %d and %q:\n%s", tc.name, err, reads, tc.exit, tc.reads, output)
		}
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
