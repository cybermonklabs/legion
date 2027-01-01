//go:build testhooks

package rest_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/ciphertoken"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/requestkit"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/graph/graphkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/goingtools"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestTheCapabilityRouteNamesNoDeclarationForAToolTheCatalogueLeavesOut(t *testing.T) {
	t.Parallel()
	rig := testserver.NewCapabilityRig(t, testserver.TestServerOptions{})
	writer := rig.Class(t, "person-broker")
	for _, command := range []string{"dispatch_review", "dispatch_finding", "dispatch_no_such_tool"} {
		t.Run(command, func(t *testing.T) {
			answer := rig.Ask(t, writer, command, map[string]string{"issue": apitest.CapabilityTitled}, nil).Answer
			if answer.Command != command || answer.Decision != "at-call" || answer.Steps == nil || len(answer.Steps) != 0 ||
				len(answer.Gaps) != 1 || answer.Gaps[0].Reason != "NO_DECLARATION" || answer.Gaps[0].Input != command || answer.Gaps[0].Message == "" {
				t.Fatalf("%s answered %+v, want decision at-call, no step and one NO_DECLARATION gap naming the command", command, answer)
			}
		})
	}
}

func TestTheReasonOfAnIssueUpdateIsAnInputNoStepReads(t *testing.T) {
	t.Parallel()
	rig := testserver.NewCapabilityRig(t, testserver.TestServerOptions{})
	writer := rig.Class(t, "person-broker")
	targets, policy := titleUpdate(apitest.CapabilityTitled, "Renamed with a reason")
	policy["reason"] = "the old title was wrong"
	answer := rig.Ask(t, writer, "dispatch_issue_update", targets, policy).Answer
	step := apitest.OneStep(t, "a title update with a reason", answer)
	if step.Method != http.MethodPatch || step.Route != "/api/v2/issues/{key}" || step.Path != "/api/v2/issues/"+apitest.CapabilityTitled || step.Verdict != "allowed" {
		t.Errorf("the title update's step is %+v, want PATCH /api/v2/issues/{key} at its path, allowed", step)
	}
	if answer.Decision != "at-call" || len(answer.Gaps) != 1 || answer.Gaps[0].Reason != "INPUT_NOT_DECLARED" || answer.Gaps[0].Input != "reason" {
		t.Errorf("answer %+v, want decision at-call and one INPUT_NOT_DECLARED gap naming reason", answer)
	}
	requirePairedWithCall(t, "a title update with a reason", step, rig.MakeCall(t, writer, "dispatch_issue_update", callArguments(targets, policy), nil))

	t.Run("an argument the tool does not declare", func(t *testing.T) {
		targets, policy := titleUpdate(apitest.CapabilityTitled, "Renamed with a colour")
		policy["colour"] = "blue"
		answer := rig.Ask(t, writer, "dispatch_issue_update", targets, policy).Answer
		if answer.Decision != "at-call" || !slices.ContainsFunc(answer.Gaps, func(gap apitest.CapabilityGapForTest) bool {
			return gap.Reason == "INPUT_NOT_DECLARED" && gap.Input == "colour"
		}) {
			t.Errorf("answer %+v, want decision at-call and an INPUT_NOT_DECLARED gap naming colour", answer)
		}
	})
}

func TestAReadOnlyTokenIsDeniedEachWriteStep(t *testing.T) {
	t.Parallel()
	rig := testserver.NewCapabilityRig(t, testserver.TestServerOptions{})
	reader := rig.Class(t, "read-only-broker")
	targets, policy := titleUpdate(apitest.CapabilityTitled, "Renamed by a reader")
	answer := rig.Ask(t, reader, "dispatch_issue_update", targets, policy).Answer
	step := apitest.OneStep(t, "a reader's title update", answer)
	if step.Verdict != "denied" || step.Code != "READ_ONLY_TOKEN" || answer.Decision != "denied" {
		t.Errorf("a reader's title update answered %+v, want its step denied READ_ONLY_TOKEN", answer)
	}
	requirePairedWithCall(t, "a reader's title update", step, rig.MakeCall(t, reader, "dispatch_issue_update", callArguments(targets, policy), nil))
}

func deployCapabilityCaller(t *testing.T, rig testserver.CapabilityRig) apitest.CredentialClass {
	t.Helper()
	caller := testserver.NewBrokerCaller(t)
	const token = "capability-deploys-only"
	for _, twin := range []*testserver.BrokerTokenRig{rig.Check, rig.Call} {
		twin.Broker.Says(token, apitest.DeploysOnlyToken(caller.Jkt))
	}
	return apitest.CredentialClass{Name: "deploys-only", Session: apitest.DeploysTokenSession,
		Request: func(t *testing.T, method, path string, body any) *http.Request {
			return caller.Presenting(t, method, path, token, body)
		}}
}

func TestADeploysTokenGetsAdviceWithoutExecutingItsWrite(t *testing.T) {
	t.Parallel()
	rig := testserver.NewCapabilityRig(t, testserver.TestServerOptions{Tracer: apitest.RequestTracer{}})
	caller := deployCapabilityCaller(t, rig)
	browser := rig.Class(t, "browser")
	documentResponse := rig.Check.Serve(browser.Request(t, http.MethodPost, "/api/v1/projects/"+apitest.PrivateTestProject+"/artifacts",
		map[string]any{"name": "Private advice document", "content": "A private project document."}))
	apitest.RequireTaken(t, "create the hidden reply document", documentResponse, http.StatusCreated)
	document := apitest.DecodeBody[apitest.UploadedArtifact](t, documentResponse).Artifact
	commentResponse := rig.Check.Serve(browser.Request(t, http.MethodPost, "/api/v1/artifacts/"+document.ID+"/comments",
		map[string]any{"body": "A private document comment."}))
	apitest.RequireTaken(t, "create the hidden document comment", commentResponse, http.StatusCreated)
	documentComment := apitest.DecodeBody[model.Comment](t, commentResponse).ID
	snapshot := func() string {
		t.Helper()
		var state string
		if err := rig.Check.Database.Pool.QueryRow(t.Context(), `
			select jsonb_build_object(
				'issue', (select to_jsonb(i) from issues i where key = $1),
				'events', (select coalesce(jsonb_agg(to_jsonb(e) - 'published_at' - 'published_destinations' order by id), '[]'::jsonb)
					from events e where issue_key = $1))::text`, apitest.CapabilityTitled).Scan(&state); err != nil {
			t.Fatalf("read the requested issue and its domain events: %v", err)
		}
		return state
	}
	before := snapshot()
	const key = "deploy-advice-runs-no-title-update"
	targets, policy := titleUpdate(apitest.CapabilityTitled, "A title advice must not write")
	keyedCaller := caller
	keyedCaller.Request = func(t *testing.T, method, path string, body any) *http.Request {
		request := caller.Request(t, method, path, body)
		request.Header.Set("Idempotency-Key", `"`+key+`"`)
		return request
	}
	for range 2 {
		response, _ := rig.TracedSend(t, keyedCaller, apitest.CapabilityRequest(caller, "dispatch_issue_update", targets, policy))
		answered := apitest.Checked{Response: response, Answer: apitest.DecodeBody[apitest.CapabilityAnswerForTest](t, response)}
		if answered.Response.Code != http.StatusOK || answered.Response.Header().Get("Idempotency-Replayed") != "" {
			t.Fatalf("deploy advice = %d %s, replay %q; want 200 without replay", answered.Response.Code,
				answered.Response.Body, answered.Response.Header().Get("Idempotency-Replayed"))
		}
		step := apitest.OneStep(t, "the deploy caller's title update", answered.Answer)
		call := rig.MakeCall(t, caller, "dispatch_issue_update", callArguments(targets, policy), nil)
		var refusal apitest.RefusalAnswer
		if err := json.Unmarshal([]byte(call.Body), &refusal); err != nil {
			t.Fatal(err)
		}
		if answered.Answer.Decision != "denied" || len(answered.Answer.Gaps) != 0 ||
			step.Method != http.MethodPatch || step.Route != "/api/v2/issues/{key}" || step.Path != "/api/v2/issues/"+apitest.CapabilityTitled ||
			step.Verdict != "denied" || step.Code != "DEPLOYS_ONLY_TOKEN" || step.Reason != "" ||
			call.Status != http.StatusForbidden || call.Code != step.Code || step.Message != refusal.Error {
			t.Errorf("deploy advice %+v, twin PATCH %d %s; want denied DEPLOYS_ONLY_TOKEN in the write's words",
				answered.Answer, call.Status, call.Body)
		}
	}
	if after := snapshot(); after != before {
		t.Errorf("advice changed the requested issue or its domain events:\nbefore %s\nafter %s", before, after)
	}
	if held := apitest.CountRows(t, rig.Check.Database, `select count(*) from request_keys where idempotency_key = $1`, key); held != 0 {
		t.Errorf("deploy advice stored %d request-key rows, want none", held)
	}

	t.Run("private-and-missing-issue", func(t *testing.T) {
		var answers []string
		for _, issue := range []string{apitest.CapabilityPrivateIssue, apitest.MissingIssue} {
			targets, policy := titleUpdate(issue, "A title advice must not write")
			answered := rig.Ask(t, caller, "dispatch_issue_update", targets, policy)
			step := apitest.OneStep(t, issue, answered.Answer)
			call := rig.MakeCall(t, caller, "dispatch_issue_update", callArguments(targets, policy), nil)
			var refusal apitest.RefusalAnswer
			if err := json.Unmarshal([]byte(call.Body), &refusal); err != nil {
				t.Fatal(err)
			}
			if answered.Answer.Decision != "denied" || len(answered.Answer.Gaps) != 0 ||
				step.Method != http.MethodPatch || step.Route != "/api/v2/issues/{key}" || step.Path != "/api/v2/issues/"+issue ||
				step.Verdict != "denied" || step.Code != "DEPLOYS_ONLY_TOKEN" || step.Reason != "" ||
				call.Status != http.StatusForbidden || call.Code != step.Code || step.Message != refusal.Error {
				t.Errorf("%s: advice %+v, twin PATCH %d %s; want denied DEPLOYS_ONLY_TOKEN before target resolution",
					issue, answered.Answer, call.Status, call.Body)
			}
			answers = append(answers, strings.ReplaceAll(answered.Response.Body.String(), issue, "<supplied-issue>"))
		}
		if answers[0] != answers[1] {
			t.Errorf("private and missing issues differ beyond the supplied identifier:\n%s\n%s", answers[0], answers[1])
		}
		for _, hidden := range []string{apitest.PrivateTestProject, "Private work"} {
			if strings.Contains(answers[0], hidden) {
				t.Errorf("deploy advice disclosed %q: %s", hidden, answers[0])
			}
		}
	})

	for _, hiddenReply := range []struct{ name, id string }{{"issue", apitest.CapabilityPrivateComment}, {"document", documentComment}} {
		t.Run("reply-to-only/"+hiddenReply.name, func(t *testing.T) {
			var answers []string
			for _, replyTo := range []string{hiddenReply.id, capabilityMissingID} {
				answered := rig.Ask(t, caller, "dispatch_comment", nil, map[string]any{"reply_to": replyTo})
				answers = append(answers, strings.ReplaceAll(answered.Response.Body.String(), replyTo, "<supplied-comment>"))
				selected := rig.Ask(t, caller, "dispatch_comment", map[string]string{"issue": apitest.CapabilityTitled}, map[string]any{"reply_to": replyTo})
				step := apitest.OneStep(t, "a reply with an explicitly selected issue", selected.Answer)
				if selected.Answer.Decision != "denied" || len(selected.Answer.Gaps) != 0 ||
					step.Method != http.MethodPost || step.Route != "/api/v2/issues/{key}/comments" ||
					step.Verdict != "denied" || step.Code != "DEPLOYS_ONLY_TOKEN" || step.Message == "" {
					t.Errorf("selected reply advice %+v, want denied DEPLOYS_ONLY_TOKEN", selected.Answer)
				}
				requireReplyOnEachRoute(t, "reply_to-only advice", answered.Answer,
					apitest.CapabilityStepForTest{Verdict: "denied", Code: "DEPLOYS_ONLY_TOKEN", Message: step.Message})
			}
			if answers[0] != answers[1] {
				t.Errorf("hidden and missing reply_to-only answers differ:\n%s\n%s", answers[0], answers[1])
			}
			for _, hidden := range []string{apitest.CapabilityPrivateIssue, apitest.PrivateTestProject, "Private work", document.ID, document.Name} {
				if strings.Contains(answers[0], hidden) {
					t.Errorf("reply_to-only advice disclosed %q: %s", hidden, answers[0])
				}
			}
		})
	}
}

func TestABodyPastItsRoutesBoundIsJudgedAsItsCall(t *testing.T) {
	t.Parallel()
	rig := testserver.NewCapabilityRig(t, testserver.TestServerOptions{})
	f := newJudgeDispatchFixture(t)
	serviceRig := testserver.CapabilityRig{Check: f.rig.BrokerTokenRig, Call: f.rig.BrokerTokenRig}
	serviceIssue := f.rig.Issue(t, apitest.BrokerTestProject, "A service token's oversized title update", nil)
	title := strings.Repeat("<", int(core.MaxJSONRequestBytesForTest)/len(`\u003c`)+1)
	tooLarge := apitest.MatrixWant{Verdict: "at-call", Reason: "INPUT_REFUSED", Code: "REQUEST_TOO_LARGE", Status: http.StatusRequestEntityTooLarge}
	for _, row := range []struct {
		rig   testserver.CapabilityRig
		class apitest.CredentialClass
		issue string
		want  apitest.MatrixWant
	}{
		{rig, rig.Class(t, "person-broker"), apitest.CapabilityTitled, tooLarge},
		{rig, rig.Class(t, "read-only-broker"), apitest.CapabilityTitled, tooLarge},
		{rig, rig.Class(t, "project-scoped"), apitest.CapabilityPrivateIssue, tooLarge},
		{serviceRig, f.Class(judgeFixtureService), serviceIssue, apitest.MatrixWant{Verdict: "denied", Code: "UNAUTHORIZED", Status: http.StatusUnauthorized}},
		{serviceRig, f.Class(publisherFixtureService), serviceIssue, tooLarge},
	} {
		t.Run(row.class.Name, func(t *testing.T) {
			class, want := row.class, row.want
			targets, policy := titleUpdate(row.issue, title)
			var unescaped bytes.Buffer
			encoder := json.NewEncoder(&unescaped)
			encoder.SetEscapeHTML(false)
			if err := encoder.Encode(apitest.CapabilityRequest(class, "dispatch_issue_update", targets, policy)); err != nil {
				t.Fatalf("encode the check: %v", err)
			}
			request := class.Request(t, http.MethodPost, apitest.CapabilityChecksPath, nil)
			request.Body, request.ContentLength = io.NopCloser(&unescaped), int64(unescaped.Len())
			request.Header.Set("Content-Type", "application/json")
			response := row.rig.Check.Serve(request)
			if response.Code != http.StatusOK {
				t.Fatalf("the check answered %d %s, want 200", response.Code, response.Body)
			}
			what := row.class.Name + "'s title past the bound on " + row.issue
			answer := apitest.DecodeBody[apitest.CapabilityAnswerForTest](t, response)
			step := apitest.OneStep(t, what, answer)
			call := row.rig.MakeCall(t, class, "dispatch_issue_update", callArguments(targets, policy), nil)
			var refusal apitest.RefusalAnswer
			_ = json.Unmarshal([]byte(call.Body), &refusal)
			if answer.Decision != want.Verdict || step.Verdict != want.Verdict || step.Reason != want.Reason || step.Code != want.Code ||
				step.Message != refusal.Error || call.Status != want.Status {
				t.Errorf("%s: advice %+v, want %s in its call's words; its call answered %d %s", what, answer, want, call.Status, call.Body)
			}
			apitest.RequireStepAsCall(t, what, step, call, want)
		})
	}
}

func TestAClientsOwnStepListChangesNoVerdict(t *testing.T) {
	t.Parallel()
	rig := testserver.NewCapabilityRig(t, testserver.TestServerOptions{})
	writer := rig.Class(t, "person-broker")
	targets, policy := titleUpdate(apitest.CapabilityPriorityTwo, "Renamed with a step list")
	policy["priority"] = 0
	plain := apitest.CapabilityRequest(writer, "dispatch_issue_update", targets, policy)
	listed := apitest.CapabilityRequest(writer, "dispatch_issue_update", targets, policy)
	listed["steps"] = []map[string]any{{"method": http.MethodPatch, "route": "/api/v2/issues/{key}", "verdict": "allowed"}}
	without, with := rig.Send(t, writer, plain, nil).Response, rig.Send(t, writer, listed, nil).Response
	if without.Code != http.StatusOK || with.Code != without.Code || with.Body.String() != without.Body.String() {
		t.Fatalf("with a step list %d %s, without one %d %s; want the same answer", with.Code, with.Body, without.Code, without.Body)
	}
}

func TestThePriorityZeroRuleReadsTheStoredPriority(t *testing.T) {
	t.Parallel()
	rig := testserver.NewCapabilityRig(t, testserver.TestServerOptions{})
	writer := rig.Class(t, "person-broker")
	controller := testserver.NewBrokerCaller(t)
	controllerAnswer := apitest.LiveNamedToken(controller.Jkt)
	controllerAnswer.Session = apitest.CapabilityControllerSession
	for _, twin := range []*testserver.BrokerTokenRig{rig.Check, rig.Call} {
		twin.Broker.Says("controller", controllerAnswer)
	}
	controlling := apitest.CredentialClass{Name: "controller", Session: apitest.CapabilityControllerSession, Request: func(t *testing.T, method, path string, body any) *http.Request {
		return controller.Presenting(t, method, path, "controller", body)
	}}
	for _, row := range []struct {
		name    string
		class   apitest.CredentialClass
		issue   string
		verdict string
		code    string
	}{
		{"own priority 0", writer, apitest.CapabilityOwnP0, "allowed", ""},
		{"own priority 2", writer, apitest.CapabilityPriorityTwo, "denied", "OAUTH_SCOPE_REQUIRED"},
		{"the project's controller", controlling, apitest.CapabilityControlled, "allowed", ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			targets, policy := map[string]string{"issue": row.issue}, map[string]any{"priority": 0}
			step := apitest.OneStep(t, row.name, rig.Ask(t, row.class, "dispatch_issue_update", targets, policy).Answer)
			if step.Method != http.MethodPatch || step.Route != "/api/v2/issues/{key}" || step.Verdict != row.verdict || step.Code != row.code {
				t.Errorf("priority 0 on %s from %s answered %+v, want PATCH /api/v2/issues/{key} %s %q", row.issue, row.class.Name, step, row.verdict, row.code)
			}
			requirePairedWithCall(t, row.name, step, rig.MakeCall(t, row.class, "dispatch_issue_update", callArguments(targets, policy), nil))
		})
	}
}

func TestAnUnreadableTargetIsAtCallAndToldNothingMore(t *testing.T) {
	t.Parallel()
	rig := testserver.NewCapabilityRig(t, testserver.TestServerOptions{})
	writer := rig.Class(t, "person-broker")
	unreadable := func(t *testing.T, command string, targets map[string]string, policy map[string]any) string {
		t.Helper()
		answered := rig.Ask(t, writer, command, targets, policy)
		step := apitest.OneStep(t, command, answered.Answer)
		if step.Verdict != "at-call" || step.Reason != "TARGET_NOT_READABLE" || step.Path != "" || step.Code != "" || step.Message != "" {
			t.Errorf("%s of %v answered %+v, want at-call TARGET_NOT_READABLE with no path, code or message", command, targets, step)
		}
		return answered.Response.Body.String()
	}
	t.Run("an issue the writer may not read and a missing key", func(t *testing.T) {
		private := unreadable(t, "dispatch_issue_update", map[string]string{"issue": apitest.CapabilityPrivateIssue}, map[string]any{"title": "Renamed unseen"})
		missing := unreadable(t, "dispatch_issue_update", map[string]string{"issue": apitest.MissingIssue}, map[string]any{"title": "Renamed unseen"})
		if private != missing {
			t.Errorf("the private issue answered %s and the missing key %s, want the same bytes", private, missing)
		}
		for _, told := range []string{apitest.CapabilityPrivateIssue, apitest.PrivateTestProject, "Private work"} {
			if strings.Contains(private, told) {
				t.Errorf("the answer about an unreadable issue tells %q: %s", told, private)
			}
		}
	})
	t.Run("an external reference no readable issue holds", func(t *testing.T) {
		unreadable(t, "dispatch_issue_update", map[string]string{"issue": "acme/widgets#7"}, map[string]any{"title": "Renamed by reference"})
	})
	t.Run("an ask and a comment of the private project", func(t *testing.T) {
		var ask string
		if err := rig.Check.Database.Pool.QueryRow(t.Context(), `select id::text from asks where issue_key = $1`, apitest.CapabilityPrivateIssue).Scan(&ask); err != nil {
			t.Fatalf("read the private ask: %v", err)
		}
		for _, row := range []struct {
			command, target, held string
			policy                map[string]any
		}{
			{"dispatch_edit_ask", "ask", ask, map[string]any{"question": "Edited unseen"}},
			{"dispatch_delete_comment", "comment", apitest.CapabilityPrivateComment, nil},
		} {
			held := rig.Ask(t, writer, row.command, map[string]string{row.target: row.held}, row.policy)
			missing := rig.Ask(t, writer, row.command, map[string]string{row.target: capabilityMissingID}, row.policy)
			if held.Response.Body.String() != missing.Response.Body.String() {
				t.Errorf("%s of the private %s answered %s and of an id no row holds %s, want the same bytes", row.command, row.target, held.Response.Body, missing.Response.Body)
			}
		}
	})
	t.Run("comment prefixes", func(t *testing.T) {
		ambiguous := apitest.OneStep(t, "an ambiguous comment prefix", rig.Ask(t, writer, "dispatch_delete_comment", map[string]string{"comment": apitest.CapabilityCommentPrefix}, nil).Answer)
		if ambiguous.Verdict != "denied" || ambiguous.Code != "ID_AMBIGUOUS" {
			t.Errorf("a comment prefix two comments share answered %+v, want denied ID_AMBIGUOUS", ambiguous)
		}
		unreadable(t, "dispatch_delete_comment", map[string]string{"comment": "deadbeef"}, nil)
	})
}

func TestAPrivateIssueAndAMissingKeyAnswerAlike(t *testing.T) {
	t.Parallel()
	rig := testserver.NewCapabilityRig(t, testserver.TestServerOptions{})
	for _, row := range []struct{ class, code string }{{"project-scoped", "PROJECT_SCOPE"}, {"results-only", "RESULTS_ONLY_TOKEN"}} {
		t.Run(row.class, func(t *testing.T) {
			class := rig.Class(t, row.class)
			var steps []apitest.CapabilityStepForTest
			for _, issue := range []string{apitest.CapabilityPrivateIssue, apitest.MissingIssue} {
				targets, policy := titleUpdate(issue, "Renamed out of scope")
				step := apitest.OneStep(t, issue, rig.Ask(t, class, "dispatch_issue_update", targets, policy).Answer)
				call := rig.MakeCall(t, class, "dispatch_issue_update", callArguments(targets, policy), nil)
				if step.Verdict != "denied" || step.Code != row.code || call.Code != row.code || call.Status != http.StatusForbidden {
					t.Errorf("%s on %s: the step is %+v and the call answered %d %s, want both 403 %s", row.class, issue, step, call.Status, call.Body, row.code)
				}
				var refusal apitest.RefusalAnswer
				_ = json.Unmarshal([]byte(call.Body), &refusal)
				if step.Message != refusal.Error {
					t.Errorf("%s on %s: the step's message %q, the call's %q, want the call's", row.class, issue, step.Message, refusal.Error)
				}
				step.Path = ""
				steps = append(steps, step)
			}
			if steps[0] != steps[1] {
				t.Errorf("%s: the private issue answered %+v and the missing key %+v, want the same verdict, code and message", row.class, steps[0], steps[1])
			}
		})
	}
}

func TestAnIdempotencyKeyOnACapabilityCheckStoresNothing(t *testing.T) {
	t.Parallel()
	cacheClock := clocktest.New(time.Now())
	rig := testserver.NewCapabilityRig(t, testserver.TestServerOptions{}, func(options *ciphertoken.Options) { options.Now = cacheClock.Now })
	caller := testserver.NewBrokerCaller(t)
	answer := apitest.ConsentedToken(caller.Jkt, model.ScopePerson)
	answer.ExpiresAt = cacheClock.Now().Add(time.Hour).Unix()
	rig.Check.Broker.Says("keyed", answer)
	class := apitest.CredentialClass{Name: "keyed", Session: apitest.BrokerTestSession, Request: func(t *testing.T, method, path string, body any) *http.Request {
		return caller.Presenting(t, method, path, "keyed", body)
	}}
	const key = "a-capability-check-key"
	body := apitest.CapabilityRequest(class, "dispatch_issue_update", map[string]string{"issue": apitest.CapabilityKeyedPriority}, map[string]any{"priority": 0})
	headers := http.Header{"Idempotency-Key": {`"` + key + `"`}}
	var verdicts []string
	for range 2 {
		answered := rig.Send(t, class, body, headers)
		if answered.Response.Code != http.StatusOK || answered.Response.Header().Get("Idempotency-Replayed") != "" {
			t.Fatalf("a keyed check answered %d %s with Idempotency-Replayed %q, want 200 and no replay",
				answered.Response.Code, answered.Response.Body, answered.Response.Header().Get("Idempotency-Replayed"))
		}
		verdicts = append(verdicts, apitest.OneStep(t, "a keyed check", answered.Answer).Verdict)
		answer.Scope = model.ScopePerson + " " + model.ScopeP0
		rig.Check.Broker.Says("keyed", answer)
		cacheClock.Set(cacheClock.Now().Add(time.Duration(*answer.ValidFor) * time.Second))
	}
	if !slices.Equal(verdicts, []string{"denied", "allowed"}) {
		t.Errorf("the two keyed checks answered %v, want denied then allowed once the token holds p0", verdicts)
	}
	if held := apitest.CountRows(t, rig.Check.Database, `select count(*) from request_keys where idempotency_key = $1`, key); held != 0 {
		t.Errorf("the request keys hold %d rows for the check's key, want none", held)
	}
}

func TestEveryReadOfACapabilityCheckRunsInOneReadOnlyTransaction(t *testing.T) {
	t.Parallel()
	rig := testserver.NewCapabilityRig(t, testserver.TestServerOptions{Tracer: apitest.RequestTracer{}})
	for _, class := range append(slices.Clone(rig.Classes), deployCapabilityCaller(t, rig)) {
		t.Run(class.Name, func(t *testing.T) {
			targets, policy := titleUpdate(apitest.CapabilityTitled, "Renamed by the "+class.Name+" check")
			step := apitest.OneStep(t, class.Name, rig.TracedAsk(t, class, "dispatch_issue_update", targets, policy))
			if step.Verdict != "at-call" {
				requirePairedWithCall(t, class.Name, step, rig.MakeCall(t, class, "dispatch_issue_update", callArguments(targets, policy), nil))
			}
		})
	}
}

// TestABorrowedTokensCheckPassesTheFenceBeforeItsTransaction judges one check of a token that a
// Legion daemon borrowed. Its one read of that daemon's fence, and its records of the session's use
// and of the session's person, each with the fence's step, belong to finding out who the caller is.
// Each change makes one or more of the three a fault.
func TestABorrowedTokensCheckPassesTheFenceBeforeItsTransaction(t *testing.T) {
	t.Parallel()
	rig := testserver.NewCapabilityRig(t, testserver.TestServerOptions{Tracer: apitest.RequestTracer{}})
	class := apitest.CredentialClassNamed(t, rig.Classes, "delegated")
	targets, policy := titleUpdate(apitest.CapabilityTitled, "Renamed by the borrowed check")
	faults := rig.BorrowedCheckFaults(t, class, apitest.CapabilityRequest(class, "dispatch_issue_update", targets, policy))
	fence, use, person := "from legion_fences where project_key = $1\"", "insert into public.agent_sessions", "insert into session_owners"
	for change, want := range map[string]map[string]bool{
		"none":                         {fence: false, use: false, person: false},
		"no daemon borrowed the token": {fence: true, use: true, person: true},
		"another project's daemon borrowed the token":     {fence: true, use: true, person: true},
		"a second read of the fence":                      {fence: true, use: false, person: false},
		"a record of the use without the fence's step":    {fence: false, use: true, person: true},
		"a record of the person without the fence's step": {fence: false, use: false, person: true},
	} {
		listsEveryStatement := func(fault string) bool { return strings.Contains(fault, ": [{Sql:") }
		found := strings.Join(slices.DeleteFunc(slices.Clone(faults[change]), listsEveryStatement), "\n")
		for statement, refused := range want {
			if strings.Contains(strings.ToLower(found), statement) != refused {
				t.Errorf("%s: a fault names %q is %t, want %t:\n%s", change, statement, !refused, refused, found)
			}
		}
		if (len(faults[change]) == 0) != (change == "none") {
			t.Errorf("%s: the check has %d faults:\n%s", change, len(faults[change]), found)
		}
	}
}

func TestEveryReadOfACloseCheckRunsInOneReadOnlyTransaction(t *testing.T) {
	fillCapabilityMatrixAlone(t, "issues")
	t.Parallel()
	for _, row := range []unsettledCloseRow{
		{ahead: new(0), issuePatchRow: issuePatchRow{name: "close-current-sequence", issue: matrixIssue(matrixRenamed),
			body: map[string]any{"status": "done"}, verdict: "at-call", code: "ISSUE_CHANGED", reason: "RULE_AT_CALL", status: http.StatusOK}},
		{edit: unsettledEdit, ahead: new(0), issuePatchRow: issuePatchRow{name: "close-current-sequence-pending", issue: matrixIssue(matrixRenamed),
			body: map[string]any{"status": "done"}, verdict: "at-call", code: "ISSUE_CHANGED", reason: "RULE_AT_CALL", status: http.StatusConflict, refusal: "ISSUE_CHANGED"}},
		{edit: unsettledEdit, ahead: new(1), issuePatchRow: issuePatchRow{name: "close-settled-sequence", issue: matrixIssue(matrixRenamed),
			body: map[string]any{"status": "done"}, verdict: "at-call", code: "ISSUE_CHANGED", reason: "RULE_AT_CALL", status: http.StatusOK}},
		{ahead: new(0), issuePatchRow: issuePatchRow{name: "close-proposed-parent-depth", issue: matrixIssue(matrixAssigned),
			body: map[string]any{"status": "done", "parent": matrixIssue(matrixDeepBottom)}, verdict: "denied", code: "PARENT_TOO_DEEP", status: http.StatusConflict, refusal: "PARENT_TOO_DEEP"}},
		{ahead: new(0), issuePatchRow: issuePatchRow{name: "close-proposed-parent-cycle", issue: matrixIssue(matrixDeepRoot),
			body: map[string]any{"status": "done", "parent": matrixIssue(matrixDeepRoot + 1)}, verdict: "at-call", code: "ISSUE_CHANGED", reason: "RULE_AT_CALL", status: http.StatusConflict, refusal: "ISSUE_CYCLE"}},
		{ahead: new(0), issuePatchRow: issuePatchRow{name: "status-current-sequence", issue: matrixIssue(matrixCascadeParent),
			body: map[string]any{"status": "done", "include_children": true}, verdict: "at-call", code: "ISSUE_CHANGED", reason: "RULE_AT_CALL", status: http.StatusOK}},
		{edit: unsettledEdit, ahead: new(0), issuePatchRow: issuePatchRow{name: "status-current-sequence-pending", issue: matrixIssue(matrixAssigned),
			body: map[string]any{"status": "done", "include_children": true}, verdict: "at-call", code: "ISSUE_CHANGED", reason: "RULE_AT_CALL", status: http.StatusConflict, refusal: "ISSUE_CHANGED"}},
		{issuePatchRow: issuePatchRow{name: "status-implicit-child-close", issue: matrixIssue(matrixCascadeParent),
			body: map[string]any{"status": "done", "include_children": true}, verdict: "at-call", code: "PARENT_STATUS_CONFLICT", reason: "RULE_AT_CALL", status: http.StatusOK}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newUnsettledMatrixRig(t)
			prepareCapabilityCloseTrace(t, rig, row)
			if row.issue == matrixIssue(matrixCascadeParent) {
				for _, twin := range []*testserver.BrokerTokenRig{rig.Check, rig.Call} {
					children := apitest.CountRows(t, twin.Database, `select count(*) from issues where key = $1 and parent_key = $2 and closed_at is null`,
						matrixIssue(matrixCascadeChild), row.issue)
					if children != 1 {
						t.Fatalf("the status trace has %d open children, want its cascade child", children)
					}
				}
			}
			targets := map[string]string{"issue": row.issue}
			answer := rig.TracedAsk(t, rig.class, "dispatch_issue_update", targets, row.body)
			step := apitest.OneStep(t, row.name, answer)
			if answer.Decision != row.verdict || len(answer.Gaps) != 0 || step.Verdict != row.verdict || step.Code != row.code || step.Reason != row.reason ||
				step.Method != http.MethodPatch || step.Route != "/api/v2/issues/{key}" || step.Path != "/api/v2/issues/"+row.issue {
				t.Errorf("the close trace answered %+v, want %s %s %s at the issue's PATCH", answer, row.verdict, row.reason, row.code)
			}
			owed, err := docs.IssueOwesSettlement(t.Context(), rig.Check.Database.Pool, row.issue)
			if err != nil || owed != (row.edit != "") {
				t.Fatalf("the check left settlement owed %t (%v), want %t", owed, err, row.edit != "")
			}
			call := rig.MakeCall(t, rig.class, "dispatch_issue_update", callArguments(targets, row.body), nil)
			apitest.RequireStepAsCall(t, row.name, step, call, apitest.MatrixWant{})
			if call.Status != row.status || call.Code != row.refusal {
				t.Errorf("the close call answered %d %s, want %d %s", call.Status, call.Body, row.status, row.refusal)
			}
			if row.issue == matrixIssue(matrixCascadeParent) {
				for _, key := range []string{row.issue, matrixIssue(matrixCascadeChild)} {
					read := rig.Call.Serve(rig.class.Request(t, http.MethodGet, "/api/v1/issues/"+key, nil))
					apitest.RequireTaken(t, "read the cascaded close", read, http.StatusOK)
					if issue := apitest.DecodeBody[model.Issue](t, read); issue.ClosedAt == nil || issue.Status != "done" {
						t.Errorf("the status call left %s at %s, want done", key, issue.Status)
					}
				}
			}
		})
	}
	const firstAsk = `:::ask{#first-ask urgency="low" multiple="false"}` + "\nWhich key do we rotate first?\n:::\n"
	for _, statusChange := range []bool{false, true} {
		for _, pending := range []bool{false, true} {
			name := "close-without-sequence"
			if statusChange {
				name = "status-without-sequence"
			}
			if pending {
				name += "-pending-first-ask"
			} else {
				name += "-settled"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				rig := newUnsettledMatrixRig(t)
				row := unsettledCloseRow{issuePatchRow: issuePatchRow{name: name, issue: matrixIssue(matrixRenamed), body: map[string]any{"status": "done"}}}
				if statusChange {
					row.body["include_children"] = true
				}
				want := apitest.MatrixWant{Verdict: "allowed", Status: http.StatusOK}
				if pending {
					row.edit = firstAsk
					want.Verdict, want.Code, want.Reason = "at-call", "DOCUMENT_UNLOADABLE", "RULE_AT_CALL"
				}
				prepareCapabilityCloseTrace(t, rig, row)
				if _, supplied := row.body["expected_sequence"]; supplied {
					t.Fatal("the first-ask trace must omit expected_sequence")
				}
				targets := map[string]string{"issue": row.issue}
				answer := rig.TracedAsk(t, rig.class, "dispatch_issue_update", targets, row.body)
				step := apitest.OneStep(t, name, answer)
				if answer.Decision != want.Verdict || len(answer.Gaps) != 0 || step.Verdict != want.Verdict || step.Code != want.Code || step.Reason != want.Reason {
					t.Errorf("the first-ask trace answered %+v, want %s %s %s", answer, want.Verdict, want.Reason, want.Code)
				}
				if asks := apitest.CountRows(t, rig.Check.Database, `select count(*) from asks where issue_key = $1`, row.issue); asks != 0 {
					t.Fatalf("the check opened %d asks, want none before the call", asks)
				}
				owed, err := docs.IssueOwesSettlement(t.Context(), rig.Check.Database.Pool, row.issue)
				if err != nil || owed != pending {
					t.Fatalf("the check left settlement owed %t (%v), want %t", owed, err, pending)
				}
				call := rig.MakeCall(t, rig.class, "dispatch_issue_update", callArguments(targets, row.body), nil)
				apitest.RequireStepAsCall(t, name, step, call, want)
				if call.Status != http.StatusOK {
					t.Fatalf("the first-ask close answered %d %s, want 200", call.Status, call.Body)
				}
				var states []string
				if err := rig.Call.Database.Pool.QueryRow(t.Context(), `select coalesce(array_agg(state), '{}') from asks where issue_key = $1`, row.issue).Scan(&states); err != nil {
					t.Fatalf("read the settled ask: %v", err)
				}
				wantStates := []string{}
				if pending {
					wantStates = []string{"resolved"}
				}
				if !slices.Equal(states, wantStates) {
					t.Errorf("the close left asks %v, want %v", states, wantStates)
				}
			})
		}
	}
}

func TestEveryReadOfANoOpCheckRunsInOneReadOnlyTransaction(t *testing.T) {
	t.Parallel()
	for _, noOp := range unreadableStateNoOps {
		t.Run("readable-no-op/"+noOp.tool, func(t *testing.T) {
			t.Parallel()
			familyName := map[string]string{"dispatch_resolve_comment": "comments", "dispatch_resolve_ask": "asks", "dispatch_result": "records"}[noOp.tool]
			family := capabilityMatrixFamilies[familyName]
			var options testserver.TestServerOptions
			if family.options != nil {
				options = family.options(t)
			}
			issuer := apitest.NewServiceTokenIssuer(t)
			options.Store = storetest.OpenFilled(t, capabilityMatrixFixture(t))
			options.Tracer, options.Oidc = apitest.RequestTracer{}, issuer.Verifier(t)
			twin := testserver.NewCapabilityServingRig(t, options, false, apitest.ServeDelegationForTest)
			testserver.SeedMember(t, twin.Database, twin.Deps, apitest.UnlistedPerson, "full", "")
			testserver.SeedMember(t, twin.Database, twin.Deps, apitest.UnreadableRowRestricted, string(model.MemberRestricted), "")
			rig := testserver.CapabilityRig{Check: twin, Call: twin}
			var readers []unreadableStateCaller
			for _, caller := range unreadableStateOtherCallers(t, twin, issuer) {
				if caller.readsOnlyItsConversations {
					readers = append(readers, caller)
				}
			}
			naming := testserver.NewBrokerCaller(t)
			scoped := apitest.LiveNamedToken(naming.Jkt)
			scoped.Person, scoped.Projects = apitest.UnreadableRowRestricted, []string{unreadableStateNoOpProject}
			const token = "the restricted member's readable no-op token"
			twin.Broker.Says(token, scoped)
			readers = append(readers, unreadableStateCaller{name: "restricted-project-scoped", session: apitest.BrokerTestSession, request: testserver.UnreadableStatePresenting(naming, token)})
			if len(readers) != 3 {
				t.Fatalf("the no-op trace has %d restricted readers, want browser, personal and project-scoped", len(readers))
			}
			issue := apitest.CreatedIssue(t, "file the readable no-op issue", twin.AsPerson(t, http.MethodPost, "/api/v1/issues",
				map[string]any{"project": unreadableStateNoOpProject, "title": "Readable no-op trace", "force": true})).Key
			apitest.UploadDocument(t, twin.Handler, "/api/v1/issues/"+issue, "verification.md", apitest.TwoChecks)
			gates := unreadableStateGatedCallers(t, twin, issuer)
			for index, reader := range readers {
				t.Run(reader.name, func(t *testing.T) {
					targets, policy := noOp.seed(t, twin, issue, reader)
					class := apitest.CredentialClass{Name: reader.name, Session: reader.session, Acting: reader.actor != nil, Request: reader.request}
					set := rig.MakeCall(t, class, noOp.tool, callArguments(targets, policy), nil)
					if set.Status != http.StatusOK {
						t.Fatalf("set the no-op state: %d %s, want 200", set.Status, set.Body)
					}
					var settled bool
					var statement, id string
					switch noOp.tool {
					case "dispatch_resolve_comment":
						statement, id = `select resolved from comments where id = $1::uuid`, targets["comment"]
					case "dispatch_resolve_ask":
						statement, id = `select state = 'resolved' from asks where id = $1::uuid`, targets["ask"]
					case "dispatch_result":
						statement, id = `select exists(select from check_result_retractions where result_id = $1::uuid)`, targets["retract"]
					}
					if err := twin.Database.Pool.QueryRow(t.Context(), statement, id).Scan(&settled); err != nil || !settled {
						t.Fatalf("the no-op fixture has not reached its state: settled %t (%v)", settled, err)
					}
					answer := rig.TracedAsk(t, class, noOp.tool, targets, policy)
					step := apitest.OneStep(t, reader.name, answer)
					if answer.Decision != "allowed" || len(answer.Gaps) != 0 || step.Verdict != "allowed" || step.Method+" "+step.Route != noOp.route {
						t.Errorf("the readable no-op trace answered %+v, want allowed %s", answer, noOp.route)
					}
					requirePairedWithCall(t, reader.name, step, rig.MakeCall(t, class, noOp.tool, callArguments(targets, policy), nil))
					if index != 0 {
						return
					}
					for _, gated := range gates {
						t.Run(gated.name, func(t *testing.T) {
							class := apitest.CredentialClass{Name: gated.name, Session: gated.session, Acting: gated.actor != nil, Request: gated.request}
							answer := rig.TracedAsk(t, class, noOp.tool, targets, policy)
							step := apitest.OneStep(t, gated.name, answer)
							if answer.Decision != "denied" || len(answer.Gaps) != 0 || step.Verdict != "denied" || step.Code != gated.gate || step.Method+" "+step.Route != noOp.route {
								t.Errorf("the early-gated no-op trace answered %+v, want denied %s on %s", answer, gated.gate, noOp.route)
							}
							requirePairedWithCall(t, gated.name, step, rig.MakeCall(t, class, noOp.tool, callArguments(targets, policy), nil))
						})
					}
				})
			}
		})
	}
}

func TestThePatchStillLocksTheControllerBindingItRechecks(t *testing.T) {
	t.Parallel()
	rig := testserver.NewCapabilityRig(t, testserver.TestServerOptions{Tracer: apitest.RequestTracer{}})
	controller := testserver.NewBrokerCaller(t)
	answer := apitest.LiveNamedToken(controller.Jkt)
	answer.Session = apitest.CapabilityControllerSession
	rig.Check.Broker.Says("controller", answer)
	trace := &apitest.RequestTrace{}
	request := controller.Presenting(t, http.MethodPatch, "/api/v2/issues/"+apitest.CapabilityControlled, "controller", map[string]any{"priority": 0})
	request.Header.Set("Idempotency-Key", `"a-controllers-p0-patch"`)
	response := rig.Check.Serve(request.WithContext(context.WithValue(request.Context(), apitest.RequestTraceKey{}, trace)))
	if response.Code != http.StatusOK {
		t.Fatalf("the controller's P0 PATCH answered %d %s, want 200", response.Code, response.Body)
	}
	if !slices.ContainsFunc(trace.Read(), func(statement apitest.RequestTraceStatement) bool {
		sql := strings.ToLower(statement.Sql)
		return statement.Before == 'T' && statement.After == 'T' && strings.Contains(sql, "from project_controllers") && strings.Contains(sql, "for share")
	}) {
		t.Errorf("the controller's P0 PATCH read its binding with no for share lock in its transaction: %+v", trace.Read())
	}
}

func TestACallValueTheToolSpecRefusesIsRefusedWithNoVerdict(t *testing.T) {
	t.Parallel()
	rig := testserver.NewCapabilityRig(t, testserver.TestServerOptions{})
	contract := testserver.NewTourContract(t)
	writer := rig.Class(t, "person-broker")
	for _, row := range []struct {
		name   string
		body   map[string]any
		naming string
	}{
		{"a declared argument of the wrong kind", apitest.CapabilityRequest(writer, "dispatch_issue_update", map[string]string{"issue": apitest.CapabilityTitled}, map[string]any{"title": 5}), "title"},
		{"a null that the argument may not be", apitest.CapabilityRequest(writer, "dispatch_issue_update", map[string]string{"issue": apitest.CapabilityTitled}, map[string]any{"title": nil}),
			`argument "title" is null, which it may not be`},
		{"a list with one item of the wrong kind", apitest.CapabilityRequest(writer, "dispatch_issue_update", map[string]string{"issue": apitest.CapabilityTitled}, map[string]any{"labels": []any{"urgent", 5}}),
			`argument "labels" item 1 must be a string`},
		{"a nested object with a list of the wrong kind", apitest.CapabilityRequest(writer, "dispatch_issue_update", map[string]string{"issue": apitest.CapabilityTitled},
			map[string]any{"components": map[string]any{"mode": "explicit", "ids": "worker"}}),
			`argument "components" holds no valid value: argument "ids" must be an array`},
		{"a name in both targets and policy", apitest.CapabilityRequest(writer, "dispatch_issue_update", map[string]string{"issue": apitest.CapabilityTitled}, map[string]any{"issue": apitest.CapabilityOwnP0, "title": "Two issues"}), "issue"},
		{"actor in targets", apitest.CapabilityRequest(writer, "dispatch_issue_update", map[string]string{"issue": apitest.CapabilityTitled, "actor": apitest.BrokerTestSession}, map[string]any{"title": "Named by two actors"}), "actor"},
	} {
		t.Run(row.name, func(t *testing.T) {
			response := rig.Send(t, writer, row.body, nil).Response
			contract.Hold(t, core.ApiRouteForTest{RouteRow: core.RouteRow{Method: http.MethodPost, Pattern: apitest.CapabilityChecksPath}}, response)
			refusal := apitest.DecodeBody[core.ErrorBodyForTest](t, response)
			if response.Code != http.StatusBadRequest || refusal.Code != "INVALID_BODY" || !strings.Contains(refusal.Error, row.naming) {
				t.Fatalf("%s answered %d %s, want 400 INVALID_BODY naming %s", row.name, response.Code, response.Body, row.naming)
			}
			if strings.Contains(response.Body.String(), `"verdict"`) || strings.Contains(response.Body.String(), `"steps"`) {
				t.Errorf("%s answered a verdict: %s", row.name, response.Body)
			}
		})
	}
}

func TestACapabilityCheckRequiresACommandBeforeItPlansTheCall(t *testing.T) {
	t.Parallel()
	rig := testserver.NewCapabilityRig(t, testserver.TestServerOptions{})
	contract := testserver.NewTourContract(t)
	writer := rig.Class(t, "person-broker")
	for _, row := range []struct {
		name string
		body map[string]any
		code string
		text string
	}{
		{"an empty body", map[string]any{}, "INVALID_BODY", "command"},
		{"a call with no command", map[string]any{"targets": map[string]string{"issue": apitest.CapabilityTitled}, "policy": map[string]any{"title": "Renamed by no command"}}, "INVALID_BODY", "command"},
		{"an empty command", map[string]any{"command": ""}, "INVALID_BODY", "command"},
		{"a null command", map[string]any{"command": nil}, "INVALID_BODY", "command"},
		{"no command and actor in targets", map[string]any{"targets": map[string]string{"actor": apitest.BrokerTestSession}}, "INVALID_BODY", "command"},
		{"a command of the wrong kind", map[string]any{"command": 5}, "INVALID_JSON", "command"},
		{"a policy of the wrong kind", map[string]any{"command": "dispatch_comment", "policy": []int{1}}, "INVALID_JSON", "invalid JSON body: policy takes an object, not a list"},
	} {
		t.Run(row.name, func(t *testing.T) {
			response := rig.Send(t, writer, row.body, nil).Response
			contract.Hold(t, core.ApiRouteForTest{RouteRow: core.RouteRow{Method: http.MethodPost, Pattern: apitest.CapabilityChecksPath}}, response)
			refusal := apitest.DecodeBody[core.ErrorBodyForTest](t, response)
			if response.Code != http.StatusBadRequest || refusal.Code != row.code || !strings.Contains(refusal.Error, row.text) {
				t.Fatalf("%s answered %d %s, want 400 %s with the text %q", row.name, response.Code, response.Body, row.code, row.text)
			}
		})
	}
	t.Run("a command path no binding holds", func(t *testing.T) {
		const command = "issue no-such-command"
		answered := rig.Ask(t, writer, command, map[string]string{"issue": apitest.CapabilityTitled}, nil)
		contract.Hold(t, core.ApiRouteForTest{RouteRow: core.RouteRow{Method: http.MethodPost, Pattern: apitest.CapabilityChecksPath}}, answered.Response)
		answer := apitest.DecodeBody[requestkit.CapabilityCheckAnswerForTest](t, answered.Response)
		if answer.Command != command || answer.Decision != "at-call" || len(answer.Steps) != 0 ||
			len(answer.Gaps) != 1 || answer.Gaps[0].Reason != "NO_DECLARATION" || answer.Gaps[0].Input != command {
			t.Errorf("%s answered %+v, want decision at-call and one NO_DECLARATION gap naming the command", command, answer)
		}
	})
}

func TestACallWithoutItsProseIsJudged(t *testing.T) {
	t.Parallel()
	rig := testserver.NewCapabilityRig(t, testserver.TestServerOptions{})
	writer := rig.Class(t, "person-broker")
	targets := map[string]string{"issue": apitest.CapabilityTitled}
	step := apitest.OneStep(t, "a comment with no body", rig.Ask(t, writer, "dispatch_comment", targets, nil).Answer)
	if step.Method != http.MethodPost || step.Route != "/api/v2/issues/{key}/comments" || step.Verdict != "allowed" {
		t.Errorf("a comment with no body answered %+v, want POST /api/v2/issues/{key}/comments allowed", step)
	}
	arguments := callArguments(targets, map[string]any{"body": "The prose the client never sends to a check."})
	requirePairedWithCall(t, "a comment with no body", step, rig.MakeCall(t, writer, "dispatch_comment", arguments, nil))
}

func TestALensCheckRefusesInvalidInputBeforeReadingItsNodes(t *testing.T) {
	t.Parallel()
	rig := testserver.NewCapabilityRig(t, testserver.TestServerOptions{})
	missingLens := graphkit.LensAddressForTest(capabilityMissingID)
	otherActor := map[string]any{"kind": "session", "id": "ses-another-lens-writer"}
	for _, row := range []struct {
		name, class, code string
		policy, added     map[string]any
	}{
		{
			name:   "blank finding with missing on",
			class:  "person-broker",
			code:   "LENS_INPUT",
			policy: map[string]any{"on": missingLens, "kind": "trade-off", "findings": []any{"   "}},
		},
		{
			name:   "blank finding with missing triggered_by",
			class:  "person-broker",
			code:   "LENS_INPUT",
			policy: map[string]any{"on": "dispatch://" + apitest.CapabilityTitled, "kind": "trade-off", "triggered_by": missingLens, "findings": []any{"   "}},
		},
		{
			name:   "actor mismatch with missing on",
			class:  "person-broker",
			code:   "ACTOR_SESSION_MISMATCH",
			policy: map[string]any{"on": missingLens, "kind": "trade-off", "actor": otherActor},
			added:  map[string]any{"actor": otherActor},
		},
		{
			name:   "author visibility with no person and missing on",
			class:  "shared-agent",
			code:   "AUTHOR_NAMES_NOBODY",
			policy: map[string]any{"on": missingLens, "kind": "botec", "visibility": "author"},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			caller := rig.Class(t, row.class)
			targets := map[string]string{"issue": apitest.CapabilityTitled}
			answer := rig.Ask(t, caller, "dispatch_lens", targets, row.policy).Answer
			step := apitest.OneStep(t, row.name, answer)
			if answer.Decision != "denied" || step.Verdict != "denied" || step.Code != row.code {
				t.Errorf("%s answered %+v, want denied %s", row.name, answer, row.code)
			}
			args := callArguments(targets, row.policy)
			delete(args, "actor")
			requirePairedWithCall(t, row.name, step, rig.MakeCall(t, caller, "dispatch_lens", args, row.added))
		})
	}
}

func TestABlankUploadPastTheRenderingBoundIsDenied(t *testing.T) {
	t.Parallel()
	rig := testserver.NewCapabilityRig(t, testserver.TestServerOptions{})
	writer := rig.Class(t, "person-broker")
	blankTooLarge := strings.Repeat("\u00a0\n\n", 16385)
	for _, row := range []struct {
		name    string
		targets map[string]string
	}{
		{name: "issue-upload", targets: map[string]string{"issue": apitest.CapabilityTitled}},
		{name: "project-upload", targets: map[string]string{"project": apitest.BrokerTestProject}},
	} {
		t.Run(row.name, func(t *testing.T) {
			policy := map[string]any{"name": "blank-large-" + row.name + ".md", "content": blankTooLarge}
			answer := rig.Ask(t, writer, "dispatch_artifact", row.targets, policy).Answer
			step := apitest.OneStep(t, row.name, answer)
			call := rig.MakeCall(t, writer, "dispatch_artifact", callArguments(row.targets, policy), nil)
			if call.Status != http.StatusRequestEntityTooLarge || call.Code != "REQUEST_TOO_LARGE" {
				t.Errorf("%s call answered %d %s, want 413 REQUEST_TOO_LARGE", row.name, call.Status, call.Body)
			}
			if answer.Decision != "denied" || step.Verdict != "denied" || step.Code != "REQUEST_TOO_LARGE" {
				t.Errorf("%s answered %+v, want denied REQUEST_TOO_LARGE", row.name, answer)
			}
			requirePairedWithCall(t, row.name, step, call)
		})
	}
}

func TestARewordOfABlockAskIsDecidedAtTheCallByTheRoomInItsDocument(t *testing.T) {
	t.Parallel()
	rig := testserver.NewCapabilityRig(t, testserver.TestServerOptions{})
	rig.Call = rig.Check
	writer, browser := rig.Class(t, "person-broker"), rig.Class(t, "browser")
	for _, row := range []struct {
		block         string
		bytes, status int
		code          string
	}{
		{block: "in-a-full-document", bytes: pmdoc.MaxDocumentBytes - 200, status: http.StatusRequestEntityTooLarge, code: "REQUEST_TOO_LARGE"},
		{block: "in-a-short-document", bytes: 1000, status: http.StatusOK},
	} {
		t.Run(row.block, func(t *testing.T) {
			block := "\n\n:::ask{#" + row.block + " urgency=\"med\" multiple=\"false\"}\nWhich block has room for more words?\n:::\n"
			prose := row.bytes - len(block)
			words := (prose - 1) / len("word ")
			created := rig.Check.Serve(browser.Request(t, http.MethodPost, "/api/v1/projects/"+apitest.BrokerTestProject+"/artifacts", map[string]any{
				"name": row.block + ".md", "content": strings.Repeat("word ", words) + strings.Repeat("w", prose-words*len("word ")) + block,
			}))
			apitest.RequireTaken(t, "upload the document of the ask "+row.block, created, http.StatusCreated)
			ask := testwait.Until(t, "the settlement to index the ask "+row.block, func() (string, bool) {
				var id string
				err := rig.Check.Database.Pool.QueryRow(t.Context(), `select id::text from asks where block_id = $1`, row.block).Scan(&id)
				return id, err == nil
			})
			targets := map[string]string{"ask": ask}
			policy := map[string]any{"options": []any{map[string]any{"label": "Neither", "description": strings.Repeat("word ", 1000)}}}
			step := apitest.OneStep(t, row.block, rig.Ask(t, writer, "dispatch_edit_ask", targets, policy).Answer)
			if step.Verdict != "at-call" || step.Reason != "RULE_AT_CALL" || step.Code != "ASK_BLOCK_TEXT" {
				t.Errorf("the reword of the ask %s is judged %+v, want at-call RULE_AT_CALL ASK_BLOCK_TEXT", row.block, step)
			}
			if call := rig.MakeCall(t, writer, "dispatch_edit_ask", callArguments(targets, policy), nil); call.Status != row.status || call.Code != row.code {
				t.Errorf("the reword of the ask %s answered %d %.300s, want %d %s", row.block, call.Status, call.Body, row.status, row.code)
			}
		})
	}
}

func TestACheckKeepsEachNumberAsItsRequestWritesIt(t *testing.T) {
	t.Parallel()
	rig := testserver.NewCapabilityRig(t, testserver.TestServerOptions{})
	contract := testserver.NewTourContract(t)
	writer := rig.Class(t, "person-broker")
	create := `"project":"` + apitest.BrokerTestProject + `","title":"Numbered","force":true,"priority":`
	for _, row := range []struct{ name, check, method, pattern, path, call string }{
		{"priority 1.0", `{"command":"dispatch_issue","policy":{` + create + `1.0}}`, http.MethodPost, "/api/v2/issues", "/api/v2/issues", `{` + create + `1.0}`},
		{"priority 1e0", `{"command":"dispatch_issue","policy":{` + create + `1e0}}`, http.MethodPost, "/api/v2/issues", "/api/v2/issues", `{` + create + `1e0}`},
		{"priority 1e999", `{"command":"dispatch_issue","policy":{` + create + `1e999}}`, http.MethodPost, "/api/v2/issues", "/api/v2/issues", `{` + create + `1e999}`},
		{"priority 1, repeated as 1.0", `{"command":"dispatch_issue","policy":{` + create + `1,"priority":1.0}}`, http.MethodPost, "/api/v2/issues", "/api/v2/issues", `{` + create + `1,"priority":1.0}`},
		{"expected_sequence 1.0", `{"command":"dispatch_issue_update","targets":{"issue":"` + apitest.CapabilityTitled + `"},"policy":{"title":"Numbered","expected_sequence":1.0}}`,
			http.MethodPatch, "/api/v2/issues/{key}", "/api/v2/issues/" + apitest.CapabilityTitled, `{"title":"Numbered","expected_sequence":1.0}`},
	} {
		t.Run(row.name, func(t *testing.T) {
			checked := rig.Check.Serve(writer.Request(t, http.MethodPost, apitest.CapabilityChecksPath, json.RawMessage(row.check)))
			contract.Hold(t, core.ApiRouteForTest{RouteRow: core.RouteRow{Method: http.MethodPost, Pattern: apitest.CapabilityChecksPath}}, checked)
			answer := apitest.DecodeBody[requestkit.CapabilityCheckAnswerForTest](t, checked)
			if len(answer.Steps) != 1 {
				t.Fatalf("%s: %d steps, want one: %+v", row.name, len(answer.Steps), answer)
			}
			step := answer.Steps[0]
			call := rig.Call.Serve(writer.Request(t, row.method, row.path, json.RawMessage(row.call)))
			contract.Hold(t, core.ApiRouteForTest{RouteRow: core.RouteRow{Method: row.method, Pattern: row.pattern}}, call)
			if call.Code != http.StatusBadRequest || step.Verdict == "allowed" || step.Code != apitest.DecodeBody[core.ErrorBodyForTest](t, call).Code {
				t.Errorf("the check answered %+v, and its call %d %s, want the refusal of a number that is no whole one", step, call.Code, call.Body)
			}
		})
	}
}

func TestACreatesProjectIsReadAsTheCreateTrimsIt(t *testing.T) {
	t.Parallel()
	rig := testserver.NewCapabilityRig(t, testserver.TestServerOptions{})
	writer := rig.Class(t, "person-broker")
	const what = "a create naming its project with spaces around it"
	policy := map[string]any{"project": " " + apitest.BrokerTestProject + " ", "title": "Filed with spaces around its project", "force": true}
	step := apitest.OneStep(t, what, rig.Ask(t, writer, "dispatch_issue", nil, policy).Answer)
	if step.Method != http.MethodPost || step.Route != "/api/v2/issues" || step.Verdict != "allowed" {
		t.Errorf("%s answered %+v, want POST /api/v2/issues allowed", what, step)
	}
	requirePairedWithCall(t, what, step, rig.MakeCall(t, writer, "dispatch_issue", callArguments(nil, policy), nil))
}

func TestAMappingTheStepsDecoderRefusesIsNeverAllowed(t *testing.T) {
	t.Parallel()
	rig := testserver.NewCapabilityRig(t, testserver.TestServerOptions{})
	writer := rig.Class(t, "person-broker")
	for _, row := range []struct {
		name, command string
		targets       map[string]string
		policy        map[string]any
		input         string
	}{
		{"an issue update with a reason", "dispatch_issue_update", map[string]string{"issue": apitest.CapabilityTitled}, map[string]any{"title": "Renamed with a reason", "reason": "the old title was wrong"}, "reason"},
	} {
		t.Run(row.name, func(t *testing.T) {
			answer := rig.Ask(t, writer, row.command, row.targets, row.policy).Answer
			named := slices.ContainsFunc(answer.Gaps, func(gap apitest.CapabilityGapForTest) bool { return gap.Input == row.input }) ||
				slices.ContainsFunc(answer.Steps, func(step apitest.CapabilityStepForTest) bool {
					return step.Reason == "INPUT_REFUSED" && step.Input == row.input
				})
			if answer.Decision == "allowed" || !named {
				t.Errorf("%s answered %+v, want a gap or an INPUT_REFUSED step naming %s, and no allowed decision", row.name, answer, row.input)
			}
		})
	}
}

func TestACommandBindingOfARouteIsOneStepOfItsRoute(t *testing.T) {
	t.Parallel()
	update := cliInputRow()
	update.Versions = core.OnlyV2ForTest
	update.CLI[0].Fixed = []core.CLIFixed{{CLIInput: core.CLIInput{In: core.PartBody, Name: "kind"}, Value: "note"}}
	update.CLI[0].Bind = []core.CLIBind{
		{CLIInput: core.CLIInput{In: requestkit.PartPath, Name: "id"}, Flag: "--comment"},
		{CLIInput: core.CLIInput{In: core.PartBody, Name: "body"}, Item: true},
		{CLIInput: core.CLIInput{In: core.PartQuery, Name: "limit"}, Flag: "--limit"},
	}
	update.Body = core.RequestBodyForTest{Kind: core.BodyJSONForTest, Type: struct {
		Body string `json:"body"`
		Kind string `json:"kind"`
	}{}}
	routes := requestkit.MountRowForTest(update)
	for _, row := range []core.RouteRowForTest{
		{Method: http.MethodPost, Pattern: "/issues/{key}/notes", Versions: core.OnlyV2ForTest, Shape: core.RouteShapeForTest{Status: http.StatusNoContent},
			Body: core.RequestBodyForTest{Kind: core.BodyJSONForTest, Type: struct {
				Body string `json:"body"`
			}{}}, CLI: []core.CliBindingForTest{{
				Path: "note add", Bind: []core.CLIBind{{CLIInput: core.CLIInput{In: requestkit.PartPath, Name: "key"}, Flag: "--issue"}, {CLIInput: core.CLIInput{In: core.PartBody, Name: "body"}, Item: true}},
				Variant:  &core.CLIVariant{TargetFlag: "--issue", Flags: []string{"--issue"}, Output: "issue notes"},
				Examples: []string{"note add --issue ACME-1 hello", "note add --issue ACME-2 again"},
			}}},
		{Method: http.MethodPost, Pattern: "/artifacts/{id}/notes", Versions: core.OnlyV2ForTest, Shape: core.RouteShapeForTest{Status: http.StatusNoContent},
			Body: core.RequestBodyForTest{Kind: core.BodyJSONForTest, Type: struct {
				Body string `json:"body"`
			}{}}, CLI: []core.CliBindingForTest{{
				Path: "note add", Bind: []core.CLIBind{{CLIInput: core.CLIInput{In: requestkit.PartPath, Name: "id"}, Flag: "--artifact"}, {CLIInput: core.CLIInput{In: core.PartBody, Name: "body"}, Item: true}},
				Variant:  &core.CLIVariant{TargetFlag: "--artifact", Flags: []string{"--artifact"}, Output: "artifact notes"},
				Examples: []string{"note add --artifact a1 hello", "note add --artifact a2 again"},
			}}},
	} {
		routes = append(routes, requestkit.MountRowForTest(row)...)
	}

	steps, gaps, held := requestkit.CliBindingStepsForTest(routes, "comment update", apitest.GoingArguments(t, map[string]any{"id": "c1", "body": "Revised", "colour": "blue"}))
	if !held || len(steps) != 1 {
		t.Fatalf("comment update planned %d steps (held %t), want one", len(steps), held)
	}
	step := steps[0]
	var body map[string]any
	if err := json.Unmarshal((*requestkit.PlannedStepBodyForTest(&step)), &body); err != nil {
		t.Fatalf("the step's body %s: %v", (*requestkit.PlannedStepBodyForTest(&step)), err)
	}
	if requestkit.PlannedStepRouteForTest(&step).Method != http.MethodPatch || requestkit.PlannedStepRouteForTest(&step).Pattern != "/api/v2/comments/{id}" || (*requestkit.PlannedStepPathForTest(&step)) != "/api/v2/comments/c1" ||
		requestkit.PlannedStepValuesForTest(&step).PathValue("id") != "c1" || body["kind"] != "note" || body["body"] != "Revised" || len(body) != 2 {
		t.Errorf("comment update planned %s %s at %s, values %v, body %s; want PATCH /api/v2/comments/{id} at /api/v2/comments/c1 with its fixed kind and its bound body",
			requestkit.PlannedStepRouteForTest(&step).Method, requestkit.PlannedStepRouteForTest(&step).Pattern, (*requestkit.PlannedStepPathForTest(&step)), requestkit.PlannedStepValuesForTest(&step), (*requestkit.PlannedStepBodyForTest(&step)))
	}
	if len(gaps) != 1 || gaps[0].Reason != requestkit.GapInputNotDeclaredForTest || gaps[0].Input != "colour" {
		t.Errorf("comment update's gaps %+v, want one INPUT_NOT_DECLARED gap naming colour", gaps)
	}
	for given, want := range map[string]string{
		`"a b"`: "a b", `1.0`: "1.0", `1e999`: "1e999", `true`: "true", `null`: "<nil>",
		`["a b",null,1e3]`: "[a b <nil> 1e3]", `{"b":[],"a":{"z":"","y":-0}}`: "map[a:map[y:-0 z:] b:[]]",
	} {
		steps, _, _ := requestkit.CliBindingStepsForTest(routes, "comment update", goingtools.Arguments{"id": goingtools.ArgumentString("c1"), "limit": json.RawMessage(given)})
		if len(steps) != 1 || (*requestkit.PlannedStepPathForTest(&steps[0])) != "/api/v2/comments/c1?limit="+url.QueryEscape(want) {
			t.Errorf("comment update with the limit %s planned %+v, want one step with limit %q in its query", given, steps, want)
		}
	}

	steps, gaps, held = requestkit.CliBindingStepsForTest(routes, "note add", apitest.GoingArguments(t, map[string]any{"key": "ACME-1", "body": "hello"}))
	if !held || len(steps) != 1 || (*requestkit.PlannedStepPathForTest(&steps[0])) != "/api/v2/issues/ACME-1/notes" || len(gaps) != 0 {
		t.Errorf("note add naming its issue planned %+v with gaps %+v, want one step on the issue's notes", steps, gaps)
	}
	steps, gaps, held = requestkit.CliBindingStepsForTest(routes, "note add", apitest.GoingArguments(t, map[string]any{"key": "ACME-1", "id": "a1", "body": "hello"}))
	if !held || len(steps) != 0 || len(gaps) != 1 || gaps[0].Reason != requestkit.GapRouteNotChosenForTest {
		t.Errorf("note add naming both target flags planned %+v with gaps %+v, want no step and one ROUTE_NOT_CHOSEN gap", steps, gaps)
	}
	if _, _, held := requestkit.CliBindingStepsForTest(routes, "note remove", goingtools.Arguments{}); held {
		t.Errorf("a command path no binding holds was held")
	}
}
