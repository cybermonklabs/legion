package api

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func init() { sightWalkSeeds = append(sightWalkSeeds, seedConfiguredHiddenSession) }

func seedConfiguredHiddenSession(t *testing.T, tour *routeTour, f *sightFixture) {
	t.Helper()
	requireTaken(t, "configure HIDDEN's agent as the new-issue session", dispatchRequest(t, tour.handler, http.MethodPut,
		"/api/v1/settings/new-issue", map[string]any{"label": "", "session": f.hiddenSession}, "alice"), http.StatusOK)
}

const (
	sightHiddenRole    = "night-watch"
	typedHiddenAgent   = "session:" + sightHiddenSession
	sightHiddenFailure = "session " + sightHiddenSession + " (HIDDEN's session) does not advertise btw"
)

// These agents are HIDDEN's by the project that Dispatch stores for them alone. Each writes to SEEN with a credential that says
// nothing of HIDDEN, and Dispatch learns their project after that.
const (
	hiddenWriterOfNoProject = "session-of-HIDDEN-by-no-project"
	hiddenWriterOfSeen      = "session-of-HIDDEN-by-SEEN"
	hiddenWriterOfAPerson   = "session-of-HIDDEN-by-a-person"
)

// Of these two writers Dispatch knows no project. A full member reads them by name, a limited one does not.
const (
	unplacedWriter = "session-of-no-project"
	unstoredWriter = "session-without-a-row"
)

var hiddenAgentTexts = []string{sightHiddenSession, "HIDDEN's session", "2027-01-15T08:00:00", "1800000000000",
	hiddenWriterOfNoProject, hiddenWriterOfSeen, hiddenWriterOfAPerson}

// seedHiddenAgentInSeen names HIDDEN's agent and HIDDEN's items in every place of SEEN that can hold them, while HIDDEN is
// still public. It answers SEEN's rows that hold them beside those of f.seen.
func seedHiddenAgentInSeen(t *testing.T, tour *routeTour, f *sightFixture) []projectFixture {
	t.Helper()
	tour.listener.mu.Lock()
	for _, session := range tour.listener.sessions {
		if session["session_id"] == f.hiddenSession {
			session["roles"], session["state"] = []string{sightHiddenRole}, envoy.StateLive
			session["capabilities"] = []string{"btw"}
		}
	}
	tour.listener.interests[f.hiddenSession] = []string{
		issueSubscriberBase(f.seen.issue) + ".>",
		documentSubscriberBase(sightSeen, f.lookup(`select slug from artifacts where id::text = $1`, f.seen.document)) + ".>",
	}
	tour.listener.mu.Unlock()
	expireStoredRoster(t, tour.served)

	const token = "a-token-of-the-agent-of-HIDDEN"
	caller := newBrokerCaller(t)
	proves := liveNamedToken(caller.jkt)
	proves.Session, proves.Projects = f.hiddenSession, []string{sightHidden}
	tour.brokerSays(token, proves)
	idOf := func(response *httptest.ResponseRecorder) string {
		t.Helper()
		return decodeBody[struct {
			ID string `json:"id"`
		}](t, response).ID
	}
	agentSends := func(method, path string, body map[string]any, status int) *httptest.ResponseRecorder {
		t.Helper()
		var sent any
		if body != nil {
			body["actor"] = map[string]any{"kind": "session", "id": f.hiddenSession,
				"origin": map[string]any{"session_title": "HIDDEN's session"}}
			sent = body
		}
		response := tour.serve(caller.presenting(t, method, path, token, sent))
		softlyTaken(t, method+" "+path+" as HIDDEN's agent", response, status)
		return response
	}
	agent := func(path string, body map[string]any, status int) *httptest.ResponseRecorder {
		t.Helper()
		return agentSends(http.MethodPost, path, body, status)
	}
	person := func(method, path string, body any, status int) *httptest.ResponseRecorder {
		t.Helper()
		response := dispatchRequest(t, tour.handler, method, path, body, "alice")
		softlyTaken(t, method+" "+path+" as alice", response, status)
		return response
	}

	named := tourIssue{Key: f.seen.issue}
	at := "/api/v1/issues/" + named.Key
	for _, implementer := range []string{tourRecipient, f.hiddenSession} {
		tour.publishRoleHolders(t, named, []issueRoleHolder{{Role: "implementer", Session: implementer}})
	}
	tour.writePlan(t, named, uuid.NewString(), tourDefaultPlan())
	step := tourStepStart()
	step["session"] = f.hiddenSession
	tour.writeStep(t, named, uuid.NewString(), step)
	seedExec(t, tour.database, "hand on the step of HIDDEN's agent", `insert into handoffs (issue_key, phase, version, body, author, step_session)
		values ($1, $2, 1, '{}', jsonb_build_object('kind', 'session', 'id', $3::text), $4)`,
		named.Key, sightHandoffPhase, legionDaemonSessionOf(named.Key), f.hiddenSession)
	seedExec(t, tour.database, "name HIDDEN's agent as SEEN's controller", `insert into project_controllers
		(project_key, session, status_session, written_at, publication_revision, published_session, published_status_session)
		values ($1, $2, $2, now(), 1, $2, $2)`, sightSeen, f.hiddenSession)
	agent(at+"/claim", map[string]any{}, http.StatusOK)
	uploadDocument(t, tour.handler, at, "verification.md", twoChecks)
	agent(at+"/results", resultBody("k1", "pass", headCommit, nil), http.StatusCreated)
	agent(at+"/comments", map[string]any{"body": "A remark of the agent."}, http.StatusCreated)

	seedExec(t, tour.database, "place the tour's recipient in SEEN", `insert into agent_sessions (id, project_key, placed_by_broker, target_project_keys)
		values ($1, $2, true, array[$2::text])
		on conflict (id) do update set project_key = excluded.project_key, placed_by_broker = excluded.placed_by_broker,
			target_project_keys = excluded.target_project_keys`, tourRecipient, sightSeen)
	broadcast := idOf(person(http.MethodPost, "/api/v1/broadcasts", map[string]any{
		"body": "A word to both agents.", "delivery": "btw", "session_ids": []string{tourRecipient, f.hiddenSession},
	}, http.StatusCreated))
	for _, version := range []string{"/api/v1", "/api/v2"} {
		f.seenValues["GET "+version+"/broadcasts/{id} {id}"] = broadcast
	}

	byRole := f.seen
	byRole.ask = idOf(agent(at+"/asks", map[string]any{"question": "Which way does the agent go?"}, http.StatusCreated))
	person(http.MethodPut, "/api/v1/asks/"+f.seen.ask+"/followers/"+f.hiddenSession, nil, http.StatusNoContent)
	person(http.MethodPatch, at, map[string]any{"route": typedHiddenAgent}, http.StatusOK)
	f.seen.comment = idOf(person(http.MethodPost, at+"/comments", map[string]any{
		"body": "A word to the agent.", "mentions": []map[string]any{{"target": typedHiddenAgent}},
	}, http.StatusCreated))
	person(http.MethodPut, "/api/v1/comments/"+f.seen.comment+"/followers/"+f.hiddenSession, nil, http.StatusNoContent)
	f.seen.message = idOf(person(http.MethodPost, at+"/messages", map[string]any{
		"body": "A note to the agent.", "target": typedHiddenAgent, "delivery": "btw",
	}, http.StatusCreated))

	const role = "role:" + sightHiddenRole
	byRole.issue = f.seenWaiting
	at = "/api/v1/issues/" + byRole.issue
	person(http.MethodPatch, at, map[string]any{"route": role}, http.StatusOK)
	byRole.comment = idOf(person(http.MethodPost, at+"/comments", map[string]any{
		"body": "A word to the night watch.", "mentions": []map[string]any{{"target": role}},
	}, http.StatusCreated))
	byRole.message = idOf(person(http.MethodPost, at+"/messages", map[string]any{
		"body": "A note to the night watch.", "target": role, "delivery": "btw",
	}, http.StatusCreated))
	seedExec(t, tour.database, "resolve the comment's role", `update comment_mentions set resolved_session_id = $2 where comment_id = $1::uuid`,
		byRole.comment, f.hiddenSession)
	seedExec(t, tour.database, "fail the comment's delivery", `
		insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state, error, resolve_error)
		values ($1::uuid, $2, 1, 'btw', $3, 'failed', $4, $4)
		on conflict (comment_id, target, attempt) do update set session_id = excluded.session_id, state = excluded.state,
			error = excluded.error, resolve_error = excluded.resolve_error`,
		byRole.comment, role, f.hiddenSession, sightHiddenFailure)
	seedExec(t, tour.database, "fail the message's delivery", `
		insert into message_deliveries (message_id, attempt, delivery, session_id, state, error)
		values ($1::uuid, 1, 'btw', $2, 'failed', $3)
		on conflict (message_id, attempt) do update set session_id = excluded.session_id, state = excluded.state, error = excluded.error`,
		byRole.message, f.hiddenSession, sightHiddenFailure)
	accessWrite(t, tour.database, "append the events of both deliveries", func(tx pgx.Tx) error {
		for kind, payload := range map[string]any{
			"comment.delivery": model.CommentDeliveryEventPayload{CommentID: byRole.comment, Target: role, Attempt: 1,
				Delivery: "btw", SessionID: &f.hiddenSession, State: model.DeliveryStateFailed, Error: sightHiddenFailure},
			"message.delivery": model.MessageDeliveryEventPayload{MessageID: byRole.message, Attempt: 1, Delivery: "btw",
				SessionID: f.hiddenSession, Target: role, Title: "HIDDEN's session", State: model.DeliveryStateFailed, Error: sightHiddenFailure},
			"message.accepted": model.MessageAcceptedEventPayload{MessageID: byRole.message, Attempt: 1,
				SessionID: f.hiddenSession, AcceptedAs: acceptedAsUserTurn, Target: role},
			"message.withdrawn": model.MessageWithdrawnEventPayload{MessageID: byRole.message, Attempt: 1,
				SessionID: f.hiddenSession, Target: role, TurnID: "turn-1"},
		} {
			if _, err := f.rig.deps.Events.Append(t.Context(), tx, model.Event{
				IssueKey: &byRole.issue, Type: kind, Actor: model.Actor{Kind: "user", ID: "alice"}, Payload: payload,
			}); err != nil {
				return err
			}
		}
		return nil
	})

	filed := f.seen
	filed.issue = decodeBody[model.Issue](t, agent("/api/v1/issues",
		map[string]any{"project": sightSeen, "title": "What the agent files", "force": true}, http.StatusCreated)).Key
	filedIssue := filed.issue
	for _, version := range []string{"/api/v1", "/api/v2"} {
		f.seenValues["GET "+version+"/near-copy-checks/{id} {id}"] = f.lookup(`select id::text from near_copy_checks where issue_key = $1`, filedIssue)
	}

	byAgent, withdrawn := f.seen, f.seen
	at = "/api/v1/issues/" + f.seen.issue
	byAgent.ask = byRole.ask
	byAgent.comment = idOf(agent(at+"/comments", map[string]any{"body": "A remark that the agent corrects."}, http.StatusCreated))
	agentSends(http.MethodPatch, "/api/v1/comments/"+byAgent.comment, map[string]any{"body": "A remark on Seen that the agent corrected."}, http.StatusOK)
	agent("/api/v1/comments/"+byAgent.comment+"/resolve", map[string]any{}, http.StatusOK)
	byAgent.message = idOf(agent(at+"/messages", map[string]any{"body": "A note that the agent corrects."}, http.StatusCreated))
	agentSends(http.MethodPatch, "/api/v1/messages/"+byAgent.message, map[string]any{"body": "A note on Seen that the agent corrected."}, http.StatusOK)
	byAgent.document = decodeBody[artifactUploadResponse](t, agent(at+"/artifacts",
		map[string]any{"name": "agent-notes.md", "content": "# Notes\n\nThe agent's notes."}, http.StatusCreated)).Artifact.ID
	withdrawn.comment = idOf(agent(at+"/comments", map[string]any{"body": "A remark that the agent takes back."}, http.StatusCreated))
	agentSends(http.MethodDelete, "/api/v1/comments/"+withdrawn.comment, map[string]any{}, http.StatusOK)
	withdrawn.message = idOf(agent(at+"/messages", map[string]any{"body": "A note that the agent takes back."}, http.StatusCreated))
	agentSends(http.MethodDelete, "/api/v1/messages/"+withdrawn.message, map[string]any{}, http.StatusOK)
	inItsPersonsName := tour.serve(caller.presenting(t, http.MethodPost, at+"/comments", token, map[string]any{"body": "A remark of the agent's person."}))
	softlyTaken(t, "comment through HIDDEN's agent in its person's name", inItsPersonsName, http.StatusCreated)

	withdrawn.document = decodeBody[artifactUploadResponse](t, agent(at+"/artifacts",
		map[string]any{"name": "agent-draft.md"}, http.StatusCreated)).Artifact.ID
	awaitSettled(t, tour.database, byAgent.document, withdrawn.document)
	const personToken = "a-token-of-a-person-through-the-agent-of-HIDDEN"
	ofPerson := personScopedTokenAnswer(caller.jkt)
	ofPerson.Session = f.hiddenSession
	tour.brokerSays(personToken, ofPerson)
	softlyTaken(t, "delete SEEN's document through HIDDEN's agent", tour.serve(caller.presenting(t, http.MethodDelete,
		"/api/v1/artifacts/"+withdrawn.document, personToken, map[string]any{})), http.StatusNoContent)
	agentSends(http.MethodPatch, "/api/v1/asks/"+byRole.ask, map[string]any{"question": "Which way does the agent go now?"}, http.StatusOK)
	settled := idOf(agent(at+"/asks", map[string]any{"question": "What does the agent settle?"}, http.StatusCreated))
	agent("/api/v1/asks/"+settled+"/resolve", map[string]any{"kind": "retracted", "reason": "The agent settled it."}, http.StatusOK)
	agent(at+"/comments", map[string]any{"body": "The agent's word on SEEN's question.", "ask_id": f.seen.ask, "turn": "agent"}, http.StatusCreated)
	handedOver := createReferenceAPIAsk(t, tour.handler, f.seen.issue, "Who takes SEEN's work from here?")
	person(http.MethodPost, "/api/v1/asks/"+handedOver.ID+"/answer",
		map[string]any{"text": "[@The agent](dispatch://agent/" + f.hiddenSession + ") takes it from here."}, http.StatusOK)
	again := decodeBody[struct {
		Result struct {
			ID string `json:"id"`
		} `json:"result"`
	}](t, agent(at+"/results", resultBody("k2", "pass", headCommit, nil), http.StatusCreated)).Result.ID
	agent("/api/v1/results/"+again+"/retract", map[string]any{"reason": "The agent misread it."}, http.StatusCreated)
	seedExec(t, tour.database, "hand off SEEN's issue as HIDDEN's agent", `insert into handoffs (issue_key, phase, version, body, author, step_session)
		values ($1, $2, 1, '{}', jsonb_build_object('kind', 'session', 'id', $3::text, 'project', $4::text), $3)`,
		filedIssue, sightHandoffPhase, f.hiddenSession, sightHidden)
	seedExec(t, tour.database, "ask for the message's delivery as HIDDEN's agent", `update message_deliveries
		set requested_by = jsonb_build_object('kind', 'session', 'id', $2::text, 'project', $3::text) where message_id = $1::uuid`,
		byRole.message, f.hiddenSession, sightHidden)
	agent("/api/v1/artifacts/"+byAgent.document+"/approval-requests", map[string]any{}, http.StatusCreated)
	tour.publishRoleHolderSessionSet(t, named, []issueRoleHolderSetEntry{{Role: "implementer", Session: f.hiddenSession}})

	seedHiddenItemsInSeen(t, tour, f)
	cited := "dispatch://" + f.seen.issue + "/comment/" + byAgent.comment + " and dispatch://" + f.seen.issue + "/message/" + byAgent.message
	for _, document := range []string{byAgent.document, withdrawn.document} {
		cited += " and dispatch://" + f.seen.issue + "/artifact/" + f.lookup(`select slug from artifacts where id::text = $1`, document)
	}
	createReferenceAPIComment(t, tour.handler, f.seen.issue, "The agent's rows: "+cited+".")
	rows := uploadDocument(t, tour.handler, at, "agent-rows.md", "# The agent's rows\n\n"+cited+".\n").Artifact.ID
	agent("/api/v1/issues/"+f.hidden.issue+"/claim", map[string]any{}, http.StatusOK)
	for child, parent := range map[string]string{f.seen.issue: f.hidden.issue, f.hiddenChild: f.seen.issue} {
		agent("/api/v1/issues/"+child+"/results",
			resultBody("dispatch://"+parent+"/artifact/verification-md#b-k1", "pass", headCommit, nil), http.StatusCreated)
	}
	seedWritersBesideTheirCredentials(t, tour, f)
	seedSeenAgent(t, tour, f, agentSends)
	seedHiddenAgentAtReaders(t, tour, f, agentSends)
	reading := f.seen
	reading.comment = f.seenReading
	reading.document = rows
	for _, event := range []struct {
		what, statement string
		args            []any
	}{
		{"tell of a state that a hidden result decides", `insert into events (issue_key, seq, type, actor, payload, notify)
			select $1, 200000, 'check.state_changed', '{"kind": "system", "id": "dispatch-check-states"}', jsonb_build_object('issue', $1::text, 'check', 'k1', 'state', 'yes',
				'roles', array['tester'], 'results', array[id::text], 'result_sources', jsonb_build_array(jsonb_build_object('project', $3::text, 'role', 'tester'))), false
			from check_results where issue_key = $2 limit 1`, []any{f.seen.issue, f.hiddenChild, sightHidden}},
		{"tell that a hidden child's event reached no session", `insert into events (issue_key, seq, type, actor, payload, notify)
			select $1, 200001, 'role.undelivered', '{"kind": "system", "id": "dispatch"}', jsonb_build_object('event_id', max(id), 'event_type', 'child.added',
				'role', 'worker', 'keeps', 3, 'event_projects', array[$2::text, $3::text]), false
			from events where issue_key = $1 and type = 'child.added'`, []any{f.seen.issue, sightHidden, sightSeen}},
		{"tell of HIDDEN's issue in an event of a type that nobody declared", `insert into events (seq, type, actor, payload, notify)
			values (1, 'nobody.declared', '{"kind": "system", "id": "dispatch"}', jsonb_build_object('key', $1::text), false)`, []any{f.hidden.issue}},
	} {
		seedExec(t, tour.database, event.what, event.statement, event.args...)
	}
	f.hiddenTexts = append(slices.Clone(hiddenAgentTexts), hiddenItemTexts(t, f)...)
	return []projectFixture{byRole, byAgent, withdrawn, filed, reading}
}

// seedHiddenItemsInSeen ties f.seen.issue to HIDDEN's items on every side: its parent, its blocker, an issue that it blocks,
// a pull request of HIDDEN's issue that it links, and references both ways. f.hiddenChild stays its only child.
func seedHiddenItemsInSeen(t *testing.T, tour *routeTour, f *sightFixture) {
	t.Helper()
	person := func(method, path string, body map[string]any, login string, status int) *httptest.ResponseRecorder {
		t.Helper()
		response := dispatchRequest(t, tour.handler, method, path, body, login)
		softlyTaken(t, method+" "+path+" as "+login, response, status)
		return response
	}
	file := func(title string, body map[string]any) string {
		t.Helper()
		body["project"], body["title"], body["force"] = sightHidden, title, true
		return createdIssue(t, "file "+title, dispatchRequest(t, tour.handler, http.MethodPost, "/api/v1/issues", body, "alice")).Key
	}
	before := file("HIDDEN's work before SEEN's", map[string]any{})
	file("HIDDEN's work after SEEN's", map[string]any{"blocked_by": []string{f.seen.issue}})
	person(http.MethodPatch, "/api/v1/issues/"+f.hidden.issue, map[string]any{"priority": 1}, "alice", http.StatusOK)
	person(http.MethodPatch, "/api/v1/issues/"+f.seen.issue, map[string]any{"parent": f.hidden.issue, "blocked_by": []string{before}}, "alice", http.StatusOK)

	person(http.MethodPatch, "/api/v1/issues/"+f.hiddenChild, map[string]any{"blocked_by": []string{before}}, "alice", http.StatusOK)
	person(http.MethodPatch, "/api/v1/issues/"+f.hidden.issue, map[string]any{"components": map[string]any{"mode": "none", "reason": "HIDDEN builds nothing."}}, "alice", http.StatusOK)
	first := file("HIDDEN's first step of SEEN's work", map[string]any{"parent": f.seenWaiting})
	file("HIDDEN's second step of SEEN's work", map[string]any{"parent": f.seenWaiting, "blocked_by": []string{first}})
	tour.legionState(t, tourIssue{Key: f.seen.issue})
	seedLegionObservation(t, tour.database, sightSeen, legion.AdmissionKey, legion.FieldAdmission, `{"cap": 2, "active": [], "waiting": ["`+
		before+`", "`+f.seen.issue+`"], "blocked": [{"issue": "`+f.seen.issue+`", "blockedBy": ["`+before+`"]}]}`,
		time.Now().UTC().Add(-10*time.Minute))
	seedLegionObservation(t, tour.database, sightSeen, f.seenWaiting, legion.FieldTree, `"`+f.hidden.issue+`"`, time.Now().UTC().Add(-10*time.Minute))
	seedLegionObservation(t, tour.database, sightSeen, f.seenWaiting, legion.FieldWaitingOn, `{"kind": "ask", "ask": "`+f.hidden.ask+`"}`,
		time.Now().UTC().Add(-10*time.Minute))
	seedLaunchPad(t, tour.database, sightSeen, 904)
	softlyTaken(t, "show SEEN's issue in its architecture", patchComponents(t, tour.handler, f.seen.issue,
		map[string]any{"mode": "explicit", "ids": []string{"pad"}}), http.StatusOK)

	const pullRequest = "https://github.com/acme/hidden/pull/18"
	writePullRequestHeads(t, tour.database, pullRequestHead{repo: "acme/hidden", number: 18, state: "merged", issue: f.hidden.issue,
		url: pullRequest, mergedAt: &mergedHeadsAt})
	seedExec(t, tour.database, "link SEEN's issue to the pull request of HIDDEN's", `insert into issue_external_links (issue_key, url, kind)
		values ($1, $2, 'url')`, f.seen.issue, pullRequest)

	createReferenceAPIComment(t, tour.handler, f.hidden.issue, "HIDDEN's reading: "+f.addressesOf(f.seen)+".")
	f.seenReading = createReferenceAPIComment(t, tour.handler, f.seen.issue, "SEEN's reading: "+f.addressesOf(f.hidden)+".").ID
	if second := createProjectDocument(t, tour.handler, sightSeen, "notes.md", "# Notes\n\nSEEN's second version reads "+f.addressesOf(f.hidden)+".\n"); second.ID != f.seen.document {
		t.Fatalf("a second notes.md of SEEN is the document %s, want a second version of %s", second.ID, f.seen.document)
	}
}

// seedWritersBesideTheirCredentials lets each of the five writers above comment on SEEN's issue.
func seedWritersBesideTheirCredentials(t *testing.T, tour *routeTour, f *sightFixture) {
	t.Helper()
	path := "/api/v1/issues/" + f.seen.issue + "/comments"
	words := func(session string) map[string]any {
		return map[string]any{"body": "A word on Seen of another agent.", "actor": map[string]any{"kind": "session", "id": session}}
	}
	for _, session := range []string{hiddenWriterOfNoProject, unplacedWriter, unstoredWriter} {
		requireTaken(t, "comment as "+session, bearerRequest(t, tour.handler, http.MethodPost, path, words(session)), http.StatusCreated)
	}
	caller := newBrokerCaller(t)
	named, person := liveNamedToken(caller.jkt), personScopedTokenAnswer(caller.jkt)
	named.Session, named.Projects = hiddenWriterOfSeen, []string{sightSeen}
	person.Session = hiddenWriterOfAPerson
	tour.brokerSays(hiddenWriterOfSeen, named)
	tour.brokerSays(hiddenWriterOfAPerson, person)
	requireTaken(t, "comment as "+hiddenWriterOfSeen, tour.serve(caller.presenting(t, http.MethodPost, path, hiddenWriterOfSeen,
		words(hiddenWriterOfSeen))), http.StatusCreated)
	requireTaken(t, "comment through "+hiddenWriterOfAPerson, tour.serve(caller.presenting(t, http.MethodPost, path, hiddenWriterOfAPerson,
		map[string]any{"body": "A word on Seen of a person through an agent."})), http.StatusCreated)
	tour.served.detached.Wait()
	seedExec(t, tour.database, "place the writers' agents", `insert into agent_sessions (id, project_key, placed_by_broker, target_project_keys)
		select id, $1, true, array[$1::text] from unnest($2::text[]) id
		union all select $3, null, false, '{}'
		on conflict (id) do update set project_key = excluded.project_key, placed_by_broker = excluded.placed_by_broker,
			target_project_keys = excluded.target_project_keys`,
		sightHidden, []string{hiddenWriterOfNoProject, hiddenWriterOfSeen, hiddenWriterOfAPerson}, unplacedWriter)
	seedExec(t, tour.database, "forget the row of "+unstoredWriter, `delete from agent_sessions where id = $1`, unstoredWriter)
}

type agentCall func(method, path string, body map[string]any, status int) *httptest.ResponseRecorder

// seedHiddenAgentAtReaders gives a member of HIDDEN and both persons outside it the same rows of their own beside HIDDEN's agent
// and items, so that no list of theirs is empty by accident of the data.
func seedHiddenAgentAtReaders(t *testing.T, tour *routeTour, f *sightFixture, agent agentCall) {
	t.Helper()
	idOf := func(response *httptest.ResponseRecorder) string {
		t.Helper()
		return decodeBody[struct {
			ID string `json:"id"`
		}](t, response).ID
	}
	plan := createProjectDocument(t, tour.handler, sightHidden, "hidden-plan.md", "# The plan\n\nIt reads "+f.addressesOf(f.seen)+".\n").ID
	awaitSettled(t, tour.database, plan)
	tour.documentAsk(t, plan)
	seen, hidden := "/api/v1/issues/"+f.seen.issue, "/api/v1/issues/"+f.hidden.issue
	for _, login := range []string{sightControl, sightOutsider, sightRestricted} {
		person := func(method, path string, body map[string]any, status int) *httptest.ResponseRecorder {
			t.Helper()
			response := dispatchRequest(t, tour.handler, method, path, body, login)
			softlyTaken(t, method+" "+path+" as "+login, response, status)
			return response
		}
		person(http.MethodPut, "/api/v1/me/issues/"+f.hidden.issue+"/state", map[string]any{"pinned": true}, http.StatusOK)
		person(http.MethodPut, "/api/v1/me/agents/"+f.hiddenSession+"/state", map[string]any{"pinned": true}, http.StatusOK)
		person(http.MethodPut, "/api/v1/me/documents/"+f.hidden.document+"/read", map[string]any{"version": 1}, http.StatusOK)
		person(http.MethodPost, "/api/v1/artifacts/"+plan+"/reviews", map[string]any{"state": "approved"}, http.StatusCreated)
		agent(http.MethodPost, "/api/v1/issues/"+f.hiddenChild+"/asks", map[string]any{"question": "What does HIDDEN ask " + login + "?", "asked_of": login}, http.StatusCreated)
		answered := createReferenceAPIAsk(t, tour.handler, f.hidden.issue, "Which way does HIDDEN go for "+login+"?")
		person(http.MethodPost, "/api/v1/asks/"+answered.ID+"/answer", map[string]any{"text": "The way of " + login + "."}, http.StatusOK)
		agent(http.MethodPost, hidden+"/comments", map[string]any{"body": "What the agent makes of the answer.", "ask_id": answered.ID, "turn": "agent"}, http.StatusCreated)
		for _, issue := range []string{seen, hidden} {
			root := idOf(person(http.MethodPost, issue+"/comments", map[string]any{"body": "A question of " + login + "."}, http.StatusCreated))
			agent(http.MethodPost, issue+"/comments", map[string]any{"body": "The agent's reply.", "reply_to": root}, http.StatusCreated)
			led := idOf(agent(http.MethodPost, issue+"/comments", map[string]any{"body": "A question of the agent."}, http.StatusCreated))
			person(http.MethodPost, issue+"/comments", map[string]any{"body": "A reply of " + login + ".", "reply_to": led, "reply_to_block": "b1"}, http.StatusCreated)
			last := idOf(agent(http.MethodPost, issue+"/comments", map[string]any{"body": "The agent's last word.", "reply_to": led}, http.StatusCreated))
			agent(http.MethodDelete, "/api/v1/comments/"+last, map[string]any{}, http.StatusOK)
			agent(http.MethodDelete, "/api/v1/comments/"+led, map[string]any{}, http.StatusOK)
		}
		seedExec(t, tour.database, "hold a conversation of "+login+" with HIDDEN's agent", `
			with root as (
				insert into messages (author, body, target)
				values (jsonb_build_object('kind', 'user', 'id', $1::text), 'A word of ' || $1::text, 'session:' || $2::text) returning id)
			insert into messages (author, body, target, in_reply_to)
			select jsonb_build_object('kind', 'session', 'id', $2::text, 'project', $3::text), 'The agent''s answer.', 'session:' || $2::text, id from root`,
			login, f.hiddenSession, sightHidden)
		search := decodeBody[struct {
			ID      string `json:"search_id"`
			Results []struct {
				Kind string `json:"kind"`
				ID   string `json:"id"`
			} `json:"results"`
		}](t, dispatchRequest(t, tour.handler, http.MethodGet, "/api/v1/search?q=work", nil, login))
		tour.served.detached.Wait()
		for index, hit := range search.Results {
			if hit.Kind == "issue" && (hit.ID == f.hidden.issue || login != sightControl) {
				person(http.MethodPost, "/api/v2/search-records/"+search.ID+"/opened-hits", map[string]any{"kind": "issue", "id": hit.ID, "rank": index + 1}, http.StatusCreated)
				break
			}
		}
	}
}

// seedSeenAgent gives SEEN's agent questions on SEEN and on HIDDEN, each answered, with a word of HIDDEN's agent on them.
func seedSeenAgent(t *testing.T, tour *routeTour, f *sightFixture, agent agentCall) {
	t.Helper()
	f.seenSession = tourRecipient
	const token = "a-token-of-the-agent-of-SEEN"
	caller := newBrokerCaller(t)
	proves := liveNamedToken(caller.jkt)
	proves.Session, proves.Projects = f.seenSession, []string{sightSeen}
	tour.brokerSays(token, proves)
	for _, issue := range []string{f.seen.issue, f.hidden.issue} {
		path := "/api/v1/issues/" + issue
		asked := tour.serve(caller.presenting(t, http.MethodPost, path+"/asks", token, map[string]any{
			"question": "What does SEEN's agent ask on " + issue + "?", "actor": map[string]any{"kind": "session", "id": f.seenSession}}))
		softlyTaken(t, "ask on "+issue+" as SEEN's agent", asked, http.StatusCreated)
		ask := decodeBody[struct {
			ID string `json:"id"`
		}](t, asked).ID
		agent(http.MethodPost, path+"/comments", map[string]any{"body": "A word of HIDDEN's agent.", "ask_id": ask, "turn": "agent"}, http.StatusCreated)
		softlyTaken(t, "answer SEEN's agent", dispatchRequest(t, tour.handler, http.MethodPost, "/api/v1/asks/"+ask+"/answer",
			map[string]any{"text": "An answer."}, "alice"), http.StatusOK)
	}
	own := decodeBody[struct {
		ID string `json:"id"`
	}](t, agent(http.MethodPost, "/api/v1/issues/"+f.hidden.issue+"/asks", map[string]any{"question": "What does HIDDEN's agent ask at home?"}, http.StatusCreated)).ID
	softlyTaken(t, "answer HIDDEN's agent", dispatchRequest(t, tour.handler, http.MethodPost, "/api/v1/asks/"+own+"/answer",
		map[string]any{"text": "An answer."}, "alice"), http.StatusOK)
	seedExec(t, tour.database, "send words of HIDDEN's agent to SEEN's", `
		insert into messages (author, body, target, deleted_at, deleted_by)
		select sender, case when deleted then '' else 'A word between agents.' end, 'session:' || $3::text,
			case when deleted then now() end, case when deleted then sender end
		from (values (false), (true)) state (deleted)
		cross join (select jsonb_build_object('kind', 'session', 'id', $1::text, 'project', $2::text) as sender) by`,
		f.hiddenSession, sightHidden, f.seenSession)
	agent(http.MethodGet, "/api/v1/search?q=Hidden", nil, http.StatusOK)
}

// addressesOf writes the address of each item of one project, as a person types them in a text.
func (f *sightFixture) addressesOf(of projectFixture) string {
	issue := "dispatch://" + of.issue
	return strings.Join([]string{
		issue, issue + "/ask/" + of.ask, issue + "/comment/" + of.comment, issue + "/message/" + of.message,
		"dispatch://" + of.key + "/artifact/" + f.lookup(`select slug from artifacts where id::text = $1`, of.document),
	}, " and ")
}

func softlyTaken(t *testing.T, what string, response *httptest.ResponseRecorder, status int) {
	t.Helper()
	if response.Code != status {
		t.Errorf("SEED %s: status=%d body=%s, want %d", what, response.Code, response.Body.String(), status)
	}
}

// hiddenItemTexts reads the keys, ids and titles that HIDDEN's items hold and no other item does.
func hiddenItemTexts(t *testing.T, f *sightFixture) []string {
	t.Helper()
	rows, err := f.rig.database.Pool.Query(t.Context(), `
		select text from (
			select unnest(array[key, title]) as text, project_key = $1 as hidden from issues
			union all select unnest(array[id::text, name, slug, ref_key]), coalesce(subject_project = $1, false) or coalesce(session_id = $2, false) from artifacts
			union all select unnest(array[id::text, question]), coalesce(project_key = $1, false) from asks
			union all select id::text, coalesce(project_key = $1, false) from comments
			union all select id::text, coalesce(project_key = $1, false) from messages
			union all select b.id::text, coalesce(b.author->>'project' = $1, false)
				or exists (select from messages m where m.broadcast_id = b.id and m.target = 'session:' || $2::text) from broadcasts b
		) named
		where btrim(text) <> '' group by text having bool_and(hidden) order by text`, sightHidden, f.hiddenSession)
	if err != nil {
		t.Fatalf("read what names HIDDEN's items: %v", err)
	}
	texts, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read what names HIDDEN's items: %v", err)
	}
	for what, want := range map[string]string{"issue": f.hidden.issue, "child": f.hiddenChild, "document": f.hidden.document,
		"question": f.hidden.ask, "comment": f.hidden.comment, "message": f.hidden.message} {
		if !slices.Contains(texts, want) {
			t.Fatalf("what names HIDDEN's items lacks its %s %s: %q", what, want, texts)
		}
	}
	return texts
}

// hiddenTextsIn answers each id and title of HIDDEN's agent, and each key, id and title of HIDDEN's items, that text holds, and
// HIDDEN's own key where it stands alone: a writer whose name is taken out must not keep its project.
func (f *sightFixture) hiddenTextsIn(text string) []string {
	var found []string
	for _, hidden := range f.hiddenTexts {
		if strings.Contains(text, hidden) {
			found = append(found, hidden)
		}
	}
	if text == sightHidden || strings.Contains(text, `"`+sightHidden+`"`) {
		found = append(found, sightHidden)
	}
	return found
}

// hiddenIn says whether text holds something of HIDDEN that the request itself did not name.
func (f *sightFixture) hiddenIn(text string, call sightCall) bool {
	return slices.ContainsFunc(f.hiddenTextsIn(text), func(hidden string) bool {
		return !slices.ContainsFunc(call.sent, func(sent string) bool { return strings.Contains(sent, hidden) })
	})
}

type shownAgentText struct {
	field, value string
	targeted     bool
	event        string
}

func (text shownAgentText) is(members ...string) bool {
	return slices.Contains(members, text.field[strings.LastIndex(text.field, ".")+1:])
}

func (text shownAgentText) endsIn(fields ...string) bool {
	return slices.ContainsFunc(fields, func(field string) bool {
		return text.field == field || strings.HasSuffix(text.field, "."+field) || strings.HasSuffix(text.field, "]."+field)
	})
}

func (f *sightFixture) shownHiddenTexts(body string, call sightCall) []shownAgentText {
	names := func(text string) bool { return f.hiddenIn(text, call) }
	if !names(body) {
		return nil
	}
	decoder := json.NewDecoder(strings.NewReader(body))
	decoder.UseNumber()
	var decoded any
	if err := decoder.Decode(&decoded); err != nil {
		return []shownAgentText{{field: "(body)", value: body}}
	}
	var found []shownAgentText
	var walk func(at shownAgentText, value any)
	walk = func(at shownAgentText, value any) {
		switch value := value.(type) {
		case map[string]any:
			at.targeted = at.targeted || value["target"] == typedHiddenAgent
			if kind, typed := value["type"].(string); typed && value["payload"] != nil {
				at.event = kind
			}
			for _, key := range slices.Sorted(maps.Keys(value)) {
				inner := at
				inner.field = strings.TrimPrefix(at.field+"."+key, ".")
				if names(key) {
					found = append(found, shownAgentText{field: inner.field + membersName, value: key, event: at.event})
				}
				walk(inner, value[key])
			}
		case []any:
			at.field += "[]"
			for _, inner := range value {
				walk(at, inner)
			}
		case string:
			if names(value) {
				at.value = value
				found = append(found, at)
			}
		case json.Number:
			if names(value.String()) {
				at.value = value.String()
				found = append(found, at)
			}
		}
	}
	walk(shownAgentText{}, decoded)
	return found
}

type agentTextRule struct {
	what   string
	reason string
	holds  func(route string, text shownAgentText) bool
}

// typedHiddenAddress matches the address of HIDDEN's agent or of one of its items, as a person types it in a text.
var typedHiddenAddress = regexp.MustCompile("dispatch://(" + sightHidden + "|agent/" + sightHiddenSession + `)[^\s"\\)]*`)

func hiddenAgentExceptions(f *sightFixture) []agentTextRule {
	const receiver = "INFRA-10021 hides the receiver of a delivery: remove this once that is in"
	delivery := func(text shownAgentText) bool {
		return slices.Contains([]string{"comment.delivery", "message.delivery", "message.accepted", "message.withdrawn"}, text.event)
	}
	const mark = "the reader set this mark, and it names the agent to nobody else"
	marked := func(text shownAgentText) bool { return text.value == sightHiddenSession }
	return []agentTextRule{
		{"an address in a text", "somebody typed it, and typed text stays as it was typed", func(_ string, text shownAgentText) bool {
			typed := strings.NewReplacer("<mark>", "", "</mark>", "").Replace(text.value)
			return text.is("body", "text", "markdown", "title", "snippet", "answer") &&
				len(f.hiddenTextsIn(typedHiddenAddress.ReplaceAllString(typed, ""))) == 0
		}},
		{"an agent as the key of the reader's marks", mark, func(route string, text shownAgentText) bool {
			return strings.HasSuffix(route, "/me/agents/state") && marked(text) && text.field == sightHiddenSession+membersName
		}},
		{"an agent in the list of the reader's marks", mark, func(route string, text shownAgentText) bool {
			return strings.HasSuffix(route, "/me/marks") && marked(text) && text.field == "items[].id"
		}},
		{"an agent in the event of the reader's mark", mark, func(_ string, text shownAgentText) bool {
			return text.event == "user_agent_state.updated" && marked(text) && text.endsIn("payload.session_id")
		}},
		{"the target of a document's reference", "INFRA-10020 leaves out a target that the reader cannot see: remove this once that is in",
			func(route string, text shownAgentText) bool {
				return strings.HasSuffix(route, "/artifacts/{id}/references") && text.field == "outgoing[].to_id"
			}},
		{"the issue of a constraint in a person's list", "INFRA-10020 gives a graph's node its project's rule: remove this once that is in",
			func(route string, text shownAgentText) bool {
				return strings.HasSuffix(route, "/nodes") && text.field == "items[].href"
			}},
		{"a route or a target", "somebody typed it, and typed text stays as it was typed", func(_ string, text shownAgentText) bool {
			return text.value == typedHiddenAgent && text.is("route", "suppressed_route", "target", "thread_target", "named_targets[]")
		}},
		{"the session of a delivery whose own target names it", "every reader reads the target, so a blank would tell a hidden agent from one that does not exist",
			func(_ string, text shownAgentText) bool { return text.targeted && text.is("session_id") }},
		{"the session that a post reached through its role", receiver, func(_ string, text shownAgentText) bool {
			return !text.targeted && text.endsIn("mentions[].session_id", "deliveries[].session_id")
		}},
		{"the error of a delivery", receiver, func(_ string, text shownAgentText) bool {
			return text.endsIn("deliveries[].error", "deliveries[].resolve_error")
		}},
		{"the session in a delivery's event", receiver, func(_ string, text shownAgentText) bool {
			return !text.targeted && delivery(text) && text.endsIn("payload.session_id")
		}},
		{"the error in a delivery's event", receiver, func(_ string, text shownAgentText) bool {
			return delivery(text) && text.endsIn("payload.error")
		}},
		{"the agent's title in a delivery's event", receiver, func(_ string, text shownAgentText) bool {
			return delivery(text) && text.endsIn("payload.title")
		}},
		{"a subscriber", "INFRA-10021 leaves a hidden subscriber out: remove this once that is in", func(route string, text shownAgentText) bool {
			return strings.HasSuffix(route, "/subscribers") && text.is("session_id", "title", "last_seen")
		}},
	}
}

const (
	refusedField = "(refusal) "
	membersName  = " (the member's name)"
)

func logHiddenColumns(t *testing.T, f *sightFixture) {
	t.Helper()
	ctx := t.Context()
	rows, err := f.rig.database.Pool.Query(ctx, `
		select c.table_name || '.' || c.column_name, format('
			select count(*) filter (where agent), count(*) filter (where item), coalesce(min(left(v, 160)) filter (where agent or item), ''-'')
			from (select v, position($1 in v) > 0 as agent, exists (select from unnest($2::text[]) h where position(h in v) > 0) as item
				from (select %I::text as v from public.%I) held) judged', c.column_name, c.table_name)
		from information_schema.columns c join information_schema.tables t using (table_schema, table_name)
		where c.table_schema = 'public' and t.table_type = 'BASE TABLE' and c.data_type in ('text', 'jsonb', 'json', 'ARRAY', 'uuid', 'character varying')
		order by 1`)
	if err != nil {
		t.Fatal(err)
	}
	type column struct{ Name, Count string }
	columns, err := pgx.CollectRows(rows, pgx.RowToStructByPos[column])
	if err != nil {
		t.Fatal(err)
	}
	for _, column := range columns {
		var agents, items int
		var sample string
		if err := f.rig.database.Pool.QueryRow(ctx, column.Count, sightHiddenSession, f.hiddenTexts[len(hiddenAgentTexts):]).Scan(&agents, &items, &sample); err != nil {
			t.Errorf("COLUMN %s: %v", column.Name, err)
			continue
		}
		if agents+items > 0 {
			t.Logf("COLUMN %s agent=%d item=%d %q", column.Name, agents, items, sample)
		}
	}
}

// hiddenAgentPlaces are the places that the API's document declares without a name: a time, a member of an event's payload, a
// member of a refusal, and the keys of a map.
func hiddenAgentPlaces() []agentTextRule {
	return []agentTextRule{
		{what: "the claim holder's last sign of life", holds: func(route string, text shownAgentText) bool {
			return strings.HasSuffix(route, "/issues/{key}") && text.endsIn("last_seen")
		}},
		{what: "who deleted a document, in the refusal of its read", holds: func(_ string, text shownAgentText) bool {
			return strings.HasPrefix(text.field, refusedField) && strings.Contains(text.field, "deleted_by")
		}},
		{what: "the session that a comment's route reached", holds: func(_ string, text shownAgentText) bool {
			return text.endsIn("payload.suppressed_route_session_id")
		}},
		{what: "the agents of a question's thread, in the list of a comment's event", holds: func(_ string, text shownAgentText) bool {
			return text.endsIn("payload.ask_sessions[]")
		}},
		{what: "the agents that an answer's text names, in the list of its event", holds: func(_ string, text shownAgentText) bool {
			return text.endsIn("payload.named_targets[]")
		}},
		{what: "the agents that a reader marked, as the keys of their marks", holds: func(route string, text shownAgentText) bool {
			return strings.HasSuffix(route, "/me/agents/state") && text.field == sightHiddenSession+membersName
		}},
	}
}

// hiddenNameMember matches the members of an answer that name an agent or an item, by an id, a key or a title.
var hiddenNameMember = regexp.MustCompile(`(^|_)(id|ids|key|keys|session|sessions|issue|issues|ask|comment|document|item|items|node|ref|root|` +
	`title|titles|name|names|target|route|holder|claimant|href|address|subject|slug|blocks|agent|parent|in_reply_to|answers|needs|by|blockedBy)$`)

// hiddenNameless matches the members whose names look like one of hiddenNameMember's and that name a place in a text, a run, a
// machine or a credential.
var hiddenNameless = regexp.MustCompile(`^(block_id|mark_id|(question|attester|task|check)_block_id|(ask_)?question_document|token_(id|name)|envelope_id|` +
	`send_request_key|(pane|window|machine|search|record|run|check_run|step)_id|(window|session)_name|workflow_ref|event_name)$`)

// answerTypes reads which members an answer declares, from the API's own document of one version.
type answerTypes struct{ document map[string]any }

func answerTypesOf(t *testing.T, version apiVersion) answerTypes {
	t.Helper()
	tree, _ := readOpenAPITreeOf(t, version)
	document, isObject := tree.(map[string]any)
	if !isObject {
		t.Fatalf("the document of /api/v%d is %T, want an object", version, tree)
	}
	return answerTypes{document}
}

func (types answerTypes) answer(pattern string) map[string]any {
	return openAPIAt(types.document, "paths", pattern, "get", "responses", "200", "content", "application/json", "schema")
}

type answerArm struct {
	holder string
	named  bool
	schema map[string]any
}

// arms follows the references and unions of a schema. An actor takes the name of the member that holds it, so that each
// member that can hold one is a field of its own.
func (types answerTypes) arms(schema map[string]any, holder, member string, named bool) []answerArm {
	if reference, refers := schema["$ref"].(string); refers {
		name := strings.TrimPrefix(reference, "#/components/schemas/")
		held := name
		if name == "Actor" {
			held = holder + "." + member
		}
		return types.arms(openAPIAt(types.document, "components", "schemas", name), held, member, true)
	}
	arms := []answerArm{{holder, named, schema}}
	for _, union := range []string{"allOf", "anyOf", "oneOf"} {
		inner, _ := schema[union].([]any)
		for _, arm := range inner {
			if arm, isObject := arm.(map[string]any); isObject {
				arms = append(arms, types.arms(arm, holder, member, named)...)
			}
		}
	}
	return arms
}

func (types answerTypes) declared(schema map[string]any, holder, member string, within []string, add func(field string)) {
	for _, arm := range types.arms(schema, holder, member, false) {
		inside := within
		if arm.named {
			if slices.Contains(within, arm.holder) {
				continue
			}
			inside = append(slices.Clone(within), arm.holder)
		}
		properties, _ := arm.schema["properties"].(map[string]any)
		for name, inner := range properties {
			if inner, isObject := inner.(map[string]any); isObject {
				types.declared(inner, arm.holder, name, inside, add)
			}
		}
		for _, elements := range []string{"items", "additionalProperties"} {
			if inner, isObject := arm.schema[elements].(map[string]any); isObject {
				types.declared(inner, arm.holder, member, inside, add)
			}
		}
		if openMember(arm.schema) && member != "" {
			add(arm.holder + "." + member)
		}
		_, listed := arm.schema["enum"]
		_, fixed := arm.schema["const"]
		if openAPITypeHolds(arm.schema["type"], "string") && !listed && !fixed && arm.schema["format"] != "date-time" && hiddenNameMember.MatchString(member) && !hiddenNameless.MatchString(member) {
			add(arm.holder + "." + member)
		}
	}
}

// openMember says that a member declares no type, so anything can stand in it.
func openMember(schema map[string]any) bool {
	for _, says := range []string{"type", "$ref", "properties", "items", "enum", "const", "allOf", "anyOf", "oneOf"} {
		if _, said := schema[says]; said {
			return false
		}
	}
	return true
}

func (types answerTypes) shown(schema map[string]any, holder, member string, value any, visit func(field, text string)) {
	for _, arm := range types.arms(schema, holder, member, false) {
		if openMember(arm.schema) && member != "" {
			if encoded, err := json.Marshal(value); err == nil {
				visit(arm.holder+"."+member, string(encoded))
			}
			continue
		}
		switch value := value.(type) {
		case map[string]any:
			properties, _ := arm.schema["properties"].(map[string]any)
			values, _ := arm.schema["additionalProperties"].(map[string]any)
			for name, inner := range value {
				if property, declared := properties[name].(map[string]any); declared {
					types.shown(property, arm.holder, name, inner, visit)
				} else if values != nil {
					types.shown(values, arm.holder, member, inner, visit)
				}
			}
		case []any:
			if items, declared := arm.schema["items"].(map[string]any); declared {
				for _, inner := range value {
					types.shown(items, arm.holder, member, inner, visit)
				}
			}
		case string:
			visit(arm.holder+"."+member, value)
		}
	}
}

// hiddenWalkQueries are the reads that show more of a row than its bare address does, or that a row needs to answer at all.
var hiddenWalkQueries = map[string][]string{
	"/api/v1/issues/{key}/asks":      {"thread=1&state=all"},
	"/api/v1/projects/{key}/related": {"title=Some+work&text=A+passage."},
	"/api/v1/references":             {"from=dispatch://{issue}"},
	"/api/v2/artifacts/{id}/asks":    {"include=thread,mark&state=all"},
	"/api/v2/asks":                   {"project={key}&include=thread,mark&state=all"},
	"/api/v2/issues/{key}":           {"include=blocks,open_asks,children,progress,design_gates,reach,legion,blocker_evidence"},
	"/api/v2/issues/{key}/asks":      {"include=thread,mark&state=all"},
	"/api/v2/references":             {"from=dispatch://{issue}"},
	"/api/v2/me/threads":             {"kind=agent", "state=inbox"},
	"/api/v2/nodes":                  {"person=alice"},
	"/api/v1/block-links":            {"from=dispatch://{issue}&to=dispatch://{issue}"},
	"/api/v2/reference-targets":      {"ref=dispatch://{issue}"},
}

func (f *sightFixture) hiddenWalkCalls(route apiRoute, of projectFixture) []sightCall {
	calls := f.calls(route, of)
	for _, query := range hiddenWalkQueries[route.Pattern] {
		query = strings.NewReplacer("{issue}", of.issue, "{key}", of.key).Replace(query)
		calls = append(calls, sightCall{target: calls[0].target + "?" + query, sent: append(slices.Clone(calls[0].sent), query)})
	}
	return calls
}

type hiddenRead struct {
	route apiRoute
	call  sightCall
}

func (read hiddenRead) name() string { return read.route.Method + " " + read.route.Pattern }

func eachHiddenRead[T any](reads []hiddenRead, answer func(hiddenRead) T) []T {
	answers, next := make([]T, len(reads)), make(chan int)
	var workers sync.WaitGroup
	for range 8 {
		workers.Go(func() {
			for at := range next {
				answers[at] = answer(reads[at])
			}
		})
	}
	for at := range reads {
		next <- at
	}
	close(next)
	workers.Wait()
	return answers
}

// hiddenWalkReads are the GET rows that the server mounts, and each at rows of SEEN, which naming completes, and at HIDDEN's own.
func (f *sightFixture) hiddenWalkReads(naming []projectFixture) (routes []apiRoute, reads []hiddenRead) {
	for _, route := range f.rig.served.routes() {
		if route.Method != http.MethodGet || strings.Contains(route.Pattern, "~test") || strings.Contains(route.Pattern, "/_test") {
			continue
		}
		routes = append(routes, route)
		targets := map[string]bool{}
		for _, of := range append([]projectFixture{f.seen, f.hidden}, naming...) {
			for _, call := range f.hiddenWalkCalls(route, of) {
				if !targets[call.target] {
					targets[call.target] = true
					reads = append(reads, hiddenRead{route, call})
				}
			}
		}
	}
	return routes, reads
}

// fieldsThatNameNothingHidden are the declared fields that no row can fill with something of HIDDEN, by the reason.
var fieldsThatNameNothingHidden = fieldsByName(map[string]string{
	"a part of a text, a table or a list, by its place": `
		AskAnswerWithTrees.id AskOptionWithTrees.id BlockAttributeValue.name BlockPath.id BlockPathEntry.id BlockTableCell.id BlockTableRow.id
		GraphFrame.name TablePosition.id TextWordingWithTrees.title`,
	"a word of the program, its API or its setup": `
		AttestationSubject.name SearchStep.name ToolField.name`,
	"a component, a priority or a task, which is no item": `
		ArchitectureComponentRead.id ArchitectureComponentRead.parent ArchitectureComponentRead.title ArchitectureTreeDependency.id
		ArchitectureTreeRetired.ids IssueAdvance.id IssueBlockerTask.id IssueComponents.ids MeInboxPriorityRank.id MeInboxPriorityRank.name`,
	"a person, who is no agent": `
		ArtifactApproval.by.id ArtifactApprovalWithTrees.by.id AskApprovalApproved.by.id MyAgreementChange.by.id`,
	"the parent that approved a child's document, which TestParentApprovalDoesNotApproveAnotherProjectsRoot keeps to the child's project": `
		ArtifactReviewRead.parent_issue_key MyReviewRow.parent_issue_key`,
	"a copy keeps to its own issue or project, so its source is as visible as the copy": `
		TextAsk.copied_from_document`,
})

// fieldsOfTheReadRow are the fields that hold the address of the row that a read asks for, or of a part of it. HIDDEN's own row is
// their only way to HIDDEN, so what proves them is an answer in which a member of HIDDEN finds one filled and that the full member
// is refused whole.
var fieldsOfTheReadRow = fieldsByName(map[string]string{
	"the row that the path names, or a part of it": `
		Anchor.artifact_id Artifact.issue_key Artifact.name Artifact.slug ArtifactBlock.id ArtifactBlockChange.id DocumentReferenceSummary.name
		DocumentReferenceSummary.slug IssueDecisions.document IssueDecisionsV2.document IssueDesignGate.artifact_id IssueDetails.decisions_artifact_id
		IssueReadV2.decisions_artifact_id IssueTreeDocument.slug SpecFormFinding.artifact_id SpecFormFinding.document SpecFormFinding.node SpecFormRead.name
		SpecFormRead.root SpecFormTerm.document SpecFormTerm.issue SpecFormUnread.artifact_id SpecFormUnread.document SpecFormUnread.issue`,
	"a post on the row that the path names, which its readers see": `
		ArtifactApproval.ask_id ArtifactApprovalWithTrees.ask_id ArtifactReviewRead.ask_id ArtifactReviewRead.id AskAnchorArtifact.name
		AskAnchorArtifact.slug AskApproval.artifact_id AskApproval.name AskApprovalDocument.artifact_id AskApprovalDocument.name AskThreadRow.artifact_id
		AskThreadRow.id AskThreadRow.issue_key CheckResult.id CommentBodyBlockV2.id CommentDelivery.comment_id CommentDelivery.reply_id
		CommentReadV2.answers CommentReadV2.artifact_id CommentReadV2.ask_id DecisionEntry.from_ask DecisionKeep.artifact_id DecisionReading.artifact_id
		Handoff.id HandoffBody.id HandoffSummary.id HandoffV2.id IssueAskRow.artifact_id IssueOpenAsk.artifact_id ItemBlock.id
		LegionIssueWaitingOn.artifact_id LegionIssueWaitingOn.ask MessageDelivery.reply_id MessageReadV2.in_reply_to MessageThreadV2.in_reply_to
		MessageWithTrees.in_reply_to SpecCheckResult.id`,
})

func fieldsByName(byReason map[string]string) map[string]string {
	byName := map[string]string{}
	for reason, fields := range byReason {
		for field := range strings.FieldsSeq(fields) {
			byName[field] = reason
		}
	}
	return byName
}

const ofTheReadRow = "OWN "

// TestNoAnswerNamesAHiddenProjectsAgent sends every GET row that the server mounts, at rows of SEEN that name HIDDEN's agent
// and items in each place where a row can, and at HIDDEN's own rows. No answer to a full member without the grant, a limited
// member or a token of SEEN holds the agent's id, title, project or last_seen, or the key, id or title of an item, but for what the
// request itself named and hiddenAgentExceptions. A member of HIDDEN is the control: every field that an answer declares and
// that can name an agent or an item shows one, in an answer that the full member gets too, or that they are refused whole.
// Refusals are searched the same way.
func TestNoAnswerNamesAHiddenProjectsAgent(t *testing.T) {
	t.Parallel()
	tour := newRouteTour(t)
	var naming []projectFixture
	f := sightFixtureOn(t, sightTourRig(tour), func(f *sightFixture) {
		seedHiddenReads(t, tour, f)
		naming = seedHiddenAgentInSeen(t, tour, f)
	})
	awaitBackgroundWrites(t, f.rig.served)
	logHiddenColumns(t, f)

	routes, reads := f.hiddenWalkReads(naming)

	type answer struct {
		code  int
		texts []shownAgentText
	}
	token := newReportReadWorker(t, f.rig, sightSeen, sightOutsider)
	const fullMember = "a full member without the grant"
	exceptions, needed, reported := hiddenAgentExceptions(f), map[string]bool{}, map[string]bool{}
	fullMemberGot := make([]int, len(reads))
	for _, reader := range []struct {
		name string
		send func(read hiddenRead) *httptest.ResponseRecorder
	}{
		{fullMember, func(read hiddenRead) *httptest.ResponseRecorder { return f.serve(read.route, read.call, sightOutsider) }},
		{"a limited member", func(read hiddenRead) *httptest.ResponseRecorder {
			return f.serve(read.route, read.call, sightRestricted)
		}},
		{"a token of SEEN", func(read hiddenRead) *httptest.ResponseRecorder {
			return f.rig.serve(token.Broker.presenting(t, http.MethodGet, read.call.target, token.Token, nil))
		}},
	} {
		answered := 0
		for at, got := range eachHiddenRead(reads, func(read hiddenRead) answer {
			response := reader.send(read)
			return answer{response.Code, f.shownHiddenTexts(response.Body.String(), read.call)}
		}) {
			if got.code == http.StatusOK {
				answered++
			}
			if reader.name == fullMember {
				fullMemberGot[at] = got.code
			}
			name := reads[at].name()
			for _, text := range got.texts {
				if at := slices.IndexFunc(exceptions, func(exception agentTextRule) bool { return exception.holds(name, text) }); at >= 0 {
					needed[exceptions[at].what] = true
					continue
				}
				if key := reader.name + " " + name + " " + text.event + " " + text.field; !reported[key] {
					reported[key] = true
					t.Errorf("%s at %s to %s: the field %q shows %q of HIDDEN: %.300q (event %q)", name, reads[at].call.target, reader.name,
						text.field, f.hiddenTextsIn(text.value), text.value, text.event)
				}
			}
		}
		if answered == 0 {
			t.Fatalf("no GET row answered %s, so the walk shows nothing", reader.name)
		}
	}
	for _, exception := range exceptions {
		if !needed[exception.what] {
			t.Errorf("no answer shows %s any more, so its exception is not needed: remove it from hiddenAgentExceptions (%s)", exception.what, exception.reason)
		}
	}

	for login, named := range map[string]bool{sightOutsider: true, sightRestricted: false} {
		comments := dispatchRequest(t, f.rig.handler, http.MethodGet, "/api/v1/issues/"+f.seen.issue+"/comments", nil, login)
		requireTaken(t, "read SEEN's comments as "+login, comments, http.StatusOK)
		for _, writer := range []string{unplacedWriter, unstoredWriter} {
			if strings.Contains(comments.Body.String(), writer) != named {
				t.Errorf("%s reads the comment of %s, of which Dispatch knows no project, with its name: %t, want %t", login, writer, !named, named)
			}
		}
	}

	places := hiddenAgentPlaces()
	types := map[apiVersion]answerTypes{apiV1: answerTypesOf(t, apiV1), apiV2: answerTypesOf(t, apiV2)}
	type filled struct {
		code   int
		fields map[string]bool
		values map[string]string
	}
	shown := func(read hiddenRead, login string) filled {
		response := f.serve(read.route, read.call, login)
		schema := types[read.route.Version].answer(read.route.Pattern)
		fields, values := map[string]bool{}, map[string]string{}
		var body any
		if response.Code == http.StatusOK && schema != nil && json.Unmarshal(response.Body.Bytes(), &body) == nil {
			types[read.route.Version].shown(schema, "", "", body, func(field, text string) {
				if f.hiddenIn(text, read.call) {
					fields[field] = true
				} else if text != "" && fieldsOfTheReadRow[field] != "" {
					fields[ofTheReadRow+field] = true
				}
				if text != "" && len(values[field]) == 0 {
					values[field] = text
				}
			})
		}
		for _, text := range f.shownHiddenTexts(response.Body.String(), read.call) {
			if response.Code != http.StatusOK {
				text.field = refusedField + text.field
			}
			for _, place := range places {
				if place.holds(read.name(), text) {
					fields[place.what] = true
				}
			}
			if _, member, inPayload := strings.Cut(text.field, "payload."); inPayload {
				fields["LOG "+text.event+" "+member] = true
			}
		}
		return filled{response.Code, fields, values}
	}
	controls, codes := slices.Clone(reads), map[string][]int{}
	for at, read := range reads {
		if fullMemberGot[at] >= http.StatusBadRequest {
			controls[at].call.sent = nil
		}
		codes[read.name()] = append(codes[read.name()], fullMemberGot[at])
	}
	stood := map[string][]string{}
	firstAt, answers, refusedWhole := map[string]map[string]int{}, map[string]bool{}, map[string]bool{}
	for at, got := range eachHiddenRead(controls, func(read hiddenRead) filled { return shown(read, sightControl) }) {
		for field, value := range got.values {
			stood[field] = append(stood[field], fmt.Sprintf("%.60q in %s (%d, the full member %d)", value, reads[at].call.target, got.code, fullMemberGot[at]))
		}
		if got.code != fullMemberGot[at] {
			for field := range got.fields {
				field = strings.TrimPrefix(field, ofTheReadRow)
				refusedWhole[field] = refusedWhole[field] || got.code == http.StatusOK && fullMemberGot[at] >= http.StatusBadRequest
			}
			continue
		}
		name := reads[at].name()
		answers[name] = answers[name] || got.code == http.StatusOK
		if firstAt[name] == nil {
			firstAt[name] = map[string]int{}
		}
		for field := range got.fields {
			if strings.HasPrefix(field, ofTheReadRow) {
				continue
			}
			if _, found := firstAt[name][field]; !found {
				firstAt[name][field] = at
			}
		}
	}
	for _, place := range places {
		if !slices.ContainsFunc(slices.Collect(maps.Values(firstAt)), func(fields map[string]int) bool { _, found := fields[place.what]; return found }) {
			t.Errorf("no answer shows a member of HIDDEN %s, so the walk could not see it leak", place.what)
		}
	}
	logged := map[string]bool{}
	for _, fields := range firstAt {
		for field := range fields {
			if text, isLog := strings.CutPrefix(field, "LOG "); isLog {
				logged[text] = true
				delete(fields, field)
			}
		}
	}
	t.Logf("payload members that show HIDDEN: %q", slices.Sorted(maps.Keys(logged)))
	anywhere := map[string]bool{}
	for _, fields := range firstAt {
		for field := range fields {
			anywhere[field] = true
		}
	}
	empty, excused := map[string][]string{}, map[string]bool{}
	for _, route := range routes {
		name, schema := route.Method+" "+route.Pattern, types[route.Version].answer(route.Pattern)
		if schema == nil || !contentSecurityRoute(route) {
			continue
		}
		if _, blind := sightBlindExempt[name]; !answers[name] && !blind && route.Sight != sightOwn {
			t.Errorf("%s answers a full member at no row of the walk (%v), so the walk could not see it leak", name, codes[name])
			continue
		}
		if !answers[name] {
			continue
		}
		types[route.Version].declared(schema, "", "", nil, func(field string) {
			if anywhere[field] || refusedWhole[field] {
				return
			}
			if _, stated := fieldsThatNameNothingHidden[field]; stated {
				excused[field] = true
				return
			}
			if !slices.Contains(empty[field], route.Pattern) {
				empty[field] = append(empty[field], route.Pattern)
			}
		})
	}
	for _, field := range slices.Sorted(maps.Keys(empty)) {
		t.Errorf("%s shows a member of HIDDEN nothing of HIDDEN, so the walk could not see it leak, at %s", field, strings.Join(empty[field], " "))
		t.Logf("STOOD %s: %d values, such as %s", field, len(stood[field]), strings.Join(stood[field][:min(4, len(stood[field]))], " | "))
	}
	for field, reason := range fieldsOfTheReadRow {
		if anywhere[field] {
			t.Errorf("%s shows HIDDEN in an answer that the full member gets too, so it is more than %s", field, reason)
		}
	}
	for field, reason := range fieldsThatNameNothingHidden {
		if !excused[field] {
			t.Errorf("fieldsThatNameNothingHidden needs no %s (%s)", field, reason)
		}
	}

	f.hiddenNoLonger(t)
	fieldsAt := map[int][]string{}
	for _, fields := range firstAt {
		for field, at := range fields {
			fieldsAt[at] = append(fieldsAt[at], field)
		}
	}
	filledReads := slices.Sorted(maps.Keys(fieldsAt))
	again := make([]hiddenRead, len(filledReads))
	for at, place := range filledReads {
		again[at] = reads[place]
	}
	for at, got := range eachHiddenRead(again, func(read hiddenRead) filled { return shown(read, sightOutsider) }) {
		for _, field := range slices.Sorted(slices.Values(fieldsAt[filledReads[at]])) {
			if !got.fields[field] {
				t.Errorf("with every project public, %s at %s shows the full member nothing of HIDDEN in %s, so its silence before proves nothing",
					again[at].name(), again[at].call.target, field)
			}
		}
	}
}

// clockTime matches a time that an answer can take from the clock.
var clockTime = regexp.MustCompile(`[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9:.]+(Z|[+-][0-9]{2}:[0-9]{2})`)

// TestNoAnswerTellsOfAHiddenSessionThatOnlyTheRosterLists sends the walk's reads before and after the listener's roster lists one
// more live session. It belongs to HIDDEN, and no item, claim or subscription names it. Each answer to a full member without the
// grant, a limited member and a token of SEEN is the same both times, times of the clock aside, so neither its id, title and
// directory nor a count tells of it. A member of HIDDEN finds all three in the list of agents.
func TestNoAnswerTellsOfAHiddenSessionThatOnlyTheRosterLists(t *testing.T) {
	t.Parallel()
	const session, title, directory = "session-of-HIDDEN-only-live", "Night watch of the vault", "/work/the-open-vault"
	tour := newRouteTour(t)
	var naming []projectFixture
	f := sightFixtureOn(t, sightTourRig(tour), func(f *sightFixture) {
		seedHiddenReads(t, tour, f)
		naming = seedHiddenAgentInSeen(t, tour, f)
		seedExec(t, tour.database, "place the live session in HIDDEN", `insert into agent_sessions (id, project_key, placed_by_broker, target_project_keys)
			values ($1, $2, true, array[$2::text])`, session, sightHidden)
	})
	awaitBackgroundWrites(t, f.rig.served)

	_, reads := f.hiddenWalkReads(naming)
	token := newReportReadWorker(t, f.rig, sightSeen, sightOutsider)
	readers := map[string]func(hiddenRead) *httptest.ResponseRecorder{
		"a full member without the grant": func(read hiddenRead) *httptest.ResponseRecorder { return f.serve(read.route, read.call, sightOutsider) },
		"a limited member": func(read hiddenRead) *httptest.ResponseRecorder {
			return f.serve(read.route, read.call, sightRestricted)
		},
		"a token of SEEN": func(read hiddenRead) *httptest.ResponseRecorder {
			return f.rig.serve(token.Broker.presenting(t, http.MethodGet, read.call.target, token.Token, nil))
		},
	}
	answers := func() map[string][]string {
		got := map[string][]string{}
		for name, send := range readers {
			got[name] = eachHiddenRead(reads, func(read hiddenRead) string {
				response := send(read)
				return fmt.Sprintf("%d %s", response.Code, clockTime.ReplaceAllString(response.Body.String(), "a time"))
			})
		}
		return got
	}
	requireListed := func(want bool) {
		t.Helper()
		response := dispatchRequest(t, f.rig.handler, http.MethodGet, "/api/v2/agents", nil, sightControl)
		requireTaken(t, "read the agents as a member of HIDDEN", response, http.StatusOK)
		for _, text := range []string{session, title, directory} {
			if strings.Contains(response.Body.String(), text) != want {
				t.Errorf("a member of HIDDEN finds %q in the list of agents: %t, want %t: %s", text, !want, want, response.Body)
			}
		}
	}

	requireListed(false)
	before, again := answers(), answers()
	tour.listener.mu.Lock()
	tour.listener.sessions = append(tour.listener.sessions, map[string]any{"session_id": session, "title": title, "dir": directory,
		"roles": []string{"vault-watch"}, "state": envoy.StateLive, "last_seen": 1800000000000})
	tour.listener.mu.Unlock()
	expireStoredRoster(t, tour.served)
	requireListed(true)
	after := answers()
	for _, name := range slices.Sorted(maps.Keys(readers)) {
		for at, read := range reads {
			was, now := before[name][at], after[name][at]
			switch {
			case strings.Contains(now, session) || strings.Contains(now, title) || strings.Contains(now, directory):
				t.Errorf("%s at %s names the session of HIDDEN to %s: %.600s", read.name(), read.call.target, name, now)
			case was != again[name][at]:
				t.Errorf("%s at %s answers %s differently each time, so it proves nothing: %s", read.name(), read.call.target, name, whereAnswersPart(was, again[name][at]))
			case was != now:
				t.Errorf("%s at %s tells %s that the roster lists one more session: %s", read.name(), read.call.target, name, whereAnswersPart(was, now))
			}
		}
	}
}

func whereAnswersPart(was, now string) string {
	at := 0
	for at < min(len(was), len(now)) && was[at] == now[at] {
		at++
	}
	from := max(0, at-80)
	return fmt.Sprintf("%.200q, then %.200q", was[from:], now[from:])
}
