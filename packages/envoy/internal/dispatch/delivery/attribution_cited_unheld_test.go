package delivery

import (
	"cmp"
	"strconv"
	"testing"
	"time"
)

// A GitHub issue the body cites stops the walk only where the issue that links it holds the pull
// request's repository. A pull request of acme/widgets on branch legion/ATTR-931,
// with the trailer `Dispatch: ATTR-931`, cites a bare #711, which NORP-1 links; NORP-1 resolves
// to no repository, so it fails the hold (attributionHeld). The citation does not stop the walk:
// the branch, the next source, credits ATTR-931. Where a citation whose linking issue fails the
// hold stopped the walk, the pull request was credited to nobody, and neither its branch nor its
// trailer was read. The same holds where the linking issue resolves to another repository: a bare
// #713 that OTHR-1, an issue of acme/other, links, and a full URL of acme/other's issue 5, which
// OTHR-2 links. The control cites #712, which ATTR-932 links, an issue of acme/widgets: that
// citation holds, and it is credited to ATTR-932, since a held citation ranks above the branch.
// Each is read three times, by the three statements that splice the citations' hold: as one pull
// request (resolveAttributionCandidates, which the head rows take), as a stored row
// (AttributePullRequests) and as a stored row's ranked candidates (ResolvedCandidates). The three
// must agree on every case, as well as with the issue each case wants: the URL a citation is
// matched by comes from the hold's own term, so a reader that drifted from it would credit a
// citation the others pass over.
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
	merged := time.Date(2026, time.November, 29, 20, 0, 0, 0, time.UTC)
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
	single := map[int]string{}
	for _, tc := range cases {
		facts := attributionFacts{
			Repo: "acme/widgets", URL: "https://github.com/acme/widgets/pull/" + strconv.Itoa(tc.number),
			HeadRef: "legion/ATTR-931", Title: "feat: the work", Body: "Dispatch: ATTR-931\n\nSee " + tc.cited + ".",
			CommitMessages: []string{"Do the work\n\nDispatch: ATTR-931"},
		}
		key, source := resolvedKey(t, ctx, pool, facts)
		single[tc.number] = cmp.Or(key, "none")
		if key != tc.want || source != tc.from {
			t.Errorf("%s: resolved %q from %q, want %q from %q", tc.name, key, source, tc.want, tc.from)
		}
		inputs := NewAttributor().attributionInputsFrom(facts)
		if err := UpsertPullRequest(ctx, pool, DeliveryPullRequest{
			Repo: facts.Repo, Number: tc.number, Title: facts.Title, URL: facts.URL,
			Author: "octocat", CreatedAt: &merged, MergedAt: &merged, Attribution: ownHead(facts.Repo, inputs),
		}); err != nil {
			t.Fatalf("%s: store #%d: %v", tc.name, tc.number, err)
		}
	}
	if _, err := NewAttributor().AttributePullRequests(ctx, pool, nil, AttributionResolveBatch); err != nil {
		t.Fatalf("attribute the stored rows: %v", err)
	}
	pulls := []PullRequestKey{}
	for _, tc := range cases {
		pulls = append(pulls, PullRequestKey{Repo: "acme/widgets", Number: tc.number})
	}
	resolved, err := NewAttributor().ResolvedCandidates(ctx, pool, pulls)
	if err != nil {
		t.Fatalf("read the stored rows' candidates: %v", err)
	}
	for _, tc := range cases {
		stored := storedIssueKey(t, ctx, pool, "acme/widgets", tc.number)
		if stored != tc.want {
			t.Errorf("%s: stored #%d credits %s, want %s", tc.name, tc.number, stored, tc.want)
		}
		if stored != single[tc.number] {
			t.Errorf("%s: the batch read credits #%d to %s, the one-pull-request read to %s", tc.name, tc.number, stored, single[tc.number])
		}
		candidates := resolved[PullRequestKey{Repo: "acme/widgets", Number: tc.number}]
		if len(candidates) == 0 || candidates[0].Key != single[tc.number] {
			t.Errorf("%s: #%d's ranked candidates read %+v, want %s first, as the one-pull-request read credits it", tc.name, tc.number, candidates, single[tc.number])
		}
	}
}
