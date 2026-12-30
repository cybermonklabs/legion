//go:build testhooks

package conversations_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

func TestAMessageToAHiddenSessionIsStoredAsOneToAMissingSession(t *testing.T) {
	t.Parallel()
	listener := apitest.NewRoleRouteListener(t)
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{EnvoyURL: listener.Server.URL})
	const hidden, missing = "hidden-message-recipient", "missing-message-recipient"
	const words = "Is the hidden work still running?"
	apitest.SeedExec(t, rig.Database, "a session of the private project", `insert into agent_sessions (id, project_key, placed_by_broker, person)
		values ($1, $2, true, 'alice')`, hidden, apitest.PrivateTestProject)
	rig.MakePrivate(t)
	for _, kind := range []string{"full", "restricted"} {
		testserver.SeedMember(t, rig.Database, rig.Deps, "bob", kind, "")
		for _, version := range []string{"v1", "v2"} {
			for _, session := range []string{hidden, missing} {
				t.Run(kind+"/"+version+"/"+session, func(t *testing.T) {
					id := testserver.CreatedID(t, apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/"+version+"/agents/"+session+"/messages",
						map[string]any{"body": words, "delivery": "btw"}, "bob"))
					testserver.SettleServed(t, rig.Served)
					var stored string
					if err := rig.Database.Pool.QueryRow(t.Context(), `
						select 'message ' || concat_ws(' ', coalesce(m.project_key, '-'), m.owner, m.parties::text)
							|| '; event ' || concat_ws(' ', coalesce(e.subject_project, '-'), e.owner, e.parties::text)
							|| '; delivery ' || concat_ws(' ', coalesce(d.project_key, '-'), d.owner, d.parties::text)
						from messages m
						join events e on e.type = 'message.created' and e.payload ->> 'id' = m.id::text
						join message_deliveries d on d.message_id = m.id and d.attempt = 1
						where m.id = $1::text::uuid`, id).Scan(&stored); err != nil {
						t.Fatalf("read what the message stored: %v", err)
					}
					const own = "- person:bob {person:bob}"
					if want := "message " + own + "; event " + own + "; delivery " + own; stored != want {
						t.Errorf("a %s member's message to %s stored %q, want %q", kind, session, stored, want)
					}
					read := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, "/api/"+version+"/messages/"+id, nil, "bob")
					if read.Code != http.StatusOK || !strings.Contains(read.Body.String(), words) {
						t.Errorf("the writer reads their message to %s: %d %s, want 200 with its words", session, read.Code, read.Body)
					}
				})
			}
		}
	}
}
