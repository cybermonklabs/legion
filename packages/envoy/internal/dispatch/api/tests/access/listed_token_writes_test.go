//go:build testhooks

package access_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

type listedTokenRig struct {
	*testserver.PrivateProjectRig
}

func newListedTokenRig(t *testing.T) listedTokenRig {
	t.Helper()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	testserver.SeedMember(t, rig.Database, rig.Deps, apitest.UnlistedPerson, "full", "")
	testserver.SeedMember(t, rig.Database, rig.Deps, apitest.ListedPerson, "full", apitest.PrivateTestProject)
	return listedTokenRig{rig}
}

func (rig listedTokenRig) daemonTokenOf(person string) string {
	token := person + "'s token of the private project's daemon"
	answer := testserver.LiveDaemonTokenOf(rig.Caller.Jkt, apitest.PrivateTestProject)
	answer.Person = person
	rig.Broker.Says(token, answer)
	return token
}

func (rig listedTokenRig) sendText(t *testing.T, token, method, path, body, key string) *httptest.ResponseRecorder {
	t.Helper()
	request := httptest.NewRequest(method, path, strings.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	if key != "" {
		request.Header.Set(contracts.IdempotencyKeyHeader, key)
	}
	rig.Presenting(t, token)(request)
	return rig.Serve(request)
}

func (rig listedTokenRig) stored(t *testing.T) string {
	t.Helper()
	var rows string
	if err := rig.Database.Pool.QueryRow(t.Context(), `
		select jsonb_build_object(
			'issues', (select jsonb_agg(jsonb_build_array(key, status, parent_key, rank, last_seq) order by key) from issues),
			'links', (select count(*) from issue_links),
			'events', (select count(*) from events where issue_key is not null),
			'messages', (select count(*) from messages),
			'comments', (select count(*) from comments),
			'results', (select count(*) from check_results),
			'role holders', (select jsonb_agg(jsonb_build_array(issue_key, role, session) order by issue_key, role, session) from issue_role_holders),
			'request keys', (select count(*) from request_keys))::text`).Scan(&rows); err != nil {
		t.Fatalf("read the stored rows: %v", err)
	}
	return rows
}

func (rig listedTokenRig) requireRefusedAsMissing(t *testing.T, what string, status int, code, hidden, missing string, keyed bool,
	send func(target, key string) *httptest.ResponseRecorder,
) {
	t.Helper()
	hiddenKey, missingKey := "", ""
	read := []string{missing, hidden}
	if keyed {
		hiddenKey, missingKey = uuid.NewString(), uuid.NewString()
		read = append(read, missingKey, hiddenKey)
	}
	before := rig.stored(t)
	refused, absent := send(hidden, hiddenKey), send(missing, missingKey)
	if after := rig.stored(t); after != before {
		t.Errorf("%s: stored\n%s\nwhere it held\n%s\nwant nothing stored", what, after, before)
	}
	if got, _ := testserver.RefusalOf(t, refused); refused.Code != status || got != code {
		t.Errorf("%s: %d %s, want %d %s", what, refused.Code, strings.TrimSpace(refused.Body.String()), status, code)
	}
	if differences := apitest.AnswerDifferences(refused, absent, strings.NewReplacer(read...)); len(differences) != 0 {
		t.Errorf("%s: the hidden target %s", what, strings.Join(differences, "; "))
	}
}

func jsonText(t *testing.T, value any) string {
	t.Helper()
	text, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("encode %v: %v", value, err)
	}
	return string(text)
}

func TestAPrivateProjectIsWrittenOnlyByATokenWhosePersonSeesIt(t *testing.T) {
	t.Parallel()
	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			t.Parallel()
			rig := newListedTokenRig(t)
			hidden := rig.Issue(t, apitest.PrivateTestProject, "Written by the listed person's token alone", nil)
			later := rig.Issue(t, apitest.PrivateTestProject, "Ranked after the first", nil)
			checked := rig.Issue(t, apitest.PrivateTestProject, "Holds a check", nil)
			apitest.UploadDocument(t, rig.Handler, "/api/v1/issues/"+checked, "verification.md", apitest.TwoChecks)
			thread := testserver.SeededID(t, rig.BrokerTokenRig, "comment", "/api/v1/issues/"+hidden+"/comments", map[string]any{"body": "Opens a thread."})
			rig.MakePrivate(t)
			testserver.SettledResultsCut(t, rig.Database, rig.Served)

			const missing = apitest.PrivateTestProject + "-999999"
			change := map[string]any{"status": "todo", "expected_sequence": apitest.IssueLastSeq(t, rig.Database, hidden)}
			result := apitest.ResultBody("k1", "pass", apitest.NewHeadCommit, nil)
			changePath, holdersPath := "/status-change", "/role-holders"
			if version == "v2" {
				changePath, holdersPath = "/status-writes", "/role-holder-set"
				change["write_id"] = uuid.NewString()
			}
			naming := map[string]string{}
			daemon := map[string]string{}
			for _, person := range []string{apitest.UnlistedPerson, apitest.ListedPerson} {
				naming[person], daemon[person] = rig.NamingTokenOf(person), rig.daemonTokenOf(person)
			}
			var allowed []func()
			for _, write := range []struct {
				name, method, collection, target, missing, path string
				tokens                                          map[string]string
				body                                            any
				taken                                           int
			}{
				{"a status change at the issue's current sequence", http.MethodPost, "issues", hidden, missing, changePath, naming, change, http.StatusOK},
				{"a message", http.MethodPost, "issues", hidden, missing, "/messages", naming, map[string]any{"body": "A message by a token."}, http.StatusCreated},
				{"a comment", http.MethodPost, "issues", hidden, missing, "/comments", naming, map[string]any{"body": "A comment by a token."}, http.StatusCreated},
				{"a reply in a thread", http.MethodPost, "issues", hidden, missing, "/comments", naming,
					map[string]any{"body": "A reply by a token.", "reply_to": thread}, http.StatusCreated},
				{"a result", http.MethodPost, "issues", checked, missing, "/results", naming, result, http.StatusCreated},
				{"the role holders", http.MethodPut, "issues", hidden, missing, holdersPath, daemon,
					map[string]any{"holders": []map[string]string{{"role": "tester", "session": "ses-of-the-tester"}}}, http.StatusOK},
				{"the delivery rank of the project's own issues", http.MethodPost, "projects", apitest.PrivateTestProject, apitest.MissingProject, "/delivery-rank", naming,
					api.DeliveryRankRequestForTest{Returned: []string{}, Starting: []string{hidden, later}}, http.StatusOK},
			} {
				send := func(person, target, body, key string) *httptest.ResponseRecorder {
					return rig.sendText(t, write.tokens[person], write.method, "/api/"+version+"/"+write.collection+"/"+target+write.path, body, key)
				}
				valid := jsonText(t, write.body)
				for _, body := range []string{valid, "", "{"} {
					rig.requireRefusedAsMissing(t, write.name+" of the body "+body, http.StatusForbidden, apicode.ProjectScope.Name(), write.target, write.missing, true,
						func(target, key string) *httptest.ResponseRecorder {
							return send(apitest.UnlistedPerson, target, body, key)
						})
				}
				allowed = append(allowed, func() {
					apitest.RequireTaken(t, write.name+" by the token of a person on the project's list", send(apitest.ListedPerson, write.target, valid, ""), write.taken)
				})
			}
			for _, write := range allowed {
				write()
			}
		})
	}
}

func TestATokensBodyNamesAHiddenProjectsTargetAsAMissingOne(t *testing.T) {
	t.Parallel()
	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			t.Parallel()
			rig := newListedTokenRig(t)
			hidden := rig.Issue(t, apitest.PrivateTestProject, "Named in a body", nil)
			moved := rig.Issue(t, apitest.BrokerTestProject, "Put under the hidden issue", nil)
			waiting := rig.Issue(t, apitest.BrokerTestProject, "Made to wait on the hidden issue", nil)
			rig.MakePrivate(t)
			testserver.SettledResultsCut(t, rig.Database, rig.Served)
			unlisted, listed := rig.NamingTokenOf(apitest.UnlistedPerson), rig.NamingTokenOf(apitest.ListedPerson)
			filed := func(title string, members map[string]any) map[string]any {
				return apitest.WithMembers(map[string]any{"project": apitest.BrokerTestProject, "title": title, "force": true}, members)
			}
			var allowed []func()
			for _, write := range []struct {
				name, method, path, hidden, missing string
				status                              int
				code                                apicode.Code
				taken                               int
				body                                func(target string) map[string]any
			}{
				{"an issue filed into the project", http.MethodPost, "/issues", apitest.PrivateTestProject, apitest.MissingProject,
					http.StatusNotFound, apicode.NotFound, http.StatusCreated, func(target string) map[string]any {
						return filed("Filed into a named project", map[string]any{"project": target})
					}},
				{"an issue filed under the issue", http.MethodPost, "/issues", hidden, apitest.MissingIssue,
					http.StatusBadRequest, apicode.ParentInput, http.StatusCreated, func(target string) map[string]any {
						return filed("Filed under a named issue", map[string]any{"parent": target})
					}},
				{"an issue filed to wait on the issue", http.MethodPost, "/issues", hidden, apitest.MissingIssue,
					http.StatusBadRequest, apicode.BlockedByInput, http.StatusCreated, func(target string) map[string]any {
						return filed("Filed to wait on a named issue", map[string]any{"blocked_by": []string{target}})
					}},
				{"an issue moved under the issue", http.MethodPatch, "/issues/" + moved, hidden, apitest.MissingIssue,
					http.StatusBadRequest, apicode.ParentInput, http.StatusOK, func(target string) map[string]any {
						return map[string]any{"parent": target}
					}},
				{"an issue made to wait on the issue", http.MethodPatch, "/issues/" + waiting, hidden, apitest.MissingIssue,
					http.StatusBadRequest, apicode.BlockedByInput, http.StatusOK, func(target string) map[string]any {
						return map[string]any{"blocked_by": []string{target}}
					}},
			} {
				send := func(token, target string) *httptest.ResponseRecorder {
					return rig.sendText(t, token, write.method, "/api/"+version+write.path, jsonText(t, write.body(target)), "")
				}
				rig.requireRefusedAsMissing(t, write.name, write.status, write.code.Name(), write.hidden, write.missing, false,
					func(target, _ string) *httptest.ResponseRecorder { return send(unlisted, target) })
				allowed = append(allowed, func() {
					apitest.RequireTaken(t, write.name+" by the token of a person on the project's list", send(listed, write.hidden), write.taken)
				})
			}
			for _, write := range allowed {
				write()
			}
		})
	}
}

func TestASessionAnswersItsDirectMessagesThoughItsPersonSeesThemNoLonger(t *testing.T) {
	t.Parallel()
	rig := newListedTokenRig(t)
	token := rig.NamingTokenOf(apitest.UnlistedPerson)
	issue := rig.Issue(t, apitest.PrivateTestProject, "Worked on by the session", nil)
	apitest.RequireTaken(t, "the session's comment while the project is public",
		rig.Send(t, token, http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{"body": "Work in the project."}), http.StatusCreated)
	direct := func(body string) string {
		t.Helper()
		sent := apitest.PostAgentMessage(t, rig.Handler, apitest.BrokerTestSession, map[string]any{"body": body, "delivery": "steer"}, apitest.UnlistedPerson)
		apitest.RequireTaken(t, "the person's direct message to the session", sent, http.StatusCreated)
		id := apitest.DecodeBody[struct {
			ID string `json:"id"`
		}](t, sent).ID
		testserver.AwaitIntentsSettled(t, rig.Database, id)
		apitest.SeedExec(t, rig.Database, "the session received the message",
			`update message_deliveries set state = 'sent', session_id = $2 where message_id = $1`, id, apitest.BrokerTestSession)
		return id
	}
	versions := []string{"v1", "v2"}
	answered, failed := map[string]string{}, map[string]string{}
	for _, version := range versions {
		answered[version], failed[version] = direct("Answer this in "+version+"."), direct("Fail this in "+version+".")
	}
	rig.MakePrivate(t)
	for _, version := range versions {
		message := "/api/" + version + "/messages/"
		apitest.RequireTaken(t, version+": the person's browser reads the message of a session that worked in a project hidden from them",
			apitest.DispatchRequest(t, rig.Handler, http.MethodGet, message+answered[version], nil, apitest.UnlistedPerson), http.StatusNotFound)
		method, accept, reply := http.MethodPost, "/deliveries/1/accept", "/reply"
		accepted := map[string]any{}
		if version == "v2" {
			method, accept, reply = http.MethodPut, "/deliveries/1/state", "/replies"
			accepted["state"] = "accepted"
		}
		apitest.RequireTaken(t, version+": the session accepts the message", rig.Send(t, token, method, message+answered[version]+accept, accepted), http.StatusOK)
		apitest.RequireTaken(t, version+": the session replies to it",
			rig.Send(t, token, http.MethodPost, message+answered[version]+reply, map[string]any{"attempt": 1, "body": "Done."}), http.StatusCreated)
		apitest.RequireTaken(t, version+": the session reports an error on the other",
			rig.Send(t, token, http.MethodPost, message+failed[version]+reply, map[string]any{"attempt": 1, "error": "No active model."}), http.StatusOK)
		if replies := apitest.CountRows(t, rig.Database, `select count(*) from messages where in_reply_to = $1`, answered[version]); replies != 1 {
			t.Errorf("%s: %d replies are stored under the message, want the session's one", version, replies)
		}
		if marked := apitest.CountRows(t, rig.Database, `select count(*) from message_deliveries where message_id = $1 and state = 'failed'`, failed[version]); marked != 1 {
			t.Errorf("%s: %d attempts of the other message are marked failed, want one", version, marked)
		}
	}
}
