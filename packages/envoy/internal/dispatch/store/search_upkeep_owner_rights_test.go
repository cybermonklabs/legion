package store

import (
	"context"
	"testing"
)

func TestAWriteRecordsTheTextOfAnIssueItsWriterDoesNotSee(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	system := openTestStore(t)
	seedIssuePolicy(t, system)
	request, err := openRequestPool(ctx, system.Pool, asRequestRole, 1)
	if err != nil {
		t.Fatal(err)
	}
	var before int64
	if err := system.Pool.QueryRow(ctx, `select coalesce(max(id), 0) from search_upkeep_marks`).Scan(&before); err != nil {
		t.Fatal(err)
	}
	outsider := WithViewer(ctx, Viewer{Person: "outsider@example.com", Sees: []string{"PUB"}})
	policyIssueKeys(t, outsider, request, []string{"PUB-1"})
	if _, err := request.Exec(outsider, `insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by)
		values ('PRIV-1', 'PRIV', 'spec', 'spec.md', 'doc', true, '{"kind":"user","id":"alice"}')`); err != nil {
		t.Fatalf("write the primary document of an issue the writer does not see: %v", err)
	}
	var title *string
	if err := system.Pool.QueryRow(ctx, `select title from search_upkeep_marks
		where source = 'issue_text' and key = 'PRIV-1' and id > $1 order by id desc limit 1`, before).Scan(&title); err != nil {
		t.Fatalf("read the mark of the write: %v", err)
	}
	if title == nil || *title != "Hidden" {
		t.Errorf("the write recorded the title %v, want the issue's own", title)
	}
}
