package store

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestOwnerItemWriteComparesRevisionAndRetainsHistory(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	ctx := context.Background()
	if _, err := database.Pool.Exec(ctx, `
		insert into projects (key, name, default_assignee) values ('PLAN', 'Plans', 'alice');
		insert into issues (key, project_key, number, title, rank, created_by)
		values ('PLAN-1', 'PLAN', 1, 'Owner items', 'U', '{"kind":"user","id":"alice"}');
	`); err != nil {
		t.Fatal(err)
	}
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if err := LockOwner(ctx, tx, IssueOwner("PLAN-1")); err != nil {
		t.Fatal(err)
	}
	at := time.Now().UTC().Truncate(time.Microsecond)
	writer := model.Actor{Kind: "user", ID: "alice", Act: &model.ActorAct{Session: "alice-session"}}
	if err := ReconcileOwnerItems(ctx, tx, "PLAN-1", map[string]string{"a": "Name the work"}, nil, at, writer); err != nil {
		t.Fatal(err)
	}
	items, err := ReadOwnerItems(ctx, tx, "PLAN-1")
	if err != nil || len(items) != 1 || items[0].Revision != 1 {
		t.Fatalf("read initial item = %+v, %v; want revision 1", items, err)
	}
	next := items[0]
	next.Revision = 2
	next.UpdatedAt = at.Add(time.Second)
	next.UpdatedBy = writer
	next.State = OwnerItemWaiting
	next.HolderSession = "alice-session"
	next.WaitsOn = &OwnerItemWait{Kind: "issue", Ref: "PLAN-2"}
	checkAt := at.Add(time.Hour)
	next.CheckAt = &checkAt
	if saved, err := SaveOwnerItem(ctx, tx, next, 1); err != nil || !saved {
		t.Fatalf("save current revision = %t, %v; want success", saved, err)
	}
	if saved, err := SaveOwnerItem(ctx, tx, next, 1); err != nil || saved {
		t.Fatalf("save stale revision = %t, %v; want refusal", saved, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	var historyCount int
	if err := database.Pool.QueryRow(ctx, `select count(*) from plan_owner_item_history where item_id = $1`, next.ItemID).Scan(&historyCount); err != nil || historyCount != 2 {
		t.Fatalf("history count = %d, %v; want creation and one change", historyCount, err)
	}
	var historyAt time.Time
	var session, holder, state string
	if err := database.Pool.QueryRow(ctx, `
		select changed_at, actor->'act'->>'session', item->>'holder_session', item->>'state'
		from plan_owner_item_history where item_id = $1 and revision = 2
	`, next.ItemID).Scan(&historyAt, &session, &holder, &state); err != nil {
		t.Fatal(err)
	}
	if !historyAt.Equal(next.UpdatedAt) || session != "alice-session" || holder != "alice-session" || state != "waiting" {
		t.Fatalf("history = %v, actor session %q, holder %q, state %q", historyAt, session, holder, state)
	}
}

func TestOwnerItemLegionManagementStopsAtForeignParent(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	ctx := context.Background()
	if _, err := database.Pool.Exec(ctx, `
		insert into projects (key, name, default_assignee) values ('PLAN', 'Plans', 'alice'), ('BOX', 'Box', 'alice');
		insert into issues (key, project_key, number, title, rank, created_by, labels, parent_key) values
		('PLAN-1', 'PLAN', 1, 'Managed root', 'U', '{"kind":"user","id":"alice"}', '{LeGiOn}', null),
		('PLAN-2', 'PLAN', 2, 'Managed child', 'V', '{"kind":"user","id":"alice"}', '{}', 'PLAN-1'),
		('BOX-1', 'BOX', 1, 'Foreign child', 'W', '{"kind":"user","id":"alice"}', '{}', 'PLAN-2'),
		('PLAN-3', 'PLAN', 3, 'No inherited label through foreign parent', 'X', '{"kind":"user","id":"alice"}', '{}', 'BOX-1'),
		('PLAN-4', 'PLAN', 4, 'Not the Legion label', 'Y', '{"kind":"user","id":"alice"}', '{LEGİON}', null);
	`); err != nil {
		t.Fatal(err)
	}
	for issue, want := range map[string]bool{"PLAN-1": true, "PLAN-2": true, "BOX-1": false, "PLAN-3": false, "PLAN-4": false} {
		if got, err := IsLegionManaged(ctx, database.Pool, issue); err != nil || got != want {
			t.Errorf("IsLegionManaged(%q) = %t, %v; want %t", issue, got, err, want)
		}
	}
}
