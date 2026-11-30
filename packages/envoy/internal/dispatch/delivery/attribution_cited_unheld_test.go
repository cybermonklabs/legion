package delivery

import (
	"testing"
)

// A GitHub issue the body cites stops the walk only where the issue that links it holds the pull
// request's repository (INFRA-3992). A pull request of acme/widgets on branch legion/ATTR-931,
// with the trailer `Dispatch: ATTR-931`, cites a bare #711, which NORP-1 links; NORP-1 resolves
// to no repository, so it fails the hold (attributionHeld). The citation does not stop the walk:
// the branch, the next source, credits ATTR-931. Where a citation whose linking issue fails the
// hold stopped the walk, the pull request was credited to nobody, and neither its branch nor its
// trailer was read. The control cites #712, which ATTR-932 links, an issue of acme/widgets: that
// citation holds, and it is credited to ATTR-932, since a held citation ranks above the branch.
func TestACitationWhoseLinkingIssueFailsTheHoldDoesNotStopTheWalk(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedAttributionIssues(t, ctx, pool, []string{"ATTR-931", "ATTR-932"}, map[string][]string{
		"ATTR-932": {"https://github.com/acme/widgets/issues/712"},
	})
	if _, err := pool.Exec(ctx, `
		insert into projects (key, name, default_assignee) values ('NORP', 'No repository', 'alice')
		on conflict (key) do nothing`); err != nil {
		t.Fatalf("seed project NORP with no default repository: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		insert into issues (key, project_key, number, title, status, created_by, rank)
		values ('NORP-1', 'NORP', 1, 'NORP-1', 'todo', '{"kind":"system","id":"test"}', 'NORP-1')`); err != nil {
		t.Fatalf("seed issue NORP-1: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		insert into issue_external_links (issue_key, url, kind) values ('NORP-1', 'https://github.com/acme/widgets/issues/711', 'github')`); err != nil {
		t.Fatalf("seed NORP-1's link: %v", err)
	}
	for _, tc := range []struct {
		name, cited, want string
		from              attributionSource
	}{
		{"a citation linked by an issue of no repository", "#711", "ATTR-931", sourceBranch},
		{"control: a citation linked by an issue of this repository", "#712", "ATTR-932", sourceGitHubIssueLink},
	} {
		key, source := resolvedKey(t, ctx, pool, ruleFacts{
			Repo: "acme/widgets", URL: "https://github.com/acme/widgets/pull/9310", HeadRef: "legion/ATTR-931",
			Title: "feat: the work", Body: "Dispatch: ATTR-931\n\nSee " + tc.cited + ".",
			CommitMessages: []string{"Do the work\n\nDispatch: ATTR-931"},
		})
		if key != tc.want || source != tc.from {
			t.Errorf("%s: resolved %q from %q, want %q from %q", tc.name, key, source, tc.want, tc.from)
		}
	}
}
