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
		{"unheld first candidate", issues.other + " mentioned in the title, but " + issues.other + " is not an issue of acme/gadgets",
			attributionFacts{Title: issues.other}, "acme/gadgets"},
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
