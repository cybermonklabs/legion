package delivery

import (
	"strings"
	"testing"
)

// TestAttributionRuleNamesTheDecidingInput holds each rank to its actual input, including the
// selected candidate's citation ordinal and the first matching trailer below a commit's subject.
func TestAttributionRuleNamesTheDecidingInput(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	issues := seedFirstSourceIssues(t, ctx, pool)
	const linked = "https://github.com/acme/gadgets/pull/1900"
	const cited = "https://github.com/acme/gadgets/issues/20"
	for _, url := range []string{linked, cited} {
		if _, err := pool.Exec(ctx, `insert into issue_external_links (issue_key, url, kind) values ($1, $2, 'github')`, issues.own, url); err != nil {
			t.Fatalf("link %s: %v", url, err)
		}
	}
	longLine := "Dispatch: " + issues.own + " " + strings.Repeat("é", 150)
	for _, tc := range []struct {
		name, reason string
		facts        attributionFacts
		headRepo     string
	}{
		{"external link", "the external link " + linked + " on " + issues.own,
			attributionFacts{URL: linked}, "acme/gadgets"},
		{"second citation", "the body cites " + cited + ", which " + issues.own + " links",
			attributionFacts{Body: "See #10 and #20."}, "acme/gadgets"},
		{"branch case", "the head branch legion/gdgt-48",
			attributionFacts{HeadRef: "legion/gdgt-48"}, "acme/gadgets"},
		{"actual long body trailer", `the body's trailer "` + longLine + `"`,
			attributionFacts{Body: " \t" + longLine + "\t \nDispatch: " + issues.own}, "acme/gadgets"},
		{"CRLF body trailer", `the body's trailer "Dispatch: ` + issues.own + `"`,
			attributionFacts{Body: "Some text\r\nDispatch: " + issues.own + "\r\nmore\r\n"}, "acme/gadgets"},
		{"first commit trailer below subject", `the trailer "dIsPaTcH: ` + issues.own + `" of commit 2 of 3`,
			attributionFacts{CommitMessages: []string{"dispatch: " + issues.own, "Work\n\n\tdIsPaTcH: " + issues.own + " \t", "More\nDispatch: " + issues.own}}, "acme/gadgets"},
		{"CRLF commit trailer", `the trailer "Dispatch: ` + issues.own + `" of commit 1 of 1`,
			attributionFacts{CommitMessages: []string{"Work\r\n\r\nDispatch: " + issues.own + "\r\n"}}, "acme/gadgets"},
		{"title mention", issues.own + " mentioned in the title",
			attributionFacts{Title: issues.own, Body: issues.own}, "acme/gadgets"},
		{"body mention not title substring", issues.own + " mentioned in the body",
			attributionFacts{Title: issues.own + "0", Body: issues.own}, "acme/gadgets"},
		{"commit mention", issues.own + " mentioned in commit 2 of 3",
			attributionFacts{CommitMessages: []string{"No key", "dispatch: " + issues.own, issues.own}}, "acme/gadgets"},
		{"unheld first candidate", `the body's trailer "Dispatch: ` + issues.other + `", but ` + issues.other + " is not an issue of acme/gadgets",
			attributionFacts{Body: "Dispatch: " + issues.other}, "acme/gadgets"},
		{"mention of another repository's issue", noAttributionReason, attributionFacts{Title: issues.other}, "acme/gadgets"},
		{"no candidate", noAttributionReason, attributionFacts{}, "acme/gadgets"},
		{"fork", "the head branch is in acme/fork, not acme/gadgets",
			attributionFacts{Title: issues.own}, "acme/fork"},
		{"fork without candidate", "the head branch is in acme/fork, not acme/gadgets", attributionFacts{}, "acme/fork"},
		{"missing head repository", "the head branch names no repository", attributionFacts{Title: issues.own}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			facts := tc.facts
			facts.Repo = "acme/gadgets"
			got, err := NewAttributor().headAttribution(ctx, silentLog, pool, facts, tc.headRepo)
			if err != nil {
				t.Fatalf("attribute the head: %v", err)
			}
			if got.reason != tc.reason {
				t.Errorf("reason = %q, want %q", got.reason, tc.reason)
			}
		})
	}
}

// TestEveryRankStatesItsDecidingInputFromTheTextsAndFromTheKeys: decidingInput is the one switch
// over the seven ranks both judges share. Every rank states its input from a read of the pull
// request's texts (a head write) and from the keys alone (the walk of the stored rows), and none
// panics: a rank in this table whose case decidingInput lacks panics here, not in the walk.
func TestEveryRankStatesItsDecidingInputFromTheTextsAndFromTheKeys(t *testing.T) {
	t.Parallel()
	const (
		url   = "https://github.com/acme/gadgets/pull/7"
		ref   = "legion/gdgt-48"
		cited = "https://github.com/acme/gadgets/issues/77"
	)
	texts := &attributionFacts{
		Repo: "acme/gadgets", URL: url, HeadRef: ref,
		Title: "feat: the work for GDGT-48", Body: "Works on it.\n\nDispatch: GDGT-48",
		CommitMessages: []string{"First step", "Second step for GDGT-48\n\nDispatch: GDGT-48"},
	}
	for _, tc := range []struct {
		rank        int
		n           int
		read, keyed string
	}{
		{rankExternalLink, 1, "the external link " + url + " on GDGT-48", "the external link " + url + " on GDGT-48"},
		{rankCitedIssue, 1, "the body cites " + cited + ", which GDGT-48 links", "the body cites " + cited + ", which GDGT-48 links"},
		{rankBranch, 1, "the head branch " + ref, "the head branch " + ref},
		{rankSingleTitle, 1, "GDGT-48 mentioned in the title", "GDGT-48 mentioned in the title"},
		{rankBodyTrailer, 1, `the body's trailer "Dispatch: GDGT-48"`, "a Dispatch: trailer of the body names GDGT-48"},
		{rankCommitTrailer, 1, `the trailer "Dispatch: GDGT-48" of commit 2 of 2`, "a Dispatch: trailer of a commit names GDGT-48"},
		{rankTitleBodyMention, 1, "GDGT-48 mentioned in the title", "GDGT-48 mentioned in the title or the body"},
		{rankCommitMention, 1, "GDGT-48 mentioned in commit 2 of 2", "GDGT-48 mentioned in a commit message"},
	} {
		candidate := attributionCandidate{key: "GDGT-48", rank: tc.rank, n: tc.n}
		if got := candidate.decidingInput(url, ref, []string{cited}, texts); got != tc.read {
			t.Errorf("rank %d from the texts = %q, want %q", tc.rank, got, tc.read)
		}
		if got := candidate.decidingInput(url, ref, []string{cited}, nil); got != tc.keyed {
			t.Errorf("rank %d from the keys = %q, want %q", tc.rank, got, tc.keyed)
		}
	}
	// A stored row whose head row names no branch still names its key.
	if got := (attributionCandidate{key: "GDGT-48", rank: rankBranch}).decidingInput(url, "", nil, nil); got != "the head branch names GDGT-48" {
		t.Errorf("a branch with no head row = %q", got)
	}
}

// TestTheVerdictHoldsAForksHeadToNobodyAndSaysWhy: attributedTo and attributionReasonOf are the
// verdict both judges give. A head in another repository, and a deleted fork's head (an empty
// string, which Dispatch stores where GitHub names no head repository), credit nobody with the
// source none whatever is picked; a head in the pull request's own repository, in whatever case
// GitHub spells it, takes the picked candidate.
func TestTheVerdictHoldsAForksHeadToNobodyAndSaysWhy(t *testing.T) {
	t.Parallel()
	picked := &attributionCandidate{key: "GDGT-48", source: sourceBranch, rank: rankBranch, n: 1, held: true}
	describe := func(candidate attributionCandidate) string { return candidate.key + " named" }
	const own = "Acme/Gadgets"
	for _, tc := range []struct {
		name     string
		headRepo string
		issue    string
		source   attributionSource
		reason   string
	}{
		{"the pull request's own repository, in another case", own, "GDGT-48", sourceBranch, "GDGT-48 named"},
		{"a fork", "someone/gadgets", "", sourceNone, "the head branch is in someone/gadgets, not acme/gadgets"},
		{"a deleted fork", "", "", sourceNone, "the head branch names no repository"},
	} {
		issue, source := attributedTo("acme/gadgets", tc.headRepo, picked)
		reason := attributionReasonOf("acme/gadgets", tc.headRepo, picked, picked, describe)
		if creditedTo(issue) != tc.issue || source != tc.source || reason != tc.reason {
			t.Errorf("%s: %q from %q because %q, want %q from %q because %q", tc.name, creditedTo(issue), source, reason, tc.issue, tc.source, tc.reason)
		}
	}
	passed := &attributionCandidate{key: "HEAD-9", rank: rankTitleBodyMention, n: 1}
	if got := attributionReasonOf("acme/gadgets", own, nil, passed, describe); got != "HEAD-9 named, but HEAD-9 is not an issue of acme/gadgets" {
		t.Errorf("no held candidate = %q", got)
	}
	if got := attributionReasonOf("acme/gadgets", own, nil, nil, describe); got != noAttributionReason {
		t.Errorf("no candidate = %q", got)
	}
}
