package graphcensus

import (
	"context"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest/facts"
)

func TestAnIssueCommentWithNoAnchorIsCountedAmongTheRows(t *testing.T) {
	database := storetest.Open(t)
	facts.LetRowsDiffer(t, database.Pool)
	ctx := context.Background()
	if _, err := database.Pool.Exec(ctx, `
		insert into projects (key, name, default_assignee) values ('CNT', 'Count', 'alice');
		insert into issues (key, project_key, number, title, created_by, rank)
		values ('CNT-1', 'CNT', 1, 'One', '{"kind":"user","id":"alice"}', 'U');
		insert into comments (issue_key, author, body) values ('CNT-1', '{"kind":"user","id":"alice"}', 'A remark.');
	`); err != nil {
		t.Fatalf("seed the project, the issue and the comment: %v", err)
	}
	census, err := ProjectCensus(ctx, database.Pool)
	if err != nil {
		t.Fatalf("take the project census: %v", err)
	}
	for _, kind := range census {
		if kind.Kind != graphstore.KindComment {
			continue
		}
		if kind.Rows != 1 || kind.Missing != 1 || kind.PastBound != 0 {
			t.Errorf("the project census reads %+v for comments, want rows=1 missing=1 past_bound=0", kind)
		}
		return
	}
	t.Fatal("the project census printed no comment kind")
}
