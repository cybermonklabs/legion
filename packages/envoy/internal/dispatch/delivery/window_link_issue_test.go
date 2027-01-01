package delivery

import (
	"strconv"
	"testing"
	"time"
)

func TestMergeBotSnapshotRequiresAnIssueClaim(t *testing.T) {
	t.Parallel()
	const repo = "acme/widgets"
	const url = "https://github.com/acme/widgets/pull/20"
	for _, tc := range []struct {
		name, title, body, link, want string
		number                        int
		branch                        string
		fork                          bool
	}{
		{name: "body mention", body: "This follows LINK-2.", want: ""},
		{name: "11444 title-only replay", number: 11444, title: "fix(dispatch): issue title help says a title names the work, not who asked for it (INFRA-9400)"},
		{name: "Dispatch line", body: "Make the change.\n\nDispatch: LINK-1", want: "LINK-1"},
		{name: "Dispatch line from a fork", fork: true, body: "Make the change.\n\nDispatch: LINK-1", want: "LINK-1"},
		{name: "exact external link", link: "LINK-2", want: "LINK-2"},
		{name: "second issue mentioned first", title: "fix: follow LINK-2", body: "Unlike LINK-2.\n\nDispatch: LINK-1", want: "LINK-1"},
		{name: "prose after Dispatch colon", body: "Dispatch: see LINK-2 for context.", want: ""},
		{name: "external link overrides a mention", body: "This follows LINK-2.", link: "GDGT-1", want: "GDGT-1"},
		{name: "external link overrides a Dispatch line", body: "Dispatch: LINK-1", link: "GDGT-1", want: "GDGT-1"},
		{name: "branch name is not a claim", branch: "legion/LINK-2"},
		{name: "Dispatch line overrides a branch name", branch: "legion/LINK-2", body: "Dispatch: LINK-1", want: "LINK-1"},
		{name: "NUL cannot complete a Dispatch line", body: "Dispatch: LINK-1\x00"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
			ctx := t.Context()
			seedWindowRepository(t, ctx, r.pool)
			seedLinkIssues(t, ctx, r.pool, 2)
			seedGadgetsIssue(t, ctx, r.pool, 1)
			number := tc.number
			if number == 0 {
				number = 20
			}
			if number == 11444 {
				seedProjectRepository(t, ctx, r.pool, "INFRA", "Infrastructure", repo)
				if _, err := r.pool.Exec(ctx, `
					insert into issues (key, project_key, number, title, status, created_by, rank)
					values ('INFRA-9400', 'INFRA', 9400, 'Unrelated verification', 'todo', '{"kind":"system","id":"test"}', 'M')
				`); err != nil {
					t.Fatal(err)
				}
			}
			if tc.link != "" {
				if _, err := r.pool.Exec(ctx, `insert into issue_external_links (issue_key, url, kind) values ($1, $2, 'url')`, tc.link, url); err != nil {
					t.Fatal(err)
				}
			}
			pull := linkTestPull(number, tc.title)
			pull["body"] = tc.body
			if tc.branch != "" {
				pull["head"].(map[string]any)["ref"] = tc.branch
			}
			if tc.fork {
				const headRepo = "fork/widgets"
				pull["head"].(map[string]any)["repo"] = map[string]any{"id": testRepositoryID(headRepo), "full_name": headRepo}
			}
			fake.mu.Lock()
			fake.rest[number] = pull
			fake.mu.Unlock()
			a := windowAttributor().WithMergeBotClaims([]string{repo})
			now := windowSnapshotNow(t, ctx, r.pool)
			if err := a.RefreshPullRequestHead(ctx, r.pool, r.github, nil, nil, repo, number, now); err != nil {
				t.Fatal(err)
			}
			snapshot, err := a.LoadEveryWindowSnapshot(ctx, r.pool, repo, now)
			if err != nil {
				t.Fatal(err)
			}
			for _, pr := range snapshot.PullRequests {
				if pr.Number != number {
					continue
				}
				t.Logf("#%d: known=%t, has issue=%t, issue=%q", pr.Number, pr.Rank.Known, pr.Rank.HasIssue, pr.Rank.IssueKey)
				if !pr.Rank.Known || pr.Rank.HasIssue != (tc.want != "") || pr.Rank.IssueKey != tc.want {
					t.Fatalf("merge bot issue = %+v, want a known issue key %q (empty means unattributed)", pr.Rank, tc.want)
				}
				return
			}
			t.Fatalf("#%d is missing from the merge bot's snapshot", number)
		})
	}
}

func TestMergeBotSnapshotRefreshesAnEditedIssueClaimAtTheSameHead(t *testing.T) {
	t.Parallel()
	const repo = "acme/widgets"
	const number = 20
	r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
	ctx := t.Context()
	seedWindowRepository(t, ctx, r.pool)
	seedLinkIssues(t, ctx, r.pool, 1)
	a := windowAttributor().WithMergeBotClaims([]string{repo})
	r.WithHeads(a, nil).WithEveryPullRequest([]string{repo})
	setBody := func(body string, updated time.Time) {
		pull := linkTestPull(number, "fix: see LINK-1")
		pull["body"], pull["updated_at"] = body, updated.Format(time.RFC3339)
		fake.mu.Lock()
		fake.rest[number] = pull
		fake.mu.Unlock()
	}
	check := func(wantKnown bool, want string) {
		t.Helper()
		s, err := a.LoadEveryWindowSnapshot(ctx, r.pool, repo, windowSnapshotNow(t, ctx, r.pool))
		if err != nil {
			t.Fatal(err)
		}
		for _, p := range s.PullRequests {
			if p.Number == number {
				if p.Rank.Known != wantKnown || p.Rank.IssueKey != want {
					t.Fatalf("rank = %+v, want known=%t and issue key %q", p.Rank, wantKnown, want)
				}
				return
			}
		}
		t.Fatalf("#%d is missing from the snapshot", number)
	}
	first := windowTestStart.Truncate(time.Second)
	setBody("Dispatch: LINK-1", first)
	if err := a.RefreshPullRequestHead(ctx, r.pool, r.github, nil, nil, repo, number, first); err != nil {
		t.Fatal(err)
	}
	check(true, "LINK-1")

	edited := first.Add(time.Second)
	setBody("This follows LINK-1.", edited)
	windowRepo, err := settingRepo(repo)
	if err != nil {
		t.Fatal(err)
	}
	next := windowGitHubPull{Number: number, Head: "head-20", HeadRef: "branch-20", BaseRef: "main", UpdatedAt: &edited, LastEditedAt: &edited, Draft: true}
	if _, err := r.headRow(ctx, windowRepo, next, true, true, new(windowPassCost)); err != nil {
		t.Fatal(err)
	}
	check(true, "")

	failedEdit := edited.Add(time.Second)
	next.UpdatedAt, next.LastEditedAt = &failedEdit, &failedEdit
	fake.mu.Lock()
	fake.restRefused = true
	fake.mu.Unlock()
	if _, err := r.headRow(ctx, windowRepo, next, true, true, new(windowPassCost)); err != nil {
		t.Fatal(err)
	}
	check(false, "")
}

func TestMergeBotSnapshotKeepsAClaimAnEventPublishedDuringAFailedRead(t *testing.T) {
	t.Parallel()
	const repo = "acme/widgets"
	const number = 20
	r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
	ctx := t.Context()
	seedWindowRepository(t, ctx, r.pool)
	seedLinkIssues(t, ctx, r.pool, 1)
	a := windowAttributor().WithMergeBotClaims([]string{repo})
	r.WithHeads(a, nil).WithEveryPullRequest([]string{repo})
	first := windowTestStart.Truncate(time.Second)
	pull := linkTestPull(number, "fix: see LINK-1")
	pull["body"], pull["updated_at"] = "This follows LINK-1.", first.Format(time.RFC3339)
	fake.mu.Lock()
	fake.rest[number] = pull
	fake.mu.Unlock()
	if err := a.RefreshPullRequestHead(ctx, r.pool, r.github, nil, nil, repo, number, first); err != nil {
		t.Fatal(err)
	}
	edited := first.Add(time.Second)
	intake := newIntake(tuningFor(t), nil, r.pool, nil, r.github, nil, nil, a)
	fake.mu.Lock()
	fake.beforeREST = func() {
		if _, err := intake.recordPullRequestHead(ctx, map[string]string{
			"kind": "pr", "action": "edited", "state": "open", "merged": "false", "repo": repo,
			"number": strconv.Itoa(number), "title": "fix: see LINK-1", "body": "Dispatch: LINK-1",
			"head_ref": "branch-20", "head_repo": repo, "head_sha": "head-20", "base_ref": "main",
			"url": "https://github.com/acme/widgets/pull/20", "updated_at": edited.Format(time.RFC3339),
		}, number); err != nil {
			t.Errorf("record the edit's event: %v", err)
		}
		fake.mu.Lock()
		fake.restRefused = true
		fake.mu.Unlock()
	}
	fake.mu.Unlock()
	windowRepo, err := settingRepo(repo)
	if err != nil {
		t.Fatal(err)
	}
	next := windowGitHubPull{Number: number, Head: "head-20", HeadRef: "branch-20", BaseRef: "main", UpdatedAt: &edited, LastEditedAt: &edited}
	if _, err := r.headRow(ctx, windowRepo, next, true, true, new(windowPassCost)); err != nil {
		t.Fatal(err)
	}
	s, err := a.LoadEveryWindowSnapshot(ctx, r.pool, repo, windowSnapshotNow(t, ctx, r.pool))
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range s.PullRequests {
		if p.Number == number {
			if !p.Rank.Known || p.Rank.IssueKey != "LINK-1" {
				t.Fatalf("rank = %+v, want LINK-1, the claim the event published during the failed read", p.Rank)
			}
			return
		}
	}
	t.Fatalf("#%d is missing from the snapshot", number)
}
