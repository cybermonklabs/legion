//go:build testhooks

package access_test

import (
	"net/http"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
)

// TestABroadcastToAnAgentOfAPrivateProjectIsHiddenFromAnOutsider sends through the API as AccessOwner, who owns HIDE: a
// person's broadcast has no project of its own. It reads under the row policy, because the answers of the broadcast's own
// routes say nothing about the row. They refuse a limited member (api/access/sight.go), and for a full member, as the
// outsider is, the server itself leaves out each copy that they may not see (broadcasts_access_test.go). The control takes
// away the trigger by which a message passes its receiver's project on to its broadcast.
func TestABroadcastToAnAgentOfAPrivateProjectIsHiddenFromAnOutsider(t *testing.T) {
	t.Parallel()
	const outsider = "outsider@example.com"
	const sessions = `[{"session_id":"hidden-agent","title":"Hidden","capabilities":["btw","aside","steer"],"last_seen":300}]`
	ctx := t.Context()
	listener, _ := apitest.NewBroadcastListener(t, sessions)
	f := testserver.NewAccessFixture(t, testserver.TestServerOptions{EnvoyURL: listener.URL})
	testserver.SeedMember(t, f.Database, f.Deps, outsider, "full", "")
	f.Project(t, "HIDE")
	f.MakePrivate(t, "HIDE")
	apitest.SeedExec(t, f.Database, "an agent of the private project",
		`insert into agent_sessions (id, project_key, placed_by_broker) values ('hidden-agent', 'HIDE', true)`)
	storetest.TurnRowSecurityOn(t, f.Database)

	send := func() string {
		t.Helper()
		response := apitest.PostBroadcast(t, f.Handler, map[string]any{
			"body": "Words for the private project.", "delivery": "btw", "session_ids": []string{"hidden-agent"},
		}, apitest.AccessOwner)
		apitest.NamedPersonStatus(t, "send the broadcast", response, http.StatusCreated)
		return apitest.DecodeBody[apitest.BroadcastResponse](t, response).ID
	}
	finds := func(broadcast, person string, sees ...string) (found bool) {
		t.Helper()
		var role string
		if err := pgx.BeginFunc(ctx, f.Database.Pool, func(tx pgx.Tx) error {
			if err := store.SetViewer(ctx, tx, store.Viewer{Person: person, Sees: sees, Open: true}); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `select set_config('role', public.dispatch_role_for_build(1), true)`); err != nil {
				return err
			}
			return tx.QueryRow(ctx, `select current_user::text, exists (select from broadcasts where id = $1)`, broadcast).Scan(&role, &found)
		}); err != nil {
			t.Fatal(err)
		}
		if role != store.RequestRole {
			t.Fatalf("the read works as %s, want %s, or no policy was asked", role, store.RequestRole)
		}
		return found
	}

	broadcast := send()
	if finds(broadcast, outsider) {
		t.Error("an outsider finds the broadcast to an agent of the private project")
	}
	if !finds(broadcast, "member@example.com", "HIDE") {
		t.Error("a member of the private project does not find the broadcast to its agent")
	}

	apitest.SeedExec(t, f.Database, "take the insert's trigger away", `drop trigger zz_row_security_propagate_insert on messages`)
	if !finds(send(), outsider) {
		t.Error("control: without the insert's trigger an outsider still does not find the broadcast, so another rule hides it")
	}
}
