package delivery

import (
	"context"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func seedAttributionIssues(t *testing.T, ctx context.Context, pool *store.Pool, keys []string, links map[string][]string) {
	t.Helper()
	seedDeliveryProject(t, ctx, pool)
	for _, key := range keys {
		number, err := strconv.Atoi(strings.TrimPrefix(key, "ATTR-"))
		if err != nil {
			t.Fatalf("issue key %q is not ATTR-<n>", key)
		}
		if _, err := pool.Exec(ctx, `
			insert into issues (key, project_key, number, title, status, created_by, rank)
			values ($1, $2, $3, $1, 'todo', '{"kind":"system","id":"test"}', $1)
			on conflict do nothing`, key, deliveryProject, attributionIssueBand+number); err != nil {
			t.Fatalf("seed issue %s: %v", key, err)
		}
		for _, url := range links[key] {
			if _, err := pool.Exec(ctx, `
				insert into issue_external_links (issue_key, url, kind) values ($1, $2, 'github')
				on conflict do nothing`, key, url); err != nil {
				t.Fatalf("seed link %s -> %s: %v", url, key, err)
			}
		}
	}
}

func resolvedKey(t *testing.T, ctx context.Context, pool *store.Pool, facts attributionFacts) (string, attributionSource) {
	t.Helper()
	attributor := NewAttributor()
	facts = withTestFactIDs(facts)
	candidates, err := attributor.resolveAttributionCandidates(ctx, pool, facts.Repo, facts.checkRepo(), facts.URL, attributionInputsFrom(facts))
	if err != nil {
		t.Fatalf("resolve the candidates of %+v: %v", facts, err)
	}
	var picked *attributionCandidate
	if i := firstHeldCandidate(candidates); i >= 0 {
		picked = &candidates[i]
	}
	key, source := attributedTo(facts.Repo, facts.Repo, picked)
	if key == nil {
		return "", source
	}
	return *key, source
}

func TestAttributionIgnoresAnExternalLinkNamingAnotherPullRequest(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedAttributionIssues(t, ctx, pool, []string{"ATTR-103"}, map[string][]string{
		"ATTR-103": {"https://github.com/acme/widgets/pull/1030"},
	})
	key, source := resolvedKey(t, ctx, pool, attributionFacts{
		Repo: "acme/widgets", URL: "https://github.com/acme/widgets/pull/103",
		Body: "Follows https://github.com/acme/widgets/pull/1030.",
	})
	if key != "" {
		t.Fatalf("resolved %q from %q, want no issue: the link names another pull request", key, source)
	}
}

func TestAttributionTakesACitedGitHubIssue(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedAttributionIssues(t, ctx, pool, []string{"ATTR-111", "ATTR-112", "ATTR-113"}, map[string][]string{
		"ATTR-111": {"https://github.com/acme/widgets/issues/77"},
		"ATTR-112": {"https://github.com/acme/other/issues/5"},
		"ATTR-113": {"https://github.com/acme/widgets/issues/88"},
	})
	for _, tc := range []struct {
		name, body, want string
	}{
		{"bare reference in the same repository", "Fixes #77.", "ATTR-111"},
		{"full URL to another repository", "See https://github.com/acme/other/issues/5 for context.", "ATTR-112"},
		{"full URL at the start of the body", "https://github.com/acme/other/issues/5 is the context.", "ATTR-112"},
		{"scheme-less citation at the start of the body", "github.com/acme/other/issues/5 is the context.", "ATTR-112"},
		{"a lookalike host is not github.com", "See https://evilgithub.com/acme/widgets/issues/77 for context.", ""},
		{"a subdomain of github.com is not github.com", "See https://pages.github.com/acme/widgets/issues/77 for context.", ""},
		{"www.github.com is a subdomain too", "See https://www.github.com/acme/widgets/issues/77 for context.", ""},
		{"github.com in another host's path", "See https://example.test/github.com/acme/widgets/issues/77 for context.", "ATTR-111"},
		{"github.com in another host's query", "See https://example.test/r?u=github.com/acme/widgets/issues/77 for context.", "ATTR-111"},
		{"github.com in another host's fragment", "See https://example.test/r#github.com/acme/widgets/issues/77 for context.", "ATTR-111"},
		{"userinfo before github.com", "See https://user@github.com/acme/widgets/issues/77 for context.", "ATTR-111"},
		{"an issue path with no host", "See /acme/widgets/issues/77 for context.", ""},
		{"first linked citation in body order", "Unlinked #12, then #88, then https://github.com/acme/other/issues/5.", "ATTR-113"},
		{"a pull request URL is not an issue", "Reverts https://github.com/acme/widgets/pull/77.", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			key, source := resolvedKey(t, ctx, pool, attributionFacts{
				Repo: "acme/widgets", URL: "https://github.com/acme/widgets/pull/110", Body: tc.body,
			})
			if key != tc.want {
				t.Fatalf("resolved %q from %q, want %q", key, source, tc.want)
			}
			if tc.want != "" && source != sourceGitHubIssueLink {
				t.Fatalf("source = %q, want %q", source, sourceGitHubIssueLink)
			}
		})
	}
}

func TestAttributionFallsBackToCommitMessages(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedAttributionIssues(t, ctx, pool, []string{"ATTR-131", "ATTR-132"}, nil)
	key, source := resolvedKey(t, ctx, pool, attributionFacts{
		Repo: "acme/widgets", URL: "https://github.com/acme/widgets/pull/130",
		CommitMessages: []string{"wip", "refs ATTR-999 and ATTR-132", "closes ATTR-131"},
	})
	if key != "ATTR-132" || source != sourceCommitMessage {
		t.Fatalf("resolved %q from %q, want ATTR-132 from %q", key, source, sourceCommitMessage)
	}
}

func TestAttributionTakesTheSourcesInOrder(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	prURL := "https://github.com/acme/widgets/pull/140"
	seedAttributionIssues(t, ctx, pool, []string{"ATTR-141", "ATTR-142", "ATTR-143", "ATTR-144", "ATTR-145"}, map[string][]string{
		"ATTR-142": {prURL},
		"ATTR-143": {"https://github.com/acme/widgets/issues/143"},
	})
	all := attributionFacts{
		Repo: "acme/widgets", URL: prURL, Title: "feat: ATTR-141", Body: "Fixes #143.",
		HeadRef: "attr-144-branch", CommitMessages: []string{"ATTR-145"},
	}
	steps := []struct {
		drop   func(*attributionFacts)
		want   string
		source attributionSource
	}{
		{func(*attributionFacts) {}, "ATTR-142", sourceExternalLink},
		{func(f *attributionFacts) { f.URL = "https://github.com/acme/widgets/pull/149" }, "ATTR-143", sourceGitHubIssueLink},
		{func(f *attributionFacts) { f.Body = "" }, "ATTR-144", sourceBranch},
		{func(f *attributionFacts) { f.HeadRef = "main" }, "ATTR-141", sourceTitleBody},
		{func(f *attributionFacts) { f.Title = "feat: none" }, "ATTR-145", sourceCommitMessage},
		{func(f *attributionFacts) { f.CommitMessages = nil }, "", sourceNone},
	}
	facts := all
	for _, step := range steps {
		step.drop(&facts)
		key, source := resolvedKey(t, ctx, pool, facts)
		if key != step.want || source != step.source {
			t.Fatalf("with %+v resolved %q from %q, want %q from %q", facts, key, source, step.want, step.source)
		}
	}
}

func TestTwoIssuesLinkingOnePullRequestRankByKeyWhateverOrderTheirLinksWereStoredIn(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	link := func(spelling string, number int) string {
		return "https://github.com/" + spelling + "/pull/" + strconv.Itoa(number)
	}
	seedAttributionIssues(t, ctx, pool, []string{"ATTR-252"}, map[string][]string{"ATTR-252": {link("acme/widgets", 250)}})
	seedAttributionIssues(t, ctx, pool, []string{"ATTR-251"}, map[string][]string{"ATTR-251": {link("Acme/Widgets", 250), link("acme/widgets", 255)}})
	seedAttributionIssues(t, ctx, pool, []string{"ATTR-252"}, map[string][]string{"ATTR-252": {link("Acme/Widgets", 255)}})
	pulls := []PullRequestKey{{Repo: "acme/widgets", Number: 250}, {Repo: "acme/widgets", Number: 255}}
	for _, pull := range pulls {
		url := "https://github.com/acme/widgets/pull/" + strconv.Itoa(pull.Number)
		facts := attributionFacts{Repo: pull.Repo, URL: url, Title: "feat: no key here"}
		key, source := resolvedKey(t, ctx, pool, facts)
		if key != "ATTR-251" || source != sourceExternalLink {
			t.Errorf("#%d resolved %q from %q, want ATTR-251, the lower key of the two linking it, from %q",
				pull.Number, key, source, sourceExternalLink)
		}
		facts = withTestFactIDs(facts)
		candidates, err := NewAttributor().resolveAttributionCandidates(ctx, pool, facts.Repo, facts.checkRepo(), facts.URL, attributionInputsFrom(facts))
		if err != nil {
			t.Fatalf("resolve the candidates of #%d: %v", pull.Number, err)
		}
		var keys []string
		for _, candidate := range candidates {
			keys = append(keys, candidate.key)
		}
		if !slices.Equal(keys, []string{"ATTR-251", "ATTR-252"}) {
			t.Errorf("#%d's candidates read %v, want [ATTR-251 ATTR-252]", pull.Number, keys)
		}
	}
}

func TestAttributionRefusesAKeyDispatchDoesNotHave(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	key, source := resolvedKey(t, ctx, pool, attributionFacts{
		Repo: "acme/widgets", URL: "https://github.com/acme/widgets/pull/150",
		Title: "feat: ATTR-9150", Body: "ATTR-9151, #9152", HeadRef: "attr-9153-x", CommitMessages: []string{"ATTR-9154"},
	})
	if key != "" || source != sourceNone {
		t.Fatalf("resolved %q from %q, want no issue: no source names a stored issue", key, source)
	}
}
