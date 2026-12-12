package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/reviewer"
)

func requireRulesRefusalLikeTarget(t *testing.T, what, code string, target, rules *httptest.ResponseRecorder) {
	t.Helper()
	if target.Code != http.StatusForbidden {
		t.Fatalf("%s: target returned %d %s, want its authorization refusal", what, target.Code, target.Body.String())
	}
	if rules.Code != target.Code || rules.Body.String() != target.Body.String() {
		t.Fatalf("%s: rules returned %d %s; target returned %d %s", what, rules.Code, rules.Body.String(), target.Code, target.Body.String())
	}
	var answer struct {
		Code string `json:"code"`
	}
	if err := json.Unmarshal(rules.Body.Bytes(), &answer); err != nil || answer.Code != code {
		t.Fatalf("%s: refusal = %s (%v), want %s", what, rules.Body.String(), err, code)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(rules.Body.Bytes(), &fields); err != nil {
		t.Fatal(err)
	}
	if fields["reader"] != nil || fields["text"] != nil {
		t.Fatalf("%s: an unauthorized target disclosed reader or rules: %s", what, rules.Body.String())
	}
}

func requireRulesAllowed(t *testing.T, what string, answer *httptest.ResponseRecorder) {
	t.Helper()
	if answer.Code != http.StatusOK {
		t.Fatalf("%s: %d %s", what, answer.Code, answer.Body.String())
	}
	if rules := decodeBody[writingRulesResponse](t, answer); rules.Text == "" {
		t.Fatalf("%s: no rules text returned", what)
	}
}

func writingRulesCurrentAsk(t *testing.T, handler http.Handler, id string) model.Ask {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/asks/"+id, nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("read ask: %d %s", response.Code, response.Body.String())
	}
	read := decodeBody[struct {
		Ask model.Ask `json:"ask"`
	}](t, response)
	if read.Ask.ID != id {
		t.Fatalf("read ask %s as %+v", id, read)
	}
	return read.Ask
}

func TestTheWritingRulesRefuseDeliveryRepliesFromAnotherSession(t *testing.T) {
	t.Parallel()
	rig := newRoleRouteReplies(t)
	const role, recipient, other = "written-rules-role", "rules-recipient", "rules-other-session"
	rig.listener.claim(role, recipient, true)
	message := rig.message(t, role, recipient, "Please review this deployment.")
	comment := rig.mention(t, role, recipient, "Please review this rollback.")
	for _, version := range []string{"/api/v1", "/api/v2"} {
		suffix := "/reply"
		if version == "/api/v2" {
			suffix = "/replies"
		}
		for _, path := range []string{version + "/messages/" + message.ID + suffix, version + "/comments/" + comment.ID + suffix} {
			body := map[string]any{"attempt": 1, "body": "The host's answer.", "actor": map[string]any{"kind": "session", "id": other}}
			target := bearerRequest(t, rig.handler, http.MethodPost, path, body)
			rules := bearerRequest(t, rig.handler, http.MethodPost, version+"/writing-rules", map[string]any{"route": "POST " + path, "body": body})
			requireRulesRefusalLikeTarget(t, path, "REPLY_FORBIDDEN", target, rules)
		}
	}
	if session, state, reply := rig.messageAttempt(t, message); session != recipient || state != "sent" || reply != nil {
		t.Fatalf("the rules changed the message attempt: %s %s %v", session, state, reply)
	}
	if session, state, reply := rig.commentAttempt(t, comment); session == nil || *session != recipient || state != "sent" || reply != nil {
		t.Fatalf("the rules changed the comment attempt: %v %s %v", session, state, reply)
	}
}

func TestTheWritingRulesKeepLiveRoleAndReplacementReplyAllowances(t *testing.T) {
	t.Parallel()
	for _, version := range []string{"/api/v1", "/api/v2"} {
		for _, allowance := range []string{"role", "replacement"} {
			t.Run(version+"/"+allowance, func(t *testing.T) {
				rig := newRoleRouteReplies(t)
				const role, recipient, successor = "rules-live-role", "rules-original-session", "rules-successor-session"
				var message model.Message
				var comment mentionedCommentRead
				if allowance == "role" {
					rig.listener.claim(role, recipient, true)
					message = rig.message(t, role, recipient, "The role receives this question.")
					comment = rig.mention(t, role, recipient, "The role receives this comment.")
					rig.listener.claim(role, successor, true)
				} else {
					message = rig.direct(t, recipient, "The original session receives this question.")
					comment = rig.mentionOf(t, "session:"+recipient, recipient, "The original session receives this comment.")
					rig.listener.replace(recipient, successor)
				}
				suffix := "/reply"
				if version == "/api/v2" {
					suffix = "/replies"
				}
				for _, path := range []string{version + "/messages/" + message.ID + suffix, version + "/comments/" + comment.ID + suffix} {
					body := map[string]any{"attempt": 1, "body": "The current host answers.", "actor": map[string]any{"kind": "session", "id": successor}}
					rules := bearerRequest(t, rig.handler, http.MethodPost, version+"/writing-rules", map[string]any{"route": "POST " + path, "body": body})
					requireRulesAllowed(t, allowance+" "+path, rules)
				}
				if _, _, reply := rig.messageAttempt(t, message); reply != nil {
					t.Fatal("the rules computation acknowledged the message")
				}
				if _, _, reply := rig.commentAttempt(t, comment); reply != nil {
					t.Fatal("the rules computation acknowledged the comment")
				}
				for _, path := range []string{version + "/messages/" + message.ID + suffix, version + "/comments/" + comment.ID + suffix} {
					body := map[string]any{"attempt": 1, "body": "The current host answers.", "actor": map[string]any{"kind": "session", "id": successor}}
					if sent := bearerRequest(t, rig.handler, http.MethodPost, path, body); sent.Code != http.StatusCreated {
						t.Fatalf("the allowed target: %d %s", sent.Code, sent.Body.String())
					}
				}
			})
		}
	}
}

func TestTheWritingRulesRefuseCorrectionsByAnotherAuthor(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	issue := createInteractionIssue(t, handler, "RCA", "Correction authority", "A spec")
	comment := createThreadComment(t, handler, issue.Key, map[string]any{"body": "The original comment."}, "alice")
	message := createIssueMessage(t, handler, issue.Key, map[string]any{"body": "The original message."}, "alice")
	for _, version := range []string{"/api/v1", "/api/v2"} {
		for _, row := range []struct{ kind, id, query string }{
			{"comments", comment.ID, `select body from comments where id = $1`},
			{"messages", message.ID, `select body from messages where id = $1`},
		} {
			var before string
			if err := database.Pool.QueryRow(t.Context(), row.query, row.id).Scan(&before); err != nil {
				t.Fatal(err)
			}
			path := version + "/" + row.kind + "/" + row.id
			body := map[string]any{"body": "The corrected sentence."}
			target := dispatchRequest(t, handler, http.MethodPatch, path, body, "bob")
			rules := dispatchRequest(t, handler, http.MethodPost, version+"/writing-rules", map[string]any{"route": "PATCH " + path, "body": body}, "bob")
			requireRulesRefusalLikeTarget(t, path, "NOT_AUTHOR", target, rules)
			requireRulesAllowed(t, "the author "+path, dispatchRequest(t, handler, http.MethodPost, version+"/writing-rules", map[string]any{"route": "PATCH " + path, "body": body}, "alice"))
			var after string
			if err := database.Pool.QueryRow(t.Context(), row.query, row.id).Scan(&after); err != nil {
				t.Fatal(err)
			}
			if after != before {
				t.Fatalf("the rules edited %s: %q became %q", row.kind, before, after)
			}
		}
	}
}

func TestTheWritingRulesRefuseAnAskRewordWithoutAuthorOrPersonScope(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	issue := createInteractionIssue(t, handler, "RAR", "Ask reword authority", "A spec")
	ask := createEditableAsk(t, handler, issue.Key)
	minted := dispatchRequest(t, handler, http.MethodPost, "/api/v1/me/agent-tokens", map[string]any{"name": "rules person scope", "scopes": []string{model.ScopePerson}}, "bob")
	if minted.Code != http.StatusCreated {
		t.Fatalf("mint the person's token: %d %s", minted.Code, minted.Body.String())
	}
	personToken := decodeBody[agentTokenResponse](t, minted).Token
	for _, version := range []string{"/api/v1", "/api/v2"} {
		path := version + "/asks/" + ask.ID
		body := map[string]any{"question": "Which deployment window?", "actor": map[string]any{"kind": "session", "id": "rules-not-the-asker"}}
		target := sessionRequest(t, handler, http.MethodPatch, path, body)
		rules := sessionRequest(t, handler, http.MethodPost, version+"/writing-rules", map[string]any{"route": "PATCH " + path, "body": body})
		requireRulesRefusalLikeTarget(t, path, "NOT_AUTHOR", target, rules)
		before := writingRulesCurrentAsk(t, handler, ask.ID)
		allowed := agentRequest(t, handler, http.MethodPost, version+"/writing-rules", map[string]any{"route": "PATCH " + path, "body": body}, personToken)
		requireRulesAllowed(t, "a person-scoped reword "+version, allowed)
		if after := writingRulesCurrentAsk(t, handler, ask.ID); after.Question != before.Question {
			t.Fatal("the rules reworded the ask")
		}
		if sent := agentRequest(t, handler, http.MethodPatch, path, body, personToken); sent.Code != http.StatusOK {
			t.Fatalf("the person-scoped target: %d %s", sent.Code, sent.Body.String())
		}
	}
}

func TestTheWritingRulesRefuseAnAnswerChangeByAnotherAnswerer(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	issue := createInteractionIssue(t, handler, "RAN", "Answer change authority", "A spec")
	ask := createChangeableAsk(t, handler, issue.Key)
	answered := answerPartAsk(t, handler, ask, "alice", []string{"Ship"}, "")
	if answered.Answer == nil {
		t.Fatal("the answer fixture holds no answer")
	}
	for _, version := range []string{"/api/v1", "/api/v2"} {
		method, path := http.MethodPost, version+"/asks/"+ask.ID+"/answer"
		body := map[string]any{"selected": []string{"Hold"}, "expected_edited_at": ask.EditedAt, "expected_answer_at": timestampValue(answered.Answer.At)}
		if version == "/api/v2" {
			method, path = http.MethodPut, version+"/asks/"+ask.ID+"/state"
			body["state"] = "answered"
		}
		target := dispatchRequest(t, handler, method, path, body, "bob")
		rules := dispatchRequest(t, handler, http.MethodPost, version+"/writing-rules", map[string]any{"route": method + " " + path, "body": body}, "bob")
		requireRulesRefusalLikeTarget(t, path, "NOT_ANSWERER", target, rules)
		requireRulesAllowed(t, "the current answerer "+version, dispatchRequest(t, handler, http.MethodPost, version+"/writing-rules", map[string]any{"route": method + " " + path, "body": body}, "alice"))
		current := writingRulesCurrentAsk(t, handler, ask.ID)
		if current.Answer == nil || !current.Answer.At.Equal(answered.Answer.At) || !slices.Equal(current.Answer.Selected, answered.Answer.Selected) {
			t.Fatal("the rules changed the stored answer")
		}
	}
}

func TestTheWritingRulesRefuseAnApprovalCloseByAnotherSession(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	issue := createInteractionIssue(t, handler, "RAC", "Approval close authority", "A spec")
	ask := requestApproval(t, handler, issue.PrimaryArtifactID)
	for _, version := range []string{"/api/v1", "/api/v2"} {
		method, path := http.MethodPost, version+"/asks/"+ask.ID+"/resolve"
		actor := map[string]any{"kind": "session", "id": closeAuthorityOther}
		body := closeOnV1("retracted", actor)
		if version == "/api/v2" {
			method, path, body = http.MethodPut, version+"/asks/"+ask.ID+"/state", closeOnV2("retracted", actor)
		}
		target := sessionRequest(t, handler, method, path, body)
		rules := sessionRequest(t, handler, http.MethodPost, version+"/writing-rules", map[string]any{"route": method + " " + path, "body": body})
		requireRulesRefusalLikeTarget(t, path, "NOT_AUTHOR", target, rules)
		requireRulesAllowed(t, "a person's approval close "+version, dispatchRequest(t, handler, http.MethodPost, version+"/writing-rules", map[string]any{"route": method + " " + path, "body": body}, "bob"))
		if current := writingRulesCurrentAsk(t, handler, ask.ID); current.State != "open" {
			t.Fatalf("the rules closed the request: %s", current.State)
		}
	}
}

func TestTheWritingRulesRefuseAWorkerSpecWriteWithoutWriting(t *testing.T) {
	t.Parallel()
	server := newSpecWriterServer(t, testServerOptions{})
	rig := server.rig(t, specWriterRigShape{})
	for _, version := range []string{"/api/v1", "/api/v2"} {
		for _, name := range specWriterBoth {
			id := rig.c.documents[name].id
			if id == "" {
				t.Fatalf("the fixture has no %s", name)
			}
			for _, operation := range []string{"edits", "versions", "upload"} {
				path := version + "/artifacts/" + id + "/" + operation
				body := map[string]any{"summary": "The writer's change.", "actor": map[string]any{"kind": "session", "id": rig.cTester}}
				switch operation {
				case "edits":
					body["ops"] = specWriterAppend
				case "upload":
					path = version + "/issues/" + rig.c.key + "/artifacts"
					body["name"], body["content"], body["precondition"] = name, documentMarkdown(t, rig.handler, id)+"\nA worker's new sentence.\n", uploadBase(t, rig.handler, id)
				}
				before := rig.snapshot(t)
				target := rig.send(t, rig.cTester, http.MethodPost, path, body)
				rules := rig.send(t, rig.cTester, http.MethodPost, version+"/writing-rules", map[string]any{"route": "POST " + path, "body": body})
				requireRulesRefusalLikeTarget(t, fmt.Sprintf("%s %s %s", version, operation, name), specWriterRefusalCode, target, rules)
				rig.requireUnchanged(t, "the worker's rules computation", before)
				body["actor"] = map[string]any{"kind": "session", "id": rig.cArchitect}
				allowed := rig.send(t, rig.cArchitect, http.MethodPost, version+"/writing-rules", map[string]any{"route": "POST " + path, "body": body})
				requireRulesAllowed(t, "the architect's rules", allowed)
				rig.requireUnchanged(t, "the architect's rules computation", before)
			}
		}
	}
}

func TestTheWritingRulesApplyTheExistingLegionStatusScope(t *testing.T) {
	t.Parallel()
	rig := newLegionStatusRig(t, true)
	shared := rig.credential(t, legionSharedToken)
	labelled := rig.issue(t, []string{"legion"}, "", "")
	child := rig.issue(t, nil, labelled, "")
	unlabelled := rig.issue(t, nil, "", "")
	for _, version := range []string{"/api/v1", "/api/v2"} {
		for _, row := range []struct {
			name, key string
			body      map[string]any
		}{
			{"status", labelled, map[string]any{"status": "todo"}},
			{"label removal", labelled, map[string]any{"labels": []string{}}},
			{"parent removal", child, map[string]any{"parent": nil}},
			{"status with merged labels", unlabelled, map[string]any{"status": "todo", "labels_add": []string{"legion"}}},
		} {
			t.Run(version+"/"+row.name, func(t *testing.T) {
				before := readLegionIssue(t, rig.database, row.key)
				path := version + "/issues/" + row.key
				row.body["title"] = "A permitted prose change beside the forbidden change."
				row.body["actor"] = sessionActor()
				target := shared.send(t, http.MethodPatch, path, row.body)
				rules := shared.send(t, http.MethodPost, version+"/writing-rules", map[string]any{"route": "PATCH " + path, "body": row.body})
				requireLegionStatusRefusal(t, target)
				requireRulesRefusalLikeTarget(t, path, "LEGION_STATUS_SCOPE_REQUIRED", target, rules)
				if rules.Header().Get("WWW-Authenticate") != target.Header().Get("WWW-Authenticate") {
					t.Fatalf("the rules changed the target's scope challenge: %q", rules.Header().Get("WWW-Authenticate"))
				}
				requireRulesAllowed(t, "the person's "+row.name, rig.asPerson(t, http.MethodPost, version+"/writing-rules", map[string]any{"route": "PATCH " + path, "body": row.body}))
				requireLegionIssueUnchanged(t, rig.database, row.key, before)
			})
		}
	}
}

func TestTheWritingRulesKeepTheIssueCreateScope(t *testing.T) {
	t.Parallel()
	for _, on := range []bool{true, false} {
		t.Run(fmt.Sprintf("enforcement %t", on), func(t *testing.T) {
			rig := newBrokerTokenRigOn(t, testServerOptions{issueCreateScope: on})
			if response := rig.asPerson(t, http.MethodPost, "/api/v1/projects", map[string]any{
				"key": brokerTestProject, "name": "Writing rules issue creation",
			}); response.Code != http.StatusCreated {
				t.Fatalf("create project: %d %s", response.Code, response.Body.String())
			}
			parentResponse := rig.asPerson(t, http.MethodPost, "/api/v1/issues", map[string]any{
				"project": brokerTestProject, "title": "Parent of the writing rules scope probes", "priority": 2, "force": true,
			})
			if parentResponse.Code != http.StatusCreated {
				t.Fatalf("create parent: %d %s", parentResponse.Code, parentResponse.Body.String())
			}
			parent := decodeBody[model.Issue](t, parentResponse).Key
			serial := 0
			for _, row := range []struct {
				name, session string
				scopes        []string
			}{
				{"neither scope", "ses_rules_create_unscoped", nil},
				{"neither scope naming the daemon", legionDaemonSessionPrefix + brokerTestProject, nil},
				{"person", "ses_rules_create_person", []string{model.ScopePerson}},
				{"issue-create alone", "ses_rules_create_granted", []string{model.ScopeIssueCreate}},
			} {
				token := personalTokenHolding(t, rig.database, row.scopes...)
				for _, version := range []string{"/api/v1", "/api/v2"} {
					path := version + "/issues"
					for _, form := range []struct {
						name            string
						external, child bool
					}{
						{"native root", false, false}, {"native child", false, true},
						{"external root", true, false}, {"external child", true, true},
					} {
						t.Run(row.name+" "+version+" "+form.name, func(t *testing.T) {
							serial++
							title := fmt.Sprintf("Writing rules issue creation scope probe %d", serial)
							body := map[string]any{
								"project": brokerTestProject, "title": title, "priority": 2, "force": true,
								"actor": map[string]any{"kind": "session", "id": row.session},
							}
							if form.child {
								body["parent"] = parent
							}
							if form.external {
								body["external"] = fmt.Sprintf("example/repo#%d", serial)
							}
							awaitBackgroundWrites(t, rig.served)
							before := issueCreateRowCounts(t, rig.database)
							rules := agentRequest(t, rig.handler, http.MethodPost, version+"/writing-rules", map[string]any{
								"route": "POST " + path, "body": body,
							}, token)
							awaitBackgroundWrites(t, rig.served)
							afterRules := issueCreateRowCounts(t, rig.database)
							for table, want := range before {
								if got := afterRules[table]; got != want {
									t.Errorf("the rules changed %s from %d rows to %d", table, want, got)
								}
							}
							target := agentRequest(t, rig.handler, http.MethodPost, path, body, token)
							awaitBackgroundWrites(t, rig.served)
							after := issueCreateRowCounts(t, rig.database)
							if on && len(row.scopes) == 0 {
								requireRefused(t, target, http.StatusForbidden, "ISSUE_CREATE_SCOPE_REQUIRED")
								for table, want := range before {
									if got := after[table]; got != want {
										t.Errorf("the refused target changed %s from %d rows to %d", table, want, got)
									}
								}
								if got, want := target.Header().Get("WWW-Authenticate"), `Bearer error="insufficient_scope", scope="issue-create"`; got != want {
									t.Errorf("the target's challenge = %q, want %q", got, want)
								}
								requireRulesRefusalLikeTarget(t, path, "ISSUE_CREATE_SCOPE_REQUIRED", target, rules)
								if got, want := rules.Header().Get("WWW-Authenticate"), target.Header().Get("WWW-Authenticate"); got != want {
									t.Errorf("the rules' challenge = %q, want the target's %q", got, want)
								}
								return
							}
							requireRulesAllowed(t, row.name, rules)
							if target.Code != http.StatusCreated {
								t.Fatalf("create: %d %s, want 201", target.Code, target.Body.String())
							}
							issue := decodeBody[model.Issue](t, target)
							if issue.Title != title {
								t.Errorf("created title = %q, want %q", issue.Title, title)
							}
							if form.child && (issue.Parent == nil || *issue.Parent != parent) || !form.child && issue.Parent != nil {
								t.Errorf("created issue parent %v does not match child=%t of %s", issue.Parent, form.child, parent)
							}
							if got, want := after["issues"], before["issues"]+1; got != want {
								t.Errorf("create left %d issues, want %d", got, want)
							}
						})
					}
				}
			}
		})
	}
}

func TestTheWritingRulesApplyTheExistingPriorityZeroScope(t *testing.T) {
	t.Parallel()
	rig := newLegionStatusRig(t, false)
	shared := rig.credential(t, legionSharedToken)
	key := rig.personIssue(t, map[string]any{"priority": 2}).Key
	before := readP0Issue(t, rig.database, key)
	for _, version := range []string{"/api/v1", "/api/v2"} {
		title := rig.title()
		for _, row := range []struct {
			method, path string
			body         map[string]any
		}{
			{http.MethodPatch, version + "/issues/" + key, map[string]any{"priority": 0, "title": "An otherwise permitted new title."}},
			{http.MethodPost, version + "/issues", map[string]any{"project": brokerTestProject, "title": title, "priority": 0, "force": true}},
		} {
			row.body["actor"] = sessionActor()
			target := shared.send(t, row.method, row.path, row.body)
			rules := shared.send(t, http.MethodPost, version+"/writing-rules", map[string]any{"route": row.method + " " + row.path, "body": row.body})
			requireP0Refusal(t, target)
			requireRulesRefusalLikeTarget(t, row.path, decodeBody[refusalAnswer](t, target).Code, target, rules)
			if rules.Header().Get("WWW-Authenticate") != target.Header().Get("WWW-Authenticate") {
				t.Fatalf("the rules changed the target's p0 challenge: %q", rules.Header().Get("WWW-Authenticate"))
			}
		}
		requireNoIssueTitled(t, rig.brokerTokenRig, title)
		requireP0IssueKept(t, rig.database, key, before)
	}
}

func TestTheWritingRulesRefuseAnUnauthorizedResultRetraction(t *testing.T) {
	t.Parallel()
	for _, version := range []string{"/api/v1", "/api/v2"} {
		t.Run(version, func(t *testing.T) {
			handler, database, _ := newTestServer(t, testServerOptions{settle: time.Hour})
			issue := createInteractionIssue(t, handler, "RRT", "Result retraction authority", "A spec\n")
			uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", twoChecks)
			const recorder, claimant, stranger = "rules-result-recorder", "rules-result-claimant", "rules-result-stranger"
			claimIssueFor(t, database, issue.Key, claimant)
			results := []string{
				recordResultAsSession(t, handler, issue.Key, recorder, resultBody("k1", "pass", headCommit, nil)).ID,
				recordResultAsSession(t, handler, issue.Key, recorder, resultBody("k1", "pass", newHeadCommit, nil)).ID,
				recordResultAsSession(t, handler, issue.Key, recorder, resultBody("k1", "pass", mergeCommit, nil)).ID,
			}
			method, suffix, taken := http.MethodPost, "/retract", http.StatusCreated
			if version == "/api/v2" {
				method, suffix, taken = http.MethodPut, "/state", http.StatusOK
			}
			t.Run("another session", func(t *testing.T) {
				path := version + "/results/" + results[0] + suffix
				body := map[string]any{"reason": "The run used the wrong build.", "actor": map[string]any{"kind": "session", "id": stranger}}
				if version == "/api/v2" {
					body["state"] = "retracted"
				}
				before := readLegionCall(t, database, []string{issue.Key})
				target := bearerRequest(t, handler, method, path, body)
				rules := bearerRequest(t, handler, http.MethodPost, version+"/writing-rules", map[string]any{"route": method + " " + path, "body": body})
				requireLegionCallUnchanged(t, database, []string{issue.Key}, before)
				if _, stands := storedRetraction(t, database, results[0]); stands {
					t.Fatal("the denied retraction or its rules wrote a retraction")
				}
				requireRulesRefusalLikeTarget(t, path, "RETRACTION_FORBIDDEN", target, rules)
			})
			for index, who := range []struct{ name, session string }{
				{"the recorder", recorder}, {"the claim holder", claimant}, {"a person", ""},
			} {
				t.Run(who.name, func(t *testing.T) {
					path := version + "/results/" + results[index] + suffix
					body := map[string]any{"reason": "The run used the wrong build."}
					if who.session != "" {
						body["actor"] = map[string]any{"kind": "session", "id": who.session}
					}
					if version == "/api/v2" {
						body["state"] = "retracted"
					}
					send := func(method, path string, body map[string]any) *httptest.ResponseRecorder {
						if who.session == "" {
							return dispatchRequest(t, handler, method, path, body, "alice")
						}
						return bearerRequest(t, handler, method, path, body)
					}
					before := readLegionCall(t, database, []string{issue.Key})
					requireRulesAllowed(t, who.name, send(http.MethodPost, version+"/writing-rules", map[string]any{"route": method + " " + path, "body": body}))
					requireLegionCallUnchanged(t, database, []string{issue.Key}, before)
					if _, stands := storedRetraction(t, database, results[index]); stands {
						t.Fatal("the allowed rules computation retracted the result")
					}
					if response := send(method, path, body); response.Code != taken {
						t.Fatalf("%s cannot retract its allowed result: %d %s", who.name, response.Code, response.Body.String())
					}
					if _, stands := storedRetraction(t, database, results[index]); !stands {
						t.Fatal("the allowed target wrote no retraction")
					}
				})
			}
		})
	}
}

func TestTheWritingRulesKeepReferencedRecordsWithinTheTargetsOwner(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{
		settle:       time.Hour,
		writingRules: WritingRulesConfig{Extra: []reviewer.RuleSet{reviewer.RuleReaderWords}},
	})
	own := rig.issue(t, brokerTestProject, "Reference owner", nil)
	foreign := rig.issue(t, privateTestProject, "Private reference owner", nil)
	ownDocument := uploadDocument(t, rig.handler, "/api/v1/projects/"+brokerTestProject, "rules-owner.md", "The public owner's document.\n").Artifact
	foreignDocument := uploadDocument(t, rig.handler, "/api/v1/projects/"+privateTestProject, "rules-private.md", "The private owner's document.\n").Artifact
	postAsBob := func(path string, body map[string]any) *httptest.ResponseRecorder {
		response := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1"+path, body, "bob")
		if response.Code != http.StatusCreated {
			t.Fatalf("seed %s: %d %s", path, response.Code, response.Body.String())
		}
		return response
	}
	commentOn := func(path string) string {
		return decodeBody[model.Comment](t, postAsBob(path+"/comments", map[string]any{"body": "The referenced comment."})).ID
	}
	askOn := func(path string) string {
		return decodeBody[model.Ask](t, postAsBob(path+"/asks", map[string]any{
			"question": "Which deployment window?",
			"options":  []map[string]string{{"label": "First"}, {"label": "Second"}},
		})).ID
	}
	ownIssuePath, foreignIssuePath := "/issues/"+own, "/issues/"+foreign
	ownDocumentPath, foreignDocumentPath := "/artifacts/"+ownDocument.ID, "/artifacts/"+foreignDocument.ID
	ownComment, foreignComment := commentOn(ownIssuePath), commentOn(foreignIssuePath)
	ownAsk, foreignAsk := askOn(ownIssuePath), askOn(foreignIssuePath)
	ownDocumentComment, foreignDocumentComment := commentOn(ownDocumentPath), commentOn(foreignDocumentPath)
	ownDocumentAsk, foreignDocumentAsk := askOn(ownDocumentPath), askOn(foreignDocumentPath)
	ownMessage := createIssueMessage(t, rig.handler, own, map[string]any{"body": "The public message."}, "bob")
	foreignMessage := createIssueMessage(t, rig.handler, foreign, map[string]any{"body": "The private message."}, "bob")
	const word = "test-owner-private-word-742"
	recordWords(t, rig.database, "bob", time.Date(2026, 1, 5, 12, 0, 0, 0, time.UTC), word)
	rig.makePrivate(t)
	writes := func() [3]int64 {
		return [3]int64{
			countRows(t, rig.database, `select count(*) from comments`),
			countRows(t, rig.database, `select count(*) from messages`),
			countRows(t, rig.database, `select count(*) from events`),
		}
	}
	for _, version := range []string{"/api/v1", "/api/v2"} {
		for _, row := range []struct{ name, path, field, foreign, own string }{
			{"issue comment reply", ownIssuePath + "/comments", "reply_to", foreignComment, ownComment},
			{"issue ask reply", ownIssuePath + "/comments", "ask_id", foreignAsk, ownAsk},
			{"document comment reply", ownDocumentPath + "/comments", "reply_to", foreignDocumentComment, ownDocumentComment},
			{"document ask reply", ownDocumentPath + "/comments", "ask_id", foreignDocumentAsk, ownDocumentAsk},
			{"issue message reply", ownIssuePath + "/messages", "in_reply_to", foreignMessage.ID, ownMessage.ID},
		} {
			t.Run(version+"/"+row.name, func(t *testing.T) {
				path := version + row.path
				body := map[string]any{"body": "A reply on the path's owner.", row.field: row.foreign}
				before, beforeWrites := rig.written(t, own, foreign), writes()
				target := rig.send(t, scopedToken, http.MethodPost, path, body)
				code, message := refusalOf(t, target)
				if target.Code != http.StatusBadRequest || code == "" || !strings.Contains(message, row.field) {
					t.Fatalf("the foreign %s was not refused by the owner check: %d %s", row.field, target.Code, target.Body.String())
				}
				rules := rig.send(t, scopedToken, http.MethodPost, version+"/writing-rules", map[string]any{"route": "POST " + path, "body": body})
				if rules.Code != target.Code || rules.Body.String() != target.Body.String() {
					t.Errorf("%s: rules returned %d %s; target returned %d %s", path, rules.Code, rules.Body.String(), target.Code, target.Body.String())
				}
				var fields map[string]json.RawMessage
				if err := json.Unmarshal(rules.Body.Bytes(), &fields); err != nil {
					t.Fatal(err)
				}
				if fields["reader"] != nil || fields["text"] != nil || strings.Contains(rules.Body.String(), word) {
					t.Errorf("a foreign record disclosed its reader or derived rules: %s", rules.Body.String())
				}
				if after := rig.written(t, own, foreign); after != before {
					t.Errorf("the foreign reference changed its owners: before %s, after %s", before, after)
				}
				if after := writes(); after != beforeWrites {
					t.Errorf("the foreign reference appended comments, messages or events: %v became %v", beforeWrites, after)
				}

				body[row.field] = row.own
				beforeWrites = writes()
				allowed := rig.send(t, scopedToken, http.MethodPost, version+"/writing-rules", map[string]any{"route": "POST " + path, "body": body})
				requireRulesAllowed(t, "the same owner's "+row.field, allowed)
				shown := decodeBody[writingRulesResponse](t, allowed)
				if shown.Reader != "bob" || !strings.Contains(shown.Text, word) {
					t.Fatalf("the authorized reply did not select its reader's own marker: %+v", shown)
				}
				if after := writes(); after != beforeWrites {
					t.Fatalf("the allowed rules computation wrote: %v became %v", beforeWrites, after)
				}
				if posted := rig.send(t, scopedToken, http.MethodPost, path, body); posted.Code != http.StatusCreated {
					t.Fatalf("the same owner's reference was refused: %d %s", posted.Code, posted.Body.String())
				}
			})
		}
	}
}

func TestTheWritingRulesKeepStatusChangeOptionsAuthorization(t *testing.T) {
	t.Parallel()
	rig := newLegionStatusRig(t, true)
	parent := rig.issue(t, []string{"legion"}, "", "in_progress")
	contracts := map[apiVersion]*tourContract{
		apiV1: writingRulesContract(t, apiV1),
		apiV2: writingRulesContract(t, apiV2),
	}
	const session = "rules-parent-architect"
	rig.publishRoles(t, parent, architectOf(session))
	architect := rig.provenSession(t, session)
	for _, row := range []struct {
		name string
		make func(*testing.T) (string, map[string]any, []string)
	}{
		{"include_children with done", func(t *testing.T) (string, map[string]any, []string) {
			key := rig.issue(t, nil, parent, "todo")
			child := rig.issue(t, nil, key, "todo")
			return key, map[string]any{"status": "done", "include_children": true}, []string{parent, key, child}
		}},
		{"unlink_children", func(t *testing.T) (string, map[string]any, []string) {
			key := rig.issue(t, nil, parent, "todo")
			child := rig.issue(t, []string{"legion"}, key, "todo")
			return key, map[string]any{"status": "backlog", "unlink_children": true}, []string{parent, key, child}
		}},
		{"include_parent", func(t *testing.T) (string, map[string]any, []string) {
			middle := rig.issue(t, nil, parent, "backlog")
			key := rig.issue(t, nil, middle, "backlog")
			return key, map[string]any{"status": "backlog", "include_parent": true}, []string{parent, middle, key}
		}},
		{"dry_run with include_children and done", func(t *testing.T) (string, map[string]any, []string) {
			key := rig.issue(t, nil, parent, "todo")
			child := rig.issue(t, nil, key, "todo")
			return key, map[string]any{"status": "done", "include_children": true, "dry_run": true}, []string{parent, key, child}
		}},
	} {
		t.Run("the architect/"+row.name, func(t *testing.T) {
			key, body, issues := row.make(t)
			path := "/api/v2/issues/" + key
			before := readLegionCall(t, rig.database, issues)
			target := architect.send(t, http.MethodPatch, path, body)
			requireLegionStatusRefusal(t, target)
			requireLegionCallUnchanged(t, rig.database, issues, before)
			for _, version := range []apiVersion{apiV1, apiV2} {
				endpoint := versionPrefix(version) + "/writing-rules"
				rules := architect.send(t, http.MethodPost, endpoint, map[string]any{"route": "PATCH " + path, "body": body})
				requireRulesRefusalLikeTarget(t, row.name, "LEGION_STATUS_SCOPE_REQUIRED", target, rules)
				contracts[version].hold(t, apiRoute{routeRow: routeRow{Method: http.MethodPost, Pattern: endpoint}, Version: version}, rules)
			}
		})
	}
	person := rig.credential(t, legionPersonScopedToken)
	for _, dryRun := range []bool{false, true} {
		t.Run(fmt.Sprintf("a non-browser person/dry_run=%t", dryRun), func(t *testing.T) {
			key := rig.issue(t, nil, parent, "todo")
			child := rig.issue(t, nil, key, "todo")
			issues := []string{parent, key, child}
			path := "/api/v2/issues/" + key
			body := map[string]any{"status": "done", "include_children": true, "dry_run": dryRun}
			before := readLegionCall(t, rig.database, issues)
			target := person.send(t, http.MethodPatch, path, body)
			requireRefused(t, target, http.StatusForbidden, "BROWSER_SIGN_IN_REQUIRED")
			requireLegionCallUnchanged(t, rig.database, issues, before)
			for _, version := range []apiVersion{apiV1, apiV2} {
				endpoint := versionPrefix(version) + "/writing-rules"
				rules := person.send(t, http.MethodPost, endpoint, map[string]any{"route": "PATCH " + path, "body": body})
				requireRulesRefusalLikeTarget(t, path, "BROWSER_SIGN_IN_REQUIRED", target, rules)
				contracts[version].hold(t, apiRoute{routeRow: routeRow{Method: http.MethodPost, Pattern: endpoint}, Version: version}, rules)
			}
		})
	}
	for _, row := range []struct {
		name string
		who  legionCredential
		body map[string]any
	}{
		{"the architect includes children in backlog", architect, map[string]any{"status": "backlog", "include_children": true}},
		{"the architect may dry-run backlog", architect, map[string]any{"status": "backlog", "dry_run": true}},
		{"a non-browser person may dry-run done without children", person, map[string]any{"status": "done", "dry_run": true}},
		{"a browser person may close the children", rig.credential(t, legionBrowserSignIn), map[string]any{"status": "done", "include_children": true}},
	} {
		t.Run(row.name, func(t *testing.T) {
			key := rig.issue(t, nil, parent, "todo")
			childStatus := "todo"
			if dryRun, _ := row.body["dry_run"].(bool); dryRun {
				childStatus = row.body["status"].(string)
			}
			child := rig.issue(t, nil, key, childStatus)
			issues := []string{parent, key, child}
			path := "/api/v2/issues/" + key
			before := readLegionCall(t, rig.database, issues)
			requireRulesAllowed(t, row.name, row.who.send(t, http.MethodPost, "/api/v2/writing-rules", map[string]any{"route": "PATCH " + path, "body": row.body}))
			requireLegionCallUnchanged(t, rig.database, issues, before)
			response := row.who.send(t, http.MethodPatch, path, row.body)
			if response.Code != http.StatusOK {
				t.Fatalf("the allowed status change: %d %s", response.Code, response.Body.String())
			}
			if dryRun, _ := row.body["dry_run"].(bool); dryRun {
				requireLegionCallUnchanged(t, rig.database, issues, before)
			} else {
				status := row.body["status"].(string)
				hasStatus(status)(t, readLegionIssue(t, rig.database, key))
				hasStatus(status)(t, readLegionIssue(t, rig.database, child))
			}
		})
	}
}

func TestTheWritingRulesNormalizeUploadNamesBeforeCheckingTheSpecWriter(t *testing.T) {
	t.Parallel()
	server := newSpecWriterServer(t, testServerOptions{})
	rig := server.rig(t, specWriterRigShape{})
	for _, version := range []string{"/api/v1", "/api/v2"} {
		for _, name := range specWriterBoth {
			t.Run(version+"/"+name, func(t *testing.T) {
				id := rig.c.documents[name].id
				path := version + "/issues/" + rig.c.key + "/artifacts"
				body := map[string]any{
					"name":         " \t" + name + "\n ",
					"content":      documentMarkdown(t, rig.handler, id) + "\nThe architect's replacement sentence.\n",
					"precondition": uploadBase(t, rig.handler, id),
					"actor":        map[string]any{"kind": "session", "id": rig.cTester},
				}
				before := rig.snapshot(t)
				target := rig.send(t, rig.cTester, http.MethodPost, path, body)
				rules := rig.send(t, rig.cTester, http.MethodPost, version+"/writing-rules", map[string]any{"route": "POST " + path, "body": body})
				requireRefused(t, target, http.StatusForbidden, specWriterRefusalCode)
				rig.requireUnchanged(t, "the padded-name upload and its rules", before)

				body["actor"] = map[string]any{"kind": "session", "id": rig.cArchitect}
				requireRulesAllowed(t, "the architect's padded-name upload", rig.send(t, rig.cArchitect, http.MethodPost, version+"/writing-rules", map[string]any{"route": "POST " + path, "body": body}))
				rig.requireUnchanged(t, "the architect's padded-name rules", before)
				uploaded := rig.send(t, rig.cArchitect, http.MethodPost, path, body)
				if uploaded.Code != http.StatusCreated {
					t.Fatalf("the architect's padded-name upload: %d %s", uploaded.Code, uploaded.Body.String())
				}
				if saved := decodeBody[uploadedArtifact](t, uploaded); saved.Artifact.ID != id {
					t.Fatalf("the padded name wrote %s instead of the existing protected document %s", saved.Artifact.ID, id)
				}
				requireRulesRefusalLikeTarget(t, "the worker's padded "+name, specWriterRefusalCode, target, rules)
			})
		}
	}
}

func TestTheWritingRulesResolveImportedIssuesBeforeCreationOnlyAuthority(t *testing.T) {
	t.Parallel()
	rig := newBrokerTokenRigOn(t, testServerOptions{issueCreateScope: true})
	for _, project := range []string{brokerTestProject, "OTHER"} {
		if response := rig.asPerson(t, http.MethodPost, "/api/v1/projects", map[string]any{
			"key": project, "name": project,
		}); response.Code != http.StatusCreated {
			t.Fatalf("create project: %d %s", response.Code, response.Body.String())
		}
	}
	const ref = "example/repo#37"
	imported := rig.asPerson(t, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": brokerTestProject, "external": ref, "priority": 2,
	})
	if imported.Code != http.StatusCreated {
		t.Fatalf("import: %d %s", imported.Code, imported.Body.String())
	}
	key := decodeBody[model.Issue](t, imported).Key
	parent := rig.asPerson(t, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": brokerTestProject, "title": "The P0 parent run by Legion",
		"priority": 0, "labels": []string{"legion"}, "force": true,
	})
	if parent.Code != http.StatusCreated {
		t.Fatalf("create parent: %d %s", parent.Code, parent.Body.String())
	}
	parentKey := decodeBody[model.Issue](t, parent).Key
	// The credential may create issues, but holds neither P0 nor person authority.
	token := personalTokenHolding(t, rig.database, model.ScopeIssueCreate)
	snapshot := func() map[string]int64 {
		awaitBackgroundWrites(t, rig.served)
		counts := issueCreateRowCounts(t, rig.database)
		var related int64
		if err := rig.database.Pool.QueryRow(t.Context(), `select count(*) from related_checks`).Scan(&related); err != nil {
			t.Fatal(err)
		}
		counts["related_checks"] = related
		return counts
	}
	for _, version := range []string{"/api/v1", "/api/v2"} {
		for _, row := range []struct {
			name, project, external, parent string
			priority                        any
			code                            string
		}{
			{"imported explicit P0 under Legion", brokerTestProject, ref, parentKey, 0, ""},
			{"imported inherited P0 under Legion", brokerTestProject, ref, parentKey, nil, ""},
			{"imported under Legion without P0", brokerTestProject, ref, parentKey, 2, ""},
			{"imported with a missing parent", brokerTestProject, ref, brokerTestProject + "-99999", 0, ""},
			{"imported into another project", "OTHER", ref, "", 0, "EXTERNAL_PROJECT_MISMATCH"},
			{"new native P0", brokerTestProject, "", "", 0, "OAUTH_SCOPE_REQUIRED"},
			{"new native P0 before a missing parent", brokerTestProject, "", brokerTestProject + "-99999", 0, "OAUTH_SCOPE_REQUIRED"},
			{"new external P0", brokerTestProject, "example/repo#38", "", 0, "OAUTH_SCOPE_REQUIRED"},
		} {
			t.Run(version+"/"+row.name, func(t *testing.T) {
				body := map[string]any{
					"project": row.project, "title": "A genuinely new priority-zero issue",
					"external": row.external, "force": true,
					"actor": map[string]any{"kind": "session", "id": "rules-importer"},
				}
				if row.parent != "" {
					body["parent"] = row.parent
				}
				if row.priority != nil {
					body["priority"] = row.priority
				}
				before := snapshot()
				rules := agentRequest(t, rig.handler, http.MethodPost, version+"/writing-rules", map[string]any{
					"route": "POST " + version + "/issues", "body": body,
				}, token)
				if after := snapshot(); !maps.Equal(after, before) {
					t.Fatalf("rules changed stored rows from %v to %v", before, after)
				}
				target := agentRequest(t, rig.handler, http.MethodPost, version+"/issues", body, token)
				switch row.code {
				case "":
					requireRulesAllowed(t, row.name, rules)
					if target.Code != http.StatusOK {
						t.Fatalf("existing import: %d %s", target.Code, target.Body.String())
					}
					if got := decodeBody[model.Issue](t, target).Key; got != key {
						t.Fatalf("existing import returned %s, want %s", got, key)
					}
				case "OAUTH_SCOPE_REQUIRED":
					requireP0Refusal(t, target)
					requireRulesRefusalLikeTarget(t, row.name, row.code, target, rules)
					if rules.Header().Get("WWW-Authenticate") != target.Header().Get("WWW-Authenticate") {
						t.Fatalf("rules changed the target's P0 challenge")
					}
				default:
					requireRefused(t, target, http.StatusBadRequest, row.code)
					requireRefused(t, rules, target.Code, row.code)
					if rules.Body.String() != target.Body.String() {
						t.Fatalf("rules returned %s; target returned %s", rules.Body.String(), target.Body.String())
					}
				}
			})
		}
	}
}

func TestTheWritingRulesKeepUploadOwnerRefusalsAtBothVersions(t *testing.T) {
	t.Parallel()
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{})
	open := createTestIssue(t, handler, "RUP", "An open upload owner")
	closed := createTestIssue(t, handler, "RUC", "A closed upload owner")
	closeIssue(t, handler, closed)
	awaitBackgroundWrites(t, served)
	before := issueCreateRowCounts(t, database)
	for _, version := range []string{"/api/v1", "/api/v2"} {
		for _, row := range []struct {
			key    string
			status int
			code   string
		}{
			{open, http.StatusOK, ""},
			{closed, http.StatusConflict, "ISSUE_CLOSED"},
			{"RUP-99999", http.StatusNotFound, "NOT_FOUND"},
		} {
			path := version + "/issues/" + row.key + "/artifacts"
			body := map[string]any{"name": "notes.md", "content": "The deployment checks passed."}
			rules := dispatchRequest(t, handler, http.MethodPost, version+"/writing-rules", map[string]any{
				"route": "POST " + path, "body": body,
			}, "alice")
			if row.code == "" {
				requireRulesAllowed(t, path, rules)
				if got := decodeBody[writingRulesResponse](t, rules).Reader; got != "alice" {
					t.Fatalf("open upload reader = %q, want alice", got)
				}
				continue
			}
			code := row.code
			if version == "/api/v2" && row.status == http.StatusNotFound {
				code = "ISSUE_NOT_FOUND"
			}
			target := dispatchRequest(t, handler, http.MethodPost, path, body, "alice")
			requireRefused(t, target, row.status, code)
			requireRefused(t, rules, row.status, code)
			if rules.Body.String() != target.Body.String() {
				t.Fatalf("%s: rules returned %s; target returned %s", path, rules.Body.String(), target.Body.String())
			}
		}
	}
	awaitBackgroundWrites(t, served)
	if after := issueCreateRowCounts(t, database); !maps.Equal(after, before) {
		t.Fatalf("upload rules or refused uploads changed stored rows from %v to %v", before, after)
	}
}

// readerRoutesWithNoAccessDecision is every route of routes that names a reader rule and has no
// entry in checks, or a gates-only entry that gives no reason: the routes
// TestEveryWritingRulesTargetHasAnAccessDecision fails on.
func readerRoutesWithNoAccessDecision(routes []apiRoute, checks map[string]rulesTargetCheck) []string {
	var missing []string
	for _, route := range routes {
		if route.Writing.Reader == "" {
			continue
		}
		name := route.Method + " " + route.Pattern
		check, found := checks[name]
		if !found || check.kind == "" || check.kind == rulesGatesOnly && check.reason == "" {
			missing = append(missing, name)
		}
	}
	slices.Sort(missing)
	return missing
}

// TestEveryWritingRulesTargetHasAnAccessDecision holds every route of either version that names a
// reader rule to an entry of writingRulesTargetChecks, and a gates-only entry to its reason.
func TestEveryWritingRulesTargetHasAnAccessDecision(t *testing.T) {
	t.Parallel()
	routes := (&server{deps: Deps{TestHooksEnabled: true}}).routes()
	for _, name := range readerRoutesWithNoAccessDecision(routes, writingRulesTargetChecks) {
		t.Errorf("%s names a reader rule but has no writing-rules access decision with its reason", name)
	}
}

// TestTheAccessDecisionGuardFindsAReaderRouteWithNoEntry is the guard's negative control: a route
// with a reader and no entry, and one whose gates-only entry gives no reason, are found; a route
// with an entry and one with no reader are not.
func TestTheAccessDecisionGuardFindsAReaderRouteWithNoEntry(t *testing.T) {
	t.Parallel()
	route := func(pattern string, reader readerRule) apiRoute {
		return apiRoute{routeRow: routeRow{Method: http.MethodPost, Pattern: pattern, Writing: writingRoute{Reader: reader}}}
	}
	routes := []apiRoute{
		route("/api/v1/undecided/comments", readerIssue),
		route("/api/v1/unreasoned/comments", readerIssue),
		route("/api/v1/decided/comments", readerIssue),
		route("/api/v1/plain/labels", ""),
	}
	checks := map[string]rulesTargetCheck{
		"POST /api/v1/unreasoned/comments": {kind: rulesGatesOnly},
		"POST /api/v1/decided/comments":    {kind: rulesComment},
	}
	want := []string{"POST /api/v1/undecided/comments", "POST /api/v1/unreasoned/comments"}
	if got := readerRoutesWithNoAccessDecision(routes, checks); !slices.Equal(got, want) {
		t.Errorf("routes with no access decision = %q, want %q", got, want)
	}
}

func TestTheWritingRulesRefuseATargetWithoutAnAccessDecision(t *testing.T) {
	t.Parallel()
	route := apiRoute{routeRow: routeRow{
		Method: http.MethodPost, Pattern: "/api/v2/unreviewed",
		Writing: writingRoute{Reader: readerNone},
	}}
	request := httptest.NewRequest(route.Method, route.Pattern, nil)
	err := (&server{}).writingRulesAuthorization(request, route, model.Actor{}, json.RawMessage(`{}`), nil, "")
	var refusal *apiError
	if !errors.As(err, &refusal) || refusal.code != apicode.InvalidBody {
		t.Fatalf("an unreviewed target = %v, want the computation's INVALID_BODY refusal", err)
	}
}

func TestTheWritingRulesRefuseANewAskOnAClosedIssue(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	key := createTestIssue(t, handler, "RQA", "A closed question owner")
	closeIssue(t, handler, key)
	for _, version := range []string{"/api/v1", "/api/v2"} {
		path := version + "/issues/" + key + "/asks"
		body := map[string]any{"question": "Which deployment window?"}
		target := dispatchRequest(t, handler, http.MethodPost, path, body, "alice")
		rules := dispatchRequest(t, handler, http.MethodPost, version+"/writing-rules", map[string]any{
			"route": "POST " + path, "body": body,
		}, "alice")
		requireRefused(t, target, http.StatusConflict, "ISSUE_CLOSED")
		requireRefused(t, rules, target.Code, "ISSUE_CLOSED")
		if rules.Body.String() != target.Body.String() {
			t.Fatalf("%s: rules returned %s; target returned %s", path, rules.Body.String(), target.Body.String())
		}
	}
}

func TestTheWritingRulesAnswerMessageNotFoundForANonUUIDReply(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	const path = "/api/v1/messages/not-a-uuid/reply"
	body := map[string]any{
		"attempt": 1, "body": "The deployment passed.",
		"actor": map[string]any{"kind": "session", "id": "rules-reply-writer"},
	}
	target := bearerRequest(t, handler, http.MethodPost, path, body)
	requireRefused(t, target, http.StatusNotFound, "MESSAGE_NOT_FOUND")
	for _, version := range []string{"/api/v1", "/api/v2"} {
		rules := bearerRequest(t, handler, http.MethodPost, version+"/writing-rules", map[string]any{
			"route": "POST " + path, "body": body,
		})
		requireRefused(t, rules, target.Code, "MESSAGE_NOT_FOUND")
		if rules.Body.String() != target.Body.String() {
			t.Fatalf("%s: rules returned %s; target returned %s", version, rules.Body.String(), target.Body.String())
		}
	}
}
