//go:build testhooks

package routes_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	apisearch "github.com/sjawhar/envoy/internal/dispatch/api/search"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/apptest/callerfixture"
)

type answeredSearch struct{ id, kind, hit string }

type wholeAnswer struct {
	status int
	header string
	body   string
}

var (
	openedTimes = regexp.MustCompile(`"opened_at":"[^"]*"`)
	waitedTimes = regexp.MustCompile(`"oldest_lacking_seconds":[0-9.]+`)
)

func wholeAnswerOf(response *httptest.ResponseRecorder, own ...string) wholeAnswer {
	if key := response.Header().Get(contracts.IdempotencyKeyHeader); key != "" {
		own = append(own, key, "KEY")
	}
	replace := strings.NewReplacer(append(own, "/api/v2", "/api/EITHER", "/api/internal", "/api/EITHER")...)
	headers := response.Header().Clone()
	headers["Vary"] = []string{strings.Join(headers.Values("Vary"), ", ")}
	var header strings.Builder
	_ = headers.Write(&header)
	body := openedTimes.ReplaceAllString(replace.Replace(response.Body.String()), `"opened_at":"THEN"`)
	return wholeAnswer{response.Code, replace.Replace(header.String()), waitedTimes.ReplaceAllString(body, `"oldest_lacking_seconds":0`)}
}

func (answer wholeAnswer) String() string {
	return fmt.Sprintf("%d %s\n%s", answer.status, strings.ReplaceAll(answer.header, "\r\n", "; "), answer.body)
}

// Huma reads the requests of the searches and of the server processes, and the RUM forward's module reads
// its own, so none of the five needs the server's decoder.
func TestTheDecoderReadsNoCallOfTheSearchesOrTheDeployment(t *testing.T) {
	t.Parallel()
	byHuma := map[string]bool{
		"GET /api/internal/search-records":        true,
		"PATCH /api/internal/search-records/{id}": true,
		"GET /api/internal/search-coverage":       true,
		"GET /api/internal/server-processes":      true,
		"POST /api/internal/rum/forward":          false,
	}
	for _, route := range apptest.Table(false) {
		name := route.Method + " " + route.Pattern
		want, ours := byHuma[name]
		if !ours {
			continue
		}
		delete(byHuma, name)
		if undecoded := route.Policy().Undecoded; route.HumaReads != want || undecoded == want {
			t.Errorf("%s: Huma reads it is %t and its module reads it is %t, want %t and %t", name, route.HumaReads, undecoded, want, !want)
		}
	}
	for name := range byHuma {
		t.Errorf("the server holds no %s", name)
	}
}

// TestTheSearchesAnswerAtTheirInternalAddressesAsAtTheOlderOnes sends the same requests, as each kind of
// caller, to the two addresses of an opened hit and to the two of the search coverage: the answers are
// one answer, and the hits that they store are the same. The two differ where a body or a query cannot be
// read, which each refuses in words of its own, where a body lacks a member, which the older address reads
// as an empty one that no hit has, and where a member is given twice or its name is in another case, which
// the older address takes. At the internal address a body that lacks a member is answered the same whether the
// search is stored or not.
func TestTheSearchesAnswerAtTheirInternalAddressesAsAtTheOlderOnes(t *testing.T) {
	t.Parallel()
	world := callerfixture.NewCallerWrites(t, callerfixture.CallerServer{}, apitest.NewServiceTokenIssuer(t), callerfixture.NewCallerIAP(t), callerfixture.CallerQuiet)
	project, _, _ := strings.Cut(world.Tour.Issue(t).Key, "-")
	target := callerfixture.CallerTarget{Project: project, Projects: []string{project}, Session: world.Session}
	send := func(t *testing.T, caller callerfixture.CapturedCaller, method, path, body string) *httptest.ResponseRecorder {
		t.Helper()
		asked := callerfixture.CallerSend{Method: method, Target: path}
		if method != http.MethodGet {
			asked.Raw, asked.ContentType = []byte(body), "application/json"
			asked.Header = http.Header{contracts.IdempotencyKeyHeader: {uuid.NewString()}}
		}
		response := httptest.NewRecorder()
		world.Handler.ServeHTTP(response, caller.Present(t, world, asked, target))
		return response
	}
	search := func(t *testing.T, caller callerfixture.CapturedCaller) (answeredSearch, bool) {
		t.Helper()
		response := send(t, caller, http.MethodGet, "/api/v2/search-results?q=toured+issue", "")
		if response.Code != http.StatusOK {
			return answeredSearch{}, false
		}
		answer := apitest.DecodeBody[apisearch.SearchResultsV2ForTest](t, response)
		testserver.AwaitBackgroundWrites(t, world.Served)
		if len(answer.Items) == 0 {
			return answeredSearch{}, false
		}
		return answeredSearch{answer.SearchID, answer.Items[0].Kind, answer.Items[0].ID}, true
	}
	stored := func(t *testing.T, search string) []string {
		t.Helper()
		rows, err := world.Database.Pool.Query(t.Context(), `
			select concat_ws(' ', rank, kind, item_id) from search_opened_hits where search_id = $1::uuid order by opened_at, id`, search)
		if err != nil {
			t.Fatal(err)
		}
		hits, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatal(err)
		}
		return hits
	}

	callers := callerfixture.CapturedCallers()
	alice := callers[slices.IndexFunc(callers, func(caller callerfixture.CapturedCaller) bool { return caller.Id == "cookie" })]
	var of [2]answeredSearch
	for index := range of {
		found := false
		if of[index], found = search(t, alice); !found {
			t.Fatal("the search of a toured issue as alice found no hit")
		}
	}
	const (
		itsHit      = "its hit, with a member that neither knows"
		withoutRank = "a body without a rank"
		noRecord    = "6f1d1c9e-5d0e-4b3a-9f0b-1a2b3c4d5e6f"
	)
	unread := []string{"INVALID_JSON", "INVALID_QUERY"}
	noSuchHit := []string{"OPENED_HIT_NOT_AT_RANK", "SEARCH_RECORD_NOT_FOUND", "SEARCH_RECORD_NOT_YOURS"}
	noted, compared, differed := 0, 0, map[string]int{}
	for _, caller := range callers {
		if len(caller.Only) > 0 {
			continue
		}
		t.Run(caller.Id, func(t *testing.T) {
			older, internal := send(t, caller, http.MethodGet, "/api/v2/search-coverage", ""), send(t, caller, http.MethodGet, "/api/internal/search-coverage", "")
			if was, is := wholeAnswerOf(older), wholeAnswerOf(internal); was != is {
				t.Errorf("the coverage: the older address answered %s\nthe internal one %s", was, is)
			}
			searches, own := of, true
			for index := range searches {
				made, found := search(t, caller)
				if own = own && found; found {
					searches[index] = made
				}
			}
			if !own {
				searches = of
			}
			unranked := func(s answeredSearch) string { return fmt.Sprintf(`{"kind":%q,"id":%q}`, s.kind, s.hit) }
			var unrankedAnswers []wholeAnswer
			bodyOf := func(search answeredSearch, rank string, more string) string {
				return fmt.Sprintf(`{"kind":%q,"id":%q,"rank":%s%s}`, search.kind, search.hit, rank, more)
			}
			for _, asked := range []struct {
				name  string
				id    string
				body  func(answeredSearch) string
				older []string
			}{
				{name: "a hit at another rank", body: func(s answeredSearch) string { return bodyOf(s, "70", "") }},
				{name: "a hit of no record", id: noRecord, body: func(s answeredSearch) string { return bodyOf(s, "1", "") }},
				{name: "a hit of an id that is no uuid", id: "S-1", body: func(s answeredSearch) string { return bodyOf(s, "1", "") }},
				{name: "a query key that neither knows", id: "S-1?colour=red", body: func(s answeredSearch) string { return bodyOf(s, "1", "") }},
				{name: "a query that does not decode", id: "S-1?colour=%zz", body: func(s answeredSearch) string { return bodyOf(s, "1", "") }, older: unread},
				{name: "a body that is no JSON", body: func(answeredSearch) string { return `{"kind":` }, older: unread},
				{name: withoutRank, body: unranked, older: noSuchHit},
				{name: withoutRank, id: noRecord, body: unranked, older: noSuchHit},
				{name: "a rank that is a text", body: func(s answeredSearch) string { return bodyOf(s, `"1"`, "") }, older: unread},
				{name: itsHit, body: func(s answeredSearch) string { return bodyOf(s, "1", `,"colour":"red"`) }},
			} {
				var answers [2]*httptest.ResponseRecorder
				var whole [2]wholeAnswer
				for index, address := range [2]struct{ method, path string }{
					{http.MethodPost, "/api/v2/search-records/%s/opened-hits"}, {http.MethodPatch, "/api/internal/search-records/%s"},
				} {
					id, query, _ := strings.Cut(asked.id, "?")
					if id == "" {
						id = searches[index].id
					}
					path := fmt.Sprintf(address.path, id)
					if query != "" {
						path += "?" + query
					}
					answers[index] = send(t, caller, address.method, path, asked.body(searches[index]))
					whole[index] = wholeAnswerOf(answers[index], searches[index].id, "SEARCH", path, "ADDRESS")
				}
				compared++
				if asked.name == withoutRank {
					unrankedAnswers = append(unrankedAnswers, whole[1])
				}
				var codes [2]string
				for index, answer := range answers {
					var refusal struct{ Code string }
					_ = json.Unmarshal(answer.Body.Bytes(), &refusal)
					codes[index] = refusal.Code
				}
				if codes[1] == "INVALID_INPUT" && slices.Contains(asked.older, codes[0]) {
					differed[codes[0]]++
					if !slices.Contains(unread, codes[0]) {
						continue
					}
					whole[0].body, whole[1].body = "", ""
				}
				if whole[0] != whole[1] {
					t.Errorf("%s: the older address answered %s\nthe internal one %s", asked.name, whole[0], whole[1])
				}
				if asked.name == itsHit && answers[1].Code == http.StatusCreated {
					noted++
				}
			}
			if its, none := unrankedAnswers[0], unrankedAnswers[1]; its != none {
				t.Errorf("%s: the internal address answered %s\nand of no record %s", withoutRank, its, none)
			}
			if was, is := stored(t, searches[0].id), stored(t, searches[1].id); own && !slices.Equal(was, is) {
				t.Errorf("the older address stored %q, and the internal one %q", was, is)
			}
		})
	}
	if noted == 0 || noted == compared {
		t.Errorf("%d of %d requests noted a hit: the callers are not of both kinds", noted, compared)
	}
	for _, code := range append(unread, "OPENED_HIT_NOT_AT_RANK") {
		if differed[code] == 0 {
			t.Errorf("the answers that each address words its own way were %v, want one at least that the older address refuses with %s", differed, code)
		}
	}

	for name, body := range map[string]string{
		"a member given twice":            `{"kind":%q,"id":%q,"rank":70,"rank":1}`,
		"a member's name in another case": `{"Kind":%q,"id":%q,"rank":1}`,
	} {
		for index, address := range []struct {
			method, path string
			status       int
		}{
			{http.MethodPost, "/api/v2/search-records/%s/opened-hits", http.StatusCreated},
			{http.MethodPatch, "/api/internal/search-records/%s", http.StatusBadRequest},
		} {
			response := send(t, alice, address.method, fmt.Sprintf(address.path, of[index].id), fmt.Sprintf(body, of[index].kind, of[index].hit))
			if response.Code != address.status {
				t.Errorf("%s: %s %s answered %d %s, want %d", name, address.method, address.path, response.Code, response.Body, address.status)
			}
		}
	}
}
