//go:build testhooks

package rest_test

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestABodyPastItsRoutesBoundIsRefused(t *testing.T) {
	t.Parallel()
	rig := testserver.NewWriteRig(t, testserver.TestServerOptions{})
	f := newJudgeDispatchFixture(t)
	serviceRig := testserver.WriteRig{BrokerTokenRig: f.rig.BrokerTokenRig}
	serviceIssue := f.rig.Issue(t, apitest.BrokerTestProject, "A service token's oversized title update", nil)
	title := strings.Repeat("<", int(core.MaxJSONRequestBytesForTest)/len(`\u003c`)+1)
	tooLarge := apitest.CallAnswers(http.StatusRequestEntityTooLarge, "REQUEST_TOO_LARGE")
	for _, row := range []struct {
		rig   testserver.WriteRig
		class apitest.CredentialClass
		issue string
		want  apitest.CallWant
	}{
		{rig, rig.Class(t, "person-broker"), apitest.WriteIssueTitled, tooLarge},
		{rig, rig.Class(t, "read-only-broker"), apitest.WriteIssueTitled, tooLarge},
		{rig, rig.Class(t, "project-scoped"), apitest.WriteIssuePrivate, tooLarge},
		{serviceRig, f.Class(judgeFixtureService), serviceIssue, apitest.CallAnswers(http.StatusUnauthorized, "UNAUTHORIZED")},
		{serviceRig, f.Class(publisherFixtureService), serviceIssue, tooLarge},
	} {
		t.Run(row.class.Name, func(t *testing.T) {
			call := row.rig.MakeCall(t, row.class, "dispatch_issue_update", map[string]any{"issue": row.issue, "title": title}, nil)
			apitest.RequireCall(t, row.class.Name+"'s title past the bound on "+row.issue, call, row.want)
		})
	}
}

func TestThePriorityZeroRuleReadsTheStoredPriority(t *testing.T) {
	t.Parallel()
	rig := testserver.NewWriteRig(t, testserver.TestServerOptions{})
	writer := rig.Class(t, "person-broker")
	controller := testserver.NewBrokerCaller(t)
	controllerAnswer := apitest.LiveNamedToken(controller.Jkt)
	controllerAnswer.Session = apitest.WriteControllerSession
	rig.Broker.Says("controller", controllerAnswer)
	controlling := apitest.CredentialClass{Name: "controller", Session: apitest.WriteControllerSession, Request: func(t *testing.T, method, path string, body any) *http.Request {
		return controller.Presenting(t, method, path, "controller", body)
	}}
	for _, row := range []struct {
		name  string
		class apitest.CredentialClass
		issue string
		want  apitest.CallWant
	}{
		{"own priority 0", writer, apitest.WriteIssueOwnP0, apitest.CallTaken()},
		{"own priority 2", writer, apitest.WriteIssuePriorityTwo, apitest.CallRefused("OAUTH_SCOPE_REQUIRED")},
		{"the project's controller", controlling, apitest.WriteIssueControlled, apitest.CallTaken()},
	} {
		t.Run(row.name, func(t *testing.T) {
			apitest.RequireCall(t, row.name, rig.MakeCall(t, row.class, "dispatch_issue_update", map[string]any{"issue": row.issue, "priority": 0}, nil), row.want)
		})
	}
}

func TestAPrivateIssueAndAMissingKeyAnswerAlike(t *testing.T) {
	t.Parallel()
	rig := testserver.NewWriteRig(t, testserver.TestServerOptions{})
	for class, code := range map[string]string{"project-scoped": "PROJECT_SCOPE", "results-only": "RESULTS_ONLY_TOKEN"} {
		t.Run(class, func(t *testing.T) {
			bodies := map[string]string{}
			for _, issue := range []string{apitest.WriteIssuePrivate, apitest.MissingIssue} {
				call := rig.MakeCall(t, rig.Class(t, class), "dispatch_issue_update", map[string]any{"issue": issue, "title": "Renamed out of scope"}, nil)
				apitest.RequireCall(t, class+" on "+issue, call, apitest.CallAnswers(http.StatusForbidden, code))
				bodies[issue] = strings.ReplaceAll(call.Body, issue, "<issue>")
			}
			if private, missing := bodies[apitest.WriteIssuePrivate], bodies[apitest.MissingIssue]; private != missing {
				t.Errorf("%s: the private issue answered %s and the missing key %s, want the same words", class, private, missing)
			}
		})
	}
}

func TestAWriteThatChangesNothingIsTakenAgain(t *testing.T) {
	t.Parallel()
	for _, noOp := range unreadableStateNoOps {
		t.Run(noOp.tool, func(t *testing.T) {
			t.Parallel()
			familyName := map[string]string{"dispatch_resolve_comment": "comments", "dispatch_resolve_ask": "asks", "dispatch_result": "records"}[noOp.tool]
			family := writeMatrixFamilies[familyName]
			var options testserver.TestServerOptions
			if family.options != nil {
				options = family.options(t)
			}
			issuer := apitest.NewServiceTokenIssuer(t)
			options.Store = storetest.OpenFilled(t, writeMatrixFixture(t))
			options.Oidc = issuer.Verifier(t)
			served := testserver.NewWriteServingRig(t, options, apitest.ServeDelegationForTest)
			rig := testserver.WriteRig{BrokerTokenRig: served}
			testserver.SeedMember(t, rig.Database, rig.Deps, apitest.UnlistedPerson, "full", "")
			testserver.SeedMember(t, rig.Database, rig.Deps, apitest.UnreadableRowRestricted, string(model.MemberRestricted), "")
			var readers []unreadableStateCaller
			for _, caller := range unreadableStateOtherCallers(t, rig.BrokerTokenRig, issuer) {
				if caller.readsOnlyItsConversations {
					readers = append(readers, caller)
				}
			}
			naming := testserver.NewBrokerCaller(t)
			scoped := apitest.LiveNamedToken(naming.Jkt)
			scoped.Person, scoped.Projects = apitest.UnreadableRowRestricted, []string{unreadableStateNoOpProject}
			const token = "the restricted member's readable no-op token"
			rig.Broker.Says(token, scoped)
			readers = append(readers, unreadableStateCaller{name: "restricted-project-scoped", session: apitest.BrokerTestSession, request: testserver.UnreadableStatePresenting(naming, token)})
			if len(readers) != 3 {
				t.Fatalf("the no-op has %d restricted readers, want browser, personal and project-scoped", len(readers))
			}
			issue := apitest.CreatedIssue(t, "file the issue", rig.AsPerson(t, http.MethodPost, "/api/v1/issues",
				map[string]any{"project": unreadableStateNoOpProject, "title": "A write sent twice", "force": true})).Key
			apitest.UploadDocument(t, rig.Handler, "/api/v1/issues/"+issue, "verification.md", apitest.TwoChecks)
			gates := unreadableStateGatedCallers(t, rig.BrokerTokenRig, issuer)
			for index, reader := range readers {
				t.Run(reader.name, func(t *testing.T) {
					targets, policy := noOp.seed(t, rig.BrokerTokenRig, issue, reader)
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
					if err := rig.Database.Pool.QueryRow(t.Context(), statement, id).Scan(&settled); err != nil || !settled {
						t.Fatalf("the no-op fixture has not reached its state: settled %t (%v)", settled, err)
					}
					apitest.RequireCall(t, reader.name, rig.MakeCall(t, class, noOp.tool, callArguments(targets, policy), nil), apitest.CallTaken())
					if index != 0 {
						return
					}
					for _, gated := range gates {
						t.Run(gated.name, func(t *testing.T) {
							class := apitest.CredentialClass{Name: gated.name, Session: gated.session, Acting: gated.actor != nil, Request: gated.request}
							apitest.RequireCall(t, gated.name, rig.MakeCall(t, class, noOp.tool, callArguments(targets, policy), nil), apitest.CallRefused(gated.gate))
						})
					}
				})
			}
		})
	}
}

func TestThePatchStillLocksTheControllerBindingItRechecks(t *testing.T) {
	t.Parallel()
	rig := testserver.NewWriteRig(t, testserver.TestServerOptions{Tracer: apitest.RequestTracer{}})
	controller := testserver.NewBrokerCaller(t)
	answer := apitest.LiveNamedToken(controller.Jkt)
	answer.Session = apitest.WriteControllerSession
	rig.Broker.Says("controller", answer)
	trace := &apitest.RequestTrace{}
	request := controller.Presenting(t, http.MethodPatch, "/api/v2/issues/"+apitest.WriteIssueControlled, "controller", map[string]any{"priority": 0})
	request.Header.Set("Idempotency-Key", `"a-controllers-p0-patch"`)
	response := rig.Serve(request.WithContext(context.WithValue(request.Context(), apitest.RequestTraceKey{}, trace)))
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

func TestALensRefusesInvalidInputBeforeReadingItsNodes(t *testing.T) {
	t.Parallel()
	rig := testserver.NewWriteRig(t, testserver.TestServerOptions{})
	missingLens := core.LensAddressForTest(writeMissingID)
	for _, row := range []struct {
		name, class, code string
		arguments, added  map[string]any
	}{
		{name: "blank finding with missing on", class: "person-broker", code: "LENS_INPUT",
			arguments: map[string]any{"on": missingLens, "kind": "trade-off", "findings": []any{"   "}}},
		{name: "blank finding with missing triggered_by", class: "person-broker", code: "LENS_INPUT",
			arguments: map[string]any{"on": "dispatch://" + apitest.WriteIssueTitled, "kind": "trade-off", "triggered_by": missingLens, "findings": []any{"   "}}},
		{name: "actor mismatch with missing on", class: "person-broker", code: "ACTOR_SESSION_MISMATCH",
			arguments: map[string]any{"on": missingLens, "kind": "trade-off"},
			added:     map[string]any{"actor": map[string]any{"kind": "session", "id": "ses-another-lens-writer"}}},
		{name: "author visibility with no person and missing on", class: "shared-agent", code: "AUTHOR_NAMES_NOBODY",
			arguments: map[string]any{"on": missingLens, "kind": "botec", "visibility": "author"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			arguments := mergeMap(row.arguments, map[string]any{"issue": apitest.WriteIssueTitled})
			apitest.RequireCall(t, row.name, rig.MakeCall(t, rig.Class(t, row.class), "dispatch_lens", arguments, row.added), apitest.CallRefused(row.code))
		})
	}
}

func TestABlankUploadPastTheRenderingBoundIsRefused(t *testing.T) {
	t.Parallel()
	rig := testserver.NewWriteRig(t, testserver.TestServerOptions{})
	for target, key := range map[string]string{"issue": apitest.WriteIssueTitled, "project": apitest.BrokerTestProject} {
		t.Run(target, func(t *testing.T) {
			call := rig.MakeCall(t, rig.Class(t, "person-broker"), "dispatch_artifact", map[string]any{
				target: key, "name": "blank-large-" + target + ".md", "content": strings.Repeat("\u00a0\n\n", 16385),
			}, nil)
			apitest.RequireCall(t, "a blank upload to the "+target, call, apitest.CallAnswers(http.StatusRequestEntityTooLarge, "REQUEST_TOO_LARGE"))
		})
	}
}

func TestARewordOfABlockAskNeedsRoomInItsDocument(t *testing.T) {
	t.Parallel()
	rig := testserver.NewWriteRig(t, testserver.TestServerOptions{})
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
			created := rig.Serve(browser.Request(t, http.MethodPost, "/api/v1/projects/"+apitest.BrokerTestProject+"/artifacts", map[string]any{
				"name": row.block + ".md", "content": strings.Repeat("word ", words) + strings.Repeat("w", prose-words*len("word ")) + block,
			}))
			apitest.RequireTaken(t, "upload the document of the ask "+row.block, created, http.StatusCreated)
			ask := testwait.Until(t, "the settlement to index the ask "+row.block, func() (string, bool) {
				var id string
				err := rig.Database.Pool.QueryRow(t.Context(), `select id::text from asks where block_id = $1`, row.block).Scan(&id)
				return id, err == nil
			})
			call := rig.MakeCall(t, writer, "dispatch_edit_ask", map[string]any{
				"ask": ask, "options": []any{map[string]any{"label": "Neither", "description": strings.Repeat("word ", 1000)}},
			}, nil)
			apitest.RequireCall(t, "the reword of the ask "+row.block, call, apitest.CallAnswers(row.status, row.code))
		})
	}
}

func TestANumberThatIsNoWholeOneIsRefused(t *testing.T) {
	t.Parallel()
	rig := testserver.NewWriteRig(t, testserver.TestServerOptions{})
	contract := testserver.NewTourContract(t)
	writer := rig.Class(t, "person-broker")
	create := `{"project":"` + apitest.BrokerTestProject + `","title":"Numbered","force":true,"priority":`
	for _, row := range []struct{ name, method, pattern, path, body string }{
		{"priority 1.0", http.MethodPost, "/api/v2/issues", "/api/v2/issues", create + `1.0}`},
		{"priority 1e0", http.MethodPost, "/api/v2/issues", "/api/v2/issues", create + `1e0}`},
		{"priority 1e999", http.MethodPost, "/api/v2/issues", "/api/v2/issues", create + `1e999}`},
		{"priority 1, repeated as 1.0", http.MethodPost, "/api/v2/issues", "/api/v2/issues", create + `1,"priority":1.0}`},
		{"expected_sequence 1.0", http.MethodPatch, "/api/v2/issues/{key}", "/api/v2/issues/" + apitest.WriteIssueTitled, `{"title":"Numbered","expected_sequence":1.0}`},
	} {
		t.Run(row.name, func(t *testing.T) {
			response := rig.Serve(writer.Request(t, row.method, row.path, json.RawMessage(row.body)))
			contract.Hold(t, core.ApiRouteForTest{RouteRow: core.RouteRow{Method: row.method, Pattern: row.pattern}}, response)
			if response.Code != http.StatusBadRequest {
				t.Errorf("%s answered %d %s, want 400", row.name, response.Code, response.Body)
			}
		})
	}
}

func TestACreateTrimsTheProjectItNames(t *testing.T) {
	t.Parallel()
	rig := testserver.NewWriteRig(t, testserver.TestServerOptions{})
	call := rig.MakeCall(t, rig.Class(t, "person-broker"), "dispatch_issue", map[string]any{
		"project": " " + apitest.BrokerTestProject + " ", "title": "Filed with spaces around its project", "force": true,
	}, nil)
	apitest.RequireCall(t, "a create naming its project with spaces around it", call, apitest.CallTaken())
}
