package rules_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/sjawhar/legion/github/gateway/rules"
)

var (
	sha1A   = strings.Repeat("a", 40)
	sha1B   = strings.Repeat("0123456789", 4)
	sha256A = strings.Repeat("ab", 32)
	sha256B = strings.Repeat("cd", 32)
)

func immutability(t *testing.T, method, target string) rules.Immutability {
	t.Helper()
	return classify(t, method, target).Immutable
}

func wantImmutability(t *testing.T, target string, want rules.Immutability) {
	t.Helper()
	for _, method := range []string{"GET", "HEAD"} {
		if got := immutability(t, method, target); got != want {
			t.Errorf("%s %s is %v, want %v", method, target, got, want)
		}
	}
}

func TestOnlyAComparisonOfTwoFullSHAsIsImmutable(t *testing.T) {
	t.Parallel()
	for _, basehead := range []string{sha1A + "..." + sha1B, sha1A + ".." + sha1B, sha256A + "..." + sha256B, sha256A + ".." + sha256B} {
		wantImmutability(t, "/repos/acme/widgets/compare/"+basehead, rules.ImmutableAlways)
		wantImmutability(t, "/repos/acme/widgets/compare/"+basehead+"?page=2&per_page=100", rules.ImmutableAlways)
	}
	for _, basehead := range []string{
		"main...feature",
		"abcdef1...1234567",
		"main..." + sha1B,
		sha1A + "...main",
		sha1A + "..." + sha256B,
		strings.ToUpper(sha1A) + "..." + sha1B,
		sha1A + "...other:" + sha1B,
		sha1A + "^..." + sha1B,
		sha1A + "...." + sha1B,
		sha1A + sha1B,
	} {
		wantImmutability(t, "/repos/acme/widgets/compare/"+basehead, rules.Mutable)
	}
	if got := classify(t, "GET", "/repos/acme/widgets/compare/"+sha1A+"..."+sha1B).Template; got != "/repos/{owner}/{repo}/compare/{basehead}" {
		t.Errorf("a compare's template is %q", got)
	}
}

func TestContentsAreImmutableOnlyAtAFullSHA(t *testing.T) {
	t.Parallel()
	wantImmutability(t, "/repos/acme/widgets/contents/README.md?ref="+sha1A, rules.ImmutableAlways)
	wantImmutability(t, "/repos/acme/widgets/contents/dir/sub/file.go?ref="+sha256A, rules.ImmutableAlways)
	for _, target := range []string{
		"/repos/acme/widgets/contents/README.md",
		"/repos/acme/widgets/contents/README.md?ref=main",
		"/repos/acme/widgets/contents/README.md?ref=abcdef1",
		"/repos/acme/widgets/contents/README.md?ref=" + sha1A + "&ref=main",
		"/repos/acme/widgets/contents/README.md?ref=" + strings.ToUpper(sha1A),
		"/repos/acme/widgets/contents?ref=" + sha1A,
	} {
		wantImmutability(t, target, rules.Mutable)
	}
}

func TestCommitsAndGitObjectsAreImmutableOnlyAtAFullSHA(t *testing.T) {
	t.Parallel()
	for _, target := range []string{
		"/repos/acme/widgets/commits/" + sha1A,
		"/repos/acme/widgets/commits/" + sha256A,
		"/repos/acme/widgets/git/blobs/" + sha1A,
		"/repos/acme/widgets/git/trees/" + sha1A + "?recursive=1",
		"/repos/acme/widgets/git/commits/" + sha1A,
		"/repos/acme/widgets/git/tags/" + sha1A,
		"/repositories/42/commits/" + sha1A,
	} {
		wantImmutability(t, target, rules.ImmutableAlways)
	}
	for _, target := range []string{
		"/repos/acme/widgets/commits/main",
		"/repos/acme/widgets/commits/abcdef1",
		"/repos/acme/widgets/commits",
		"/repos/acme/widgets/commits/" + sha1A + "/check-runs",
		"/repos/acme/widgets/commits/" + sha1A + "/status",
		"/repos/acme/widgets/commits/" + sha1A + "/pulls",
		"/repos/acme/widgets/git/blobs/abcdef1",
		"/repos/acme/widgets/git/refs/heads/main",
		"/repos/acme/widgets/git/ref/heads/main",
		"/repos/acme/widgets/git/trees/main",
	} {
		wantImmutability(t, target, rules.Mutable)
	}
}

func TestAnAttemptOrALogIsMutable(t *testing.T) {
	t.Parallel()
	for _, target := range []string{
		"/repos/acme/widgets/actions/runs/7/attempts/1",
		"/repos/acme/widgets/actions/runs/7/attempts/1/jobs",
		"/repos/acme/widgets/actions/runs/7/attempts/1/logs",
		"/repos/acme/widgets/actions/runs/7/logs",
		"/repos/acme/widgets/actions/jobs/9/logs",
		"/repos/acme/widgets/actions/jobs/9",
		"/repos/acme/widgets/actions/artifacts/3/zip",
		"/repos/acme/widgets/tarball/" + sha1A,
		"/repos/acme/widgets/zipball/" + sha1A,
		"/repos/acme/widgets/check-runs/5",
		"/repos/acme/widgets/statuses/" + sha1A,
	} {
		wantImmutability(t, target, rules.Mutable)
	}
}

func TestAWriteIsNoRead(t *testing.T) {
	t.Parallel()
	for _, method := range []string{"POST", "PUT", "PATCH", "DELETE"} {
		rt := classify(t, method, "/repos/acme/widgets/compare/"+sha1A+"..."+sha1B)
		if rt.Read || rt.Immutable != rules.Mutable {
			t.Errorf("%s of a compare is read %t and %v, want a mutable non-read", method, rt.Read, rt.Immutable)
		}
	}
	for _, method := range []string{"GET", "HEAD"} {
		if rt := classify(t, method, "/repos/acme/widgets"); !rt.Read {
			t.Errorf("%s is no read", method)
		}
	}
}

func refused(t *testing.T, target string) {
	t.Helper()
	path, query, _ := strings.Cut(target, "?")
	rt, err := rules.Classify(rules.Request{Host: rules.HostAPI, Method: "GET", RawPath: path, Query: query})
	if !errors.Is(err, rules.ErrPathRefused) {
		t.Errorf("Classify(%s) answered %+v, %v; want ErrPathRefused", target, rt, err)
	}
}

func TestAPathWithAnEncodedSlashIsRefused(t *testing.T) {
	t.Parallel()
	for _, target := range []string{"/repos/acme%2Fx/widgets", "/repos/acme%2fx/widgets", "/repos/acme/widgets/contents/a%2Fb", "/search%2Fissues"} {
		refused(t, target)
	}
}

func TestAPathWithADotSegmentIsRefused(t *testing.T) {
	t.Parallel()
	for _, target := range []string{
		"/repos/acme/widgets/../other",
		"/repos/acme/widgets/%2e%2e/other",
		"/repos/acme/widgets/%2E%2E/other",
		"/repos/acme/widgets/.%2e/other",
		"/repos/acme/./widgets",
		"/repos/acme/%2e/widgets",
		"/repos/acme/widgets/..",
	} {
		refused(t, target)
	}
}

func TestADoubledSlashIsRefused(t *testing.T) {
	t.Parallel()
	for _, target := range []string{"/repos/acme//widgets", "//repos/acme/widgets", "/repos/acme/widgets//pulls", "/repos/acme/widgets/", "repos/acme/widgets", ""} {
		refused(t, target)
	}
}

func TestAPathWithAControlCharacterOrABackslashIsRefused(t *testing.T) {
	t.Parallel()
	for _, target := range []string{
		"/repos/acme/wid%00gets", "/repos/acme/wid%0agets", "/repos/acme%5Cx/widgets", "/repos/acme/widgets/%zz", "/repos/acme/wid gets",
		"/repos/acme/widgets/contents/a%00b", "/repos/acme/widgets/contents/a%7Fb", "/repos/acme/widgets/contents/a b", "/repos/acme/widgets/contents/a\\b",
	} {
		refused(t, target)
	}
}

func TestRepositoryScopeFoldsCase(t *testing.T) {
	t.Parallel()
	rt := classify(t, "GET", "/repos/Acme/Widgets/pulls")
	if rt.Kind != rules.RouteRepo || rt.Owner != "acme" || rt.Repo != "widgets" {
		t.Fatalf("/repos/Acme/Widgets/pulls is %+v, want RouteRepo acme/widgets", rt)
	}
	check(t, "/repos/Acme/Widgets/pulls in scope acme/widgets", rules.Authorize(delegated("acme", []string{"acme/widgets"}, reading), rt, wide), installationChecked)
	check(t, "/repos/ACME/WIDGETS for a grant of every repository", rules.Authorize(delegated("acme", nil, reading), classify(t, "GET", "/repos/ACME/WIDGETS"), wide), installationChecked)
}

func TestAPageByRepositoryIDIsItsOwnKind(t *testing.T) {
	t.Parallel()
	rt := classify(t, "GET", "/repositories/42/pulls?page=2")
	if rt.Kind != rules.RouteRepoByID || rt.RepoID != 42 || rt.Owner != "" || rt.Repo != "" || rt.Template != "/repositories/{id}/pulls" {
		t.Fatalf("/repositories/42/pulls?page=2 is %+v, want RouteRepoByID 42 with template /repositories/{id}/pulls", rt)
	}
	for _, target := range []string{"/repositories/x/pulls", "/repositories/0/pulls", "/repositories/-1", "/repositories/99999999999999999999"} {
		refused(t, target)
	}
}

func TestEachRouteHasItsKindAndATemplateOfNoValue(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		target   string
		kind     rules.RouteKind
		template string
	}{
		{"/repos/acme/widgets", rules.RouteRepo, "/repos/{owner}/{repo}"},
		{"/repos/acme/widgets/pulls/7/files?page=3", rules.RouteRepo, "/repos/{owner}/{repo}/pulls/{pull_number}/files"},
		{"/repos/acme/widgets/contents/dir/file.go?ref=main", rules.RouteRepo, "/repos/{owner}/{repo}/contents/{path}"},
		{"/repos/acme/widgets/actions/runs/7/attempts/2/jobs", rules.RouteRepo, "/repos/{owner}/{repo}/actions/runs/{run_id}/attempts/{attempt_number}/jobs"},
		{"/repos/acme/widgets/git/refs/heads/feature/x", rules.RouteRepo, "/repos/{owner}/{repo}/git/refs/{ref}"},
		{"/repos/acme/widgets/some/thing/new", rules.RouteRepo, "other"},
		{"/repositories/42", rules.RouteRepoByID, "/repositories/{id}"},
		{"/repositories/42/some/thing/new", rules.RouteRepoByID, "other"},
		{"/orgs/acme/repos", rules.RouteAccount, "/orgs/{org}/repos"},
		{"/users/octocat", rules.RouteAccount, "/users/{username}"},
		{"/user", rules.RouteAccount, "/user"},
		{"/installation/repositories", rules.RouteInstallation, "/installation/repositories"},
		{"/app/installations", rules.RouteApp, "/app/installations"},
		{"/app/hook/deliveries/77", rules.RouteApp, "other"},
		{"/search/issues?q=x", rules.RouteSearch, "/search/issues"},
		{"/search/secret-new-kind", rules.RouteSearch, "other"},
		{"/rate_limit", rules.RouteRateLimit, "/rate_limit"},
		{"/graphql", rules.RouteGraphQL, "/graphql"},
		{"/meta", rules.RouteOther, "/meta"},
		{"/gists/abc", rules.RouteOther, "other"},
		{"/repos/acme", rules.RouteOther, "other"},
	} {
		path, query, _ := strings.Cut(row.target, "?")
		rt, err := rules.Classify(rules.Request{Host: rules.HostAPI, Method: "GET", RawPath: path, Query: query})
		if err != nil || rt.Kind != row.kind || rt.Template != row.template {
			t.Errorf("%s is %+v (%v), want kind %v and template %q", row.target, rt, err, row.kind, row.template)
		}
	}
}

func TestARepositoryNameGitHubDoesNotGiveIsRefused(t *testing.T) {
	t.Parallel()
	for _, target := range []string{"/repos/%E2%84%AAacme/widgets", "/repos/acme/wid%20gets", "/repos/acme/wid%C3%A9gets", "/repos/acme:x/widgets"} {
		refused(t, target)
	}
}
