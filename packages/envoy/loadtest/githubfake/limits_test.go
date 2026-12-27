package githubfake_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"testing"

	"github.com/sjawhar/envoy/githubrate"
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

func TestGraphQLPricingChargesPointsAndPreservesRequestCounts(t *testing.T) {
	t.Parallel()
	const query = "{ rateLimit { cost } }"
	table := fmt.Sprintf(`[
  {"kind":"SYNTHETIC.rate-limit","query_sha256":%q,"cost":7,"source":"SYNTHETIC test fixture, not a GitHub measurement"}
]
`, sha256Hex(query))
	fake, base := serveFake(t, syntheticPricingCommand(t, table).Options)
	id := installationOf(t, base, "acme/widgets")
	const issuer = "header.eyJpc3MiOiJTWU5USEVUSUMifQ.signature"
	response, body := call(t, http.MethodPost, base+"/app/installations/"+strconv.FormatInt(id, 10)+"/access_tokens", issuer, nil, nil)
	if response.StatusCode != http.StatusCreated {
		t.Fatalf("mint answered %d %s", response.StatusCode, body)
	}
	token := decode[struct{ Token string }](t, body).Token
	counter := githubrate.NewCounter()
	counter.Register(token, "acme")
	client := &http.Client{Transport: counter.Transport(base, testTransport)}
	send := func(caller string) (*http.Response, []byte) {
		t.Helper()
		encoded, err := json.Marshal(map[string]string{"query": query})
		if err != nil {
			t.Fatal(err)
		}
		request, err := http.NewRequestWithContext(githubrate.WithCaller(t.Context(), caller), http.MethodPost, base+"/graphql", bytes.NewReader(encoded))
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("Authorization", "Bearer "+token)
		response, err := client.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = response.Body.Close() }()
		body, err := io.ReadAll(response.Body)
		if err != nil {
			t.Fatal(err)
		}
		if response.StatusCode != http.StatusOK {
			t.Fatalf("GraphQL answered %d %s", response.StatusCode, body)
		}
		return response, body
	}
	baseline, _ := send("baseline")
	if baseline.Header.Get("X-RateLimit-Used") != "7" {
		t.Fatalf("baseline headers %v; want 7 SYNTHETIC points", baseline.Header)
	}
	before := countsOf(t, base)
	response, body = send("results")
	after := countsOf(t, base)
	answered := decode[struct {
		Data struct {
			RateLimit struct{ Cost int } `json:"rateLimit"`
		} `json:"data"`
	}](t, body)
	if answered.Data.RateLimit.Cost != 7 {
		t.Errorf("rateLimit.cost = %d; want 7 SYNTHETIC points", answered.Data.RateLimit.Cost)
	}
	if response.Header.Get("X-RateLimit-Resource") != "graphql" || response.Header.Get("X-RateLimit-Used") != "14" ||
		response.Header.Get("X-RateLimit-Remaining") != strconv.Itoa(githubfake.GraphQLLimit-14) || response.Header.Get("X-RateLimit-Limit") != strconv.Itoa(githubfake.GraphQLLimit) {
		t.Errorf("GraphQL headers %v; want 14 used and %d remaining", response.Header, githubfake.GraphQLLimit-14)
	}
	budget := after.Installations["inst-1"].GraphQL
	if budget.Charged != 14 || budget.Charged-before.Installations["inst-1"].GraphQL.Charged != 7 ||
		len(budget.Windows) != 1 || budget.Windows[0].Used != 14 {
		t.Errorf("GraphQL budget %+v; want 14 total points, 7 after baseline, and 14 in the window", budget)
	}
	if total(after)-total(before) != 1 || after.Requests["POST /graphql"][githubfake.TokenInstallation]-before.Requests["POST /graphql"][githubfake.TokenInstallation] != 1 ||
		after.Apps["SYNTHETIC"]-before.Apps["SYNTHETIC"] != 1 || after.Unhandled != before.Unhandled {
		t.Errorf("one priced request changed counts from %+v to %+v; want one request and App call, no unhandled request", before, after)
	}
	_, requests, points, bound := counter.OwnWithPoints("acme", true)
	if !maps.Equal(requests, map[string]int{"baseline": 1, "results": 1}) || !maps.Equal(points, map[string]int{"results": 7}) ||
		!maps.Equal(bound, map[string]int{"baseline": 7}) || points["results"]+bound["baseline"] != budget.Charged {
		t.Errorf("githubrate.Counter requests %v, points %v, bound %v; want two requests, 7 measured results points, 7 baseline points, matching %+v", requests, points, bound, budget)
	}
	pricing := pricingOf(t, base)
	if pricing.TableSHA256 != sha256Hex(table) || !maps.Equal(pricing.Priced, map[string]int{"SYNTHETIC.rate-limit": 2}) || len(pricing.Unpriced) != 0 {
		t.Errorf("pricing %+v; want the raw SYNTHETIC table hash and two priced requests", pricing)
	}

	first, _ := call(t, http.MethodGet, base+"/repos/acme/widgets", token, nil, nil)
	notModified, _ := call(t, http.MethodGet, base+"/repos/acme/widgets", token, nil, http.Header{"If-None-Match": {first.Header.Get("ETag")}})
	if first.StatusCode != http.StatusOK || notModified.StatusCode != http.StatusNotModified || notModified.Header.Get("X-RateLimit-Used") != "1" {
		t.Errorf("REST responses %d then %d, headers %v; want one point and an uncharged 304", first.StatusCode, notModified.StatusCode, notModified.Header)
	}
	free, _ := call(t, http.MethodGet, base+"/rate_limit", token, nil, nil)
	afterFree := countsOf(t, base)
	if free.StatusCode != http.StatusOK || afterFree.Installations["inst-1"].Core.Charged != 1 || afterFree.Installations["inst-1"].GraphQL.Charged != 14 {
		t.Errorf("rate-limit read answered %d with budgets %+v; want REST 1 and GraphQL 14 unchanged", free.StatusCode, afterFree.Installations["inst-1"])
	}
	for _, row := range []struct {
		name, query, kind string
		cost              int
		status            int
	}{
		{"priced request", query, "SYNTHETIC.rate-limit", 7, http.StatusOK},
		{"unpriced request", query + "\n", "", 1, http.StatusOK},
		{"unhandled request", "{ unknownPricingField }", "", 0, http.StatusNotImplemented},
	} {
		t.Run(row.name, func(t *testing.T) {
			before := countsOf(t, base)
			encoded, err := json.Marshal(map[string]string{"query": row.query})
			if err != nil {
				t.Fatal(err)
			}
			request := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/graphql", bytes.NewReader(encoded))
			request.Header.Set("Authorization", "Bearer "+token)
			finish := heldAfterAnswer(t, fake, request)
			if during := countsOf(t, base); !reflect.DeepEqual(during, before) {
				t.Errorf("an uncommitted query changed its snapshot from %+v to %+v", before, during)
			}
			answer := finish()
			after := countsOf(t, base)
			if answer.Code != row.status || total(after)-total(before) != 1 || !after.Started.Equal(before.Started) ||
				!reflect.DeepEqual(after.Installations["inst-1"].Core, before.Installations["inst-1"].Core) {
				t.Errorf("GraphQL answer %d changed counts from %+v to %+v; want one request on the same process with core unchanged", answer.Code, before, after)
			}
			if row.status == http.StatusNotImplemented {
				if after.Unhandled-before.Unhandled != 1 || !reflect.DeepEqual(after.Requests, before.Requests) ||
					!maps.Equal(after.Apps, before.Apps) || !reflect.DeepEqual(after.GraphQLPricing, before.GraphQLPricing) ||
					!reflect.DeepEqual(after.Installations, before.Installations) || answer.Header().Get("X-RateLimit-Resource") != "" {
					t.Errorf("an unhandled query changed accounting from %+v to %+v with headers %v; want only Unhandled advanced", before, after, answer.Header())
				}
				return
			}
			answered := decode[struct {
				Data struct {
					RateLimit struct{ Cost int } `json:"rateLimit"`
				} `json:"data"`
			}](t, answer.Body.Bytes())
			budget := after.Installations["inst-1"].GraphQL
			if answered.Data.RateLimit.Cost != row.cost ||
				after.Requests["POST /graphql"][githubfake.TokenInstallation]-before.Requests["POST /graphql"][githubfake.TokenInstallation] != 1 ||
				after.Apps["SYNTHETIC"]-before.Apps["SYNTHETIC"] != 1 || after.Unhandled != before.Unhandled ||
				budget.Charged-before.Installations["inst-1"].GraphQL.Charged != row.cost ||
				len(budget.Windows) != 1 || budget.Windows[0].Used != budget.Charged ||
				answer.Header().Get("X-RateLimit-Used") != strconv.Itoa(budget.Charged) ||
				answer.Header().Get("X-RateLimit-Resource") != "graphql" ||
				answer.Header().Get("X-RateLimit-Limit") != strconv.Itoa(githubfake.GraphQLLimit) ||
				answer.Header().Get("X-RateLimit-Remaining") != strconv.Itoa(githubfake.GraphQLLimit-budget.Charged) ||
				answer.Header().Get("X-RateLimit-Reset") != strconv.FormatInt(budget.Windows[0].Reset.Unix(), 10) {
				t.Errorf("GraphQL answer %s %v changed counts from %+v to %+v; want one request and %d points together", answer.Body, answer.Header(), before, after, row.cost)
			}
			wantPriced, wantUnpriced := maps.Clone(before.GraphQLPricing.Priced), maps.Clone(before.GraphQLPricing.Unpriced)
			if row.kind == "" {
				wantUnpriced[sha256Hex(row.query)]++
			} else {
				wantPriced[row.kind]++
			}
			if after.GraphQLPricing.TableSHA256 != sha256Hex(table) || !maps.Equal(after.GraphQLPricing.Priced, wantPriced) ||
				!maps.Equal(after.GraphQLPricing.Unpriced, wantUnpriced) {
				t.Errorf("pricing %+v; want unchanged table hash, priced %v and unpriced %v in the charged request's snapshot", after.GraphQLPricing, wantPriced, wantUnpriced)
			}
		})
	}
	for _, credential := range []struct {
		name, bearer, class string
		spends              bool
	}{
		{"user", userToken, githubfake.TokenUser, true},
		{"App", issuer, githubfake.TokenAppJWT, false},
		{"unknown token", "ghs_mintedbynofake", githubfake.TokenUnknown, false},
		{"no token", "", githubfake.TokenNone, false},
	} {
		t.Run(credential.name, func(t *testing.T) {
			before := countsOf(t, base)
			encoded, err := json.Marshal(map[string]string{"query": query})
			if err != nil {
				t.Fatal(err)
			}
			request := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/graphql", bytes.NewReader(encoded))
			if credential.bearer != "" {
				request.Header.Set("Authorization", "Bearer "+credential.bearer)
			}
			finish := heldAfterAnswer(t, fake, request)
			if during := countsOf(t, base); !reflect.DeepEqual(during, before) {
				t.Errorf("an uncommitted %s query changed its snapshot from %+v to %+v", credential.name, before, during)
			}
			answer := finish()
			after := countsOf(t, base)
			wantRequests := maps.Clone(before.Requests["POST /graphql"])
			wantRequests[credential.class]++
			wantPriced := maps.Clone(before.GraphQLPricing.Priced)
			wantPriced["SYNTHETIC.rate-limit"]++
			wantApps := maps.Clone(before.Apps)
			if credential.class == githubfake.TokenAppJWT {
				wantApps["SYNTHETIC"]++
			}
			answered := decode[struct {
				Data struct {
					RateLimit struct{ Cost int } `json:"rateLimit"`
				} `json:"data"`
			}](t, answer.Body.Bytes())
			if answer.Code != http.StatusOK || answered.Data.RateLimit.Cost != 7 ||
				total(after)-total(before) != 1 || !maps.Equal(after.Requests["POST /graphql"], wantRequests) ||
				!maps.Equal(after.Apps, wantApps) || after.Unhandled != before.Unhandled ||
				!reflect.DeepEqual(after.Installations, before.Installations) || !after.Started.Equal(before.Started) ||
				after.GraphQLPricing.TableSHA256 != sha256Hex(table) ||
				!maps.Equal(after.GraphQLPricing.Priced, wantPriced) ||
				!maps.Equal(after.GraphQLPricing.Unpriced, before.GraphQLPricing.Unpriced) {
				t.Errorf("%s query answered %d %s and changed counts from %+v to %+v; want one classified request and no installation charge", credential.name, answer.Code, answer.Body, before, after)
			}
			if !credential.spends {
				for _, name := range []string{"Resource", "Used", "Limit", "Remaining", "Reset"} {
					if value := answer.Header().Get("X-RateLimit-" + name); value != "" {
						t.Errorf("%s query answered X-RateLimit-%s %q; want no budget header", credential.name, name, value)
					}
				}
				return
			}
			for name, want := range map[string]string{
				"Resource": "graphql", "Used": "7", "Limit": strconv.Itoa(githubfake.GraphQLLimit),
				"Remaining": strconv.Itoa(githubfake.GraphQLLimit - 7),
				"Reset":     strconv.FormatInt(after.Installations["inst-1"].GraphQL.Windows[0].Reset.Unix(), 10),
			} {
				if value := answer.Header().Get("X-RateLimit-" + name); value != want {
					t.Errorf("user query answered X-RateLimit-%s %q; want %q on the user's own budget", name, value, want)
				}
			}
		})
	}
}
