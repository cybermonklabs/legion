package store

import (
	"context"
	"slices"
	"testing"
)

func init() {
	registerRowSecurityKeyCases("issues", issueRowSecurityKeyCases)
}

func issueRowSecurityKeyCases(t *testing.T, _ *Store) []rowSecurityKeyCase {
	t.Helper()
	return []rowSecurityKeyCase{{
		Name:              "self-stated-project",
		Tables:            []string{"issues"},
		Seed:              seedIssuePolicy,
		MoveNotApplicable: "issues.project_key is the original NOT NULL project identity, not a key inherited from parent_key or a writing credential. The production issue patch updates neither project_key nor the issue key, so no source parent can move this identity.",
		WriteOld: func(t *testing.T, database *Store) {
			t.Helper()
			tag, err := database.Pool.Exec(context.Background(), `update issues set title = title || ' updated' where key in ('PUB-1', 'PRIV-1')`)
			if err != nil || tag.RowsAffected() != 2 {
				t.Fatalf("legacy issue title update affected %d rows (%v), want 2", tag.RowsAffected(), err)
			}
		},
		Verify: func(t *testing.T, database *Store, phase string) {
			t.Helper()
			ctx := context.Background()
			var held []string
			if err := database.Pool.QueryRow(ctx, `select array_agg(key || ' ' || project_key || ' ' || coalesce(parent_key, '-') || ' ' || title order by key) from issues`).Scan(&held); err != nil {
				t.Fatal(err)
			}
			want := []string{"PRIV-1 PRIV PUB-1 Hidden", "PUB-1 PUB - Visible"}
			if phase == "old-write" {
				want = []string{"PRIV-1 PRIV PUB-1 Hidden updated", "PUB-1 PUB - Visible updated"}
			}
			if !slices.Equal(held, want) {
				t.Errorf("issues in phase %s = %v, want %v", phase, held, want)
			}
			turnRowSecurityOnForTest(t, database)
			request, err := openRequestPool(ctx, database.Pool, asRequestRole, 1)
			if err != nil {
				t.Fatal(err)
			}
			outsider := WithViewer(ctx, Viewer{Person: "outsider@example.com", Sees: []string{"PUB"}, Open: true})
			member := WithViewer(ctx, Viewer{Person: "member@example.com", Sees: []string{"PUB", "PRIV"}})
			policyIssueKeys(t, outsider, request, []string{"PUB-1"})
			policyIssueKeys(t, member, request, []string{"PRIV-1", "PUB-1"})
			policyIssueKeys(t, WithViewer(ctx, Viewer{}), request, nil)
			policyIssueKeys(t, ctx, request.pool, nil)
		},
	}}
}
