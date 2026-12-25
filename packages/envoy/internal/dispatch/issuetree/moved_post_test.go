package issuetree

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestTheIssueTreeListsAMovedPostAsItsComment: a message the base writes on the issue, and its
// reply, are moved posts, each the comment of the same id the mirror writes. The issue's tree
// lists the post once, as that comment, the reply once, as the post's child comment, and a branch
// read of the post resolves it as a comment. Production change that fails it: a tree source that
// reads the messages table beside the comments, which lists each moved post twice.
func TestTheIssueTreeListsAMovedPostAsItsComment(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	ctx := t.Context()
	for _, statement := range []string{
		`insert into projects (key, name, default_assignee) values ('MOVE', 'Moved posts', 'alice')`,
		`insert into issues (key, project_key, number, title, created_by, rank)
			values ('MOVE-1', 'MOVE', 1, 'Moved posts', '{"kind":"user","id":"alice"}', 'U0001')`,
	} {
		if _, err := db.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("write the issue: %v", err)
		}
	}
	var post, reply string
	if err := db.Pool.QueryRow(ctx, `insert into messages (issue_key, author, body)
		values ('MOVE-1', '{"kind":"user","id":"alice"}', 'A base post.') returning id::text`).Scan(&post); err != nil {
		t.Fatalf("write the base's post: %v", err)
	}
	if err := db.Pool.QueryRow(ctx, `insert into messages (issue_key, author, body, in_reply_to)
		values ('MOVE-1', '{"kind":"user","id":"alice"}', 'A base reply.', $1) returning id::text`, post).Scan(&reply); err != nil {
		t.Fatalf("write the base's reply: %v", err)
	}
	source := NewStoreSource(db.Pool, "MOVE-1", model.Actor{Kind: "user", ID: "alice"}, model.Viewer{Open: true, All: true})
	children := func(parent Position) []string {
		t.Helper()
		answers, err := source.Children(ctx, []Position{parent}, MaxChildren)
		if err != nil {
			t.Fatalf("read the children of %s %s: %v", parent.Kind, parent.ID, err)
		}
		var nodes []string
		for _, child := range answers[0].Rows {
			nodes = append(nodes, child.Node.Kind+" "+child.Node.ID)
		}
		return nodes
	}
	if got, want := children(Position{Kind: "issue", ID: "MOVE-1"}), []string{"comment " + post}; !slices.Equal(got, want) {
		t.Errorf("the issue's tree lists %v, want the moved post once, as its comment, %v", got, want)
	}
	if got, want := children(Position{Kind: "comment", ID: post}), []string{"comment " + reply}; !slices.Equal(got, want) {
		t.Errorf("the moved post's branch lists %v, want its reply once, as its comment, %v", got, want)
	}
	branch, err := source.ResolveBranch(ctx, post)
	if err != nil {
		t.Fatalf("resolve the moved post's branch: %v", err)
	}
	if branch.Kind != "comment" {
		t.Errorf("the moved post's branch resolves as %q, want comment", branch.Kind)
	}
}
