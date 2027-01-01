//go:build testhooks

package search_test

import (
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/search/searchkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
)

var privateProjectOutsiders = []string{"bob", "bob-agent", "agent"}

var privateProjectRoutes = []string{"/api/v1/search/results", "/api/v2/search-results"}

func seedPrivateProjectNumbers(t *testing.T, vault bool, lists searchkit.SearchKeywordListsForTest) (testserver.ProjectAccessFixture, string) {
	t.Helper()
	f := testserver.SeedProjectAccessOn(t, vault, serverOnLists(lists).SearchTestOptions)
	f.Embedder.Vectors[searchedRunID] = apitest.QueryVector()
	for _, project := range []string{"WHARF", "XEBEC", "YAWL"} {
		apitest.CreateInteractionIssue(t, f.Handler, project, "Notes of "+project, "Notes on the quay.")
	}
	for _, shelf := range []string{"one", "two", "three", "four"} {
		key := apitest.CreateSearchIssue(t, f.Handler, "OPEN", "Shelf "+shelf+" moved from VAULT-1", "The vault1 shelf.")
		apitest.CreateThreadComment(t, f.Handler, key, map[string]any{"body": "Run " + searchedRunID + " checked shelf " + shelf + "."}, "alice")
	}
	apitest.CreateThreadComment(t, f.Handler, "OPEN-1", map[string]any{"body": "Run " + searchedRunID + " passed."}, "alice")
	run := ""
	if vault {
		run = "comment " + apitest.CreateThreadComment(t, f.Handler, "VAULT-1", map[string]any{"body": "Run " + searchedRunID + " failed."}, "alice").ID
		f.Items["VAULT"] = append(f.Items["VAULT"], run)
	}
	testserver.AwaitBackgroundWrites(t, f.Served)
	apitest.DrainSearchItems(t, t.Context(), f.Database)
	return f, run
}

func namesAPublicProject(names []string) bool {
	return slices.ContainsFunc(names, func(name string) bool { return strings.HasPrefix(name, "OPEN") || strings.HasPrefix(name, "WHARF") })
}

func ofProject(hit displaymodel.SearchResult, project string) bool {
	return hit.Owner.Project == project || strings.HasPrefix(hit.Owner.Key, project+"-")
}

func tiesAsSets(placed []string) []string {
	held := slices.Clone(placed)
	for start := 0; start < len(held); {
		score, _, _ := strings.Cut(held[start], " ")
		end := start + 1
		for end < len(held) && strings.HasPrefix(held[end], score+" ") {
			end++
		}
		slices.Sort(held[start:end])
		start = end
	}
	return held
}

func requireAsNeverWritten(t *testing.T, held testserver.ProjectAccessFixture, reader, target, baseline string, got, never apitest.ProjectAccessAnswer) {
	t.Helper()
	for _, hit := range got.Hits {
		if slices.Contains(held.Items["VAULT"], hit) {
			t.Errorf("%s reads VAULT's %s at %s", reader, hit, target)
		}
	}
	if namesVault(got.Named) {
		t.Errorf("%s reads hits that name VAULT at %s: %v", reader, target, got.Named)
	}
	if got.Total != never.Total || got.Reachable != never.Reachable || len(got.Hits) != len(never.Hits) || got.Degraded != never.Degraded {
		t.Errorf("%s reads %d hits, total %d, reachable %d, degraded %q at %s; %s reads %d, %d, %d, %q",
			reader, len(got.Hits), got.Total, got.Reachable, got.Degraded, target, baseline, len(never.Hits), never.Total, never.Reachable, never.Degraded)
	}
	if !slices.Equal(tiesAsSets(got.Placed), tiesAsSets(never.Placed)) {
		t.Errorf("%s reads hits placed %v at %s; %s reads %v (in answer order, those of one score as a set: their next keys, updated_at and id, differ between two worlds)",
			reader, got.Placed, target, baseline, never.Placed)
	}
	if got.Degraded != "" || never.Degraded != "" {
		t.Errorf("%s reads at %s an answer degraded %q, and %s reads %q; want two full reads", reader, target, got.Degraded, baseline, never.Degraded)
	}
}

func requirePublicHit(t *testing.T, reader, target string, got apitest.ProjectAccessAnswer) {
	t.Helper()
	if !namesAPublicProject(got.Named) {
		t.Errorf("%s reads %v at %s, want a hit of OPEN or WHARF, so that the read is one that answers", reader, got.Hits, target)
	}
}

func requireEachPageAsNeverWritten(t *testing.T, held, absent testserver.ProjectAccessFixture, private string, queries ...string) {
	t.Helper()
	first, later := "&limit=3", "&limit=3&offset=3"
	for _, query := range queries {
		for _, route := range privateProjectRoutes {
			// Not parallel: a parallel read waits behind the binary's other tests, and the time of this test counts the wait.
			t.Run(route+"?"+query, func(t *testing.T) {
				for _, page := range []string{first, later} {
					target := route + "?" + query + page
					never := absent.Search(t, target, "bob")
					if page == later && len(never.Hits) == 0 {
						t.Errorf("bob reads no hit at %s where VAULT was never written, so that page compares no hit", target)
					}
					for _, reader := range privateProjectOutsiders {
						got := held.Search(t, target, reader)
						requireAsNeverWritten(t, held, reader, target, "bob where VAULT was never written", got, never)
						if page == first {
							requirePublicHit(t, reader, target, got)
						}
					}
					alice := held.Search(t, target, "alice")
					if alice.Total == never.Total || alice.Degraded != "" {
						t.Errorf("alice reads a total of %d, degraded %q, at %s, as bob reads where VAULT was never written: want a full read that counts VAULT's items for the person who may read them",
							alice.Total, alice.Degraded, target)
					}
					if page == first && !slices.Contains(alice.Hits, private) {
						t.Errorf("alice reads %v at %s, want VAULT's %s among them: the search finds it for the person who may read it", alice.Hits, target, private)
					}
				}
			})
		}
	}
}

// TestAPlainNumberOfAPrivateProjectsIssueAnswersAsIfThatProjectWereNeverWritten: a search for a
// plain number, alone and with VAULT as the project its number is read in (number_project), leads
// with the issues of that number only where its caller may read their project
// (searchOwnIssueKeys). VAULT is private and alice's; WHARF, a public project whose key sorts after
// VAULT's, holds an issue of the same number, so a hidden key among the number's keys would move
// WHARF-1's rank. bob, a full member, his agent, and alice's agent, whose token names OPEN alone,
// read on the first page and on a later one the hits in answer order, those of one score as a set,
// each with its score and snippet, the total, reachable count and degraded mark that bob reads where
// VAULT was never written, with a public hit on the first page and a hit on the later page of each
// query; alice finds VAULT-1 on the first page, and on each page a total other than bob's.
func TestAPlainNumberOfAPrivateProjectsIssueAnswersAsIfThatProjectWereNeverWritten(t *testing.T) {
	t.Parallel()
	aPlainNumberAnswersAsIfThatProjectWereNeverWritten(t, kindLists)
}

// TestAPlainNumberOfAPrivateProjectsIssueAnswersAsIfThatProjectWereNeverWrittenOnTheOneKeywordList reads
// the same pages with DISPATCH_SEARCH_KEYWORD_LIST=one.
func TestAPlainNumberOfAPrivateProjectsIssueAnswersAsIfThatProjectWereNeverWrittenOnTheOneKeywordList(t *testing.T) {
	t.Parallel()
	aPlainNumberAnswersAsIfThatProjectWereNeverWritten(t, oneList)
}

func aPlainNumberAnswersAsIfThatProjectWereNeverWritten(t *testing.T, lists searchkit.SearchKeywordListsForTest) {
	t.Helper()
	held, _ := seedPrivateProjectNumbers(t, true, lists)
	absent, _ := seedPrivateProjectNumbers(t, false, lists)
	requireEachPageAsNeverWritten(t, held, absent, "issue VAULT-1", "q=1", "q=1&number_project=VAULT")
	requireOnlyTheOneKeywordListRead(t, lists, held, absent)
}

// TestARunIDAPrivateProjectsCommentHoldsAnswersAsIfThatProjectWereNeverWritten: a bare run ID, a
// number of ten digits or more, lists the items that hold it first, read from the fused legs and
// their totals (search_exact_number.go). A comment of VAULT, private and alice's, holds the run ID
// beside five comments of OPEN. bob, a full member, his agent, and alice's agent, whose token names
// OPEN alone, read on the first page and on a later one, with meaning and by keywords alone, the hits
// in answer order, those of one score as a set, each with its score and snippet, the total,
// reachable count and degraded mark that bob reads where VAULT was never written, with a public hit
// on the first page and a hit on the later page of each query; alice finds VAULT's comment on the
// first page, and on each page a total other than bob's.
func TestARunIDAPrivateProjectsCommentHoldsAnswersAsIfThatProjectWereNeverWritten(t *testing.T) {
	t.Parallel()
	held, run := seedPrivateProjectNumbers(t, true, kindLists)
	absent, _ := seedPrivateProjectNumbers(t, false, kindLists)
	requireEachPageAsNeverWritten(t, held, absent, run, "q="+searchedRunID, "q="+searchedRunID+"&keywords_only=true")
}

// TestAnIssueKeyOfAPrivateProjectAnswersAsIfThatProjectWereNeverWritten: a search for VAULT-1, as a
// key, as a compact key and as a key among issues alone, which reads the key's issue first where its
// caller may read the key's project (searchIssueKey, the named-key leg). Four OPEN issues name the
// key in their title and its compact form vault1 in their body, so that a reader who may not read
// VAULT still finds something. bob, a full member, his agent, and alice's agent, whose token names
// OPEN alone, read on the first page and on a later one the hits in answer order, those of one score
// as a set, each with its score and snippet, the total, reachable count and degraded mark that bob
// reads where VAULT was never written, with a public hit on the first page and a hit on the later
// page of each query; alice finds VAULT-1 on the first page, and on each page a total other than
// bob's.
func TestAnIssueKeyOfAPrivateProjectAnswersAsIfThatProjectWereNeverWritten(t *testing.T) {
	t.Parallel()
	held, _ := seedPrivateProjectNumbers(t, true, kindLists)
	absent, _ := seedPrivateProjectNumbers(t, false, kindLists)
	requireEachPageAsNeverWritten(t, held, absent, "issue VAULT-1", "q=VAULT-1", "q=vault1", "q=VAULT-1&kind=issue")
}

// TestAnAskOfNoProjectOnAPrivateProjectsSessionAnswersAsIfThatProjectWereNeverWritten: an ask on the
// file of an agent conversation names no issue and no project, so a search reads it by its owner's
// rule (access.ItemOwnerClause: the conversation's session), with meaning
// (searchMeaningAskOwnerRule) and by keywords alone. The session wrote in VAULT, private and
// alice's, and is alice's. bob, a full member who may not read VAULT, his agent, and alice's agent,
// whose token names OPEN alone, read with the ask, at v1 and v2, the hits, ranks, total, reachable
// count and degraded mark they read before it was written, each with a public hit; alice reads the
// ask.
func TestAnAskOfNoProjectOnAPrivateProjectsSessionAnswersAsIfThatProjectWereNeverWritten(t *testing.T) {
	t.Parallel()
	f := testserver.SeedProjectAccess(t, true)
	apitest.SeedExec(t, f.Database, "place the conversation's session in VAULT and tie it to alice", `
		with placed as (
			insert into session_projects (session_id, project_key) values ($1, 'VAULT')
		), tied as (
			insert into session_owners (session_id, login) values ($1, 'alice')
		)
		insert into session_projects_filled default values on conflict do nothing`, apitest.ConversationSession)
	word := url.QueryEscape(apitest.ProjectAccessWord)
	var targets []string
	for _, route := range privateProjectRoutes {
		targets = append(targets, route+"?q="+word, route+"?q="+word+"&keywords_only=true")
	}
	before := map[string]apitest.ProjectAccessAnswer{}
	for _, target := range targets {
		for _, reader := range privateProjectOutsiders {
			before[reader+" "+target] = f.Search(t, target, reader)
		}
	}
	ask := uuid.NewString()
	apitest.SeedExec(t, f.Database, "an ask on a conversation's file", `
		with file as (
			insert into artifacts (session_id, slug, name, kind, created_by)
			values ($1, 'shed-png', 'shed.png', 'image', jsonb_build_object('kind', 'session', 'id', $1::text))
			returning id)
		insert into asks (id, artifact_id, author, question)
		select $2::uuid, id, jsonb_build_object('kind', 'session', 'id', $1::text), 'Which shed holds the `+apitest.ProjectAccessWord+`?' from file`,
		apitest.ConversationSession, ask)
	if indexed, err := refs.IndexOwedItemBlocks(t.Context(), f.Database.Pool.Begin, refs.OwedItemBlock{Kind: refs.ItemAsk, ID: ask}, apitest.TestOrigins); err != nil || !indexed {
		t.Fatalf("index the parts of the ask on the conversation's file = %v (%v), want them indexed", indexed, err)
	}
	apitest.EmbedWindowsAs(t, f.Database, f.Embedder, "ask_part", "ask/"+ask, apitest.AngledVector(0.95, 40))
	apitest.ProcessAllPending(t, f.Database, f.Embedder)
	apitest.DrainSearchItems(t, t.Context(), f.Database)
	for _, target := range targets {
		// Not parallel: a parallel read waits behind the binary's other tests, and the time of this test counts the wait.
		t.Run(target, func(t *testing.T) {
			for _, reader := range privateProjectOutsiders {
				got := f.Search(t, target, reader)
				if slices.Contains(got.Hits, "ask "+ask) {
					t.Errorf("%s reads the ask on the conversation's file at %s", reader, target)
				}
				requireAsNeverWritten(t, f, reader, target, reader+" before the ask was written", got, before[reader+" "+target])
				requirePublicHit(t, reader, target, got)
			}
			if alice := f.Search(t, target, "alice"); !slices.Contains(alice.Hits, "ask "+ask) {
				t.Errorf("alice reads %v at %s, want the ask on the conversation's file among them", alice.Hits, target)
			}
		})
	}
}

func privateProjectRequest(t *testing.T, f testserver.ProjectAccessFixture, method, target, login string, body any) *httptest.ResponseRecorder {
	t.Helper()
	request := f.Request(t, method, target, login, body)
	if method == http.MethodPost {
		request.Header.Set(contracts.IdempotencyKeyHeader, uuid.NewString())
	}
	response := httptest.NewRecorder()
	f.Handler.ServeHTTP(response, request)
	return response
}

func relatedExcluding(t *testing.T, f testserver.ProjectAccessFixture, route, project, login, name, key string) *httptest.ResponseRecorder {
	t.Helper()
	query := url.Values{"title": {apitest.ProjectAccessWord}, name: {key}}
	body := map[string]any{"title": apitest.ProjectAccessWord, name: key}
	if name == "exclude_issues" {
		body[name] = []string{key}
	}
	switch route {
	case "GET v1":
		return privateProjectRequest(t, f, http.MethodGet, "/api/v1/projects/"+project+"/related?"+query.Encode(), login, nil)
	case "POST v1":
		return privateProjectRequest(t, f, http.MethodPost, "/api/v1/projects/"+project+"/related", login, body)
	}
	return privateProjectRequest(t, f, http.MethodPost, "/api/v2/projects/"+project+"/related-searches?include=other_projects", login, body)
}

// TestARelatedCheckAnswersAHiddenExcludedIssueAsOneThatDoesNotExist: the related-item check of OPEN
// refuses an issue to leave out that is no issue of OPEN, and names an issue of a project its caller
// may not read as one that does not exist (requireProjectIssue), at GET v1, POST v1 and POST v2.
// bob, a full member, his agent, and alice's agent, whose token names OPEN alone, read for VAULT-1,
// an issue of VAULT, private and alice's, the status and body they read for VAULT-404, which no
// project holds, and for NOWHERE-1, of a project nobody holds, for exclude_issue and for
// exclude_issues, and each reads the check of OPEN that leaves out OPEN-2 with a public hit, without
// OPEN-2 and with no item of VAULT; alice reads VAULT-1 refused as an issue that is not OPEN's,
// VAULT's answered question in the check of OPEN at the two POST routes, which offer other projects'
// answers, and the check of VAULT that leaves VAULT-1 out with an item of VAULT.
func TestARelatedCheckAnswersAHiddenExcludedIssueAsOneThatDoesNotExist(t *testing.T) {
	t.Parallel()
	f := testserver.SeedProjectAccess(t, true)
	shelf := apitest.CreateSearchIssue(t, f.Handler, "OPEN", "The "+apitest.ProjectAccessWord+" shelf", "Notes on the shelf.")
	for _, route := range []string{"GET v1", "POST v1", "POST v2"} {
		// Not parallel: a parallel read waits behind the binary's other tests, and the time of this test counts the wait.
		t.Run(route, func(t *testing.T) {
			for _, reader := range append(slices.Clone(privateProjectOutsiders), "alice") {
				public := relatedExcluding(t, f, route, "OPEN", reader, "exclude_issue", shelf)
				if public.Code != http.StatusOK {
					t.Fatalf("%s's check of OPEN leaving out %s: status=%d body=%s", reader, shelf, public.Code, public.Body.String())
				}
				offered := suggestionItems(apitest.DecodeBody[displaymodel.Suggestions](t, public))
				if !slices.ContainsFunc(offered, func(item string) bool { return strings.HasSuffix(item, " OPEN") }) ||
					slices.ContainsFunc(offered, func(item string) bool { return strings.HasPrefix(item, "issue "+shelf+" ") }) {
					t.Errorf("%s's check of OPEN leaving out %s offers %v, want an item of OPEN and not the issue left out", reader, shelf, offered)
				}
				if reader != "alice" && namesVault(offered) {
					t.Errorf("%s's check of OPEN leaving out %s offers %v, which names VAULT", reader, shelf, offered)
				}
				if reader == "alice" && route != "GET v1" && !namesVault(offered) {
					t.Errorf("alice's check of OPEN leaving out %s offers %v, want VAULT's answered question: the check finds it for the person who may read it", shelf, offered)
				}
				for _, name := range []string{"exclude_issue", "exclude_issues"} {
					hidden := relatedExcluding(t, f, route, "OPEN", reader, name, "VAULT-1")
					missing := relatedExcluding(t, f, route, "OPEN", reader, name, "VAULT-404")
					nowhere := relatedExcluding(t, f, route, "OPEN", reader, name, "NOWHERE-1")
					if hidden.Code != http.StatusBadRequest || missing.Code != http.StatusBadRequest || nowhere.Code != http.StatusBadRequest {
						t.Errorf("%s's check of OPEN with %s VAULT-1 answers %d, with VAULT-404 %d, with NOWHERE-1 %d; want 400 for each", reader, name, hidden.Code, missing.Code, nowhere.Code)
					}
					answersAs := func(other *httptest.ResponseRecorder, key string) bool {
						return hidden.Code == other.Code && strings.ReplaceAll(hidden.Body.String(), "VAULT-1", key) == other.Body.String()
					}
					if reader == "alice" && name == "exclude_issue" {
						if answersAs(missing, "VAULT-404") || !strings.Contains(hidden.Body.String(), "exclude_issue VAULT-1 is not an issue of project OPEN") {
							t.Errorf("alice's check of OPEN with exclude_issue VAULT-1 answers %s; want VAULT-1 named as an issue that is not OPEN's, unlike VAULT-404, which nobody holds (%s)", hidden.Body.String(), missing.Body.String())
						}
						continue
					}
					if !answersAs(missing, "VAULT-404") || !answersAs(nowhere, "NOWHERE-1") {
						t.Errorf("%s's check of OPEN with %s VAULT-1 answers %d %s; with VAULT-404, an issue nobody holds, %d %s; with NOWHERE-1, of a project nobody holds, %d %s",
							reader, name, hidden.Code, hidden.Body.String(), missing.Code, missing.Body.String(), nowhere.Code, nowhere.Body.String())
					}
				}
			}
			own := relatedExcluding(t, f, route, "VAULT", "alice", "exclude_issue", "VAULT-1")
			if own.Code != http.StatusOK {
				t.Fatalf("alice's check of VAULT leaving out VAULT-1: status=%d body=%s", own.Code, own.Body.String())
			}
			offered := suggestionItems(apitest.DecodeBody[displaymodel.Suggestions](t, own))
			if !slices.ContainsFunc(offered, func(item string) bool { return strings.HasSuffix(item, " VAULT") }) ||
				slices.ContainsFunc(offered, func(item string) bool { return strings.HasPrefix(item, "issue VAULT-1 ") }) {
				t.Errorf("alice's check of VAULT leaving out VAULT-1 offers %v, want an item of VAULT and not the issue left out", offered)
			}
		})
	}
}

var searchRecordVersions = []string{"/api/v1", "/api/v2"}

func privateProjectSearch(t *testing.T, f testserver.ProjectAccessFixture, target, login string) (string, []displaymodel.SearchResult) {
	t.Helper()
	response := privateProjectRequest(t, f, http.MethodGet, target, login, nil)
	search := apitest.SearchIDOf(t, login+" "+target, response)
	answer := apitest.DecodeBody[displaymodel.SearchResponse](t, response)
	if answer.Degraded != "" {
		t.Fatalf("%s's search %s is degraded %q, want a full read", login, target, answer.Degraded)
	}
	return search, answer.Results
}

func openHitAs(t *testing.T, f testserver.ProjectAccessFixture, version, login, search, kind, id string, rank int) *httptest.ResponseRecorder {
	t.Helper()
	return privateProjectRequest(t, f, http.MethodPost, version+"/search-records/"+search+"/opened-hits",
		login, map[string]any{"kind": kind, "id": id, "rank": rank})
}

func recordsOf(t *testing.T, f testserver.ProjectAccessFixture, version, login string) map[string]searchRecordAnswer {
	t.Helper()
	now := time.Now().UTC()
	target := version + "/search-records?" + url.Values{
		"from": {now.Add(-time.Hour).Format(time.RFC3339Nano)}, "to": {now.Add(time.Hour).Format(time.RFC3339Nano)}}.Encode()
	response := privateProjectRequest(t, f, http.MethodGet, target, login, nil)
	if response.Code != http.StatusOK {
		t.Fatalf("GET %s as %s answered %d %s, want 200", target, login, response.Code, response.Body.String())
	}
	page := apitest.DecodeBody[searchRecordsAnswer](t, response)
	if len(page.Items) >= page.Limit || page.Total == nil || *page.Total != len(page.Items) {
		t.Errorf("GET %s as %s lists %d records of a limit of %d, total %s; want every record on one page, and the total counting those it lists", target, login, len(page.Items), page.Limit, searchRecordsTotal(page))
	}
	records := map[string]searchRecordAnswer{}
	for _, record := range page.Items {
		records[record.ID] = record
	}
	return records
}

func refusalWithout(t *testing.T, response *httptest.ResponseRecorder, search string) string {
	t.Helper()
	code, text := testserver.RefusalOf(t, response)
	return http.StatusText(response.Code) + " " + code + " " + strings.ReplaceAll(text, search, "<search>")
}

// TestASearchRecordOfAPrivateProjectsHitsShowsAReaderNothingTheyMayNotRead: alice searches for the
// word over every project, which answers VAULT's items, private and hers, and over OPEN alone, and
// her agent whose token names OPEN and VAULT searches over every project. While VAULT is public, bob,
// a full member, his agent, and alice's agent, whose token names OPEN alone, search over every
// project, and so do an agent of his and one of hers that each have a session of their own; each of
// them opens VAULT-1 at its rank in their own search; then VAULT is private again, each outsider
// opens a hit of OPEN in their own search, alice opens VAULT-1 in hers, and the agent that names
// VAULT opens VAULT-1 at its rank in its own. At v1 and v2, an opened hit of alice's search of every
// project, which no outsider may list, is refused in the words of a search id no record has, and one
// of her search of OPEN alone as another caller's; VAULT-1 sent at its rank, by each outsider in
// their own search and by the OPEN agent in the search of the agent that names VAULT too, is refused
// as a wrong guess at that rank is, as no hit they may see now; no refusal stores a hit. In the
// search records that bob, his agent and both agents with a session of their own read at v1 and v2,
// alice's search of OPEN alone is listed, and neither her search of every project nor that of her
// agent that names VAULT is; no result and no opened hit names VAULT; where an outsider's search
// showed an item of VAULT, a result holds its rank alone and an opened hit its rank and the time it
// was opened, and every other one names its kind; the total counts the records listed. The reader's
// own record, which a personal token isn't shown, shows VAULT-1's result and opened hit so, and the
// hit of OPEN they opened. alice and her agent that names VAULT read VAULT-1 in the record of their
// search.
func TestASearchRecordOfAPrivateProjectsHitsShowsAReaderNothingTheyMayNotRead(t *testing.T) {
	t.Parallel()
	f := testserver.SeedProjectAccess(t, true)
	word := url.QueryEscape(apitest.ProjectAccessWord)
	every, everyHits := privateProjectSearch(t, f, "/api/v1/search?q="+word, "alice")
	open, _ := privateProjectSearch(t, f, "/api/v1/search?q="+word+"&project=OPEN", "alice")
	wide, wideHits := privateProjectSearch(t, f, "/api/v1/search?q="+word, "agent-wide")
	testserver.SetVaultVisibility(t, f, model.ProjectPublic)
	outsiders := slices.Concat(privateProjectOutsiders, []string{"bob-session", "agent-apart"})
	own := map[string]string{}
	ownHits := map[string][]displaymodel.SearchResult{}
	for _, reader := range outsiders {
		own[reader], ownHits[reader] = privateProjectSearch(t, f, "/api/v1/search?q="+word, reader)
	}
	api.ServerDetachedForTest(f.Served).Wait()
	rankOf := func(hits []displaymodel.SearchResult) int {
		return slices.IndexFunc(hits, func(hit displaymodel.SearchResult) bool { return hit.Kind == "issue" && hit.ID == "VAULT-1" }) + 1
	}
	ranks := map[string]int{"alice": rankOf(everyHits), "agent-wide": rankOf(wideHits)}
	vaultRanks := map[string][]string{}
	for _, reader := range outsiders {
		ranks[reader] = rankOf(ownHits[reader])
		for place, hit := range ownHits[reader] {
			if ofProject(hit, "VAULT") || strings.HasPrefix(hit.ID, "VAULT-") {
				vaultRanks[own[reader]] = append(vaultRanks[own[reader]], strconv.Itoa(place+1))
			}
		}
	}
	for _, searcher := range slices.Sorted(maps.Keys(ranks)) {
		if ranks[searcher] == 0 {
			t.Fatalf("%s's search over every project answered %v, want VAULT-1 among its hits", searcher, ranks)
		}
	}
	for _, reader := range outsiders {
		if opened := openHitAs(t, f, "/api/v2", reader, own[reader], "issue", "VAULT-1", ranks[reader]); opened.Code != http.StatusCreated {
			t.Fatalf("%s's hit VAULT-1 at rank %d of their own search, while VAULT is public, answered %d %s, want 201", reader, ranks[reader], opened.Code, opened.Body.String())
		}
	}
	testserver.SetVaultVisibility(t, f, model.ProjectPrivate)
	openedPublic := map[string]storedOpenedHit{}
	for _, reader := range outsiders {
		place := slices.IndexFunc(ownHits[reader], func(hit displaymodel.SearchResult) bool { return ofProject(hit, "OPEN") })
		if place < 0 {
			t.Fatalf("%s's own search answered %v, want a hit of OPEN", reader, resultKinds(ownHits[reader]))
		}
		hit := ownHits[reader][place]
		if opened := openHitAs(t, f, "/api/v2", reader, own[reader], hit.Kind, hit.ID, place+1); opened.Code != http.StatusCreated {
			t.Fatalf("%s's hit %s %s of their own search answered %d %s, want 201", reader, hit.Kind, hit.ID, opened.Code, opened.Body.String())
		}
		openedPublic[reader] = storedOpenedHit{Rank: place + 1, Kind: hit.Kind, ItemID: hit.ID}
	}
	if opened := openHitAs(t, f, "/api/v1", "alice", every, "issue", "VAULT-1", ranks["alice"]); opened.Code != http.StatusCreated {
		t.Fatalf("alice's hit VAULT-1 of her own search answered %d %s, want 201", opened.Code, opened.Body.String())
	}
	if opened := openHitAs(t, f, "/api/v1", "agent-wide", wide, "issue", "VAULT-1", ranks["agent-wide"]); opened.Code != http.StatusCreated {
		t.Fatalf("the hit VAULT-1 of the search of the agent that names VAULT, sent by that agent, answered %d %s, want 201", opened.Code, opened.Body.String())
	}

	t.Run("opened hits", func(t *testing.T) {
		for _, version := range searchRecordVersions {
			missing := uuid.NewString()
			for _, reader := range outsiders {
				hidden := openHitAs(t, f, version, reader, every, "issue", "VAULT-1", ranks["alice"])
				requireOpenedHitRefused(t, version+" "+reader+"'s hit of alice's search over every project", hidden, apicode.SearchRecordNotFound)
				none := openHitAs(t, f, version, reader, missing, "issue", "VAULT-1", ranks["alice"])
				if refusalWithout(t, hidden, every) != refusalWithout(t, none, missing) {
					t.Errorf("%s %s's hit of alice's search over every project is refused %s; of a search id no record has %s",
						version, reader, hidden.Body.String(), none.Body.String())
				}
				public := openHitAs(t, f, version, reader, open, "issue", "OPEN-1", 1)
				requireOpenedHitRefused(t, version+" "+reader+"'s hit of alice's search of OPEN alone", public, apicode.SearchRecordNotYours)
			}
			for _, reader := range outsiders {
				hidden := openHitAs(t, f, version, reader, own[reader], "issue", "VAULT-1", ranks[reader])
				wrong := openHitAs(t, f, version, reader, own[reader], "issue", "OPEN-404", ranks[reader])
				requireOpenedHitRefused(t, version+" "+reader+"'s VAULT-1 at its rank in their own search, once VAULT is private", hidden, apicode.OpenedHitNotAtRank)
				if refusalWithout(t, hidden, own[reader]) != refusalWithout(t, wrong, own[reader]) {
					t.Errorf("%s %s's VAULT-1 at its rank in their own search is refused %s; a wrong guess at that rank %s", version, reader, hidden.Body.String(), wrong.Body.String())
				}
			}
			hidden := openHitAs(t, f, version, "agent", wide, "issue", "VAULT-1", ranks["agent-wide"])
			wrong := openHitAs(t, f, version, "agent", wide, "issue", "OPEN-404", ranks["agent-wide"])
			requireOpenedHitRefused(t, version+" the OPEN agent's VAULT-1 at its rank in the search of the agent that names VAULT", hidden, apicode.OpenedHitNotAtRank)
			if refusalWithout(t, hidden, wide) != refusalWithout(t, wrong, wide) {
				t.Errorf("%s the OPEN agent's VAULT-1 at its rank in the search of the agent that names VAULT is refused %s; a wrong guess at that rank %s", version, hidden.Body.String(), wrong.Body.String())
			}
		}
		for _, reader := range outsiders {
			requireOpenedHits(t, f.Database, reader+"'s hits", own[reader], storedOpenedHit{Rank: ranks[reader], Kind: "issue", ItemID: "VAULT-1"}, openedPublic[reader])
		}
		requireOpenedHits(t, f.Database, "the hits of the search of the agent that names VAULT", wide, storedOpenedHit{Rank: ranks["agent-wide"], Kind: "issue", ItemID: "VAULT-1"})
		requireOpenedHits(t, f.Database, "the hits of alice's search", every, storedOpenedHit{Rank: ranks["alice"], Kind: "issue", ItemID: "VAULT-1"})
	})

	for _, version := range searchRecordVersions {
		for member, search := range map[string]string{"alice": every, "agent-wide": wide} {
			record, found := recordsOf(t, f, version, member)[search]
			if !found || !slices.ContainsFunc(record.Results, func(item map[string]json.RawMessage) bool {
				return string(item["id"]) == `"VAULT-1"`
			}) {
				t.Errorf("%s reads its own search %s at %s as %s (listed %t), want VAULT-1 among its results", member, search, version, record.Results, found)
			}
		}
		// agent is left out: it shares the session of agent-wide, so it owns the searches of that one too.
		for _, reader := range []string{"bob", "bob-agent", "bob-session", "agent-apart"} {
			t.Run("the records "+reader+" reads at "+version, func(t *testing.T) {
				records := recordsOf(t, f, version, reader)
				listed := slices.Sorted(maps.Keys(records))
				for _, hidden := range []string{every, wide} {
					if _, found := records[hidden]; found {
						t.Errorf("%s reads the search %s of alice (%s) or of her agent that names VAULT (%s), over every project, whose words and total count VAULT's items", reader, hidden, every, wide)
					}
				}
				if _, found := records[open]; !found {
					t.Errorf("%s reads the records %v, want alice's search of OPEN alone %s among them, so that a search of hers it does not read is one hidden from it", reader, listed, open)
				}
				public := false
				for id, record := range records {
					for _, shown := range []struct {
						items  []map[string]json.RawMessage
						hidden []string
					}{{record.Results, []string{"rank"}}, {record.OpenedHits, []string{"opened_at", "rank"}}} {
						for _, item := range shown.items {
							names := memberNames(item)
							if atVault := slices.Contains(vaultRanks[id], string(item["rank"])); atVault && !slices.Equal(names, shown.hidden) || !atVault && !slices.Contains(names, "kind") {
								t.Errorf("%s reads in record %s at rank %s the members %v; want the kind of an item it may read, and %v alone where an outsider's search showed an item of VAULT (%v)",
									reader, id, item["rank"], names, shown.hidden, vaultRanks[id])
							}
							if strings.Contains(string(item["id"])+string(item["ref"])+string(item["owner"])+string(item["title"]), "VAULT") {
								t.Errorf("%s reads a result of record %s that names VAULT: %s", reader, id, item)
							}
							if strings.Contains(string(item["owner"]), `"OPEN"`) {
								public = true
							}
						}
					}
				}
				if !public {
					t.Errorf("%s reads the records %v, want a result of OPEN among them", reader, listed)
				}
				if reader == "bob-agent" {
					return // A personal token isn't shown its own searches.
				}
				rank := strconv.Itoa(ranks[reader])
				shownAs := func(want ...string) func(map[string]json.RawMessage) bool {
					return func(item map[string]json.RawMessage) bool {
						return string(item["rank"]) == rank && slices.Equal(memberNames(item), want)
					}
				}
				record, found := records[own[reader]]
				if !found || !slices.ContainsFunc(record.Results, shownAs("rank")) || !slices.ContainsFunc(record.OpenedHits, shownAs("opened_at", "rank")) ||
					!slices.ContainsFunc(record.OpenedHits, func(item map[string]json.RawMessage) bool { return strings.Contains(string(item["owner"]), `"OPEN"`) }) {
					t.Errorf("%s reads the records %v, want its own search %s with VAULT-1's result at rank %s shown by its rank alone, its opened hit by its rank and the time it was opened, and the hit of OPEN it opened: %s; %s",
						reader, listed, own[reader], rank, record.Results, record.OpenedHits)
				}
			})
		}
	}
}

// TestNoSearchAnswersAnAgentAnItemOfAProjectItsTokenMayNotRead: the searches and past-time searches
// of TestNoSearchAnswersAnItemOfAProjectItsCallerMayNotRead, read by bob's agent, whose token is his
// and names no project, and by alice's agent, whose token names OPEN alone. VAULT is private and
// alice's. Each agent reads no VAULT item and no hit that names VAULT, and reads the hits, each with
// its rank and snippet, and the total, reachable count and degraded mark that bob reads where VAULT
// was never written, in a full read, with a hit of OPEN where the search finds one; alice reads
// VAULT's items in a full read with the same request.
func TestNoSearchAnswersAnAgentAnItemOfAProjectItsTokenMayNotRead(t *testing.T) {
	t.Parallel()
	noSearchAnswersAnAgentAnItemOfVault(t, kindLists)
}

// TestNoSearchAnswersAnAgentAnItemOfAProjectItsTokenMayNotReadOnTheOneKeywordList reads the same
// searches with DISPATCH_SEARCH_KEYWORD_LIST=one.
func TestNoSearchAnswersAnAgentAnItemOfAProjectItsTokenMayNotReadOnTheOneKeywordList(t *testing.T) {
	t.Parallel()
	noSearchAnswersAnAgentAnItemOfVault(t, oneList)
}

func noSearchAnswersAnAgentAnItemOfVault(t *testing.T, lists searchkit.SearchKeywordListsForTest) {
	t.Helper()
	searching := serverOnLists(lists).SearchTestOptions
	held := testserver.SeedProjectAccessOn(t, true, searching)
	absent := testserver.SeedProjectAccessOn(t, false, searching)
	requireNoReadAnswersVault(t, held, absent, "bob-agent", "agent")
	requireOnlyTheOneKeywordListRead(t, lists, held, absent)
}

func requireOnlyTheOneKeywordListRead(t *testing.T, lists searchkit.SearchKeywordListsForTest, fixtures ...testserver.ProjectAccessFixture) {
	t.Helper()
	if lists != oneList {
		return
	}
	for at, f := range fixtures {
		api.ServerDetachedForTest(f.Served).Wait()
		var one, other int
		if err := f.Database.Pool.QueryRow(t.Context(), `
			select count(*) filter (where step ->> 'path' like 'one-%'), count(*) filter (where step ->> 'path' not like 'one-%')
			  from search_records r cross join lateral jsonb_array_elements(r.steps) step where step ->> 'name' = $1`,
			searchkit.SearchStepBM25ReadForTest).Scan(&one, &other); err != nil {
			t.Fatalf("read the paths of the searches of fixture %d: %v", at, err)
		}
		if one == 0 || other != 0 {
			t.Errorf("fixture %d: %d searches read the one keyword list and %d another, want every one of them on the one list", at, one, other)
		}
	}
}
