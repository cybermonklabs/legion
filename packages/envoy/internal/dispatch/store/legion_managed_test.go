package store

import (
	"context"
	"testing"
)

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
