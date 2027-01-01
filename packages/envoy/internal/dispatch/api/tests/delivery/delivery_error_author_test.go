//go:build testhooks

package delivery_test

import (
	"net/http"
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
)

func TestAnAgentsErrorReportKeepsItsAuthorAndTheAuthorsProject(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRig(t)
	testserver.SeedSessionProjects(t, rig.Database, apitest.BrokerTestProject, "OTHER")
	issue := testserver.CreateProjectIssue(t, rig.Handler, "OTHER", "An issue that asks an agent of another project", "")
	caller := testserver.NewBrokerCaller(t)
	rig.Broker.Says("placing-token", apitest.LiveNamedToken(caller.Jkt))
	testserver.PresentWhoami(t, rig, caller, "placing-token")
	testserver.WantSessionUse(t, rig.Database, apitest.BrokerTestSession, apitest.BrokerTestProject, "broker", apitest.BrokerTestPerson, apitest.BrokerTestProject)
	token := apitest.MintPersonalToken(t, rig.Handler, "alice", "agent", nil).Token

	for _, post := range []struct{ name, route, sent, read string }{
		{"a message", "messages", `
			with message as (
				insert into messages (issue_key, author, body, target)
				values ($1, '{"kind":"user","id":"alice"}', 'Can this ship?', 'session:' || $2::text) returning id
			)
			insert into message_deliveries (message_id, attempt, delivery, session_id, state)
			select id, 1, 'steer', $2, 'sent' from message returning message_id::text`,
			`select error, error_author, copied_project_keys from message_deliveries where message_id = $1 and attempt = 1`},
		{"a comment", "comments", `
			with comment as (
				insert into comments (issue_key, author, body)
				values ($1, '{"kind":"user","id":"alice"}', 'Can this ship?') returning id
			), mention as (
				insert into comment_mentions (comment_id, target, delivery) select id, 'session:' || $2::text, 'steer' from comment
			)
			insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state)
			select id, 'session:' || $2::text, 1, 'steer', $2, 'sent' from comment returning comment_id::text`,
			`select error, error_author, copied_project_keys from comment_deliveries where comment_id = $1 and attempt = 1`},
	} {
		t.Run(post.name, func(t *testing.T) {
			var id string
			if err := rig.Database.Pool.QueryRow(t.Context(), post.sent, issue, apitest.BrokerTestSession).Scan(&id); err != nil {
				t.Fatalf("store the delivery: %v", err)
			}
			const words = "No active model on session"
			answer := apitest.AgentRequest(t, rig.Handler, http.MethodPost, "/api/v1/"+post.route+"/"+id+"/reply", map[string]any{
				"actor": model.Actor{Kind: "session", ID: apitest.BrokerTestSession}, "attempt": 1, "error": words,
			}, token)
			if answer.Code != http.StatusOK {
				t.Fatalf("report the error: status=%d body=%s", answer.Code, answer.Body.String())
			}
			var stored string
			var author *model.Actor
			var copied []string
			if err := rig.Database.Pool.QueryRow(t.Context(), post.read, id).Scan(&stored, &author, &copied); err != nil {
				t.Fatal(err)
			}
			if stored != words || author == nil || author.Kind != "session" || author.ID != apitest.BrokerTestSession {
				t.Errorf("the delivery stores the error %q by %+v, want %q by %s", stored, author, words, apitest.BrokerTestSession)
			}
			if !slices.Contains(copied, apitest.BrokerTestProject) {
				t.Errorf("a reader of the delivery needs the projects %v, want the author's project %s among them", copied, apitest.BrokerTestProject)
			}
		})
	}
}
