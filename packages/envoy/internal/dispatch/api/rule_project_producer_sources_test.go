package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	dispatchenvoy "github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

func seedRuleProjectSourceProducers(t *testing.T, world *driveWorld) {
	t.Helper()
	seedPeople(t, world.raw, "listed@example.com")
	for _, project := range []string{"ACME", "BETA"} {
		world.as(t, ruleProjectProducerPerson, http.MethodPut, "/api/v1/projects/"+project+"/access/people/listed@example.com", nil, http.StatusOK)
		issue := world.values["producer"+project+"Issue"]
		uploadDocument(t, world.rig.handler, "/api/v1/issues/"+issue, "verification.md", twoChecks)
	}
	for _, project := range []string{"ACME", "BETA"} {
		other := "ACME"
		if project == "ACME" {
			other = "BETA"
		}
		child := decodeBody[model.Issue](t, world.as(t, ruleProjectProducerPerson, http.MethodPost, "/api/v1/issues", map[string]any{
			"project": project, "title": project + " records another project's check", "parent": world.values["producer"+other+"Issue"], "force": true,
		}, http.StatusCreated))
		result := decodeBody[recordedResult](t, world.as(t, ruleProjectProducerPerson, http.MethodPost, "/api/v1/issues/"+child.Key+"/results", resultBody("k1", "pass", headCommit, nil), http.StatusCreated)).Result
		world.values["producer"+project+"Result"] = result.ID
		world.as(t, ruleProjectProducerPerson, http.MethodPost, "/api/v1/results/"+result.ID+"/retract", map[string]string{"reason": "The producer fixture keeps the retraction beside the result."}, http.StatusCreated)
	}
	sessions := map[string]string{"ACME": "ses_00000000ac01", "BETA": "ses_00000000be01"}
	records := []string{driveSessionsJSON[1 : len(driveSessionsJSON)-1]}
	for _, project := range []string{"ACME", "BETA"} {
		records = append(records, strings.ReplaceAll(records[0], driveSession, sessions[project]))
	}
	listener := driveListener(t, "["+strings.Join(records, ",")+"]", nil)
	served := world.rig.served
	previousListener := served.deps.Envoy
	served.deps.Envoy = dispatchenvoy.New(listener,
		dispatchenvoy.WithAccountTokenFile(testEnvoyAccountTokenFile(t, listener)),
		dispatchenvoy.WithTimeout(pastTheRun))
	defer func() { served.deps.Envoy = previousListener }()
	for _, project := range []string{"ACME", "BETA"} {
		session := sessions[project]
		world.values["producer"+project+"SourceSession"] = session
		answer := personScopedTokenAnswer(world.caller.jkt)
		answer.Session, answer.Person = session, ruleProjectProducerPerson
		answer.Projects = []string{"ACME", "BETA"}
		token := "the-producer-session-token-" + strings.ToLower(project)
		world.rig.broker.Says(token, answer)
		resolved := world.rig.serve(world.caller.presenting(t, http.MethodGet, "/api/v1/whoami", token, nil))
		if resolved.Code != http.StatusOK {
			t.Fatalf("resolve the producer's session: %d %s", resolved.Code, resolved.Body.String())
		}
		issue := world.values["producer"+project+"Issue"]
		opened := world.rig.serve(world.caller.presenting(t, http.MethodPost, "/api/v1/issues/"+issue+"/asks", token, map[string]any{"question": "Which way does the producer go?"}))
		if opened.Code != http.StatusCreated {
			t.Fatalf("open the session's producer ask: %d %s", opened.Code, opened.Body.String())
		}
		ask := idOf(t, "session producer ask", opened)
		world.as(t, ruleProjectProducerPerson, http.MethodPost, "/api/v1/asks/"+ask+"/rewrites", map[string]any{}, http.StatusAccepted)
		question := testwait.Until(t, "the real rewrite's project-scoped side question", func() (string, bool) {
			var id string
			err := world.raw.Pool.QueryRow(t.Context(), `select question_message::text from ask_rewrites where ask_id=$1::uuid and question_message is not null`, ask).Scan(&id)
			return id, err == nil && id != ""
		})
		world.values["producer"+project+"SourceMessage"] = question
		world.asSession(t, session, http.MethodPost, "/api/v1/messages/"+question+"/reply", map[string]any{"attempt": 1, "body": "The producer writes project rows."}, http.StatusCreated)
		waitAskRewrite(t, world.raw, ask, model.RewriteRewritten)
		request := newDispatchRequest(t, http.MethodPost, "/api/v1/agents/"+session+"/messages", map[string]any{
			"body": "The person's keyed reply keeps its parent's source project.", "delivery": "btw", "in_reply_to": question,
		}, ruleProjectProducerPerson)
		request.Header.Set(contracts.IdempotencyKeyHeader, uuid.NewString())
		response := httptest.NewRecorder()
		world.rig.handler.ServeHTTP(response, request)
		if response.Code != http.StatusCreated {
			t.Fatalf("the keyed source reply: %d %s", response.Code, response.Body.String())
		}
		world.values["producer"+project+"KeyedMessage"] = idOf(t, "keyed source reply", response)
		root := idOf(t, "person's direct root", world.as(t, ruleProjectProducerPerson, http.MethodPost, "/api/v1/agents/"+session+"/messages", map[string]any{
			"body": "A person's direct thread for the dismissal producer.", "delivery": "btw",
		}, http.StatusCreated))
		world.asSession(t, session, http.MethodPost, "/api/v1/messages/"+root+"/reply", map[string]any{"attempt": 1, "body": "The session answered the direct root."}, http.StatusCreated)
		if got := dismissRows(t, world.rig.handler, world.raw, ruleProjectProducerPerson, inboxDismissAgentPrefix+root); got != 1 {
			t.Fatalf("dismissed %d real Agent roots, want one", got)
		}
		world.values["producer"+project+"DismissedRoot"] = root
	}
	ctx := store.WithSystemWork(t.Context())
	tx, err := world.raw.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, _, err := access.FillSessionProjects(ctx, tx); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	for _, project := range []string{"ACME", "BETA"} {
		var reached []string
		if err := world.raw.Pool.QueryRow(t.Context(), `select coalesce(array_agg(project_key order by project_key),'{}'::text[]) from session_projects where session_id=$1`, sessions[project]).Scan(&reached); err != nil {
			t.Fatal(err)
		}
		if len(reached) != 1 || reached[0] != project {
			t.Fatalf("%s's source session reached %v, want only %s", project, reached, project)
		}
	}
	if err := world.waitReadWork(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func init() {
	ruleProjectProducerFamilies["api_source_conjunctions"] = ruleProjectProducerFamily{
		Tables: map[string]string{
			"check_results":               "POST cross-project child results -> recordCheckResult (result issue and check issue differ)",
			"check_result_retractions":    "POST /results/{id}/retract -> retractCheckResult",
			"message_send_request_keys":   "session ask -> Rewrite side question -> keyed POST /agents/{session}/messages reply -> createStoredMessage",
			"project_access_changes":      "PUT /projects/{key}/access/people/{person} -> access change event and recorded affected principal",
			"user_agent_thread_dismissed": "POST person direct root -> session reply -> POST /me/inbox/dismiss (the runtime root has no project)",
		},
		ProjectFree: map[string]string{
			"user_agent_thread_dismissed": "The Agent root predicate requires no issue, no parent and a user author. Only the system Rewrite side-question writer sets a source on a root; source inheritance requires a reply. No server-produced eligible user root can hold a project.",
		},
		Seed: seedRuleProjectSourceProducers,
	}
}
