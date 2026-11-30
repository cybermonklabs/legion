package delivery

import (
	"strconv"
	"testing"
)

// A change of an issue's links that leaves a pull request's first naming source naming only an
// issue of another repository decides the row there, as its writer does: the walk stops at that
// source and credits nobody, and the commit messages, which the writer never read since a source
// above them named an issue, could change nothing (attribution.go). So the change stamps the row
// with this rule, as the writer stamps the row of the same text, and does not hand it to the
// reconcile for a read of GitHub that cannot move it.
//
// #61 of acme/app, the repository ACME-1 resolves to, is titled after GDGT-62, an issue of
// acme/gadgets, and ACME-1 links it, so its writer credits ACME-1 by the link and reads no commit
// message. #62, the twin, has the same text and no link: its writer credits nobody, from a
// complete read at this rule. The link to #61 goes, and #61 must end as #62 is.
//
// Catches: a change that gives rule 0 to a row whose stored inputs decide it, because its commit
// messages were not read, though no source below the first naming one is ever consulted.
func TestALinkChangeDecidesARowWhoseFirstNamingSourceHoldsNothing(t *testing.T) {
	fastPageRetries(t)
	pool, ctx := deliveryTestPool(t)
	url := func(number int) string {
		return "https://github.com/" + linkedIssueRepo + "/pull/" + strconv.Itoa(number)
	}
	seedLinkedIssue(t, ctx, pool, url(61))
	foreign := seedGadgetsIssue(t, ctx, pool, 62)

	intake := newIntake(tuningFor(t), nil, pool, nil, newFakeGitHub(t).newTestClient(), nil, nil, unrenamed())
	for _, number := range []int{61, 62} {
		envelope := map[string]string{
			"kind": "pr", "action": "opened", "repo": linkedIssueRepo, "number": strconv.Itoa(number),
			"title": foreign + ": the work", "body": "", "head_ref": "work/rows", "head_repo": linkedIssueRepo,
			"head_sha": strconv.Itoa(number) + "0000000000000000000000000000000000000000"[len(strconv.Itoa(number)):],
			"base_ref": "main", "merged": "false", "url": url(number), "updated_at": "2026-11-29T00:00:00Z",
		}
		if _, err := intake.recordPullRequestHead(ctx, envelope, number); err != nil {
			t.Fatalf("record the head of %s#%d: %v", linkedIssueRepo, number, err)
		}
	}
	twin := readHead(t, ctx, pool, linkedIssueRepo, 62)
	if twin.IssueKey != nil || twin.AttributionSource != string(sourceNone) || twin.attributionRule != AttributionRuleVersion {
		t.Fatalf("the writer leaves #62 = %s from %q under rule %d, want nobody from %q under rule %d: its title names only %s, of another repository",
			creditedTo(twin.IssueKey), twin.AttributionSource, twin.attributionRule, sourceNone, AttributionRuleVersion, foreign)
	}
	if row := readHead(t, ctx, pool, linkedIssueRepo, 61); row.IssueKey == nil || *row.IssueKey != linkedIssue {
		t.Fatalf("#61 while ACME-1 links it = %s from %q, want %s", creditedTo(row.IssueKey), row.AttributionSource, linkedIssue)
	}

	if _, err := pool.Exec(ctx, `delete from issue_external_links where issue_key = $1 and url = $2`, linkedIssue, url(61)); err != nil {
		t.Fatalf("remove the link to #61: %v", err)
	}
	if _, err := unrenamed().LinksChanged(ctx, pool, linkedIssue, []string{url(61)}, nil); err != nil {
		t.Fatalf("judge again the pull request ACME-1 no longer links: %v", err)
	}
	row := readHead(t, ctx, pool, linkedIssueRepo, 61)
	if row.IssueKey != nil || row.AttributionSource != string(sourceNone) || row.attributionRule != AttributionRuleVersion {
		t.Fatalf("#61 after its link went = %s from %q under rule %d, want nobody from %q under rule %d, as the writer leaves its twin #62",
			creditedTo(row.IssueKey), row.AttributionSource, row.attributionRule, sourceNone, AttributionRuleVersion)
	}
}
