//go:build testhooks

package routes_test

import (
	"net/http"
	"net/url"
	"path"
	"slices"
	"strings"
	"testing"
)

const (
	v2RoutesDir        = "../../testdata/v2-routes"
	v2AddressFaultsDir = "../../testdata/v2-address-faults"
)

var actionWords = []string{
	"accept", "address", "answer", "apply", "approve", "archive", "assign", "cancel", "close", "consume",
	"create", "decline", "delete", "deny", "disable", "dismiss", "draft", "dry-run", "enable", "export",
	"get", "history", "import", "keep", "latest", "lock", "lookup", "move", "notify", "open", "pause", "post",
	"process", "publish", "read", "rebuild", "refresh", "reject", "release", "rename",
	"reopen", "replay", "reply", "reset", "resolve", "restore", "resume", "retract", "retry", "revoke",
	"rewrite", "search", "settle", "snooze", "start", "stop", "submit", "sync", "take", "transfer",
	"unarchive", "undo", "unlock", "update", "validate", "verify", "withdraw",
}

type addressRule struct {
	rule   string
	breaks []string
	broken func(served []string, method, pattern string) bool
}

var addressRules = []addressRule{
	{
		rule:   "a route names its method",
		breaks: []string{"/api/v2/widgets/{id}"},
		broken: func(_ []string, _, pattern string) bool { return pattern == "" },
	},
	{
		rule: "no part of an address is an action word, alone or at either end of a hyphenated name",
		breaks: []string{
			"GET /api/v2/widgets/{id}/dismiss",
			"GET /api/v2/widgets/{id}/process",
			"DELETE /api/v2/widgets/resolve/{id}",
			"PATCH /api/v2/widgets/mark-read/{id}",
			"GET /api/v2/widgets/{id}/retry-jobs",
			"PUT /api/v2/widgets/{id}/archive",
			"DELETE /api/v2/widgets/{id}/archive",
		},
		broken: func(_ []string, _, pattern string) bool {
			return slices.ContainsFunc(strings.Split(pattern, "/"), isActionWord)
		},
	},
	{
		rule:   "what a POST makes can be read, so GET serves its address or an item directly below it",
		breaks: []string{"POST /api/v2/widgets/{id}/paint", "POST /api/v2/paints"},
		broken: func(served []string, method, pattern string) bool {
			return method == http.MethodPost && !slices.ContainsFunc(served, func(other string) bool {
				below, read := strings.CutPrefix(other, http.MethodGet+" "+pattern)
				return read && (below == "" || strings.HasPrefix(below, "/{") && strings.Count(below, "/") == 1)
			})
		},
	},
	{
		rule: "a PUT, PATCH or DELETE changes a thing, so its address ends in an item or in state, or GET, PUT or DELETE serves it too",
		breaks: []string{
			"PUT /api/v2/widgets/{id}/cancellation",
			"PATCH /api/v2/widgets/{id}/colour",
			"DELETE /api/v2/widgets/{id}/shade",
		},
		broken: func(served []string, method, pattern string) bool {
			last := path.Base(pattern)
			return slices.Contains([]string{http.MethodPut, http.MethodPatch, http.MethodDelete}, method) &&
				!strings.HasPrefix(last, "{") && last != "state" &&
				!slices.ContainsFunc([]string{http.MethodGet, http.MethodPut, http.MethodDelete}, func(other string) bool {
					return other != method && slices.Contains(served, other+" "+pattern)
				})
		},
	},
}

func isActionWord(segment string) bool {
	first, _, _ := strings.Cut(segment, "-")
	last := segment[strings.LastIndex(segment, "-")+1:]
	return slices.Contains(actionWords, segment) || slices.Contains(actionWords, last) ||
		first != "search" && slices.Contains(actionWords, first)
}

func brokenAddressRules(served []string, name string) []string {
	method, pattern, _ := strings.Cut(name, " ")
	var broken []string
	for _, rule := range addressRules {
		if rule.broken(served, method, pattern) {
			broken = append(broken, rule.rule)
		}
	}
	return broken
}

// TestTheServedV2RoutesAreTheListedOnes holds the /api/v2 routes a deployment serves to the files
// of testdata/v2-routes/, one empty file for each route, named as the files of testdata/v1-routes/
// are. A pull request that adds a route adds a file, which its reviewer sees: no other test shows a
// new /api/v2 route.
func TestTheServedV2RoutesAreTheListedOnes(t *testing.T) {
	t.Parallel()
	listed, served := listedRoutes(t, v2RoutesDir), servedRoutes(t, "/api/v2")
	for _, name := range served {
		if !slices.Contains(listed, name) {
			t.Errorf("%s is served and testdata/v2-routes has no file for it: /api/v2 gets a new route only when another one goes, or when the owner of the API agrees. Say which in the pull request, then add the empty file testdata/v2-routes/%s", name, url.PathEscape(name))
		}
	}
	for _, name := range listed {
		if !slices.Contains(served, name) {
			t.Errorf("%s is listed and not served: delete testdata/v2-routes/%s", name, url.PathEscape(name))
		}
	}
}

// TestEveryV2AddressKeepsTheRules judges each /api/v2 route by its method and address alone, whatever
// kind its row declares. The routes that break a rule are the files of testdata/v2-address-faults/,
// exactly: a route that is renamed or deleted takes its file with it. An address that starts with
// search- names what a search made, such as search-results, and is no action.
func TestEveryV2AddressKeepsTheRules(t *testing.T) {
	t.Parallel()
	listed, served := listedRoutes(t, v2AddressFaultsDir), servedRoutes(t, "/api/v2")
	for _, name := range served {
		switch broken := brokenAddressRules(served, name); {
		case len(broken) > 0 && !slices.Contains(listed, name):
			t.Errorf("%s breaks a rule for addresses: %s", name, strings.Join(broken, "; "))
		case len(broken) == 0 && slices.Contains(listed, name):
			t.Errorf("%s keeps every rule now: delete testdata/v2-address-faults/%s", name, url.PathEscape(name))
		}
	}
	for _, name := range listed {
		if !slices.Contains(served, name) {
			t.Errorf("%s is not served: delete testdata/v2-address-faults/%s", name, url.PathEscape(name))
		}
	}
}

// TestEachAddressRuleRefusesTheAddressesThatBreakItAlone gives the rules made-up routes, served
// together, each of which breaks one rule and keeps the others.
func TestEachAddressRuleRefusesTheAddressesThatBreakItAlone(t *testing.T) {
	t.Parallel()
	for _, rule := range addressRules {
		for _, name := range rule.breaks {
			if broken := brokenAddressRules(rule.breaks, name); !slices.Equal(broken, []string{rule.rule}) {
				t.Errorf("%s breaks %q, want %q alone", name, broken, rule.rule)
			}
		}
	}
}
