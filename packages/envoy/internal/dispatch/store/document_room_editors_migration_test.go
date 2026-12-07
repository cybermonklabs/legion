package store

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/testwait"
)

func TestTheEditorsTriggersNotifyEachTouchedArtifactAndAnEarlierBuildsRow(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := openMigratedTestStore(t, latestVersion)
	const (
		first   = "10000000-0000-4000-8000-000000000001"
		second  = "10000000-0000-4000-8000-000000000002"
		process = "10000000-0000-4000-8000-000000000003"
		channel = "dispatch_document_editors"
		mark    = "end of test write"
	)
	if _, err := database.Pool.Exec(ctx, `insert into projects (key, name, default_assignee) values ('TEST', 'Test', 'alice')`); err != nil {
		t.Fatalf("seed the project: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `
		insert into artifacts (id, project_key, slug, name, kind, created_by) values
			($1, 'TEST', 'first', 'First', 'doc', '{"kind":"user","id":"alice"}'),
			($2, 'TEST', 'second', 'Second', 'doc', '{"kind":"user","id":"alice"}')`, first, second); err != nil {
		t.Fatalf("seed the two documents: %v", err)
	}
	listener := connectForTest(t, ctx, database)
	if _, err := listener.Exec(ctx, "listen "+channel); err != nil {
		t.Fatalf("listen on %s: %v", channel, err)
	}

	writeAndRead := func(what, sql string, want []string, args ...any) {
		t.Helper()
		if _, err := database.Pool.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		// The marker commits after the write, so it arrives after every notification from it.
		// An unexpected notification or an absent one fails without waiting on a timer.
		if _, err := database.Pool.Exec(ctx, `select pg_notify($1, $2)`, channel, mark); err != nil {
			t.Fatalf("%s: send notification marker: %v", what, err)
		}
		var got []string
		for {
			change, err := listener.WaitForNotification(ctx)
			if err != nil {
				t.Fatalf("%s: wait for the notification marker: %v", what, err)
			}
			if change.Payload == mark {
				break
			}
			got = append(got, change.Payload)
		}
		slices.Sort(got)
		if !slices.Equal(got, want) {
			t.Errorf("%s: notification payloads = %q, want %q", what, got, want)
		}
	}

	artifacts := []string{first, second}
	writeAndRead("insert editors of two documents", `
		insert into document_room_editors (artifact_id, process, actor_kind, actor_id) values
			($1, $3, 'user', 'alice'), ($1, $3, 'user', 'bob'), ($2, $3, 'user', 'alice')`, artifacts, first, second, process)
	writeAndRead("refresh the editor rows' seen_at", `
		update document_room_editors set seen_at = now() where process = $1`, nil, process)
	writeAndRead("delete the editors of both documents", `
		delete from document_room_editors where process = $1`, artifacts, process)

	fleet := []string{"*"}
	const expire = `update server_processes set heartbeat_at = clock_timestamp() - interval '16 seconds' where instance = $1`
	const renew = `update server_processes set heartbeat_at = clock_timestamp() where instance = $1`
	const remove = `delete from server_processes where instance = $1`
	writeAndRead("register a build that does not report room editors", `
		insert into server_processes (instance, heartbeat_at, owner_lock_protocol, legion_state_intake)
		values ($1, 'infinity', 1, 1)`, fleet, process)
	// The old heartbeat is live even though this update sets the new heartbeat outside the window.
	writeAndRead("update an earlier build's row while its old heartbeat is live", expire, nil, process)
	writeAndRead("renew an earlier build's expired heartbeat through admission", `
		insert into server_processes (instance, owner_lock_protocol, legion_state_intake)
		values ($1, 1, 1) on conflict (instance) do update set heartbeat_at = now()`, fleet, process)
	writeAndRead("deregister a build that does not report room editors", remove, fleet, process)

	writeAndRead("register a build that reports room editors", `
		insert into server_processes (instance, heartbeat_at, owner_lock_protocol, legion_state_intake, room_editors)
		values ($1, 'infinity', 1, 1, 1)`, nil, process)
	writeAndRead("update a reporting build's live heartbeat", expire, nil, process)
	writeAndRead("renew a reporting build's expired heartbeat", renew, nil, process)
	writeAndRead("deregister a build that reports room editors", remove, nil, process)
}
