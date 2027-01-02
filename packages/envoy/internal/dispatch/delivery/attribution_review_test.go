package delivery

import (
	"testing"
)

func TestAttributionMatchesGitHubURLsWhateverTheirCase(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedAttributionIssues(t, ctx, pool, []string{"ATTR-201", "ATTR-202"}, map[string][]string{
		"ATTR-201": {"https://github.com/acme/widgets/pull/201"},
		"ATTR-202": {"https://github.com/acme/widgets/issues/277"},
	})

	key, source := resolvedKey(t, ctx, pool, attributionFacts{
		Repo: "Acme/Widgets", URL: "https://github.com/Acme/Widgets/pull/201",
	})
	if key != "ATTR-201" || source != sourceExternalLink {
		t.Fatalf("a mixed-case pull request URL = %q (%s), want ATTR-201 from its external link", key, source)
	}
	key, source = resolvedKey(t, ctx, pool, attributionFacts{
		Repo: "Acme/Widgets", URL: "https://github.com/Acme/Widgets/pull/202", Body: "Closes #277",
	})
	if key != "ATTR-202" || source != sourceGitHubIssueLink {
		t.Fatalf("a bare #277 in a mixed-case repository = %q (%s), want ATTR-202 from the cited issue's link", key, source)
	}
}

func TestAPullRequestTitledAfterTwoOfItsOwnIssuesTakesTheFirst(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedAttributionIssues(t, ctx, pool, []string{"ATTR-221", "ATTR-222"}, nil)

	key, source := resolvedKey(t, ctx, pool, attributionFacts{
		Repo: "acme/widgets", URL: "https://github.com/acme/widgets/pull/221",
		Title: "ATTR-221 and ATTR-222, both of this repository",
	})
	if key != "ATTR-221" || source != sourceTitleBody {
		t.Fatalf("a title naming two issues of acme/widgets = %q from %q, want ATTR-221, the first of them, from %q", key, source, sourceTitleBody)
	}
}
