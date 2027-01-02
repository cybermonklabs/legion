package delivery

import (
	"strconv"
	"testing"
)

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
	seedProjectRepository(t, ctx, pool, "OTHR", "Another repository", "acme/other")
	for _, linked := range []struct{ project, key, url string }{
		{"NORP", "NORP-1", "https://github.com/acme/widgets/issues/711"},
		{"OTHR", "OTHR-1", "https://github.com/acme/widgets/issues/713"},
		{"OTHR", "OTHR-2", "https://github.com/acme/other/issues/5"},
	} {
		if _, err := pool.Exec(ctx, `
			insert into issues (key, project_key, number, title, status, created_by, rank)
			values ($1, $2, (select count(*) + 1 from issues where project_key = $2), $1, 'todo', '{"kind":"system","id":"test"}', $1)`,
			linked.key, linked.project); err != nil {
			t.Fatalf("seed issue %s: %v", linked.key, err)
		}
		if _, err := pool.Exec(ctx, `
			insert into issue_external_links (issue_key, url, kind) values ($1, $2, 'github')`, linked.key, linked.url); err != nil {
			t.Fatalf("seed %s's link: %v", linked.key, err)
		}
	}
	cases := []struct {
		name, cited, want string
		number            int
		from              attributionSource
	}{
		{"a citation linked by an issue of no repository", "#711", "ATTR-931", 9310, sourceBranch},
		{"control: a citation linked by an issue of this repository", "#712", "ATTR-932", 9311, sourceGitHubIssueLink},
		{"a citation linked by an issue of another repository", "#713", "ATTR-931", 9312, sourceBranch},
		{"a full URL of another repository's issue", "https://github.com/acme/other/issues/5", "ATTR-931", 9313, sourceBranch},
	}
	for _, tc := range cases {
		facts := attributionFacts{
			Repo: "acme/widgets", URL: "https://github.com/acme/widgets/pull/" + strconv.Itoa(tc.number),
			HeadRef: "legion/ATTR-931", Title: "feat: the work", Body: "Dispatch: ATTR-931\n\nSee " + tc.cited + ".",
			CommitMessages: []string{"Do the work\n\nDispatch: ATTR-931"},
		}
		key, source := resolvedKey(t, ctx, pool, facts)
		if key != tc.want || source != tc.from {
			t.Errorf("%s: resolved %q from %q, want %q from %q", tc.name, key, source, tc.want, tc.from)
		}
	}
}
