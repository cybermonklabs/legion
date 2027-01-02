//go:build testhooks

package delivery

import (
	"slices"
	"testing"
)

func (r *unreadRemovalRig) bind(t *testing.T, issue string) {
	t.Helper()
	claimMarkExec(t, r.pool, `insert into workflow_task_pull_requests (repo, number, issue_key, task_key) values ($1, $2, $3, 'the-task')`,
		gadgetsRepo, unreadRemovalNumber, issue)
}

func (r *unreadRemovalRig) credit(t *testing.T, issue *string, source attributionSource) {
	t.Helper()
	claimMarkExec(t, r.pool, `update pull_request_heads set issue_key = $3, attribution_source = $4 where repo = $1 and number = $2`,
		gadgetsRepo, unreadRemovalNumber, issue, string(source))
}

func (r *unreadRemovalRig) storeRead(t *testing.T, pull firstSourcePull) {
	t.Helper()
	fake := newFakeGitHub(t)
	serveFirstSourcePullWith(t, fake, unreadRemovalNumber, &pull, nil)
	r.refresh(t, fake, unreadRemovalNumber)
	r.drain(t)
	// Attribution reads no commits of a pull request that a link or its branch decides, or that comes from a fork.
	if err := r.read(r.serve(t, &pull, nil)); err != nil {
		t.Fatalf("read every word of the pull request: %v", err)
	}
	r.drain(t)
}

func TestAPullRequestIsClaimedByTheIssueWhosePlanBindsIt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		hidden bool
	}{
		{"a hidden issue's plan", true},
		{"a visible issue's plan", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newUnreadRemovalRig(t)
			issue := rig.own
			if tc.hidden {
				issue = hiddenIssue
			}
			rig.storeRead(t, firstSourcePull{title: "Work", branch: "work", commits: []string{"feat: work"}})
			rig.recordRun(t, unreadRemovalNumber)
			rig.requireHidden(t, "before a plan binds it", false)

			for _, step := range []struct {
				when   string
				write  func()
				hidden bool
			}{
				{"once a plan binds it", func() { rig.bind(t, issue) }, tc.hidden},
				{"once the binding credits its issue", func() { rig.credit(t, &issue, sourceTaskBinding) }, tc.hidden},
				{"once the head has lost the credit", func() { rig.credit(t, nil, sourceNone) }, tc.hidden},
				{"once the binding is deleted", func() {
					claimMarkExec(t, rig.pool, `delete from workflow_task_pull_requests where repo = $1 and number = $2`, gadgetsRepo, unreadRemovalNumber)
				}, false},
			} {
				step.write()
				rig.drain(t)
				rig.requireHidden(t, step.when, step.hidden)
			}
		})
	}
}

func TestABindingLeavesUnreadWordsUnread(t *testing.T) {
	t.Parallel()
	for _, source := range []attributionSource{sourceExternalLink, sourceTaskBinding} {
		t.Run(string(source), func(t *testing.T) {
			t.Parallel()
			rig := newUnreadRemovalRig(t)
			rig.storeHead(t, &rig.own, string(source), true)
			var unread bool
			if err := rig.pool.QueryRow(rig.ctx, `select item_claims_unread from pull_request_items where repo = $1 and number = $2`,
				gadgetsRepo, unreadRemovalNumber).Scan(&unread); err != nil || !unread {
				t.Errorf("the claims of a head that %s credits, with unread words, are unread: %t, %v; want true", source, unread, err)
			}
			rig.requireHidden(t, "credited to a visible issue with unread words", true)
		})
	}
}

func TestTheKeyFillClaimsAPullRequestThatWasBoundBefore(t *testing.T) {
	t.Parallel()
	rig := newUnreadRemovalRig(t)
	claimMarkExec(t, rig.pool, `alter table pull_request_heads disable trigger user; alter table workflow_task_pull_requests disable trigger user`)
	claimMarkExec(t, rig.pool, `insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, title, attribution_source)
		values ($1, $2, 'bound-before', 'work', 'main', 'open', 'Work', 'none')`, gadgetsRepo, unreadRemovalNumber)
	rig.bind(t, hiddenIssue)
	claimMarkExec(t, rig.pool, `alter table pull_request_heads enable trigger user; alter table workflow_task_pull_requests enable trigger user`)
	claimMarkExec(t, rig.pool, `select fill_pull_request_item_claims($1, $2)`, gadgetsRepo, unreadRemovalNumber)
	var claims []string
	if err := rig.pool.QueryRow(rig.ctx, `select item_claim_issue_keys from pull_request_items where repo = $1 and number = $2`,
		gadgetsRepo, unreadRemovalNumber).Scan(&claims); err != nil || !slices.Equal(claims, []string{hiddenIssue}) {
		t.Errorf("the fill claims %v, %v; want %s", claims, err, hiddenIssue)
	}
}

func TestACitationClaimsEveryIssueThatLinksIt(t *testing.T) {
	t.Parallel()
	const cited = "https://github.com/acme/gadgets/issues/77"
	for _, tc := range []struct {
		name, projectRepo string
		pull              firstSourcePull
		ownBranch, linked bool
		visible           bool
	}{
		{name: "its project has no recorded id of the repository"},
		{name: "its project uses another repository", projectRepo: "acme/elsewhere"},
		{name: "the repository was renamed after the pull request was stored", pull: firstSourcePull{baseRepo: "acme/renamed", headRepo: "acme/renamed"}},
		{name: "the pull request comes from a fork", pull: firstSourcePull{headRepo: "octocat/gadgets"}},
		{name: "attribution chose a visible issue that its branch names", ownBranch: true, visible: true},
		{name: "attribution chose a visible issue that links it", linked: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newUnreadRemovalRig(t)
			seedProjectRepositoryID(t, rig.ctx, rig.pool, "HIDE", gadgetsRepo, 0)
			if tc.projectRepo != "" {
				claimMarkExec(t, rig.pool, `update issues set repo = $2 where key = $1`, hiddenIssue, tc.projectRepo)
			}
			pull := tc.pull
			pull.title, pull.branch, pull.body, pull.commits = "Work", "work", "Fixes "+cited, []string{"feat: work"}
			if tc.ownBranch {
				pull.branch = "legion/" + rig.own
			}
			if tc.linked {
				rig.link(t, rig.own, firstSourceURL(unreadRemovalNumber))
			}
			rig.storeRead(t, pull)
			rig.recordRun(t, unreadRemovalNumber)
			rig.requireHidden(t, "while no issue links what it cites", false)

			rig.link(t, hiddenIssue, cited)
			rig.drain(t)
			rig.requireHidden(t, "once a hidden issue links what it cites", !tc.visible)
			want := firstSourcePick{"", sourceNone}
			switch {
			case tc.ownBranch:
				want = firstSourcePick{rig.own, sourceBranch}
			case tc.linked:
				want = firstSourcePick{rig.own, sourceExternalLink}
			}
			if got := rig.headCredit(t, unreadRemovalNumber); got != want {
				t.Errorf("attribution chose %+v, want %+v", got, want)
			}
			claimMarkExec(t, rig.pool, `delete from issue_external_links where issue_key = $1 and url = $2`, hiddenIssue, cited)
			rig.drain(t)
			rig.requireHidden(t, "once the link is gone", false)
		})
	}
}
