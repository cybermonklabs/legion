//go:build testhooks

package search_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/kepttriggers"
)

var lackingSeconds = regexp.MustCompile(`"oldest_lacking_seconds":\d+`)

func withoutLackingSeconds(text []byte) string {
	return string(lackingSeconds.ReplaceAll(text, []byte(`"oldest_lacking_seconds":0`)))
}

func splitCoverage(t *testing.T, response *httptest.ResponseRecorder) (list, coverage string) {
	t.Helper()
	body := bytes.TrimSpace(response.Body.Bytes())
	at := bytes.LastIndex(body, []byte(`,"coverage":`))
	if at < 0 {
		return string(body), ""
	}
	members := apitest.DecodeBody[map[string]json.RawMessage](t, response)
	return string(body[:at]) + "}", string(members["coverage"])
}

func TestTheInternalSearchRecordsAreThePublicListWithTheCoverageAskedFor(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{Embedder: &apitest.FakeEmbedder{}})
	rig.Broker.Says("daemon", testserver.LiveDaemonTokenOf(rig.Caller.Jkt, apitest.BrokerTestProject))
	rig.Broker.Says("another-daemon", testserver.LiveDaemonTokenOf(rig.Caller.Jkt, apitest.PrivateTestProject))
	rig.Broker.Says("read-only", apitest.ReadOnlyToken(rig.Caller.Jkt))
	rig.Broker.Says("no-person", apitest.ServiceOnlyToken(rig.Caller.Jkt))
	open := rig.Issue(t, apitest.BrokerTestProject, "Of the public project", nil)
	hidden := rig.Issue(t, apitest.PrivateTestProject, "Of the hidden project", nil)
	rig.MakePrivate(t)
	const restricted = "restricted@other.example"
	testserver.SeedMember(t, rig.Database, rig.Deps, restricted, string(model.MemberRestricted), apitest.BrokerTestProject)
	from := time.Date(2026, 11, 22, 0, 0, 0, 0, time.UTC)
	seeded := func(hour int, caller, issue, filters string) apitest.SeededSearchRecord {
		return apitest.SeededSearchRecord{At: from.Add(time.Duration(hour) * time.Hour), CallerID: caller, Filters: filters,
			Kinds: []string{"issue"}, Ids: []string{issue}}
	}
	records := apitest.SeedSearchRecords(t, rig.Database,
		seeded(1, apitest.BrokerTestPerson, open, `{"projects":["`+apitest.BrokerTestProject+`"]}`),
		seeded(2, apitest.BrokerTestPerson, hidden, `{"projects":["`+apitest.PrivateTestProject+`"]}`),
		seeded(3, "mallory@example.com", open, `{"projects":["`+apitest.BrokerTestProject+`"]}`))

	token := func(name string) func(string) *httptest.ResponseRecorder {
		return func(path string) *httptest.ResponseRecorder { return rig.Send(t, name, http.MethodGet, path, nil) }
	}
	person := func(login string) func(string) *httptest.ResponseRecorder {
		return func(path string) *httptest.ResponseRecorder {
			request := apitest.BrokerRequest(t, http.MethodGet, path, nil, "", "")
			if login != "" {
				request = apitest.WithPerson(request, login)
			}
			return rig.Serve(request)
		}
	}
	window := url.Values{"from": {from.Format(time.RFC3339)}, "to": {from.Add(24 * time.Hour).Format(time.RFC3339)}}
	with := func(more url.Values) string {
		query := url.Values{}
		for _, values := range []url.Values{window, more} {
			for key, value := range values {
				query[key] = value
			}
		}
		return "?" + query.Encode()
	}
	covered := 0
	for _, sent := range []struct {
		name     string
		ask      func(string) *httptest.ResponseRecorder
		list     int
		coverage int
		records  []string
	}{
		{"the owner of the hidden project", person(apitest.BrokerTestPerson), http.StatusOK, http.StatusOK, records},
		{"a person who does not see the hidden project", person("mallory@example.com"), http.StatusOK, http.StatusNotFound, []string{records[0], records[2]}},
		{"a restricted member of the public project", person(restricted), http.StatusOK, http.StatusNotFound, []string{records[0], records[2]}},
		{"a daemon", token("daemon"), http.StatusOK, http.StatusNotFound, nil},
		{"another project's daemon", token("another-daemon"), http.StatusOK, 0, nil},
		{"a read-only token", token("read-only"), http.StatusOK, 0, nil},
		{"a service with no person", token("no-person"), http.StatusOK, 0, nil},
		{"nobody", person(""), http.StatusUnauthorized, http.StatusUnauthorized, nil},
	} {
		for _, query := range []string{with(nil), with(url.Values{"limit": {"1"}, "offset": {"1"}}), with(url.Values{"source": {"answerer"}}), "",
			with(url.Values{"before": {from.Add(3*time.Hour).Format(time.RFC3339Nano) + "," + records[2]}}), with(url.Values{"after": {"never"}})} {
			public, internal := sent.ask("/api/v2/search-records"+query), sent.ask("/api/internal/search-records"+query)
			if public.Code != internal.Code || public.Body.String() != internal.Body.String() {
				t.Errorf("%s, %q: the public address answered %d %s, and the internal one %d %s", sent.name, query,
					public.Code, public.Body.String(), internal.Code, internal.Body.String())
			}
		}
		alone := sent.ask("/api/v2/search-records" + with(nil))
		if alone.Code != sent.list {
			t.Errorf("%s: the list answered %d %s, want %d", sent.name, alone.Code, alone.Body.String(), sent.list)
		}
		if sent.records != nil {
			if got := searchRecordIDs(apitest.DecodeBody[searchRecordsAnswer](t, alone)); !slices.Equal(got, sent.records) {
				t.Errorf("%s reads the records %v, want %v", sent.name, got, sent.records)
			}
		}

		coverage, both := sent.ask("/api/v2/search-coverage"), sent.ask("/api/internal/search-records"+with(url.Values{"include": {"coverage"}}))
		if sent.coverage != 0 && coverage.Code != sent.coverage {
			t.Errorf("%s: the coverage answered %d %s, want %d", sent.name, coverage.Code, coverage.Body.String(), sent.coverage)
		}
		if both.Code != coverage.Code {
			t.Errorf("%s: the list with its coverage answered %d %s, want %d as the coverage alone", sent.name, both.Code, both.Body.String(), coverage.Code)
			continue
		}
		if coverage.Code != http.StatusOK {
			if both.Body.String() != coverage.Body.String() {
				t.Errorf("%s: the list with its coverage is refused %s, want the refusal of the coverage: %s", sent.name, both.Body.String(), coverage.Body.String())
			}
			continue
		}
		covered++
		list, part := splitCoverage(t, both)
		if want := string(bytes.TrimSpace(alone.Body.Bytes())); list != want {
			t.Errorf("%s: with its coverage the list is %s, want the list alone: %s", sent.name, list, want)
		}
		if got, want := withoutLackingSeconds([]byte(part)), withoutLackingSeconds(bytes.TrimSpace(coverage.Body.Bytes())); got != want {
			t.Errorf("%s: the coverage is %s, want the coverage alone: %s", sent.name, got, want)
		}
	}
	if covered == 0 {
		t.Error("no caller read the coverage, so it was not compared")
	}

	owner := person(apitest.BrokerTestPerson)
	for query, code := range map[string]string{
		"?include=coverage":                                  apicode.SearchRecordsWindowOver24Hours.Name(),
		with(url.Values{"include": {"everything"}}):          apicode.InvalidQuery.Name(),
		with(url.Values{"include": {"coverage"}, "x": {""}}): apicode.QueryKeyUnknown.Name(),
	} {
		if refused := owner("/api/internal/search-records" + query); refused.Code != http.StatusBadRequest || apitest.GateRefusalOf(refused).Code != code {
			t.Errorf("%q answered %d %s, want 400 %s", query, refused.Code, refused.Body.String(), code)
		}
	}
	if refused := owner("/api/v2/search-records" + with(url.Values{"include": {"coverage"}})); refused.Code != http.StatusBadRequest ||
		apitest.GateRefusalOf(refused).Code != apicode.QueryKeyUnknown.Name() {
		t.Errorf("the public address answered an include %d %s, want %s", refused.Code, refused.Body.String(), apicode.QueryKeyUnknown.Name())
	}
}

func TestTheInternalSearchRecordsKeepTheCoveragesRefusal(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	if _, err := database.Pool.Exec(t.Context(), kepttriggers.DropSQL); err != nil {
		t.Fatalf("drop the kept count triggers: %v", err)
	}
	window := "?from=2026-11-22T00:00:00Z&to=2026-11-23T00:00:00Z"
	alone := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/search-coverage", nil, "alice")
	both := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/internal/search-records"+window+"&include=coverage", nil, "alice")
	if both.Code != http.StatusServiceUnavailable || apitest.GateRefusalOf(both).Code != apicode.SearchCoverageNotFilled.Name() || both.Body.String() != alone.Body.String() {
		t.Errorf("the list with its coverage answered %d %s, want the coverage's refusal: %d %s", both.Code, both.Body.String(), alone.Code, alone.Body.String())
	}
	if list := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/internal/search-records"+window, nil, "alice"); list.Code != http.StatusOK {
		t.Errorf("the list alone answered %d %s, want 200", list.Code, list.Body.String())
	}
}
