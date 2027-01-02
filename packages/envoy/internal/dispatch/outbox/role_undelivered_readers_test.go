package outbox

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestWhoReadsWhatTheOutboxSaysOfARole: the row rules tell an ordinary comment of the outbox from a notice by its id, so each
// comes here from the code that writes it. The comment about one event leaves another project's role out, and whoever reads the
// issue reads it. The notice about the events of an older build names its role, and is for readers of every project, as the
// message that it is and as a comment with the same id.
func TestWhoReadsWhatTheOutboxSaysOfARole(t *testing.T) {
	ctx := context.Background()
	rig := newRoleRig(t)
	const ended, noted = "ended-in-this-build", "noted-by-an-older-build"
	rig.silent(t, contracts.RoleTopicPrefix+ended)
	rig.silent(t, contracts.RoleTopicPrefix+noted)
	rig.silent(t, contracts.AgentTopicPrefix+">")
	event := rig.routedEvent(t, "TT-1", ended, model.Actor{Kind: "user", ID: "alice"})
	outbox := holding(t, rig.withIssueMessages(t, rig.deps()))
	outbox.scan(ctx, unfenced{})
	ordinary, _ := endAfterEveryKeep(t, rig, outbox, ended, event.ID, false)
	seedOlderNote(t, rig, noted, "dispatch://T-1/message/8f14e45f-ceea-467a-9c1e-000000000001")
	endWindows(t, rig.database, noted)
	outbox.passKeptExpiries(ctx, unfenced{})
	notices := systemMessages(t, rig.database, "T-1")
	if len(notices) != 1 {
		t.Fatalf("T-1 holds the outbox's messages %+v, want its one notice", notices)
	}

	if _, err := rig.database.Pool.Exec(ctx, `insert into projects (key, name, default_assignee, visibility, owner) values ('HIDE', 'Hidden', 'alice', 'private', 'alice')`); err != nil {
		t.Fatalf("make a private project: %v", err)
	}
	storetest.TurnRowSecurityOn(t, rig.database)
	if _, err := rig.database.Pool.Exec(ctx, `insert into comments (id, issue_key, author, body) select id, issue_key, author, body from messages where id = $1`, notices[0].id); err != nil {
		t.Fatalf("store the notice as a comment: %v", err)
	}
	reads := func(viewer store.Viewer, table, post string) (found bool) {
		t.Helper()
		var role string
		if err := pgx.BeginFunc(ctx, rig.database.Pool, func(tx pgx.Tx) error {
			if err := store.SetViewer(ctx, tx, viewer); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `select set_config('role', public.dispatch_role_for_build(1), true)`); err != nil {
				return err
			}
			return tx.QueryRow(ctx, `select current_user::text, exists (select from `+table+` where id = $1)`, post).Scan(&role, &found)
		}); err != nil || role != store.RequestRole {
			t.Fatalf("read %s of %s as %q: %v, want the request's role", post, table, role, err)
		}
		return found
	}
	var projects []string
	if err := rig.database.Pool.QueryRow(ctx, `select array_agg(key) from projects`).Scan(&projects); err != nil {
		t.Fatalf("read the projects: %v", err)
	}
	for _, reader := range []struct {
		name   string
		viewer store.Viewer
		notice bool
	}{
		{"a member who sees every project", store.Viewer{Person: "alice", Open: true, Sees: projects}, true},
		{"a member who does not see the private project", store.Viewer{Person: "bob", Open: true, Sees: []string{"TT"}}, false},
		{"a limited person on the issue's project", store.Viewer{Person: "carol", Sees: []string{"TT"}}, false},
	} {
		if !reads(reader.viewer, "comments", ordinary.id) {
			t.Errorf("%s does not read the comment about an event: %s", reader.name, ordinary.body)
		}
		for _, table := range []string{"messages", "comments"} {
			if found := reads(reader.viewer, table, notices[0].id); found != reader.notice {
				t.Errorf("%s reads the notice in %s: %t, want %t", reader.name, table, found, reader.notice)
			}
		}
	}
}
