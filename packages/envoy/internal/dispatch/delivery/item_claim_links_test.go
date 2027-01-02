package delivery

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

func citingDelivery(t *testing.T, q claimMarkWriter, number int, cited []string) {
	t.Helper()
	claimMarkExec(t, q, `insert into delivery_pull_requests (repo, number, title, url, author, attribution_title_keys, attribution_cited_issues,
			attribution_branch_keys, attribution_commit_keys)
		values ($1, $2, 'Work', $3, 'octocat', '{}', $4, '{}', '{}')`, gadgetsRepo, number, firstSourceURL(number), cited)
}

func TestEveryAddressOfACitedIssueClaimsThePullRequest(t *testing.T) {
	t.Parallel()
	const number, cited = 906, "https://github.com/acme/gadgets/issues/60"
	for name, tc := range map[string]struct {
		link   string
		claims bool
	}{
		"its plain address":                     {cited, true},
		"one of its comments":                   {cited + "#issuecomment-123", true},
		"with a slash at its end":               {cited + "/", true},
		"with the .git of its repository":       {"https://www.github.com/Acme/Gadgets.git/issues/60?a=b", true},
		"control: another issue":                {"https://github.com/acme/gadgets/issues/61", false},
		"control: another repository":           {"https://github.com/acme/gadgets.git.git/issues/60", false},
		"control: a pull request of its number": {"https://github.com/acme/gadgets/pull/60", false},
	} {
		for _, linkedFirst := range []bool{true, false} {
			when := "after the citation"
			if linkedFirst {
				when = "before the citation"
			}
			t.Run(name+" "+when, func(t *testing.T) {
				t.Parallel()
				rig := newItemProtectionRig(t)
				if linkedFirst {
					rig.link(t, hiddenIssue, tc.link)
				}
				citingDelivery(t, rig.pool, number, []string{cited})
				if !linkedFirst {
					rig.link(t, hiddenIssue, tc.link)
				}
				requireClaim := func(when string, want bool) {
					t.Helper()
					rig.settle(t)
					var claims []string
					if err := rig.pool.QueryRow(rig.ctx, `select item_claim_issue_keys from pull_request_items where repo = $1 and number = $2`,
						gadgetsRepo, number).Scan(&claims); err != nil {
						t.Fatal(err)
					}
					if slices.Contains(claims, hiddenIssue) != want {
						t.Errorf("%s, %v claim the pull request; want %s among them: %t", when, claims, hiddenIssue, want)
					}
				}
				requireClaim("with the link", tc.claims)
				claimMarkExec(t, rig.pool, `delete from issue_external_links where issue_key = $1`, hiddenIssue)
				requireClaim("without the link", false)
			})
		}
	}
}

func TestALinkedPullRequestIsHiddenUntilItsWordsAreRead(t *testing.T) {
	t.Parallel()
	const number, cited = 951, "https://github.com/acme/gadgets/issues/60"
	for _, tc := range []struct {
		name, source, link string
		ownBranch, cites   bool
		admitted           bool
	}{
		{name: "its branch names the issue that links it", ownBranch: true, source: "branch", link: firstSourceURL(number) + "/files"},
		{name: "a link alone gives its issue", source: "external_link", link: firstSourceURL(number)},
		{name: "it cites a linked GitHub issue and nothing gives its issue", source: "none", link: cited, cites: true},
		{name: "its branch names an issue, and it cites a linked GitHub issue", ownBranch: true, source: "branch", link: cited, cites: true},
		{name: "it cites a GitHub issue that nobody links", source: "none", cites: true, admitted: true},
		{name: "its branch names an issue that does not link it", ownBranch: true, source: "branch", admitted: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newItemProtectionRig(t)
			claimMarkExec(t, rig.pool, `update issues set repo = 'acme/elsewhere' where key = $1`, hiddenIssue)
			claimMarkExec(t, rig.pool, `delete from project_repository_ids where project = 'HIDE'`)
			branch, issue := "work", &rig.own
			if tc.ownBranch {
				branch = "legion/" + strings.ToLower(rig.own)
			}
			if tc.source == "none" {
				issue = nil
			}
			claimMarkExec(t, rig.pool, `insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, title, url, issue_key, attribution_source)
				values ($1, $2, repeat('9', 40), $3, 'main', 'open', 'Work', $4, $5, $6)`, gadgetsRepo, number, branch, firstSourceURL(number), issue, tc.source)
			if tc.link != "" {
				rig.link(t, rig.own, tc.link)
			}
			if tc.cites {
				citingDelivery(t, rig.pool, number, []string{cited})
			}
			rig.settle(t)
			var wordsUnread, named bool
			if err := rig.pool.QueryRow(rig.ctx, `select item_words_unread, public.pull_request_repository_named_unseen($1, $3)
				from pull_request_items where repo = $1 and number = $2`, gadgetsRepo, number, []string{deliveryProject, "GDGT"}).Scan(&wordsUnread, &named); err != nil {
				t.Fatal(err)
			}
			if named || !wordsUnread {
				t.Fatalf("a hidden project names the repository: %t, and the words are unread: %t; the case needs false and true", named, wordsUnread)
			}
			if admitted, projects := rig.admits(t, rig.outsider, number); admitted != tc.admitted {
				t.Errorf("a reader who misses a project is admitted: %t, by %v; want %t", admitted, projects, tc.admitted)
			}
			if admitted, _ := rig.admits(t, rig.everyone, number); !admitted {
				t.Error("a reader of every project is not admitted")
			}
		})
	}
}

func TestOneGroupOfMovesHoldsThePullRequestsOfManyRepositories(t *testing.T) {
	t.Parallel()
	var judged []storedJudgement
	for index := range attributionMovesTogether + 5 {
		repo := "acme/r" + string(rune('a'+index))
		judged = append(judged, storedJudgement{repo: repo, number: 1, write: writeMoveHead}, storedJudgement{repo: strings.ToUpper(repo), number: 1})
	}
	together := movesTogether(judged)
	if len(together) != 2*attributionMovesTogether {
		t.Fatalf("one transaction takes %d of the %d rows, want the two rows of each of %d pull requests", len(together), len(judged), attributionMovesTogether)
	}
	for index, row := range together {
		if other := together[index^1]; !strings.EqualFold(row.repo, other.repo) {
			t.Errorf("%s is taken beside %s, want the rows of one pull request together", row.repo, other.repo)
		}
	}
}

func TestAPassThatMayLockFewIssuesKeepsTheRowsOfAPullRequestTogether(t *testing.T) {
	t.Parallel()
	off := func(repo string, number int, issue string) storedJudgement {
		return storedJudgement{repo: repo, number: number, issue: &issue, write: writeMoveUnheaded}
	}
	judged := []storedJudgement{off("acme/a", 1, "A-1"), off("acme/a", 2, "A-2"), off("Acme/A", 1, "A-3"), off("acme/a", 3, "A-1")}
	for most, want := range map[int][]string{
		1: {"acme/a#1", "Acme/A#1"},
		2: {"acme/a#1", "acme/a#2", "Acme/A#1"},
		3: {"acme/a#1", "acme/a#2", "Acme/A#1", "acme/a#3"},
	} {
		var kept []string
		for _, j := range pullRequestsUpToLocks(judged, most) {
			kept = append(kept, fmt.Sprintf("%s#%d", j.repo, j.number))
		}
		if !slices.Equal(kept, want) {
			t.Errorf("a pass that may lock %d issues keeps %v, want %v", most, kept, want)
		}
	}
}
