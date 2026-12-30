//go:build testhooks

package delivery_test

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func TestRelationshipDeclaredGroupReadsRestoreRequestRole(t *testing.T) {
	t.Parallel()
	handler, database, deps, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Admins: []string{apitest.AccessAdmin}})
	if !served.Deps.Store.Pool.IsRequest() {
		t.Fatal("the group owner-boundary server does not run its routes on a request pool")
	}
	f := testserver.AccessFixture{Handler: handler, Database: database, Deps: deps}
	testserver.SeedMember(t, database, deps, apitest.AccessOwner, "full", "")
	f.Project(t, "PUB")
	f.Project(t, "PRIV")
	for _, row := range []struct{ session, project string }{
		{"owner-group-visible-session", "PUB"},
		{"owner-group-hidden-session", "PRIV"},
	} {
		apitest.SeedExec(t, database, "a canonical owner-boundary group session", `
			insert into agent_sessions (id, project_key, placed_by_broker, person)
			values ($1, $2, true, 'alice')`, row.session, row.project)
	}
	visible := createSessionGroup(t, database, "Owner-boundary visible crew", "owner-group-visible-session")
	mixed := createSessionGroup(t, database, "Owner-boundary mixed crew", "owner-group-hidden-session")
	apitest.SeedExec(t, database, "a mixed group's visible session", `
		insert into agent_sessions (id, project_key, placed_by_broker, person)
		values ('owner-group-mixed-visible', 'PUB', true, 'alice')`)
	apitest.SeedExec(t, database, "a mixed group's visible member", `
		insert into delivery_session_group_members (session_id, group_id)
		values ('owner-group-mixed-visible', $1::uuid)`, mixed.ID)
	f.MakePrivate(t, "PRIV")
	const route = "GET " + core.LiveSocketPattern
	viewer := store.Viewer{
		Person: "bob", Session: "owner-group-reader", Sees: []string{"PUB"}, HeldTo: "PUB", Open: true,
	}
	ctx := store.WithViewer(t.Context(), viewer)
	ctx = store.WithOwnerRules(ctx, route, []store.OwnerRule{delivery.OwnerManagesSessionGroups})
	requireRaw := func(q store.Queryer) {
		t.Helper()
		var role string
		var groups, members bool
		var hidden int
		if err := q.QueryRow(ctx, `select current_user::text,
			has_any_column_privilege(current_user, 'delivery_session_groups', 'select'),
			(select count(*) from agent_sessions where id = 'owner-group-hidden-session'),
			has_any_column_privilege(current_user, 'delivery_session_group_members', 'select')`).
			Scan(&role, &groups, &hidden, &members); err != nil {
			t.Fatal(err)
		}
		if role != store.RequestRole || groups || hidden != 0 || members {
			t.Fatalf("raw group boundary: role=%q reads_groups=%t hidden_sessions=%d reads_members=%t, want %s, false, 0, false", role, groups, hidden, members, store.RequestRole)
		}
	}
	requireGroups := func(q store.Queryer, person string, wantMixed bool) {
		t.Helper()
		groups, err := delivery.ListSessionGroups(ctx, q)
		if err != nil {
			t.Fatal(err)
		}
		want := 1
		if wantMixed {
			want = 2
		}
		if len(groups) != want {
			t.Fatalf("complete groups as %s = %+v, want %d groups", person, groups, want)
		}
		foundVisible, foundMixed := false, false
		for _, group := range groups {
			switch group.ID {
			case visible.ID:
				foundVisible = slices.Equal(group.Sessions, []string{"owner-group-visible-session"})
			case mixed.ID:
				foundMixed = slices.Equal(group.Sessions, []string{"owner-group-hidden-session", "owner-group-mixed-visible"})
			default:
				t.Fatalf("complete group read returned an unseeded group %+v", group)
			}
		}
		if !foundVisible || foundMixed != wantMixed {
			t.Fatalf("complete groups as %s lost a visible group or returned incomplete membership: %+v", person, groups)
		}
	}
	requireRaw(served.Deps.Store.Pool)
	requireGroups(served.Deps.Store.Pool, "bob", false)
	requireRaw(served.Deps.Store.Pool)
	tx, err := served.Deps.Store.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.WithoutCancel(ctx))
	apitest.AssertSnapshotSettings(t, ctx, tx, "PUB", "bob", "owner-group-reader", "PUB", true)
	requireRaw(tx)
	requireGroups(tx, "bob", false)
	apitest.AssertSnapshotSettings(t, ctx, tx, "PUB", "bob", "owner-group-reader", "PUB", true)
	requireRaw(tx)
	undeclared := store.WithOwnerRules(ctx, route, nil)
	if _, err := delivery.ListSessionGroups(undeclared, tx); !errors.Is(err, store.ErrOwnerRuleNotDeclared) {
		t.Fatalf("a same-transaction group read without its declaration returned %v, want ErrOwnerRuleNotDeclared", err)
	}
	apitest.AssertSnapshotSettings(t, ctx, tx, "PUB", "bob", "owner-group-reader", "PUB", true)
	requireRaw(tx)
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	requireRaw(served.Deps.Store.Pool)
	ctx = store.WithViewer(ctx, store.Viewer{Person: "alice", Sees: []string{"PRIV", "PUB"}, Open: true})
	requireGroups(served.Deps.Store.Pool, "alice", true)
}
