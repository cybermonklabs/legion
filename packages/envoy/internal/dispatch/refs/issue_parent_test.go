package refs

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestGraphIssueParentRequiresItsOwnVisibility(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := storetest.Open(t)
	for _, statement := range []string{
		`insert into projects (key, name, default_assignee) values
			('PCHILD', 'Visible child', 'alice'), ('PHIDDEN', 'Hidden parent', 'alice')`,
		`insert into issues (key, project_key, number, title, created_by, rank) values
			('PHIDDEN-1', 'PHIDDEN', 1, 'Private parent', '{"kind":"user","id":"alice"}', 'a'),
			('PCHILD-1', 'PCHILD', 1, 'Visible child', '{"kind":"user","id":"alice"}', 'a')`,
		`update issues set parent_key = 'PHIDDEN-1' where key = 'PCHILD-1'`,
	} {
		if _, err := database.Pool.Exec(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}
	request := storetest.Request(t, database)
	who := model.Actor{Kind: "user", ID: "alice"}
	for _, open := range []bool{true, false} {
		for _, seesParent := range []bool{false, true} {
			projects := []string{"PCHILD"}
			if seesParent {
				projects = append(projects, "PHIDDEN")
			}
			read := store.WithViewer(ctx, store.Viewer{Person: "alice", Open: open, Sees: projects})
			node, found, err := Node(read, request.Pool, who, "issue", "PCHILD-1", false)
			if err != nil || !found || node.ID != "PCHILD-1" {
				t.Fatalf("read visible child: open=%t seesParent=%t node=%+v found=%t error=%v", open, seesParent, node, found, err)
			}
			if seesParent {
				if node.Parent == nil || node.Parent.ID != "PHIDDEN-1" || node.Parent.Ref != "dispatch://PHIDDEN-1" {
					t.Errorf("accessible parent lost: open=%t parent=%+v", open, node.Parent)
				}
			} else if node.Parent != nil {
				t.Errorf("inaccessible parent disclosed: open=%t parent=%+v", open, node.Parent)
			}
		}
	}
}
