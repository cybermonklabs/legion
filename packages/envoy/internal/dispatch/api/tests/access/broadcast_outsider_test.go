//go:build testhooks

package access_test

import (
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

// TestABroadcastToAnAgentOfAPrivateProjectIsHiddenFromAnOutsider writes the broadcast and its copy as a build before
// release 1 writes them, in broadcasts and messages: a person's broadcast has no project of its own. It reads under the row
// policy, because the answers of the broadcast's own routes say nothing about the row. They refuse a limited member
// (api/access/sight.go), and for a full member, as the outsider is, the server itself leaves out each copy that they may not
// see (broadcasts_access_test.go). The control takes away the triggers by which a message, and the comment that it becomes,
// pass their receiver's project on to their broadcast.
func TestABroadcastToAnAgentOfAPrivateProjectIsHiddenFromAnOutsider(t *testing.T) {
	t.Parallel()
	const outsider = "outsider@example.com"
	ctx := t.Context()
	f := testserver.NewAccessFixture(t, testserver.TestServerOptions{})
	testserver.SeedMember(t, f.Database, f.Deps, outsider, "full", "")
	f.Project(t, "HIDE")
	f.MakePrivate(t, "HIDE")
	apitest.SeedExec(t, f.Database, "an agent of the private project",
		`insert into agent_sessions (id, project_key, placed_by_broker) values ('hidden-agent', 'HIDE', true)`)
	storetest.TurnRowSecurityOn(t, f.Database)

	send := func() string {
		t.Helper()
		var broadcast string
		if err := f.Database.Pool.QueryRow(ctx, `
			insert into broadcasts (author, body, delivery)
			values (jsonb_build_object('kind', 'user', 'id', $1::text), 'Words for the private project.', 'btw')
			returning id::text`, apitest.AccessOwner).Scan(&broadcast); err != nil {
			t.Fatalf("write the broadcast: %v", err)
		}
		apitest.SeedExec(t, f.Database, "the broadcast's copy", `
			insert into messages (author, body, target, broadcast_id, broadcast_position)
			select author, body, 'session:hidden-agent', id, 0 from broadcasts where id = $1`, broadcast)
		return broadcast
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

	for _, posts := range []string{"messages", "comments"} {
		apitest.SeedExec(t, f.Database, "take the insert's trigger away from "+posts, `drop trigger zz_row_security_propagate_insert on `+posts)
	}
	if !finds(send(), outsider) {
		t.Error("control: without the inserts' triggers an outsider still does not find the broadcast, so another rule hides it")
	}
}
