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

var actionWords = []string{
	"accept", "address", "answer", "apply", "approve", "archive", "assign", "cancel", "close", "consume",
	"create", "decline", "delete", "deny", "disable", "dismiss", "draft", "dry-run", "enable", "export",
	"get", "history", "import", "keep", "latest", "lock", "lookup", "move", "notify", "open", "pause", "post",
	"process", "publish", "read", "rebuild", "refresh", "reject", "release", "rename",
	"reopen", "replay", "reply", "reset", "resolve", "restore", "resume", "retract", "retry", "revoke",
	"search", "settle", "snooze", "start", "stop", "submit", "sync", "take", "transfer",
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
			return len(actionWordsIn(pattern)) > 0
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

func actionWordsIn(address string) []string {
	var found []string
	for segment := range strings.SplitSeq(address, "/") {
		first, _, _ := strings.Cut(segment, "-")
		last := segment[strings.LastIndex(segment, "-")+1:]
		words := []string{segment, last}
		if first != "search" {
			words = append(words, first)
		}
		if index := slices.IndexFunc(words, func(word string) bool { return slices.Contains(actionWords, word) }); index >= 0 {
			found = append(found, words[index])
		}
	}
	return found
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

// TestEveryFinalV2AddressKeepsTheRules judges each route of routes/v2/final/ by its method and
// address alone, beside the others there, whatever kind its row declares. The routes that break a
// rule are the files of testdata/v2-address-faults/, where a route that goes may have one too, and
// needs none. An address that starts with search- names what a search made, such as search-results,
// and is no action.
func TestEveryFinalV2AddressKeepsTheRules(t *testing.T) {
	t.Parallel()
	listed, final := listedRoutes(t, v2AddressFaults), listedRoutes(t, v2Final)
	for _, name := range final {
		switch broken := brokenAddressRules(final, name); {
		case len(broken) > 0 && !slices.Contains(listed, name):
			if words := actionWordsIn(name); len(words) > 0 {
				broken = append(broken, "the action word here is "+strings.Join(words, " and "))
			}
			t.Errorf("%s breaks a rule for addresses: %s", name, strings.Join(broken, "; "))
		case len(broken) == 0 && slices.Contains(listed, name):
			t.Errorf("%s keeps every rule now: delete testdata/v2-address-faults/%s", name, url.PathEscape(name))
		}
	}
	for _, fault := range v2AddressFaults.without(listed, slices.Concat(final, goingAllowed(t)), "in routes/v2/final") {
		t.Error(fault)
	}
}

// TestEachActionWordIsNamed gives addresses whose action word stands in each of its places.
func TestEachActionWordIsNamed(t *testing.T) {
	t.Parallel()
	for address, want := range map[string][]string{
		"/api/v2/widgets/{id}/close":     {"close"},
		"/api/v2/widgets/mark-read/{id}": {"read"},
		"/api/v2/retry-jobs/dry-run":     {"retry", "dry-run"},
		"/api/v2/search":                 {"search"},
		"/api/v2/search-results/{id}":    nil,
	} {
		if words := actionWordsIn(address); !slices.Equal(words, want) {
			t.Errorf("the action words of %s are %q, want %q", address, words, want)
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
