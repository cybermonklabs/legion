package outbox

import (
	"log/slog"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/keylesstest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestKeptExpiryPassRepairsALegacySummaryAfterItsLateMark(t *testing.T) {
	t.Parallel()
	rig := newRoleRig(t)
	ctx := t.Context()
	for _, statement := range []string{
		`insert into projects (key, name, default_assignee) values ('HOME', 'Home', 'carol'), ('SOURCE', 'Source', 'carol')`,
		`insert into issues (key, title, project_key, number, created_by, rank) values ('HOME-1', 'Visible issue', 'HOME', 1, '{"kind":"user","id":"carol"}', 'U')`,
	} {
		if _, err := rig.database.Pool.Exec(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}
	var event int64
	if err := rig.database.Pool.QueryRow(ctx, `insert into events
		(issue_key, type, actor, payload, notify, seq, copied_project_keys, copied_owner_required, copied_parties, published_at)
		values ('HOME-1', 'comment.created', '{"kind":"user","id":"carol"}', '{}', false, 1, '{SOURCE}', true, '{person:carol}', now())
		returning id`).Scan(&event); err != nil {
		t.Fatal(err)
	}
	if _, err := rig.database.Pool.Exec(ctx, `insert into outbox_role_undelivered_notes
		(event_id, role, issue_key, event_type, keeps, reason, window_opened_at)
		values ($1, 'reviewer', 'HOME-1', 'comment.created', 1, 'expired', now())`, event); err != nil {
		t.Fatal(err)
	}
	keylesstest.DropConstraints(t, rig.database.Pool)
	const message = "66666666-6666-4666-8666-666666666666"
	if _, err := rig.database.Pool.Exec(ctx, `insert into messages (id, issue_key, author, body)
		values ($1, 'HOME-1', '{"kind":"system","id":"dispatch-outbox"}', 'earlier summary')`, message); err != nil {
		t.Fatal(err)
	}
	if err := rig.database.FillKeys(ctx, slog.New(slog.DiscardHandler)); err != nil {
		t.Fatal(err)
	}
	if _, err := rig.database.Pool.Exec(ctx, `update outbox_role_undelivered_notes
		set message_id = $2, posted_at = now() where event_id = $1`, event, message); err != nil {
		t.Fatal(err)
	}
	deps := rig.withIssueMessages(t, rig.deps())
	deps.Store = storetest.SingleConnection(t, rig.database)
	outbox := holding(t, deps)
	if full, failed := outbox.passKeptExpiries(ctx, unfenced{}); full || failed {
		t.Fatalf("the quiet expiry pass returned full=%t failed=%t, want neither", full, failed)
	}
	var role string
	var ids []int64
	var projects, parties []string
	var ownerRequired bool
	if err := rig.database.Pool.QueryRow(ctx, `select undelivered_role, undelivered_event_ids, target_project_keys,
		coalesce(target_owner_required, false), target_parties from messages where id = $1`, message).
		Scan(&role, &ids, &projects, &ownerRequired, &parties); err != nil ||
		role != "reviewer" || !slices.Equal(ids, []int64{event}) || !slices.Equal(projects, []string{"HOME", "SOURCE"}) ||
		!ownerRequired || !slices.Equal(parties, []string{"person:carol"}) {
		t.Fatalf("quiet pass repaired role=%s ids=%v projects=%v owner required=%t parties=%v (%v)", role, ids, projects, ownerRequired, parties, err)
	}
	if messages := systemMessages(t, rig.database, "HOME-1"); len(messages) != 1 || messages[0].id != message {
		t.Fatalf("quiet pass reposted the legacy summary: %+v", messages)
	}
}
