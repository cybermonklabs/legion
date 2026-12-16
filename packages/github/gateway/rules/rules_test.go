package rules_test

import (
	"strings"
	"testing"

	"github.com/sjawhar/envoy/githubwire/gatewaywire"

	"github.com/sjawhar/legion/github/gateway/rules"
)

// installations is a test's stand-in for the gateway's listing: each account the App is installed
// on, with the permissions the installation holds.
type installations map[string]map[string]string

func (in installations) Has(account string) bool                      { _, ok := in[account]; return ok }
func (in installations) Permissions(account string) map[string]string { return in[account] }

// wide is an installation on acme and one on other, each holding more than a reading grant.
var wide = installations{
	"acme":  {"metadata": "read", "contents": "write", "pull_requests": "write", "actions": "read", "issues": "write"},
	"other": {"metadata": "read", "contents": "write"},
}

var reading = map[string]string{"metadata": "read", "contents": "read", "pull_requests": "read"}

func delegated(account string, repositories []string, permissions map[string]string) rules.Caller {
	return rules.Caller{
		Kind: rules.CallerDelegated,
		Name: "broker:GITHUB_READ",
		Delegation: &gatewaywire.Delegation{
			Grant: "grant-1", Enrollment: "enrollment-1", Profile: "GITHUB_READ", Source: "LEGION_IMPLEMENT_APP",
			Account: account, Repositories: repositories, Permissions: permissions,
		},
	}
}

func classify(t *testing.T, method, target string) rules.Route {
	t.Helper()
	return classifyOn(t, rules.HostAPI, method, target)
}

func classifyOn(t *testing.T, host rules.Host, method, target string) rules.Route {
	t.Helper()
	path, query, _ := strings.Cut(target, "?")
	rt, err := rules.Classify(rules.Request{Host: host, Method: method, RawPath: path, Query: query})
	if err != nil {
		t.Fatalf("Classify(%s %s): %v", method, target, err)
	}
	return rt
}

// want is the part of a Decision a row holds the code to: Reason is words for a person.
type want struct {
	Allow         bool
	Code          string
	Account       string
	Token         rules.Token
	CheckAccepted bool
}

func check(t *testing.T, what string, got rules.Decision, w want) {
	t.Helper()
	gotPart := want{Allow: got.Allow, Code: got.Code, Account: got.Account, Token: got.Token, CheckAccepted: got.CheckAccepted}
	if gotPart != w {
		t.Errorf("%s: decided %+v (reason %q), want %+v", what, gotPart, got.Reason, w)
	}
	if !got.Allow && got.Reason == "" {
		t.Errorf("%s: a refusal with no reason", what)
	}
}

var installationChecked = want{Allow: true, Account: "acme", Token: rules.TokenInstallation, CheckAccepted: true}

func TestADelegatedReadOfItsRepositoryUsesTheInstallationTokenAndIsChecked(t *testing.T) {
	t.Parallel()
	for _, scope := range [][]string{nil, {"acme/widgets"}} {
		for _, method := range []string{"GET", "HEAD"} {
			for _, path := range []string{"/repos/acme/widgets", "/repos/acme/widgets/pulls/7", "/repos/acme/widgets/compare/main...feature"} {
				got := rules.Authorize(delegated("acme", scope, reading), classify(t, method, path), wide)
				check(t, method+" "+path+" with scope "+strings.Join(scope, ","), got, installationChecked)
			}
		}
	}
}

func TestADelegatedCallReadsOnlyRepositoriesItsGrantNames(t *testing.T) {
	t.Parallel()
	caller := delegated("acme", []string{"acme/widgets"}, reading)
	for _, path := range []string{"/repos/acme/gadgets", "/repos/acme/gadgets/pulls", "/repos/acme/widgets-two/pulls", "/repos/acme/widget"} {
		check(t, path, rules.Authorize(caller, classify(t, "GET", path), wide),
			want{Code: gatewaywire.RefusalRepositoryOutOfScope, Account: "acme"})
	}
	check(t, "/repos/acme/widgets/pulls", rules.Authorize(caller, classify(t, "GET", "/repos/acme/widgets/pulls"), wide), installationChecked)
}

func TestAReadOfAnotherOwnersRepositoryStaysOnTheGrantsInstallation(t *testing.T) {
	t.Parallel()
	route := classify(t, "GET", "/repos/other/public/pulls")
	check(t, "a grant of every repository", rules.Authorize(delegated("acme", nil, reading), route, wide), installationChecked)
	check(t, "a grant of named repositories", rules.Authorize(delegated("acme", []string{"acme/widgets"}, reading), route, wide),
		want{Allow: true, Account: "acme", Token: rules.TokenScoped})
}

var repositoryless = []string{
	"/search/issues?q=repo:acme/widgets",
	"/search/code?q=x",
	"/user",
	"/users/octocat",
	"/orgs/acme",
	"/orgs/acme/repos",
	"/installation/repositories",
	"/meta",
	"/repositories/42/pulls",
	"/",
}

func TestARepositoryNarrowedGrantsRepositorylessReadIsScoped(t *testing.T) {
	t.Parallel()
	caller := delegated("acme", []string{"acme/widgets"}, reading)
	for _, path := range repositoryless {
		check(t, path, rules.Authorize(caller, classify(t, "GET", path), wide), want{Allow: true, Account: "acme", Token: rules.TokenScoped})
	}
}

func TestAGrantOfEveryRepositoryReadsSearchOnTheInstallationToken(t *testing.T) {
	t.Parallel()
	caller := delegated("acme", nil, reading)
	for _, path := range repositoryless {
		check(t, path, rules.Authorize(caller, classify(t, "GET", path), wide), installationChecked)
	}
}

func TestRateLimitNeedsNoPermission(t *testing.T) {
	t.Parallel()
	route := classify(t, "GET", "/rate_limit")
	for _, caller := range []rules.Caller{
		delegated("acme", nil, reading),
		delegated("acme", []string{"acme/widgets"}, reading),
		delegated("acme", []string{"acme/widgets"}, map[string]string{}),
	} {
		check(t, "/rate_limit", rules.Authorize(caller, route, wide), want{Allow: true, Account: "acme", Token: rules.TokenInstallation})
	}
}

func TestADelegatedCallNeverReachesAnAppRoute(t *testing.T) {
	t.Parallel()
	everything := map[string]string{"metadata": "read", "contents": "write", "pull_requests": "write", "actions": "read", "issues": "write"}
	for _, path := range []string{"/app", "/app/installations", "/app/installations/1", "/app/hook/deliveries?per_page=1"} {
		check(t, path, rules.Authorize(delegated("acme", nil, everything), classify(t, "GET", path), wide),
			want{Code: gatewaywire.RefusalAppRoute, Account: "acme"})
	}
}

func TestACallerHoldingEveryInstallationPermissionIsNotChecked(t *testing.T) {
	t.Parallel()
	in := installations{"acme": {"metadata": "read", "contents": "read"}}
	route := classify(t, "GET", "/repos/acme/widgets/contents/README.md")
	check(t, "a caller above the installation", rules.Authorize(delegated("acme", nil, map[string]string{"metadata": "read", "contents": "write"}), route, in),
		want{Allow: true, Account: "acme", Token: rules.TokenInstallation})
	check(t, "a caller equal to the installation", rules.Authorize(delegated("acme", nil, map[string]string{"metadata": "read", "contents": "read"}), route, in),
		want{Allow: true, Account: "acme", Token: rules.TokenInstallation})
	check(t, "a caller without metadata", rules.Authorize(delegated("acme", nil, map[string]string{"contents": "write"}), route, in), installationChecked)
	written := installations{"acme": {"metadata": "read", "contents": "write"}}
	check(t, "a caller below the installation's level", rules.Authorize(delegated("acme", nil, map[string]string{"metadata": "read", "contents": "read"}), route, written), installationChecked)
}

func TestANonReadIsNotServed(t *testing.T) {
	t.Parallel()
	writer := map[string]string{"metadata": "read", "contents": "write", "issues": "write", "pull_requests": "write"}
	for _, row := range []struct {
		host         rules.Host
		method, path string
	}{
		{rules.HostAPI, "POST", "/repos/acme/widgets/issues"},
		{rules.HostAPI, "PATCH", "/repos/acme/widgets/issues/1"},
		{rules.HostAPI, "PUT", "/repos/acme/widgets/pulls/1/merge"},
		{rules.HostAPI, "DELETE", "/repos/acme/widgets/git/refs/heads/x"},
		{rules.HostAPI, "POST", "/graphql"},
		{rules.HostAPI, "POST", "/search/issues"},
		{rules.HostUploads, "POST", "/repos/acme/widgets/releases/1/assets?name=a.zip"},
	} {
		for _, scope := range [][]string{nil, {"acme/widgets"}} {
			check(t, row.method+" "+row.path, rules.Authorize(delegated("acme", scope, writer), classifyOn(t, row.host, row.method, row.path), wide),
				want{Code: gatewaywire.RefusalMethodNotServed, Account: "acme"})
		}
	}
}

func TestAnAccountWithNoInstallationIsRefused(t *testing.T) {
	t.Parallel()
	check(t, "a grant of an account the App is not installed on", rules.Authorize(delegated("nobody", nil, reading), classify(t, "GET", "/repos/nobody/x"), wide),
		want{Code: gatewaywire.RefusalUnknownInstallation, Account: "nobody"})
}

func TestACallerWithoutADelegationIsRefused(t *testing.T) {
	t.Parallel()
	check(t, "a caller with no delegation", rules.Authorize(rules.Caller{Kind: rules.CallerDelegated, Name: "envoy/someone"}, classify(t, "GET", "/repos/acme/widgets"), wide),
		want{Code: gatewaywire.RefusalDelegationRefused})
}

// A grant that names repositories, none of them the account's, would go out on a token asked for no
// repository, which reaches every one.
func TestAGrantOfNoRepositoryOfTheAccountReadsNothing(t *testing.T) {
	t.Parallel()
	for _, path := range []string{"/repos/acme/widgets", "/search/issues?q=x", "/repos/other/public", "/rate_limit"} {
		check(t, path, rules.Authorize(delegated("acme", []string{}, reading), classify(t, "GET", path), wide),
			want{Code: gatewaywire.RefusalRepositoryOutOfScope, Account: "acme"})
	}
}
