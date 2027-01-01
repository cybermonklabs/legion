//go:build testhooks

package routes_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apisearch "github.com/sjawhar/envoy/internal/dispatch/api/search"
	"github.com/sjawhar/envoy/internal/dispatch/api/usecases"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

type callerValueCheck struct {
	code              apicode.Code
	check, value, why string
	mounts            []string
	witness           callerMounted
	layer             func(mount callerMount, credential callerCredential) bool
	ruleAfter         bool
	vary              func(t *testing.T, v callerVary) callerReply
	unvaried          func(t *testing.T, v callerVary) string
}

func callerALayer(callerMount, callerCredential) bool { return true }

// callerSessionAnswersMounts are the reads of a session's answers, which carry the direct messages
// written to it, so a credential without the person scope reads them only for a session of its own
// person (refuseAnswersOfAnotherPerson).
var callerSessionAnswersMounts = []string{"GET /api/v1/agents/{session_id}/answers", "GET /api/v2/agents/{session_id}/answers"}

const callerAgentMark = "PUT /api/v1/me/agents/{session_id}/state"

func takeBackFilledPairs(t *testing.T, w *callerWorld) {
	t.Helper()
	testcleanup.Add(t, func() {
		apitest.SeedExec(t, w.database, "take back the mark that the session pairs are filled", `delete from session_projects_filled`)
	})
}

var callerValueChecks = []callerValueCheck{
	{code: apicode.ActorSessionMismatch, check: "the Referenced by page's and count's hold of a session's credential to its own session (referencedByListing)",
		value: "the session the query names", why: "a credential that proved one session reads as that session; the query's session parameter names another",
		mounts:  []string{"GET /api/v2/reference-rows", "GET /api/v2/reference-row-count"},
		witness: callerMounted{mount: "GET /api/v2/reference-rows"},
		vary: func(t *testing.T, v callerVary) callerReply {
			return v.Send(t, callerQueryEdited(v.built.send, func(query url.Values) { query.Del("session") }), v.built.target)
		},
		unvaried: func(t *testing.T, v callerVary) string {
			_, raw, _ := strings.Cut(v.built.send.target, "?")
			query, _ := url.ParseQuery(raw)
			issue := callerSend{method: http.MethodGet, target: "/api/v2/issues/" + strings.TrimPrefix(query.Get("to"), "dispatch://")}
			if reply := v.w.Send(t, v.mount, v.kind.present(t, v.w, issue, v.built.target)); reply.status == http.StatusNotFound {
				return "the caller may not read the issue the query names, which GET /api/v2/issues/{key} answers 404, so the read answers 404 whatever session the query names"
			}
			return ""
		}},
	{code: apicode.ActorSessionMismatch, check: "the person rule of a session's answers (refuseAnswersOfAnotherPerson)",
		value: "the session the path names", why: "a credential without the person scope reads no answers of a session that now acts for another person",
		mounts: callerSessionAnswersMounts, witness: callerMounted{mount: callerSessionAnswersMounts[0]},
		vary: func(t *testing.T, v callerVary) callerReply {
			actor, _ := v.resolve(t, v.kind.present(t, v.w, v.built.send.rekeyed(), v.built.target))
			if actor.Owner == nil {
				v.sent.unsent = "its credential names no person to tie the path's session to"
				return callerReply{}
			}
			session := v.mount.pathValue(v.built.send.target, "{session_id}")
			var tied time.Time
			if err := v.w.database.Pool.QueryRow(context.Background(), `
				insert into session_owners (session_id, login, first_at)
				select $1, $2, greatest(clock_timestamp(), max(first_at) + interval '1 microsecond') from session_owners where session_id = $1
				returning first_at
			`, session, model.CanonicalLogin(*actor.Owner)).Scan(&tied); err != nil {
				t.Fatalf("tie %s to the caller's person: %v", session, err)
			}
			defer v.Exec(t, `delete from session_owners where session_id = $1 and first_at = $2`, session, tied)
			return v.Send(t, v.built.send, v.built.target)
		}},
	{code: apicode.ActorSessionMismatch, check: "core.Server.BearerSessionActor, which the late parts of the session and daemon rules run as the handler does",
		value: "the writer the body's actor member names", why: "a credential that proved one session writes as that session, and a person's token as no Legion daemon; the body names another",
		witness: callerMounted{mount: "POST /api/v1/comments/{id}/reply"},
		layer: func(mount callerMount, credential callerCredential) bool {
			switch kind := mount.rule().Kind; {
			case testserver.JudgesItsWriterByBody(kind):
				return !credential.person
			case kind == core.CallerOwnSessionForTest:
				return !core.ApiRouteDecodedForTest(mount.route)
			}
			return false
		},
		ruleAfter: true,
		vary: func(t *testing.T, v callerVary) callerReply {
			built := v.fresh(t)
			if strings.HasSuffix(v.mount.pattern, "/reply") || strings.HasSuffix(v.mount.pattern, "/replies") || v.mount.acceptsAttempt() {
				v.answersAttempt(t, built)
			}
			return v.Send(t, callerBodyEdited(t, built.send, func(body map[string]any) { delete(body, "actor") }), built.target)
		},
		unvaried: func(t *testing.T, v callerVary) string {
			session := v.credentialActor(t, v.built).ID
			if _, err := model.ParseRoute("session:" + session); v.mount.acceptsAttempt() && err != nil {
				return "no message is sent to a session whose id no route reads, a Legion daemon's, so none is its own to accept"
			}
			return ""
		}},
	{code: apicode.NotAuthor, check: "the author check of an ask's, a comment's or a message's edit",
		value: "the object the path names", why: "only its author edits it, which the stored row says",
		witness: callerMounted{mount: "PATCH /api/v1/comments/{id}"},
		vary: func(t *testing.T, v callerVary) callerReply {
			built := v.fresh(t)
			table := map[string]string{"asks": "asks", "comments": "comments", "messages": "messages"}[v.mount.segmentBefore("{id}")]
			facts.ExecItems(t, v.w.database.Pool, `update `+table+` set author = $2::jsonb where id = $1::uuid`,
				v.mount.pathValue(built.send.target, "{id}"), v.Recorded(t, built))
			return v.Send(t, built.send, built.target)
		}},
	{code: apicode.RetractionForbidden, check: "the retraction of a check result (results_retract.go)",
		value: "the result the path names", why: "only the session that recorded it, the claimant of its issue or a person retracts it, which the stored row says",
		witness: callerMounted{mount: "PUT /api/v2/results/{id}/state"},
		vary: func(t *testing.T, v callerVary) callerReply {
			built := v.fresh(t)
			var recorder model.Actor
			if err := json.Unmarshal(v.Recorded(t, built), &recorder); err != nil {
				t.Fatalf("read the caller's recorded actor: %v", err)
			}
			v.Exec(t, `update check_results set session = $2 where id = $1::uuid`, v.mount.pathValue(built.send.target, "{id}"), recorder.ID)
			return v.Send(t, built.send, built.target)
		}},
	{code: apicode.SearchRecordNotYours, check: "the opened hit of a search record (search_opened_hits.go)",
		value: "the search record the path names", why: "only the caller who searched writes its opened hits, which the stored record says",
		witness: callerMounted{server: callerServer{public: true}, mount: "POST /api/v2/search-records/{id}/opened-hits"},
		vary: func(t *testing.T, v callerVary) callerReply {
			search, hit := v.ownSearch(t)
			send := v.built.send.rekeyed()
			send.target = strings.Replace(v.mount.pattern, "{id}", search, 1)
			send.body, send.raw = map[string]any{"kind": hit.Kind, "id": hit.ID, "rank": 1}, nil
			return v.Send(t, send, v.built.target)
		}},
	{code: apicode.SettleNotPermitted, check: "settleNodeFrom (maySettle)",
		value: "the proposal the path names", why: "a caller who is not a person settles only a proposal whose stored author it proves",
		witness: callerMounted{mount: "POST /api/v1/issues/{key}/nodes/{id}/settle"},
		vary: func(t *testing.T, v callerVary) callerReply {
			built := v.fresh(t)
			kind, id, _ := strings.Cut(v.mount.pathValue(built.send.target, "{id}"), "/")
			v.Exec(t, `update graph_nodes set made_by = $3::jsonb where kind = $1 and id = $2`, kind, id, v.Recorded(t, built))
			return v.Send(t, built.send, built.target)
		}},
	{code: apicode.ReaderWordsForbidden, check: "the read of a reader's recorded words (reader_words.go)",
		value: "the reader the query names", why: "a person reads their own words alone, and the query names another person",
		witness: callerMounted{mount: "GET /api/v2/words"},
		vary: func(t *testing.T, v callerVary) callerReply {
			var reader model.Actor
			if err := json.Unmarshal(v.Recorded(t, v.built), &reader); err != nil {
				t.Fatalf("read the caller's recorded actor: %v", err)
			}
			return v.Send(t, callerQueryEdited(v.built.send, func(query url.Values) { query.Set("reader", reader.ID) }), v.built.target)
		}},
	{code: apicode.IssueCreateScopeRequired, check: "the issue-create scope's project check (refuseIssueCreateWithoutScope)",
		value: "the body's project", why: "the rule admits a credential that holds issue-create, which creates issues in the one project it names alone",
		mounts:  callerIssueCreateMounts,
		witness: callerMounted{server: callerServer{issueCreateScope: true}, mount: "POST /api/v2/issues"},
		vary: func(t *testing.T, v callerVary) callerReply {
			built := v.fresh(t)
			actor, _, err := api.ServerOptionalActorForTest(v.w.served, v.kind.present(t, v.w, built.send.rekeyed(), built.target))
			switch {
			case err != nil:
				v.sent.unsent = fmt.Sprintf("its credential does not resolve: %v", err)
				return callerReply{}
			case actor.Credential == nil || len(actor.Credential.Projects) != 1:
				v.sent.unsent = "its credential names no one project to move the create to"
				return callerReply{}
			}
			return v.Send(t, callerBodyEdited(t, built.send, func(body map[string]any) {
				body["project"], body["force"] = actor.Credential.Projects[0], true
			}), built.target)
		}},
	{code: apicode.SessionScope, check: "gateV2Authorities, the sessions a /api/v2 body names (routing.SessionAddressing)",
		value: "the session of each `agent` item of the body", why: "a broker token of one session writes the agent mark of that session alone, whatever scopes it holds",
		mounts: []string{"PATCH /api/v2/me/marks"}, layer: callerALayer,
		witness: callerMounted{mount: "PATCH /api/v2/me/marks"},
		vary: func(t *testing.T, v callerVary) callerReply {
			built := v.fresh(t)
			var session model.Actor
			if err := json.Unmarshal(v.Recorded(t, built), &session); err != nil {
				t.Fatalf("read the caller's recorded actor: %v", err)
			}
			return v.Send(t, callerBodyEdited(t, built.send, func(body map[string]any) {
				items, _ := body["items"].([]any)
				for _, item := range items {
					if mark, _ := item.(map[string]any); mark["kind"] == "agent" {
						mark["id"] = session.ID
					}
				}
			}), built.target)
		}},
	{code: apicode.RunReportForbidden, check: "the hold of a report to its launch's worker, or to the issue's daemon forwarding that worker's report (reportSubmitter, readRunReport)",
		value:   "the launch the path or the body names, and the session a forwarding daemon's body names",
		why:     "the rule admits every proven session and the issue's daemon, and the stored launch says which session reports for it",
		mounts:  []string{reportWriteRow, apitest.LatestReportReadRow, apitest.ReceiptReportReadRow},
		witness: callerMounted{mount: reportWriteRow},
		vary: func(t *testing.T, v callerVary) callerReply {
			built := v.fresh(t)
			session, run := v.credentialActor(t, built).ID, v.mount.pathValue(built.send.target, "{run}")
			var bound string
			if err := v.w.database.Pool.QueryRow(context.Background(), `select session from workflow_run_launches where run_id = $1::uuid`, run).Scan(&bound); err != nil {
				t.Fatalf("read the session the launch of %s binds: %v", run, err)
			}
			if v.mount.method != http.MethodGet && session == core.LegionDaemonSessionOfForTest(v.mount.pathValue(built.send.target, "{key}")) {
				return v.Send(t, callerBodyEdited(t, built.send, func(body map[string]any) { body["session"] = bound }), built.target)
			}
			const bind = `update workflow_run_launches set session = $2 where run_id = $1::uuid`
			v.Exec(t, bind, run, session)
			defer v.Exec(t, bind, run, bound)
			return v.Send(t, built.send, built.target)
		}},
	{code: apicode.RunReportForbidden, check: "the exact session bound to the requested task launch (authorizeTaskLaunchSession)",
		value:   "the stored launch's worker session",
		why:     "a proved session can receive work for a launch bound to that session",
		mounts:  []string{apitest.TaskLaunchReadRow},
		witness: callerMounted{mount: apitest.TaskLaunchReadRow},
		vary: func(t *testing.T, v callerVary) callerReply {
			built := v.fresh(t)
			session := v.credentialActor(t, built).ID
			issue := v.mount.pathValue(built.send.target, "{key}")
			run := v.mount.pathValue(built.send.target, "{run}")
			number := v.mount.pathValue(built.send.target, "{number}")
			const boundTo = `select session from workflow_run_launches where issue_key = $1 and run_id = $2::uuid and launch = $3::text::bigint`
			var bound string
			if err := v.w.database.Pool.QueryRow(t.Context(), boundTo, issue, run, number).Scan(&bound); err != nil {
				t.Fatalf("read the bound worker of %s/%s/%s: %v", issue, run, number, err)
			}
			const bind = `update workflow_run_launches set session = $4 where issue_key = $1 and run_id = $2::uuid and launch = $3::text::bigint`
			v.Exec(t, bind, issue, run, number, session)
			defer v.Exec(t, bind, issue, run, number, bound)
			return v.Send(t, built.send, built.target)
		}},
	{code: apicode.RunReportForbidden, check: "a session's hold of its task to itself (agentTask)",
		value:   "the session the path names",
		why:     "the rule admits every proven session, and each reads the task of its own session alone",
		mounts:  []string{apitest.AgentTaskReadRow},
		witness: callerMounted{mount: apitest.AgentTaskReadRow},
		vary: func(t *testing.T, v callerVary) (reply callerReply) {
			session := v.credentialActor(t, v.built).ID
			send := v.built.send.rekeyed()
			send.target = callerFilled(t, v.mount.pattern, map[string]string{"session_id": session}, nil)
			v.w.whileDriveProjectIsPublic(t, func() {
				v.w.drive.SeedAgentTask(t, session)
				reply = v.Send(t, send, v.built.target)
			})
			return reply
		}},
	{code: apicode.RunReportForbidden, check: "the daemon of the team that took the exact task attempt (RecordTaskLaunchExecution)",
		value:   "the attempt's stored team project",
		why:     "the daemon's proven project must match the launch's executing team",
		mounts:  []string{"PUT /api/v2/issues/{key}/runs/{run}/launches/{number}/execution"},
		witness: callerMounted{server: callerServer{public: true}, mount: "PUT /api/v2/issues/{key}/runs/{run}/launches/{number}/execution"},
		vary: func(t *testing.T, v callerVary) callerReply {
			built := v.fresh(t)
			actor := v.credentialActor(t, built)
			if actor.Project == nil {
				t.Fatal("execution reached its team check with no proven project")
			}
			issue := v.mount.pathValue(built.send.target, "{key}")
			run := v.mount.pathValue(built.send.target, "{run}")
			const reassign = `update workflow_task_attempts set team_project = $3 where issue_key = $1 and id = $2::uuid`
			v.Exec(t, reassign, issue, run, *actor.Project)
			return v.Send(t, built.send, built.target)
		}},
	{code: apicode.SessionScope, check: "the mark of an agent whose conversation the credential reads (requireMarkableSession)",
		value: "the session the path names", why: "a person marks any agent at their own sign-in, and their token or their agent only one that it reads",
		mounts:  []string{callerAgentMark},
		witness: callerMounted{mount: callerAgentMark},
		vary: func(t *testing.T, v callerVary) callerReply {
			const turn = `update projects set visibility = $2 where key = $1`
			v.Exec(t, turn, callerOtherProject, model.ProjectPublic)
			defer v.Exec(t, turn, callerOtherProject, model.ProjectPrivate)
			ofPublic := "a-session-of-a-public-project-" + uuid.NewString()
			v.w.placeSession(t, ofPublic, callerOtherProject)
			send := v.built.send.rekeyed()
			send.target = callerFilled(t, v.mount.pattern, map[string]string{"session_id": ofPublic}, nil)
			return v.Send(t, send, v.built.target)
		}},
	callerAuthority("GET /api/v2/projects", "the query's include=default_assignee, the person each project defaults to, which only a credential holding person reads",
		func(t *testing.T, v callerVary) callerReply {
			return v.Send(t, callerQueryEdited(v.built.send, func(query url.Values) { query.Del("include") }), v.built.target)
		}),
	callerAuthority("GET /api/v2/agents/{session_id}/artifacts", "the query's slug left out: the list of a conversation's files, where naming one file reads it without person",
		func(t *testing.T, v callerVary) callerReply {
			return v.Send(t, callerQueryEdited(v.built.send, func(query url.Values) { query.Set("slug", v.w.drive.Values["fileSlug"]) }), v.built.target)
		}),
	callerAuthority("PATCH /api/v2/asks/{id}", "the body's asked_of, which hands the ask to a person (askAskedOfAuthority)",
		func(t *testing.T, v callerVary) callerReply {
			built := v.fresh(t)
			facts.SetAuthor(t, v.w.database.Pool, "ask", v.mount.pathValue(built.send.target, "{id}"), v.Recorded(t, built))
			return v.Send(t, callerBodyEdited(t, built.send, func(body map[string]any) {
				delete(body, "asked_of")
				body["question"] = "Which way does the tour go now?"
			}), built.target)
		}),
	callerAuthority("PATCH /api/v2/projects/{key}", "the body's default_assignee, or its proven_sessions set to false, which a person decides",
		func(t *testing.T, v callerVary) callerReply {
			built := v.fresh(t)
			return v.Send(t, callerBodyEdited(t, built.send, func(body map[string]any) {
				delete(body, "default_assignee")
				delete(body, "proven_sessions")
			}), built.target)
		}),
	callerAuthority("PUT /api/v2/asks/{id}/state", "the body's state answered or declined, a person's answer (askAnsweredAuthority, askDeclinedAuthority)",
		func(t *testing.T, v callerVary) callerReply {
			built := v.fresh(t)
			return v.Send(t, callerBodyEdited(t, built.send, func(body map[string]any) {
				clear(body)
				body["state"], body["reason"] = "resolved", "Settled on the issue."
			}), built.target)
		}),
	callerAuthority("PUT /api/v2/credential-requests/{id}/state", "the body's state: approved or denied, which needs person and approve, or dismissed, which needs person",
		func(t *testing.T, v callerVary) callerReply {
			record := v.mount.pathValue(v.built.send.target, "{id}")
			v.w.tour.Secrets.Answer(http.MethodPost, "/v1/credential-requests/"+record+"/dismiss", http.StatusOK, map[string]any{
				"record_id": record, "dismissed_by": "alice", "dismissed_at": "2026-11-19T00:00:00Z",
			})
			return v.Send(t, callerBodyEdited(t, v.built.send, func(body map[string]any) {
				clear(body)
				body["state"] = "dismissed"
			}), v.built.target)
		}),
}

func callerAuthority(mount, value string, vary func(t *testing.T, v callerVary) callerReply) callerValueCheck {
	return callerValueCheck{code: apicode.OAuthScopeRequired, check: "gateV2Authorities, an authority rule of the route", value: value,
		why: "the route's caller rule implies no scope; the scope is one this value of the request needs", mounts: []string{mount},
		witness: callerMounted{mount: mount}, layer: callerALayer, vary: vary}
}

func (mount callerMount) valueCheck(reply callerReply) (string, callerValueCheck, bool) {
	for at, check := range callerValueChecks {
		if reply.code == mount.CodeName(check.code) && (check.mounts == nil || slices.Contains(check.mounts, mount.Name())) {
			return callerValueEntry(at), check, true
		}
	}
	return "", callerValueCheck{}, false
}

func callerValueEntry(at int) string { return fmt.Sprintf("callerValueChecks[%d]", at) }

func (v callerVary) moved(t *testing.T, check callerValueCheck, moved callerReply) (string, bool) {
	t.Helper()
	if moved.succeeded() {
		return "a 2xx", true
	}
	rule := v.mount.rule()
	code := core.CallerRuleRefusalCodeForTest(rule)
	call, resolves := v.w.callOf(t, v.mount, v.kind, v.sent.send, v.sent.target)
	if !resolves || !check.ruleAfter || code.IsZero() {
		return "a 2xx", false
	}
	if call.admission(v.w, v.mount) != callerRefusesLate {
		_, next, listed := v.mount.handlerCheck(moved, callerCredential{resolves: true, person: call.Holds(model.ScopePerson)})
		if listed && next.admit(t, v).succeeded() {
			return "a 2xx past " + next.check, true
		}
		return "a 2xx", false
	}
	name := v.mount.CodeName(code)
	wanted := "a 2xx or the caller rule's own 403 " + name + " from its late part, with the handler not run"
	if moved.status != http.StatusForbidden || moved.code != name {
		return wanted, false
	}
	request := v.kind.present(t, v.w, v.sent.send.rekeyed(), v.sent.target)
	key := request.Header.Get(contracts.IdempotencyKeyHeader)
	reply, ran := v.w.Probe(t, v.mount, request)
	if ran > 0 || reply.status != moved.status || reply.code != name {
		return fmt.Sprintf("%s, and through the route's own chain it was answered %s and ran the handler %d times", wanted, reply, ran), false
	}
	if usecases.KeyedMethodForTest(v.mount.route) && (!v.w.keyless(t, moved, v.sent.key) || !v.w.keyless(t, reply, key)) {
		return fmt.Sprintf("%s, naming no Idempotency-Key and leaving no row under the key its request sent; through the route's own chain it was answered %s", wanted, reply), false
	}
	return "the caller rule's own 403 " + name + " from its late part", true
}

type callerHandlerCheck struct {
	code       apicode.Code
	check, why string
	mounts     []string
	witness    callerMounted
	admit      func(t *testing.T, v callerVary) callerReply
	// noPerson limits the check to a credential that holds no person, where a check of a person on
	// the same mounts gives the same code.
	noPerson bool
}

var callerHandlerChecks = []callerHandlerCheck{
	{code: apicode.RunReportForbidden, check: "the import handlers' check for the issue's proven project daemon",
		why:     "the route's signed-in rule admits other identities and the import handler checks the writer against the stored issue's project",
		mounts:  []string{"PUT /api/v2/issues/{key}/workflow/import", "PUT /api/v2/issues/{key}/workflow/import/continuation"},
		witness: callerMounted{mount: "PUT /api/v2/issues/{key}/workflow/import"},
		admit:   admitAsIssueDaemon},
	{code: apicode.ParentApproverRequired, check: "the parent approval's hold of the caller to a session that holds the architect claim of the child's parent (lockParentApprover)",
		why:     "the proven-session rule admits every proven session's broker token, and only the approval's transaction reads, under the locks of the child and its parent, which sessions the Legion daemon published as the parent's architect",
		mounts:  []string{"POST /api/v2/issues/{key}/parent-approvals"},
		witness: callerMounted{mount: "POST /api/v2/issues/{key}/parent-approvals"},
		admit: func(t *testing.T, v callerVary) callerReply {
			built := v.fresh(t)
			v.w.holdParentArchitect(t, v.mount.pathValue(built.send.target, "{key}"), v.credentialActor(t, built).ID)
			return v.Send(t, built.send, built.target)
		}},
	{code: apicode.RoleHolderForbidden, check: "the wait write's hold of the caller to the issue's current architect (writeWorkflowWait)",
		why:     "the wait caller rule verifies the session credential, and the handler checks the issue's daemon-published architect assignment under the issue lock",
		mounts:  []string{"PUT /api/v2/issues/{key}/workflow/waits/{id}", "PUT /api/v2/issues/{key}/workflow/waits/{id}/acknowledgement"},
		witness: callerMounted{mount: "PUT /api/v2/issues/{key}/workflow/waits/{id}"},
		admit: func(t *testing.T, v callerVary) callerReply {
			built := v.fresh(t)
			issue := v.mount.pathValue(built.send.target, "{key}")
			key := testserver.NewBrokerCaller(t)
			token := "wait-architect-republication-" + uuid.NewString()
			v.w.tour.BrokerSays(token, testserver.LiveDaemonTokenOf(key.Jkt, core.LegionProjectOfForTest(issue)))
			daemon := testserver.TourCaller{Token: token, Broker: key}
			testserver.PublishPeopleArchitect(t, v.w.tour, issue, v.credentialActor(t, built).ID, daemon)
			return v.Send(t, built.send, built.target)
		}},
	{code: apicode.BrowserSignInRequired, check: "the handler's check of the deployment's sign-in (github_account.go)",
		why:     "the browser rule admits any person at a browser, and the handler alone reads whether the deployment's sign-in holds a verified principal for that browser",
		mounts:  []string{"GET /api/v1/me/github-account", "GET /api/v2/me/github-account", "DELETE /api/v2/me/github-account"},
		witness: callerMounted{mount: "GET /api/v2/me/github-account"},
		admit: func(t *testing.T, v callerVary) callerReply {
			var person model.Actor
			if err := json.Unmarshal(v.Recorded(t, v.built), &person); err != nil {
				t.Fatalf("read the caller's recorded actor: %v", err)
			}
			signIn := api.ServerDepsForTest(v.w.served).Identity
			api.ServerDepsForTest(v.w.served).Identity = callerVerified{PrincipalIdentity: signIn.(identity.PrincipalIdentity), login: person.ID}
			defer func() { api.ServerDepsForTest(v.w.served).Identity = signIn }()
			return v.Send(t, v.built.send.rekeyed(), v.built.target)
		}},
	{code: apicode.StepWriter, noPerson: true,
		check: "the daemon record writes' hold of the writer to a credential that proves the daemon session (requireDaemonRecordProof)",
		why: "the daemon's rules admit a credential that names the issue's daemon session and proves none, the shared token, " +
			"which still writes a step's rating; the record handlers alone refuse it every other daemon record",
		mounts:  daemonRecordProofMounts,
		witness: callerMounted{server: callerServer{public: true}, mount: "PUT /api/v2/issues/{key}/steps/{id}/experiment"},
		admit:   admitAsIssueDaemon},
	{code: apicode.RoleHolderNotProven, check: "the role-holder writes' hold of the daemon to a credential that proves its session (writeRoleHoldersNotProven)",
		why: "the role-holder rule admits a credential that names the issue's daemon session and proves none, the shared token, " +
			"and only the handler refuses it",
		mounts: []string{"PUT /api/v2/issues/{key}/role-holder-set",
			"PUT /api/v2/issues/{key}/role-holder-session-set"},
		witness: callerMounted{server: callerServer{public: true}, mount: "PUT /api/v2/issues/{key}/role-holder-set"},
		admit:   admitAsIssueDaemon},
	{code: apicode.StepWriter, check: "the step write's and the commits write's hold of a person to the issue's assignee and to an acceptance run that person makes (refuseAllButTheAssignee, workflowstore.PutOwnAcceptance)",
		why: "the step writer's rule admits every credential that holds person, and only the write's transaction reads the issue's assignee and the run its write names",
		mounts: []string{"PUT /api/v1/issues/{key}/steps/{id}", "PUT /api/v2/issues/{key}/steps/{id}",
			"PUT /api/v1/issues/{key}/steps/{id}/commit-set", "PUT /api/v2/issues/{key}/steps/{id}/commit-set"},
		witness: callerMounted{mount: "PUT /api/v2/issues/{key}/steps/{id}"},
		admit: func(t *testing.T, v callerVary) callerReply {
			person := v.credentialActor(t, v.built)
			login := person.ID
			if person.Owner != nil {
				login = *person.Owner
			}
			key := v.mount.pathValue(v.built.send.target, "{key}")
			v.Exec(t, `update issues set assignee = $2 where key = $1`, key, login)
			send := v.built.send.rekeyed()
			send.target = callerFilled(t, v.mount.pattern, map[string]string{"key": key, "id": uuid.NewString()}, nil)
			acceptance := map[string]any{"task": "a", "step": 2, "kind": "step", "role": "acceptance", "generation": 1}
			if strings.HasSuffix(v.mount.pattern, "/commit-set") {
				acceptance["end_commit"] = strings.Repeat("a", 40)
			} else {
				acceptance["started_at"] = time.Now().UTC().Format(time.RFC3339)
			}
			send.body, send.raw = acceptance, nil
			return v.Send(t, send, v.built.target)
		}},
	{code: apicode.ProjectOwnerRequired, check: "the access writes' hold of the caller to the project's owner or an administrator (mayChangeAccess)",
		why: "the access writes admit every credential that holds person and approve, and only the write's transaction reads the project's owner, under the locks an access write takes (writeProjectAccess)",
		mounts: []string{"PUT /api/v2/projects/{key}/access", "PUT /api/v2/projects/{key}/access/persons/{email}",
			"DELETE /api/v2/projects/{key}/access/persons/{email}"},
		witness: callerMounted{server: callerServer{public: true}, mount: "PUT /api/v2/projects/{key}/access"},
		admit: func(t *testing.T, v callerVary) callerReply {
			person := v.credentialActor(t, v.built)
			login := person.ID
			if person.Owner != nil {
				login = *person.Owner
			}
			key := v.mount.pathValue(v.built.send.target, "{key}")
			var owner *string
			if err := v.w.database.Pool.QueryRow(context.Background(), `select owner from projects where key = $1`, key).Scan(&owner); err != nil {
				t.Fatalf("read %s's owner: %v", key, err)
			}
			v.Exec(t, `update projects set owner = $2 where key = $1`, key, login)
			defer v.Exec(t, `update projects set owner = $2 where key = $1`, key, owner)
			return v.Send(t, v.built.send.rekeyed(), v.built.target)
		}},
	{code: apicode.IssueCreateScopeRequired, check: "the outage join's hold of an opening issue to DISPATCH_ISSUE_CREATE_OUTAGE_PROJECTS (outageIssueGranted)",
		why:     "the project-daemon rule admits the project's proven daemon, and the outage handler alone reads whether the deployment grants that project an outage issue when the join opens one",
		mounts:  []string{"POST /api/v2/projects/{key}/legion-outages"},
		witness: callerMounted{server: callerServer{issueCreateScope: true}, mount: "POST /api/v2/projects/{key}/legion-outages"},
		admit: func(t *testing.T, v callerVary) callerReply {
			key := v.mount.pathValue(v.built.send.target, "{key}")
			prior := api.ServerDepsForTest(v.w.served).OutageIssueProjects
			api.ServerDepsForTest(v.w.served).OutageIssueProjects = append(slices.Clone(prior), key)
			defer func() { api.ServerDepsForTest(v.w.served).OutageIssueProjects = prior }()
			return v.Send(t, v.built.send.rekeyed(), v.built.target)
		}},
	{code: apicode.CheckInNotOwner, check: "the check-in removal's hold of the caller to the person who turned the check-in on (deleteCheckIn)",
		why:     "the person rule admits every person who may see the issue, and only the write's transaction reads, under the issue's lock, who owns the issue's check-in",
		mounts:  []string{"DELETE /api/v2/issues/{key}/check-in"},
		witness: callerMounted{server: callerServer{public: true}, mount: "DELETE /api/v2/issues/{key}/check-in"},
		admit: func(t *testing.T, v callerVary) callerReply {
			built := v.fresh(t)
			person := v.credentialActor(t, built)
			login := person.ID
			if person.Owner != nil {
				login = *person.Owner
			}
			v.Exec(t, `update check_ins set owner_login = $2 where issue_key = $1`, v.mount.pathValue(built.send.target, "{key}"), model.CanonicalLogin(login))
			return v.Send(t, built.send, built.target)
		}},
	{code: apicode.CheckInOtherSession, check: "the reminder's hold of the caller to the session the check-in names (recordCheckInReminder)",
		why:     "the bearer rule admits every bearer credential that proves or names a session, and only the record's transaction reads, under the issue's lock and the check-in's row lock, which session the check-in names",
		mounts:  []string{"POST /api/v2/issues/{key}/check-in/reminders"},
		witness: callerMounted{mount: "POST /api/v2/issues/{key}/check-in/reminders"},
		admit: func(t *testing.T, v callerVary) callerReply {
			built := v.fresh(t)
			v.Exec(t, `update check_ins set session_id = $2 where issue_key = $1 and state <> 'removed'`,
				v.mount.pathValue(built.send.target, "{key}"), v.credentialActor(t, built).ID)
			return v.Send(t, built.send, built.target)
		}},
}

func admitAsIssueDaemon(t *testing.T, v callerVary) callerReply {
	t.Helper()
	at := slices.IndexFunc(capturedCallers(), func(kind capturedCaller) bool { return kind.id == "daemon" })
	if at < 0 {
		t.Fatalf("no issue daemon caller for the admission control of %s", v.mount.Name())
	}
	v.kind = capturedCallers()[at]
	built := v.fresh(t)
	return v.Send(t, built.send, built.target)
}

func (mount callerMount) handlerCheck(reply callerReply, credential callerCredential) (string, callerHandlerCheck, bool) {
	for at, check := range callerHandlerChecks {
		if reply.code == mount.CodeName(check.code) && slices.Contains(check.mounts, mount.Name()) && !(check.noPerson && credential.person) {
			return callerHandlerEntry(at), check, true
		}
	}
	return "", callerHandlerCheck{}, false
}

func callerHandlerEntry(at int) string { return fmt.Sprintf("callerHandlerChecks[%d]", at) }

func (reply callerReply) succeeded() bool {
	return reply.status >= http.StatusOK && reply.status < http.StatusMultipleChoices
}

type callerVary struct {
	w     *callerWorld
	mount callerMount
	kind  capturedCaller
	built callerBuilt
	sent  *callerSent
}

type callerSent struct {
	send   callerSend
	target callerTarget
	key    string
	unsent string
}

func (v callerVary) fresh(t *testing.T) callerBuilt {
	t.Helper()
	_, requests, _ := sharedCallerParts(t)
	return requests[v.mount.Name()](t, v.w, v.mount)(t)
}

func (v callerVary) Send(t *testing.T, send callerSend, target callerTarget) callerReply {
	t.Helper()
	send.bearerActor = send.bearerActor || declaresActor(v.mount.route.Body)
	send = send.rekeyed()
	request := v.kind.present(t, v.w, send, target)
	*v.sent = callerSent{send: send, target: target, key: request.Header.Get(contracts.IdempotencyKeyHeader)}
	return v.w.Send(t, v.mount, request)
}

func declaresActor(body core.RequestBodyForTest) bool {
	return slices.ContainsFunc(access.BodyTypesForTest(body), func(typ reflect.Type) bool {
		return core.DeclaresMemberForTest(core.MembersDeclaredByForTest(typ), "actor")
	})
}

func (v callerVary) answersAttempt(t *testing.T, built callerBuilt) {
	t.Helper()
	var session model.Actor
	if err := json.Unmarshal(v.Recorded(t, built), &session); err != nil {
		t.Fatalf("read the caller's recorded actor: %v", err)
	}
	id := v.mount.pathValue(built.send.target, "{id}")
	deliveries := map[string][2]string{"comments": {"comment_deliveries", "comment_id"}, "messages": {"message_deliveries", "message_id"}}[v.mount.segmentBefore("{id}")]
	v.Exec(t, `update `+deliveries[0]+` set session_id = $2 where `+deliveries[1]+` = $1::uuid and attempt = 1`, id, session.ID)
	if v.mount.acceptsAttempt() {
		v.Exec(t, `update messages set target = 'session:' || $2 where id = $1::uuid and in_reply_to is null`, id, session.ID)
	}
}

func (mount callerMount) acceptsAttempt() bool {
	return strings.Contains(mount.pattern, "/deliveries/{attempt}/")
}

func (v callerVary) Recorded(t *testing.T, built callerBuilt) []byte {
	t.Helper()
	send := built.send.rekeyed()
	send.bearerActor = send.bearerActor || declaresActor(v.mount.route.Body)
	presented := v.kind.present(t, v.w, send, built.target)
	actor, human := v.resolve(t, presented)
	var body struct {
		Actor *model.Actor `json:"actor"`
	}
	if presented.Body != nil {
		if raw, err := io.ReadAll(presented.Body); err == nil {
			_ = json.Unmarshal(raw, &body)
		}
	}
	if written, _, err := v.w.served.ResolveRecordedActor(presented, actor, human, body.Actor); err == nil {
		actor = written
	}
	encoded, err := json.Marshal(actor.Recorded())
	if err != nil {
		t.Fatalf("encode %s's actor: %v", v.kind.id, err)
	}
	return encoded
}

func (v callerVary) credentialActor(t *testing.T, built callerBuilt) model.Actor {
	t.Helper()
	actor, _ := v.resolve(t, v.kind.present(t, v.w, built.send.rekeyed(), built.target))
	return actor.Recorded()
}

func (v callerVary) resolve(t *testing.T, presented *http.Request) (model.Actor, bool) {
	t.Helper()
	actor, human, err := api.ServerOptionalActorForTest(v.w.served, presented)
	if err != nil {
		t.Fatalf("resolve %s: %v", v.kind.id, err)
	}
	return actor, human
}

func (v callerVary) Exec(t *testing.T, statement string, args ...any) {
	t.Helper()
	changed, err := v.w.database.Pool.Exec(context.Background(), statement, args...)
	if err != nil || changed.RowsAffected() != 1 {
		t.Fatalf("change the value (%s %v): %d rows, %v", statement, args, changed.RowsAffected(), err)
	}
}

func (v callerVary) ownSearch(t *testing.T) (string, displaymodel.SearchResult) {
	t.Helper()
	answer := v.searchToured(t)
	if len(answer.Items) == 0 {
		v.w.tour.Issue(t)
		created := apitest.DispatchRequest(t, v.w.handler, http.MethodPost, "/api/v1/issues", map[string]any{
			"project": callerOtherProject, "title": "A toured issue", "spec": "# Spec\n\nA passage the tour reads.", "force": true,
		}, "alice")
		if created.Code != http.StatusCreated {
			t.Fatalf("create an issue of %s: status=%d body=%s", callerOtherProject, created.Code, apitest.CutBody(created.Body.String()))
		}
		testserver.AwaitSettled(t, v.w.database, apitest.DecodeBody[apitest.TourIssue](t, created).Document)
		answer = v.searchToured(t)
	}
	testserver.AwaitBackgroundWrites(t, v.w.served)
	if len(answer.Items) == 0 {
		return answer.SearchID, displaymodel.SearchResult{Kind: "issue", ID: "NONE-1"}
	}
	return answer.SearchID, answer.Items[0]
}

func (v callerVary) searchToured(t *testing.T) apisearch.SearchResultsV2ForTest {
	t.Helper()
	response := httptest.NewRecorder()
	v.w.handler.ServeHTTP(response, v.kind.present(t, v.w, callerSend{method: http.MethodGet, target: "/api/v2/search-results?q=toured+issue"}, v.built.target))
	if response.Code != http.StatusOK {
		t.Fatalf("search as %s: status=%d body=%s", v.kind.id, response.Code, apitest.CutBody(response.Body.String()))
	}
	return apitest.DecodeBody[apisearch.SearchResultsV2ForTest](t, response)
}

func (mount callerMount) segmentBefore(wildcard string) string {
	segments := strings.Split(mount.pattern, "/")
	if at := slices.Index(segments, wildcard); at > 0 {
		return segments[at-1]
	}
	return ""
}

func callerBodyEdited(t *testing.T, send callerSend, edit func(body map[string]any)) callerSend {
	t.Helper()
	encoded := send.raw
	if encoded == nil {
		var err error
		if encoded, err = json.Marshal(send.body); err != nil {
			t.Fatalf("encode the body of %s %s: %v", send.method, send.target, err)
		}
	}
	body := map[string]any{}
	if err := json.Unmarshal(encoded, &body); err != nil {
		t.Fatalf("the body of %s %s is no JSON object: %v", send.method, send.target, err)
	}
	edit(body)
	send.body, send.raw, send.contentType = body, nil, ""
	return send
}

func callerQueryEdited(send callerSend, edit func(query url.Values)) callerSend {
	path, raw, _ := strings.Cut(send.target, "?")
	query, _ := url.ParseQuery(raw)
	edit(query)
	send.target = path
	if encoded := query.Encode(); encoded != "" {
		send.target += "?" + encoded
	}
	return send
}
