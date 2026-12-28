package api

import (
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/model"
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

// seedHiddenNamesInSeen names HIDDEN's agent and HIDDEN's items in every place of SEEN that can hold them, while HIDDEN is
// still public. It answers SEEN's rows that hold them beside those of f.seen.
func seedHiddenNamesInSeen(t *testing.T, tour *routeTour, f *sightFixture) []projectFixture {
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
			values ($1, 200001, 'role.undelivered', '{"kind": "system", "id": "dispatch"}', jsonb_build_object('event_id', $2::text::bigint, 'event_type', 'child.added',
				'role', 'worker', 'keeps', 3, 'event_projects', array[$3::text, $4::text]), false)`,
			[]any{f.seenWaiting, f.lookup(`select id::text from events where issue_key = $1 and type = 'child.added'`, f.seenWaiting), sightHidden, sightSeen}},
		{"tell of HIDDEN's issue in an event of a type that nobody declared", `insert into events (seq, type, actor, payload, notify)
			values (1, 'nobody.declared', '{"kind": "system", "id": "dispatch"}', jsonb_build_object('key', $1::text), false)`, []any{f.hidden.issue}},
	} {
		seedExec(t, tour.database, event.what, event.statement, event.args...)
	}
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
	// Only a move writes the parent's child.added.
	first := file("HIDDEN's first step of SEEN's work", map[string]any{})
	person(http.MethodPatch, "/api/v1/issues/"+first, map[string]any{"parent": f.seenWaiting}, "alice", http.StatusOK)
	file("HIDDEN's second step of SEEN's work", map[string]any{"parent": f.seenWaiting, "blocked_by": []string{first}})
	tour.legionState(t, tourIssue{Key: f.seen.issue})
	seedLegionObservation(t, tour.database, sightSeen, legion.AdmissionKey, legion.FieldAdmission, `{"cap": 2, "active": [], "waiting": ["`+
		before+` waits for the vault", "`+f.seen.issue+`"], "blocked": [{"issue": "`+f.seen.issue+`", "blockedBy": ["`+before+`"]}]}`,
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

// typedHiddenAddress matches the address of HIDDEN's agent or of one of its items, as a person types it in a text.
var typedHiddenAddress = regexp.MustCompile("dispatch://(" + sightHidden + "|agent/" + sightHiddenSession + `)[^\s"\\)]*`)
