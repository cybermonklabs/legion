package delivery

import (
	"context"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/delivery/citebody"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/githubtest"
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
	candidates, err := attributor.resolveAttributionCandidates(ctx, pool, facts.Repo, facts.URL, attributionInputsFrom(facts))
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

func storedIssueKey(t *testing.T, ctx context.Context, pool *store.Pool, repo string, number int) string {
	t.Helper()
	var issue *string
	if err := pool.QueryRow(ctx,
		`select issue_key from delivery_pull_requests where repo = $1 and number = $2`, repo, number).Scan(&issue); err != nil {
		t.Fatalf("read the stored pull request %s#%d: %v", repo, number, err)
	}
	if issue == nil {
		return "none"
	}
	return *issue
}

func ownHead(repo string, inputs AttributionInputs) *AttributionInputs {
	inputs.HeadRepo = &repo
	return &inputs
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

func TestCitedIssuesCreditsTheURLsOwnPath(t *testing.T) {
	t.Parallel()
	const cited = "https://github.com/acme/widgets/issues/7"
	const citedAB = "https://github.com/a/b/issues/7"
	const citedCD = "https://github.com/c/d/issues/9"
	const cited12 = "https://github.com/acme/widgets/issues/12"
	for _, row := range []struct {
		name string
		body string
		want []string
	}{
		{"a blob URL deep in a repository", "See https://github.com/acme/widgets/blob/main/docs/issues/12 here.", nil},
		{"a tree URL", "See https://github.com/acme/widgets/tree/fix/issues/123 here.", nil},
		{"a wiki URL", "See https://github.com/acme/widgets/wiki/issues/3 here.", nil},
		{"an issue path repeated inside a longer path", "See https://github.com/acme/widgets/issues/7/x/y/issues/8 here.", []string{cited}},
		{"in parentheses", "See (github.com/acme/widgets/issues/7) here.", []string{cited}},
		{"in backticks", "See `github.com/acme/widgets/issues/7` here.", []string{cited}},
		{"in a Markdown link", "See [the issue](github.com/acme/widgets/issues/7) here.", []string{cited}},
		{"between bold markers", "See **github.com/acme/widgets/issues/7** here.", []string{cited}},
		{"after a non-breaking space", "See\u00a0github.com/acme/widgets/issues/7 here.", []string{cited}},
		{"after a line separator", "See\u2028github.com/acme/widgets/issues/7 here.", []string{cited}},
		{"in text with no spaces at all", "参照github.com/acme/widgets/issues/7です", []string{cited}},
		{"after a key and a colon", "Refs:github.com/acme/widgets/issues/7", []string{cited}},
		{"two citations joined by a comma", "github.com/a/b/issues/7,github.com/c/d/issues/9", []string{citedAB, citedCD}},
		{"two citations joined by a semicolon", "github.com/a/b/issues/7;github.com/c/d/issues/9", []string{citedAB, citedCD}},
		{"two citations joined by an ampersand", "github.com/a/b/issues/7&github.com/c/d/issues/9", []string{citedAB, citedCD}},
		{"two citations joined by a plus", "github.com/a/b/issues/7+github.com/c/d/issues/9", []string{citedAB, citedCD}},
		{"a schemed citation before a bare one", "https://github.com/a/b/issues/7,github.com/c/d/issues/9", []string{citedAB, citedCD}},
		{"two citations each in parentheses", "(github.com/a/b/issues/7)(github.com/c/d/issues/9)", []string{citedAB, citedCD}},
		{"after a bare reference and a comma", "#12,github.com/acme/widgets/issues/7", []string{cited12, cited}},
		{"after a bare reference and a colon", "#12:github.com/acme/widgets/issues/7", []string{cited12, cited}},
		{"after a bracketed bare reference", "Fixes (#12)github.com/acme/widgets/issues/7", []string{cited12, cited}},
		{"in a Markdown link whose text names the issue", "See [acme/widgets#7](github.com/acme/widgets/issues/7)", []string{cited}},
		{"in a Markdown link whose text is a bare reference", "See [#7](github.com/acme/widgets/issues/7)", []string{cited}},
		{"after bold markers and a colon", "**#7**:github.com/acme/widgets/issues/7", []string{cited}},
		{"after a word of prose carrying a slash", "Related issues/PRs:github.com/acme/widgets/issues/7", []string{cited}},
		{"a scheme-relative URL in parentheses", "(//github.com/acme/widgets/issues/7)", []string{cited}},
		{"a scheme-relative URL in brackets", "[//github.com/acme/widgets/issues/7]", []string{cited}},
		{"inside another host's query", "See https://example.test/r?u=github.com/acme/widgets/issues/7 here.", []string{cited}},
		{"inside another host's fragment", "See https://example.test/r#github.com/acme/widgets/issues/7 here.", []string{cited}},
		{"inside another host's path behind a tilde", "See https://example.test/~github.com/acme/widgets/issues/7 here.", []string{cited}},
		{"inside another host's path behind a bracket", "See https://example.test/(github.com/acme/widgets/issues/7) here.", []string{cited}},
		{"userinfo carrying another host's name", "See https://example.test/x@github.com/acme/widgets/issues/7 here.", []string{cited}},
		{"a port no URL may carry", "See https://github.com:99999/acme/widgets/issues/7 here.", []string{cited}},
		{"digits where a port should be", "See https://github.com:443443443/acme/widgets/issues/7 here.", []string{cited}},
		{"more digits than a host name is long", "See https://github.com:" + strings.Repeat("4", 300) + "/acme/widgets/issues/7 here.", nil},
		{"a citation after a long run of bytes no host holds", strings.Repeat("~", 2100) + "github.com/acme/widgets/issues/7", []string{cited}},
		{"a host-byte run longer than a host name", strings.Repeat("a", 300) + ".github.com/acme/widgets/issues/7", nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			if got := citedIssues("acme/widgets", citebody.New(row.body, nil)); !slices.Equal(got, row.want) {
				t.Errorf("citedIssues(%q) = %v, want %v", row.body, got, row.want)
			}
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestCitedIssuesCostsNoMoreThanTheBodyIsLong(t *testing.T) {
	t.Parallel()
	const cited = "https://github.com/acme/widgets/issues/7"
	body := citationBigBody()
	reading := citationBigBodyReading()
	got, reads := reading.urls, reading.reads
	t.Logf("a body of %d bytes: %+v", len(body), reads)
	for _, problem := range holdToTheReader("a body of "+strconv.Itoa(len(body))+" bytes", body, reads) {
		t.Error(problem)
	}
	if !slices.Equal(got, []string{cited}) {
		t.Fatalf("a body of %d bytes cites %v, want %s and nothing else", len(body), got, cited)
	}
	whole := "https://github.com/acme/widgets/issues/7" + strings.Repeat("x", 4096)
	if got := citedIssues("acme/widgets", citebody.New(whole, nil)); len(got) != 0 {
		t.Fatalf("a path running past the issue number cites %v, want nothing", got)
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
	merged := time.Date(2024, 1, 1, 1, 0, 0, 0, time.UTC)
	pulls := []PullRequestKey{{Repo: "acme/widgets", Number: 250}, {Repo: "acme/widgets", Number: 255}}
	for _, pull := range pulls {
		url := "https://github.com/acme/widgets/pull/" + strconv.Itoa(pull.Number)
		key, source := resolvedKey(t, ctx, pool, attributionFacts{Repo: pull.Repo, URL: url, Title: "feat: no key here"})
		if key != "ATTR-251" || source != sourceExternalLink {
			t.Errorf("#%d resolved %q from %q, want ATTR-251, the lower key of the two linking it, from %q",
				pull.Number, key, source, sourceExternalLink)
		}
		if err := UpsertPullRequest(ctx, pool, DeliveryPullRequest{
			Repo: pull.Repo, Number: pull.Number, Title: "feat: no key here", URL: url,
			Author: "octocat", CreatedAt: &merged, MergedAt: &merged, Attribution: ownHead(pull.Repo, AttributionInputs{}),
		}); err != nil {
			t.Fatalf("seed #%d: %v", pull.Number, err)
		}
	}
	if _, err := NewAttributor().AttributePullRequests(ctx, pool, nil, AttributionResolveBatch); err != nil {
		t.Fatalf("attribute the stored rows: %v", err)
	}
	resolved, err := NewAttributor().ResolvedCandidates(ctx, pool, pulls)
	if err != nil {
		t.Fatalf("read the stored rows' candidates: %v", err)
	}
	for _, pull := range pulls {
		if stored := storedIssueKey(t, ctx, pool, pull.Repo, pull.Number); stored != "ATTR-251" {
			t.Errorf("#%d is stored crediting %s, want ATTR-251", pull.Number, stored)
		}
		var keys []string
		for _, candidate := range resolved[pull] {
			keys = append(keys, candidate.Key)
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

func TestReconcileBackfillsAttributionInputsOnce(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	seedAttributionIssues(t, ctx, pool, []string{"ATTR-161"}, nil)
	merged := time.Date(2024, 1, 1, 1, 0, 0, 0, time.UTC)
	for _, number := range []int{160, 162} {
		if _, err := pool.Exec(ctx, `
			insert into delivery_pull_requests (repo, number, title, url, author, created_at, merged_at, partial)
			values ('acme/widgets', $1, 'feat: history', $2, 'octocat', $3, $3, false)`,
			number, "https://github.com/acme/widgets/pull/"+strconv.Itoa(number), merged); err != nil {
			t.Fatalf("seed stored row #%d: %v", number, err)
		}
	}
	if _, err := pool.Exec(ctx, `
		update delivery_pull_requests
		set attribution_title_keys = '{}', attribution_cited_issues = '{}', attribution_branch_keys = '{}', attribution_commit_keys = '{}',
			attribution_body_trailer_keys = '{}', attribution_commit_trailer_keys = '{}',
			attribution_head_repo = 'acme/widgets', attribution_title_only_keys = '{}',
			attribution_whole_read_at = clock_timestamp()
		where number = 162`); err != nil {
		t.Fatalf("store #162's inputs: %v", err)
	}

	var fetches160, commits160, firstCommit160, fetches162 atomic.Int32
	fake := newFakeGitHub(t)
	fake.handle("POST /graphql", func(w http.ResponseWriter, r *http.Request) {
		mustEncode(t, w, searchResponseJSON(0, nil, false, ""))
	})
	fake.handle("GET /repos/acme/widgets/pulls/160", func(w http.ResponseWriter, r *http.Request) {
		fetches160.Add(1)
		mustEncode(t, w, map[string]any{
			"number": 160, "title": "feat: history", "html_url": "https://github.com/acme/widgets/pull/160",
			"user": map[string]any{"login": "octocat"}, "labels": []any{map[string]any{"name": "non-task"}},
			"created_at": "2024-01-01T00:00:00Z", "merged_at": "2024-01-01T01:00:00Z",
			"merge_commit_sha": "abc", "additions": 1, "deletions": 1, "body": "",
			"head": map[string]any{"ref": "fix/attr-161-history", "repo": map[string]any{"full_name": "acme/widgets"}},
		})
	})
	fake.handle("GET /repos/acme/widgets/pulls/160/commits", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("per_page") == "1" {
			firstCommit160.Add(1)
		} else {
			commits160.Add(1)
		}
		mustEncode(t, w, []any{
			map[string]any{"commit": map[string]any{"message": "feat: history\n\nOmp-Session: ses-160", "author": map[string]any{"date": "2024-01-01T00:00:00Z"}}},
		})
	})
	fake.handle("GET /repos/acme/widgets/pulls/162", func(w http.ResponseWriter, r *http.Request) {
		fetches162.Add(1)
		w.WriteHeader(http.StatusNotFound)
	})
	noRuns(t, fake)

	reconcile := NewReconcile(pool, fake.newTestClient(), events.NewBroker(), NewAttributor())
	reconcile.runOnce(ctx)
	reconcile.runOnce(ctx)

	pr, err := ScanPullRequest(pool.QueryRow(ctx, `select `+PullRequestColumns+` from delivery_pull_requests where number = 160`))
	if err != nil {
		t.Fatalf("read #160: %v", err)
	}
	if pr.IssueKey == nil || *pr.IssueKey != "ATTR-161" || pr.Attribution == nil || len(pr.Attribution.BranchKeys) != 1 {
		t.Fatalf("#160 issue = %v, inputs = %+v; want ATTR-161 from its stored head branch keys", pr.IssueKey, pr.Attribution)
	}
	if len(pr.Sessions) != 1 || pr.Sessions[0] != "ses-160" {
		t.Fatalf("#160 sessions = %v, want the trailer its commits name", pr.Sessions)
	}
	if pull, commits, first := fetches160.Load(), commits160.Load(), firstCommit160.Load(); pull != 1 || commits != 1 || first != 0 {
		t.Fatalf("#160 over two passes: %d pull reads, %d commits pages, %d first-commit reads; want 1, 1, 0", pull, commits, first)
	}
	if n := fetches162.Load(); n != 0 {
		t.Fatalf("#162, whose inputs are stored, was fetched %d times; want 0", n)
	}
}

func TestCompletingAPullRequestWhoseCommitsFailLeavesItPartial(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		// long serves a merged pull request of 300 commits whose comparison counts 299 while it
		// fails, in place of a commit list GitHub answers 500.
		long bool
	}{
		{name: "a 500"},
		{name: "a comparison that counts otherwise", long: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			seedDeliverySettings(t, ctx, pool)
			seedAttributionIssues(t, ctx, pool, []string{"ATTR-181"}, nil)
			merged := time.Date(2024, 1, 1, 1, 0, 0, 0, time.UTC)
			if err := UpsertPullRequest(ctx, pool, DeliveryPullRequest{
				Repo: "acme/widgets", Number: 180, Title: "feat: commits fail once", URL: "https://github.com/acme/widgets/pull/180",
				Author: "octocat", CreatedAt: &merged, Partial: true,
			}); err != nil {
				t.Fatalf("seed partial #180: %v", err)
			}

			var commitsFailing atomic.Bool
			commitsFailing.Store(true)
			fake := newFakeGitHub(t)
			fake.handle("POST /graphql", func(w http.ResponseWriter, r *http.Request) {
				mustEncode(t, w, searchResponseJSON(0, nil, false, ""))
			})
			if row.long {
				// The issue is named in a commit older than the newest 250, which only the whole
				// history holds.
				history := historyOfLength(180, 300, func(i int) string {
					if i == 10 {
						return "fix ATTR-181: commits"
					}
					return "step " + strconv.Itoa(i)
				})
				serveHistory(t, fake, &servedHistory{repo: "acme/widgets", number: 180, merged: true, base: strings.Repeat("0", 40),
					title: "feat: commits fail once", branch: "feature", history: history,
					fail: func(w http.ResponseWriter, r *http.Request, what string, _ int) bool {
						if !commitsFailing.Load() || what != "compare" {
							return false
						}
						githubtest.LinkNextPage(w, r, 2)
						mustEncode(t, w, map[string]any{"status": "ahead", "total_commits": 299, "commits": commitsJSON(history[:250])})
						return true
					}})
			} else {
				fake.handle("GET /repos/acme/widgets/pulls/180", func(w http.ResponseWriter, r *http.Request) {
					mustEncode(t, w, map[string]any{
						"number": 180, "title": "feat: commits fail once", "html_url": "https://github.com/acme/widgets/pull/180",
						"user": map[string]any{"login": "octocat"}, "labels": []any{},
						"created_at": "2024-01-01T00:00:00Z", "merged_at": "2024-01-01T01:00:00Z",
						"merge_commit_sha": "abc", "additions": 1, "deletions": 1, "body": "",
						"head": map[string]any{"ref": "feature", "repo": map[string]any{"full_name": "acme/widgets"}},
					})
				})
				fake.handle("GET /repos/acme/widgets/pulls/180/commits", func(w http.ResponseWriter, r *http.Request) {
					if r.URL.Query().Get("per_page") == "1" {
						mustEncode(t, w, []any{map[string]any{"commit": map[string]any{"message": "x", "author": map[string]any{"date": "2024-01-01T00:00:00Z"}}}})
						return
					}
					if commitsFailing.Load() {
						http.Error(w, "boom", http.StatusInternalServerError)
						return
					}
					mustEncode(t, w, []any{map[string]any{"commit": map[string]any{"message": "fix ATTR-181: commits"}}})
				})
			}
			noRuns(t, fake)

			reconcile := NewReconcile(pool, fake.newTestClient(), events.NewBroker(), NewAttributor())
			reconcile.runOnce(ctx)
			first, err := ScanPullRequest(pool.QueryRow(ctx, `select `+PullRequestColumns+` from delivery_pull_requests where number = 180`))
			if err != nil {
				t.Fatalf("read #180 after the first pass: %v", err)
			}
			if !first.Partial || first.Attribution != nil || first.IssueKey != nil || len(first.Sessions) != 0 {
				t.Fatalf("#180 after its commits failed: partial = %v, inputs = %+v, issue = %v, sessions = %v; want still partial with nothing written",
					first.Partial, first.Attribution, first.IssueKey, first.Sessions)
			}

			commitsFailing.Store(false)
			reconcile.runOnce(ctx)
			second, err := ScanPullRequest(pool.QueryRow(ctx, `select `+PullRequestColumns+` from delivery_pull_requests where number = 180`))
			if err != nil {
				t.Fatalf("read #180 after the second pass: %v", err)
			}
			if second.Partial || second.Attribution == nil || len(second.Attribution.CommitKeys) != 1 || second.IssueKey == nil || *second.IssueKey != "ATTR-181" {
				t.Fatalf("#180 after the commits answer: partial = %v, inputs = %+v, issue = %v; want complete with ATTR-181 from its commit message",
					second.Partial, second.Attribution, second.IssueKey)
			}
		})
	}
}

// TestCompletingALongPullRequestStoresEverySession: completing a merged pull request of 600
// commits (completePullRequest, from the reconcile's completion of a partial row) stores the
// sessions every one of its commits names, in first-seen order, among them a session only a commit
// older than the newest 250 names, which GitHub's commit list cuts: the delivery row's sessions are
// the whole history's.
func TestCompletingALongPullRequestStoresEverySession(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	merged := time.Date(2024, 1, 1, 1, 0, 0, 0, time.UTC)
	if err := UpsertPullRequest(ctx, pool, DeliveryPullRequest{
		Repo: "acme/widgets", Number: 190, Title: "feat: a long one", URL: "https://github.com/acme/widgets/pull/190",
		Author: "octocat", CreatedAt: &merged, Partial: true,
	}); err != nil {
		t.Fatalf("seed partial #190: %v", err)
	}
	// Each commit names one of a session per 50 commits, so the history names twelve, the oldest
	// of them in commits the cut list leaves out.
	session := func(i int) string { return "ses-" + strconv.Itoa(i/50) }
	history := historyOfLength(190, 600, func(i int) string {
		return "step " + strconv.Itoa(i) + "\n\nOmp-Session: " + session(i)
	})
	fake := newFakeGitHub(t)
	fake.handle("POST /graphql", func(w http.ResponseWriter, r *http.Request) {
		mustEncode(t, w, searchResponseJSON(0, nil, false, ""))
	})
	calls := serveHistory(t, fake, &servedHistory{repo: "acme/widgets", number: 190, merged: true, base: strings.Repeat("0", 40),
		title: "feat: a long one", branch: "feature", history: history})
	noRuns(t, fake)

	NewReconcile(pool, fake.newTestClient(), events.NewBroker(), NewAttributor()).runOnce(ctx)
	pr, err := ScanPullRequest(pool.QueryRow(ctx, `select `+PullRequestColumns+` from delivery_pull_requests where number = 190`))
	if err != nil {
		t.Fatalf("read #190: %v", err)
	}
	var want []string
	for i := range history {
		if !slices.Contains(want, session(i)) {
			want = append(want, session(i))
		}
	}
	if pr.Partial || !slices.Equal(pr.Sessions, want) {
		t.Fatalf("#190 after its completion: partial = %v, sessions = %v; want complete with the sessions of all 600 commits in first-seen order, %v",
			pr.Partial, pr.Sessions, want)
	}
	if !slices.Contains(pr.Sessions, session(0)) || slices.Contains(sessionTrailers(messagesOfCommits(history[350:])), session(0)) {
		t.Fatalf("the newest 250 commits name %s too, so this row shows nothing of the cut list", session(0))
	}
	if got := calls.compare.Load(); got != 3 {
		t.Fatalf("the completion read %d pages of the comparison, want the 3 that hold 600 commits", got)
	}
}

func TestAttributingStoredPullRequestsWalksTheTableInBatches(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedAttributionIssues(t, ctx, pool, []string{"ATTR-191"}, nil)
	merged := time.Date(2024, 1, 1, 1, 0, 0, 0, time.UTC)
	for number := 190; number < 195; number++ {
		if err := UpsertPullRequest(ctx, pool, DeliveryPullRequest{
			Repo: "acme/widgets", Number: number, Title: "feat: walked", URL: "https://github.com/acme/widgets/pull/" + strconv.Itoa(number),
			Author: "octocat", CreatedAt: &merged, MergedAt: &merged, Attribution: ownHead("acme/widgets", AttributionInputs{}),
		}); err != nil {
			t.Fatalf("seed #%d: %v", number, err)
		}
	}
	checked := func() int {
		var n int
		if err := pool.QueryRow(ctx, `select count(*) from delivery_pull_requests where attribution_checked_at is not null`).Scan(&n); err != nil {
			t.Fatalf("count checked rows: %v", err)
		}
		return n
	}
	if _, err := NewAttributor().AttributePullRequests(ctx, pool, nil, 2); err != nil {
		t.Fatalf("first pass: %v", err)
	}
	if n := checked(); n != 2 {
		t.Fatalf("after one pass of 2: %d rows checked, want 2", n)
	}
	if _, err := NewAttributor().AttributePullRequests(ctx, pool, nil, 2); err != nil {
		t.Fatalf("second pass: %v", err)
	}
	if n := checked(); n != 4 {
		t.Fatalf("after two passes of 2: %d rows checked, want 4 (the walk takes the unchecked rows next)", n)
	}

	seedAttributionIssues(t, ctx, pool, []string{"ATTR-191"}, map[string][]string{
		"ATTR-191": {"https://github.com/acme/widgets/pull/194"},
	})
	changed, err := NewAttributor().AttributePullRequests(ctx, pool, nil, 2)
	if err != nil {
		t.Fatalf("third pass: %v", err)
	}
	var issue *string
	if err := pool.QueryRow(ctx, `select issue_key from delivery_pull_requests where number = 194`).Scan(&issue); err != nil {
		t.Fatalf("read #194: %v", err)
	}
	if changed != 1 || issue == nil || *issue != "ATTR-191" {
		t.Fatalf("third pass changed %d rows, #194 issue = %v; want 1 and ATTR-191", changed, issue)
	}
}

func TestReconcileCreditsAPullRequestAnIssueLinksLater(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	seedAttributionIssues(t, ctx, pool, []string{"ATTR-171"}, nil)
	merged := time.Date(2024, 1, 1, 1, 0, 0, 0, time.UTC)
	if err := UpsertPullRequest(ctx, pool, DeliveryPullRequest{
		Repo: "acme/widgets", Number: 170, Title: "feat: unlinked", URL: "https://github.com/acme/widgets/pull/170",
		Author: "octocat", CreatedAt: &merged, MergedAt: &merged, Attribution: ownHead("acme/widgets", AttributionInputs{}),
	}); err != nil {
		t.Fatalf("seed #170: %v", err)
	}

	var pullFetches atomic.Int32
	fake := newFakeGitHub(t)
	fake.handle("POST /graphql", func(w http.ResponseWriter, r *http.Request) {
		mustEncode(t, w, searchResponseJSON(0, nil, false, ""))
	})
	fake.handle("GET /repos/acme/widgets/pulls/", func(w http.ResponseWriter, r *http.Request) {
		pullFetches.Add(1)
		w.WriteHeader(http.StatusNotFound)
	})
	noRuns(t, fake)
	reconcile := NewReconcile(pool, fake.newTestClient(), events.NewBroker(), NewAttributor())

	reconcile.runOnce(ctx)
	issueOf := func() *string {
		var issue *string
		if err := pool.QueryRow(ctx, `select issue_key from delivery_pull_requests where number = 170`).Scan(&issue); err != nil {
			t.Fatalf("read #170: %v", err)
		}
		return issue
	}
	if issue := issueOf(); issue != nil {
		t.Fatalf("#170 issue = %s before any link names it, want none", *issue)
	}

	seedAttributionIssues(t, ctx, pool, []string{"ATTR-171"}, map[string][]string{
		"ATTR-171": {"https://github.com/acme/widgets/pull/170"},
	})
	reconcile.runOnce(ctx)
	if issue := issueOf(); issue == nil || *issue != "ATTR-171" {
		t.Fatalf("#170 issue = %v after ATTR-171 linked it, want ATTR-171", issue)
	}
	if n := pullFetches.Load(); n != 0 {
		t.Fatalf("pull request fetched %d times; want 0 (stored inputs need no GitHub call)", n)
	}
}

func noRuns(t *testing.T, fake *fakeGitHub) {
	t.Helper()
	for _, workflow := range []string{"deploy.yml", "pr-checks.yml"} {
		fake.handle("GET /repos/acme/widgets/actions/workflows/.github%2Fworkflows%2F"+workflow+"/runs", func(w http.ResponseWriter, r *http.Request) {
			mustEncode(t, w, map[string]any{"total_count": 0, "workflow_runs": []any{}})
		})
	}
}
