package githubfake_test

import (
	"maps"
	"net/http"
	"strconv"
	"testing"

	"github.com/sjawhar/envoy/loadtest/githubfake"
)

// While a run switches the limits (LimitsPath), the fake answers an installation's token the limit
// it was told, in X-RateLimit-Limit and X-RateLimit-Remaining and in GET /rate_limit, against the
// same hour's calls and reset, and production's again once switched back. Before the switch, and
// to a user's token during it, it answers production's; the counts the judge reads keep
// production's limits throughout; no switch is a counted request; and a switch it cannot take is
// refused and changes nothing.
func TestTheFakeAnswersASwitchedLimitToInstallationTokensUntilSwitchedBack(t *testing.T) {
	t.Parallel()
	const repository = "/repos/acme/widgets"
	base := serve(t, githubfake.Options{Latency: githubfake.LatencyNone, Sample: sampleOf(nil, 1)})
	installation := mint(t, base, "acme/widgets")
	read := func(t *testing.T, token, path string) (http.Header, []byte) {
		t.Helper()
		response, body := call(t, http.MethodGet, base+path, token, nil, nil)
		if response.StatusCode != http.StatusOK {
			t.Fatalf("GET %s answered %d %s", path, response.StatusCode, body)
		}
		return response.Header, body
	}
	answers := func(t *testing.T, header http.Header, limit, remaining int, reset string) {
		t.Helper()
		if header.Get("X-RateLimit-Limit") != strconv.Itoa(limit) || header.Get("X-RateLimit-Remaining") != strconv.Itoa(remaining) ||
			header.Get("X-RateLimit-Reset") != reset {
			t.Errorf("answered X-RateLimit-Limit %q, -Remaining %q, -Reset %q; want %d, %d, %s", header.Get("X-RateLimit-Limit"),
				header.Get("X-RateLimit-Remaining"), header.Get("X-RateLimit-Reset"), limit, remaining, reset)
		}
	}
	limits := func(t *testing.T, method string, body any) (int, map[string]int) {
		t.Helper()
		response, answer := call(t, method, base+githubfake.LimitsPath, "", body, nil)
		if response.StatusCode != http.StatusOK {
			return response.StatusCode, nil
		}
		return response.StatusCode, decode[map[string]int](t, answer)
	}
	counted := func(t *testing.T) int {
		t.Helper()
		counts := countsOf(t, base)
		if budgets := counts.Installations["inst-1"]; budgets.Core.Limit != githubfake.CoreLimit || budgets.GraphQL.Limit != githubfake.GraphQLLimit {
			t.Errorf("the counts name inst-1's limits core %d and graphql %d; want production's, %d and %d", budgets.Core.Limit, budgets.GraphQL.Limit, githubfake.CoreLimit, githubfake.GraphQLLimit)
		}
		if counts.Unhandled != 0 {
			t.Errorf("the fake counted %d requests unhandled; want none", counts.Unhandled)
		}
		return total(counts)
	}

	before, _ := read(t, installation, repository)
	reset := before.Get("X-RateLimit-Reset")
	answers(t, before, githubfake.CoreLimit, githubfake.CoreLimit-1, reset)
	requests := counted(t)

	if status, answered := limits(t, http.MethodPut, map[string]int{"core": 150000}); status != http.StatusOK ||
		!maps.Equal(answered, map[string]int{"core": 150000, "graphql": githubfake.GraphQLLimit}) {
		t.Fatalf("PUT %s of core 150000 answered %d %v; want 200 and core 150000 beside production's graphql", githubfake.LimitsPath, status, answered)
	}
	during, _ := read(t, installation, repository)
	answers(t, during, 150000, 150000-2, reset)
	header, body := read(t, installation, "/rate_limit")
	answers(t, header, 150000, 150000-2, reset)
	rate := decode[struct {
		Resources map[string]struct {
			Limit     int `json:"limit"`
			Remaining int `json:"remaining"`
		} `json:"resources"`
	}](t, body).Resources
	if rate["core"].Limit != 150000 || rate["core"].Remaining != 150000-2 || rate["graphql"].Limit != githubfake.GraphQLLimit {
		t.Errorf("GET /rate_limit answered %+v; want core 150000 with 149998 remaining and production's graphql", rate)
	}
	user, _ := read(t, userToken, repository)
	if user.Get("X-RateLimit-Limit") != strconv.Itoa(githubfake.CoreLimit) {
		t.Errorf("a user's token was answered the limit %q while the installations' was switched; want production's %d", user.Get("X-RateLimit-Limit"), githubfake.CoreLimit)
	}

	for _, refused := range []struct {
		method string
		body   any
		status int
	}{
		{http.MethodPut, map[string]int{"core": 0}, http.StatusBadRequest},
		{http.MethodPut, map[string]int{"cores": 5}, http.StatusBadRequest},
		{http.MethodPut, map[string]int{}, http.StatusBadRequest},
		{http.MethodPut, "core", http.StatusBadRequest},
		{http.MethodGet, nil, http.StatusMethodNotAllowed},
		{http.MethodPost, map[string]int{"core": 5}, http.StatusMethodNotAllowed},
	} {
		if status, _ := limits(t, refused.method, refused.body); status != refused.status {
			t.Errorf("%s %s of %v answered %d; want %d", refused.method, githubfake.LimitsPath, refused.body, status, refused.status)
		}
	}
	still, _ := read(t, installation, repository)
	answers(t, still, 150000, 150000-3, reset)

	if status, answered := limits(t, http.MethodDelete, nil); status != http.StatusOK ||
		!maps.Equal(answered, map[string]int{"core": githubfake.CoreLimit, "graphql": githubfake.GraphQLLimit}) {
		t.Fatalf("DELETE %s answered %d %v; want 200 and production's limits", githubfake.LimitsPath, status, answered)
	}
	after, _ := read(t, installation, repository)
	answers(t, after, githubfake.CoreLimit, githubfake.CoreLimit-4, reset)
	if got := counted(t) - requests; got != 5 {
		t.Errorf("the fake counted %d requests after the first read; want the 5 reads, the switches uncounted", got)
	}
}
