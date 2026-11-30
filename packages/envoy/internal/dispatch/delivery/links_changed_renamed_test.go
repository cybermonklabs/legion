package delivery

import (
	"fmt"
	"testing"
)

// A change of an issue's links finds a pull request whose row the build before this one wrote
// during a roll, under the name its repository was renamed away from: the link a person adds
// names the pull request under the repository's new name, and the read of the rows the change
// names takes every spelling of that URL (refs.Renames.URLSpellings), as the attribution's link
// sources compare it. The pull request is the issue's once the link holds it. A pull request of
// another number, stored under the old name too, is no row the link names.
func TestALinkChangeFindsARowStoredUnderTheRepositorysOldName(t *testing.T) {
	pool, ctx := deliveryTestPool(t)
	issue := seedGadgetsIssue(t, ctx, pool, 32)
	seedRenamedGadgets(t, ctx, pool)
	for _, number := range []int{40, 41} {
		if _, err := pool.Exec(ctx, `
			insert into pull_request_heads (repo, number, head_sha, state, url, attribution_source,
				attribution_rule, attribution_title_keys, attribution_cited_issues,
				attribution_branch_keys, attribution_commit_keys, head_in_repo,
				attribution_body_trailer_keys, attribution_commit_trailer_keys)
			values ($1, $2, $3, 'merged', $4, 'none', $5, '{}', '{}', '{}', '{}', true, '{}', '{}')
		`, gadgetsOldRepo, number, fmt.Sprintf("%040d", number),
			fmt.Sprintf("https://github.com/%s/pull/%d", gadgetsOldRepo, number), AttributionRuleVersion); err != nil {
			t.Fatalf("store %s#%d under the old name: %v", gadgetsOldRepo, number, err)
		}
	}
	linked := fmt.Sprintf("https://github.com/%s/pull/40", gadgetsRepo)
	if _, err := pool.Exec(ctx, `insert into issue_external_links (issue_key, url, kind) values ($1, $2, 'url')`,
		issue, linked); err != nil {
		t.Fatalf("link %s to %s: %v", linked, issue, err)
	}

	changed, err := NewAttributor(renamesOf(t, ctx, pool)).LinksChanged(ctx, pool, issue, []string{linked}, []string{linked})
	if err != nil {
		t.Fatalf("judge again the pull requests whose links of %s changed: %v", issue, err)
	}
	if len(changed) != 1 || changed[0].Number != 40 || changed[0].To == nil || *changed[0].To != issue {
		t.Fatalf("the link change of %s judged %+v, want #40 alone, to %s: its row is stored under %s, the name the link's %s was renamed away from",
			issue, changed, issue, gadgetsOldRepo, gadgetsRepo)
	}
	for number, want := range map[int]string{40: issue, 41: ""} {
		var held *string
		if err := pool.QueryRow(ctx, `select issue_key from pull_request_heads where repo = $1 and number = $2`,
			gadgetsOldRepo, number).Scan(&held); err != nil {
			t.Fatalf("read the issue of #%d: %v", number, err)
		}
		if got := deref(held); got != want {
			t.Errorf("#%d is %q's after the link change, want %q", number, got, want)
		}
	}
}

// A GitHub-issue link a person resends under its repository's new name removes no link. The issue
// stores its link under the name the repository was renamed away from, as the build before this
// one wrote it during a roll, or as the issue PATCH read it before the boot's pass rewrote it; the
// PATCH stores the resent link under the new name (refs.Renames.CanonicalURL), so the change's
// URLs are both spellings and the links after it the new one. The old spelling is a link the
// links after it hold under the pair's other name, as every other read of the change compares a
// link, so the change names no row and judges none. #36 is GDGT-33's by a citation of that GitHub
// issue and stores no citations, so the change would take it from the issue had the link gone,
// which the link's removal after the resend shows.
//
// Catches: a removed GitHub-issue link found by an exact compare of the URL with the links after
// the change, which makes the PATCH judge #36 again and take it from the issue though no link
// went.
func TestAGitHubIssueLinkResentUnderTheNewNameRemovesNoLink(t *testing.T) {
	pool, ctx := deliveryTestPool(t)
	issue := seedGadgetsIssue(t, ctx, pool, 33)
	seedRenamedGadgets(t, ctx, pool)
	oldLink := fmt.Sprintf("https://github.com/%s/issues/71", gadgetsOldRepo)
	newLink := fmt.Sprintf("https://github.com/%s/issues/71", gadgetsRepo)
	if _, err := pool.Exec(ctx, `insert into issue_external_links (issue_key, url, kind) values ($1, $2, 'url')`,
		issue, oldLink); err != nil {
		t.Fatalf("link %s to %s: %v", oldLink, issue, err)
	}
	if _, err := pool.Exec(ctx, `
		insert into pull_request_heads (repo, number, head_sha, state, url, issue_key,
			attribution_source, attribution_rule)
		values ($1, 36, $2, 'merged', $3, $4, $5, $6)
	`, gadgetsRepo, fmt.Sprintf("%040d", 36), fmt.Sprintf("https://github.com/%s/pull/36", gadgetsRepo),
		issue, string(sourceGitHubIssueLink), AttributionRuleVersion); err != nil {
		t.Fatalf("store %s#36, %s's by a citation, with no stored citations: %v", gadgetsRepo, issue, err)
	}
	attributor := NewAttributor(renamesOf(t, ctx, pool))
	// change is the PATCH's work on a change of the links from before to after: its read phase's
	// question, the write of the links, and its write phase's judgement.
	change := func(urls, after []string) (bool, []HeadOfChangedLink) {
		t.Helper()
		gate, err := attributor.LinksChangeNamesRows(ctx, pool, issue, urls, after)
		if err != nil {
			t.Fatalf("read whether the links of %s name a stored pull request: %v", issue, err)
		}
		if _, err := pool.Exec(ctx, `delete from issue_external_links where issue_key = $1`, issue); err != nil {
			t.Fatalf("delete the links of %s: %v", issue, err)
		}
		for _, link := range after {
			if _, err := pool.Exec(ctx, `insert into issue_external_links (issue_key, url, kind) values ($1, $2, 'url')`,
				issue, link); err != nil {
				t.Fatalf("link %s to %s: %v", link, issue, err)
			}
		}
		judged, err := attributor.LinksChanged(ctx, pool, issue, urls, after)
		if err != nil {
			t.Fatalf("judge again the pull requests whose links of %s changed: %v", issue, err)
		}
		return gate, judged
	}

	if gate, judged := change([]string{newLink, oldLink}, []string{newLink}); gate || len(judged) != 0 {
		t.Fatalf("resending %s as %s: gate=%v judged=%+v, want gate=false and nothing judged: the link is the one the issue held, under the repository's new name",
			oldLink, newLink, gate, judged)
	}
	if row := readHead(t, ctx, pool, gadgetsRepo, 36); deref(row.IssueKey) != issue || row.AttributionSource != string(sourceGitHubIssueLink) {
		t.Fatalf("#36 is %q's by %s after the resend, want %s's by %s", deref(row.IssueKey), row.AttributionSource, issue, sourceGitHubIssueLink)
	}

	gate, judged := change([]string{newLink}, nil)
	if !gate || len(judged) != 1 || judged[0].Number != 36 || judged[0].To != nil {
		t.Fatalf("removing %s: gate=%v judged=%+v, want gate=true and #36 alone, to nobody: the issue held it by a citation whose link went",
			newLink, gate, judged)
	}
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}
