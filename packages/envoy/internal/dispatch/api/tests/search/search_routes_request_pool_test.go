//go:build testhooks

package search_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/search/searchkit"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const searchRoutesRestricted = "rita@example.com"

var searchRouteNames = []string{
	"GET /api/v1/search", "GET /api/v1/search/results", "GET /api/v2/search-results",
	"POST /api/v1/projects/{key}/related", "POST /api/v2/projects/{key}/related-searches",
}

type searchRouteRead struct {
	method, target string
	body           map[string]any
}

func (read searchRouteRead) name() string { return read.method + " " + read.target }

func searchRouteReads(keywordsOnly bool) []searchRouteRead {
	word := url.QueryEscape(apitest.ProjectAccessWord)
	var reads []searchRouteRead
	for _, route := range []string{"/api/v1/search", "/api/v1/search/results", "/api/v2/search-results"} {
		target := route + "?q=" + word
		if keywordsOnly {
			target += "&keywords_only=true"
		}
		reads = append(reads, searchRouteRead{method: http.MethodGet, target: target})
	}
	body := map[string]any{"title": apitest.ProjectAccessWord}
	if keywordsOnly {
		body["keywords_only"] = true
	}
	return append(reads,
		searchRouteRead{method: http.MethodPost, target: "/api/v1/projects/OPEN/related", body: body},
		searchRouteRead{method: http.MethodPost, target: "/api/v2/projects/OPEN/related-searches?include=other_projects", body: body})
}

type searchRouteAnswer struct {
	body, shown string
	hits        []string
	total       int
}

type searchRoutesWorld struct {
	f      testserver.ProjectAccessFixture
	deps   core.Deps
	roles  atomic.Pointer[storetest.RequestRoles]
	byRule http.Handler
}

func newSearchRoutesWorld(t *testing.T, searching apitest.SearchTestOptions) *searchRoutesWorld {
	t.Helper()
	w := &searchRoutesWorld{}
	w.roles.Store(&storetest.RequestRoles{})
	w.f = testserver.SeedProjectAccessBesideRequests(t, true, searching, w.roles.Load)
	w.deps = *api.ServerDepsForTest(w.f.Served)
	owner := w.f.Served.Deps
	owner.Requests = owner.Store
	direct := testserver.DirectServer(owner)
	(*api.ServerSearchBoundForTest(direct)) = apitest.PastTheRun
	w.byRule = testserver.RoutesUnderViewer(t, w.f.Served, direct, searchRouteNames...)
	return w
}

func (w *searchRoutesWorld) limit(t *testing.T) func() {
	return func() {
		testserver.SeedMember(t, w.f.Database, w.deps, searchRoutesRestricted, "restricted", "OPEN")
	}
}

func (w *searchRoutesWorld) answer(t *testing.T, on http.Handler, read searchRouteRead, login string) searchRouteAnswer {
	t.Helper()
	response := httptest.NewRecorder()
	on.ServeHTTP(response, w.f.Request(t, read.method, read.target, login, read.body))
	if response.Code != http.StatusOK {
		t.Fatalf("%s as %s: status=%d body=%.600s", read.name(), login, response.Code, response.Body.String())
	}
	answer := searchRouteAnswer{body: response.Body.String()}
	if read.method == http.MethodGet {
		got := testserver.SearchAnswerOf(t, read.target, response)
		answer.shown, answer.hits, answer.total = fmt.Sprintf("%+v", got), got.Hits, got.Total
		return answer
	}
	var suggestions displaymodel.Suggestions
	if err := json.Unmarshal([]byte(answer.body), &suggestions); err != nil {
		t.Fatalf("%s as %s: read the suggestions: %v\n%.600s", read.name(), login, err, answer.body)
	}
	shown, err := json.Marshal(suggestions)
	if err != nil {
		t.Fatalf("%s as %s: write the suggestions: %v", read.name(), login, err)
	}
	answer.shown = string(shown)
	answer.hits = slices.Concat(apitest.CrossProjectItemIDs(suggestions.Related), apitest.CrossProjectItemIDs(suggestions.OtherProjects))
	return answer
}

func (w *searchRoutesWorld) requireSame(t *testing.T, who string, read searchRouteRead, login string) searchRouteAnswer {
	t.Helper()
	got, want := w.answer(t, w.f.Handler, read, login), w.answer(t, w.byRule, read, login)
	if got.shown != want.shown {
		t.Errorf("%s, %s beside the request pool answers\n%s\nwant what the route answers on the tables' owner's pool\n%s", who, read.name(), got.shown, want.shown)
	}
	return got
}

func searchRouteShows(answer searchRouteAnswer, item string) bool {
	_, id, _ := strings.Cut(item, " ")
	return slices.Contains(answer.hits, item) || strings.Contains(answer.body, id)
}

// TestTheSearchRoutesAnswerTheSameInEachStateOfRowSecurity: beside a request pool, with row security off, with it off and
// rita limited to OPEN, and with it on, each of the five search routes, by meaning and by keywords alone, answers alice
// (who sees the private VAULT), bob (a full member who does not) and an agent whose token names OPEN alone what the same
// route answers on the tables' owner's pool: the same hits in the same order, with the same total. rita gets what the
// route answers her there, and no item of VAULT shows or counts. The database role of each request's reads is the one of
// its state, the request role where a member is limited, so the reads of the routes run for the caller.
func TestTheSearchRoutesAnswerTheSameInEachStateOfRowSecurity(t *testing.T) {
	t.Parallel()
	w := newSearchRoutesWorld(t, apitest.SearchTestOptions{})
	reads := slices.Concat(searchRouteReads(false), searchRouteReads(true))
	testserver.InEachRowSecurityState(t, w.f.Database, &w.roles, w.limit(t), func(state testserver.RowSecurityState) {
		for _, read := range reads {
			state.RequireRole(t, read.name(), func() {
				for _, login := range []string{"alice", "bob", "agent"} {
					got := w.requireSame(t, "while "+state.Name+", "+login, read, login)
					vault := slices.ContainsFunc(w.f.Items["VAULT"], func(item string) bool { return slices.Contains(got.hits, item) })
					if login == "alice" && read.method == http.MethodGet && !vault {
						t.Errorf("control: while %s, alice reads %v at %s, want an item of VAULT among them", state.Name, got.hits, read.name())
					}
				}
				if !state.Policies {
					return
				}
				got := w.requireSame(t, "while "+state.Name+", rita", read, searchRoutesRestricted)
				for _, item := range w.f.Items["VAULT"] {
					if searchRouteShows(got, item) {
						t.Errorf("while %s, rita, who is limited to OPEN, reads %s at %s: %.600s", state.Name, item, read.name(), got.body)
					}
				}
				if strings.Contains(got.body, "VAULT") {
					t.Errorf("while %s, rita's answer at %s names VAULT: %.600s", state.Name, read.name(), got.body)
				}
			})
		}
	})
}

// TestASearchBesideARequestPoolShowsNoHitWhoseItemTheRoleOfRequestsDoesNotRead: with row security on and rita limited, a
// comment and a document of OPEN are hidden from the role of requests alone. Each of the five search routes, by meaning
// and by keywords alone, then shows bob and an agent of OPEN neither, while the same route on the tables' owner's pool,
// which only the server's own rule holds, shows bob both: the route reads each hit's item in the role of requests before
// it shows it.
func TestASearchBesideARequestPoolShowsNoHitWhoseItemTheRoleOfRequestsDoesNotRead(t *testing.T) {
	t.Parallel()
	w := newSearchRoutesWorld(t, apitest.SearchTestOptions{})
	var states []testserver.RowSecurityState
	testserver.InEachRowSecurityState(t, w.f.Database, &w.roles, w.limit(t), func(state testserver.RowSecurityState) {
		states = append(states, state)
	})
	on := states[len(states)-1]
	comment, document := w.f.Items["OPEN"][4], w.f.Items["OPEN"][5]
	_, commentID, _ := strings.Cut(comment, " ")
	_, documentID, _ := strings.Cut(document, " ")
	storetest.HideFromRequests(t, w.f.Database, "comments", `id = '`+commentID+`'::uuid`)
	storetest.HideFromRequests(t, w.f.Database, "artifacts", `id = '`+documentID+`'::uuid`)
	shownByRule := map[string]bool{}
	for _, read := range slices.Concat(searchRouteReads(false), searchRouteReads(true)) {
		on.RequireRole(t, read.name(), func() {
			for _, login := range []string{"bob", "agent"} {
				got := w.answer(t, w.f.Handler, read, login)
				for _, item := range []string{comment, document} {
					if searchRouteShows(got, item) {
						t.Errorf("while %s, %s reads %s at %s, which the role of requests does not read: %.600s", on.Name, login, item, read.name(), got.body)
					}
				}
			}
		})
		if read.method == http.MethodGet {
			want := w.answer(t, w.byRule, read, "bob")
			for _, item := range []string{comment, document} {
				shownByRule[item] = shownByRule[item] || slices.Contains(want.hits, item)
			}
		}
	}
	for _, item := range []string{comment, document} {
		if !shownByRule[item] {
			t.Errorf("control: on the tables' owner's pool bob reads %s at no search route, so the test proves nothing about it", item)
		}
	}
}

// TestAPersonFindsTheirOwnCommentAndAskOnTheirSessionFileInEachStateOfRowSecurity: alice's agent conversation wrote in
// VAULT, and its file holds a comment and an ask of that session, with no issue and no project. Beside a request pool,
// with row security off, with it off and rita limited, and with it on, the two search routes that read asks answer alice
// and bob, by meaning and by keywords alone, what they answer on the tables' owner's pool: alice reads the comment and the
// ask, bob neither, and rita, once limited, neither.
func TestAPersonFindsTheirOwnCommentAndAskOnTheirSessionFileInEachStateOfRowSecurity(t *testing.T) {
	t.Parallel()
	w := newSearchRoutesWorld(t, apitest.SearchTestOptions{})
	apitest.SeedExec(t, w.f.Database, "place the conversation's session in VAULT and tie it to alice", `
		with placed as (
			insert into session_projects (session_id, project_key) values ($1, 'VAULT')
		), tied as (
			insert into session_owners (session_id, login) values ($1, 'alice')
		)
		insert into session_projects_filled default values on conflict do nothing`, apitest.ConversationSession)
	ask, comment := uuid.NewString(), uuid.NewString()
	apitest.SeedExec(t, w.f.Database, "a comment and an ask on a conversation's file", `
		with file as (
			insert into artifacts (session_id, slug, name, kind, created_by)
			values ($1, 'shed-png', 'shed.png', 'image', jsonb_build_object('kind', 'session', 'id', $1::text))
			returning id
		), asked as (
			insert into asks (id, artifact_id, author, question)
			select $2::uuid, id, jsonb_build_object('kind', 'session', 'id', $1::text), 'Which shed holds the `+apitest.ProjectAccessWord+`?' from file
		)
		insert into comments (id, artifact_id, author, body)
		select $3::uuid, id, jsonb_build_object('kind', 'session', 'id', $1::text), 'The `+apitest.ProjectAccessWord+` sits in the east shed.' from file`,
		apitest.ConversationSession, ask, comment)
	for _, item := range []refs.OwedItemBlock{{Kind: refs.ItemAsk, ID: ask}, {Kind: refs.ItemComment, ID: comment}} {
		if indexed, err := refs.IndexOwedItemBlocks(t.Context(), w.f.Database.Pool.Begin, item, apitest.TestOrigins); err != nil || !indexed {
			t.Fatalf("index the parts of the %s on the conversation's file = %v (%v), want them indexed", item.Kind, indexed, err)
		}
	}
	apitest.EmbedWindowsAs(t, w.f.Database, w.f.Embedder, "ask_part", "ask/"+ask, apitest.AngledVector(0.95, 40))
	apitest.EmbedWindowsAs(t, w.f.Database, w.f.Embedder, "comment_block", "comment/"+comment, apitest.AngledVector(0.95, 41))
	apitest.ProcessAllPending(t, w.f.Database, w.f.Embedder)
	apitest.DrainSearchItems(t, t.Context(), w.f.Database)
	own := []string{"ask " + ask, "comment " + comment}
	var reads []searchRouteRead
	for _, read := range slices.Concat(searchRouteReads(false), searchRouteReads(true)) {
		if read.method == http.MethodGet && !strings.HasPrefix(read.target, "/api/v1/search?") {
			reads = append(reads, read)
		}
	}
	testserver.InEachRowSecurityState(t, w.f.Database, &w.roles, w.limit(t), func(state testserver.RowSecurityState) {
		for _, read := range reads {
			state.RequireRole(t, read.name(), func() {
				alice := w.requireSame(t, "while "+state.Name+", alice", read, "alice")
				for _, item := range own {
					if !slices.Contains(alice.hits, item) {
						t.Errorf("while %s, alice reads %v at %s, want her own %s on her session's file among them", state.Name, alice.hits, read.name(), item)
					}
				}
				others := map[string]searchRouteAnswer{"bob": w.requireSame(t, "while "+state.Name+", bob", read, "bob")}
				if state.Policies {
					others["rita"] = w.answer(t, w.f.Handler, read, searchRoutesRestricted)
				}
				for who, got := range others {
					for _, item := range own {
						if searchRouteShows(got, item) {
							t.Errorf("while %s, %s reads alice's %s on her session's file at %s", state.Name, who, item, read.name())
						}
					}
				}
			})
		}
	})
}

// TestTheSearchRoutesReadTheReadinessOfTheOneKeywordListOnTheServersPool: on the one keyword list, beside a request pool
// whose role may not read the record of the stored terms' fill, a search by keywords alone reads the one list in each state
// of row security, as its record shows: the search reads whether that list is ready as the server, not for its caller.
func TestTheSearchRoutesReadTheReadinessOfTheOneKeywordListOnTheServersPool(t *testing.T) {
	t.Parallel()
	w := newSearchRoutesWorld(t, serverOnLists(oneList).SearchTestOptions)
	apitest.SeedExec(t, w.f.Database, "the fill of the stored terms is done", `delete from search_items_bm25_terms_fill;
		insert into search_items_bm25_terms_fill (done, completed_at) values (true, now())`)
	target := "/api/v1/search?q=" + url.QueryEscape(apitest.ProjectAccessWord) + "&keywords_only=true"
	testserver.InEachRowSecurityState(t, w.f.Database, &w.roles, w.limit(t), func(state testserver.RowSecurityState) {
		state.RequireRole(t, "GET "+target, func() {
			for _, login := range []string{"alice", "bob"} {
				core.FillRecordReadRereadAtForTest(&w.f.Served.KeywordListReady).Store(0)
				response := apitest.ServeSearch(w.f.Handler, apitest.SearchAs(target, login, "dispatch/1.4.0 (routes)"))
				if response.Code != http.StatusOK {
					t.Fatalf("while %s, %s's search answered %d %s, want 200", state.Name, login, response.Code, response.Body)
				}
				api.ServerDetachedForTest(w.f.Served).Wait()
				record := oneSearchRecord(t, w.f.Database, "id = $1::uuid", apitest.SearchIDOf(t, state.Name, response))
				read := slices.IndexFunc(record.Steps, func(step searchkit.SearchStep) bool { return step.Name == searchkit.SearchStepBM25ReadForTest })
				if read < 0 || record.Steps[read].Path != pathOneWide {
					t.Errorf("while %s, %s's search record holds the steps %+v, want %s on %s", state.Name, login, record.Steps, searchkit.SearchStepBM25ReadForTest, pathOneWide)
				}
			}
		})
	})
}

// TestOnlyAMessageOrADirectPostTakesTheKeysOfASecondProject reads the rules of row security as the program holds them
// after start. A search reads its candidates by the project of the item itself, and leaves out the rows of kind message
// for a reader who does not see every project: an item of the search index has no second project then, since among the
// tables that give a search item its keys only messages and the direct posts of comments take a second project, and
// the comment source of the index takes no direct post (TestNoSearchFindsADirectPost). A table that takes a second
// project beside them needs a rule for it first: dispatch://INFRA-7181.
func TestOnlyAMessageOrADirectPostTakesTheKeysOfASecondProject(t *testing.T) {
	t.Parallel()
	const directPost = "t.direct_session_id is not null and t.issue_key is null and t.artifact_id is null"
	items := store.RowSecurityClasses["search_items"]
	takes := map[string]int{}
	for _, parent := range items.Targets {
		for _, target := range store.RowSecurityClasses[parent.Table].Targets {
			switch {
			case parent.Table == "messages":
			case parent.Table == "comments" && strings.Contains(target.On, directPost):
			default:
				t.Errorf("%s takes the keys of %s where %s: a search item of that table then has a second project, which a search that reads its candidates by the item's own project does not see (dispatch://INFRA-7181)", parent.Table, target.Table, target.On)
			}
			takes[parent.Table]++
		}
	}
	if takes["messages"] == 0 || takes["comments"] == 0 {
		t.Errorf("among the tables %v that give a search item its keys, messages take %d second projects and comments %d: the test no longer reads the rules it is about", items.Targets, takes["messages"], takes["comments"])
	}
}

// TestADirectPostThatAsksAnAgentToWriteAQuestionAgainGetsNoSearchRow: the side question of an ask's Rewrite is Dispatch's
// direct post to the asking session, and it takes the keys of a second project, the ask's. The comment source of the search
// index takes no direct post, so once the rewrite route wrote it and the search items were drained, it has no row of the
// index, while its ask has one. A direct post let into the search needs a rule for its second project first:
// dispatch://INFRA-7181.
func TestADirectPostThatAsksAnAgentToWriteAQuestionAgainGetsNoSearchRow(t *testing.T) {
	t.Parallel()
	rig := testserver.NewRewriteRig(t, []string{"btw", "steer"}, apitest.RefineRule(t))
	id := rig.Ask(apitest.RewriteQuestion)
	rig.Rewrite(id)
	rig.WaitRewrite(id, model.RewriteRewritten)
	question := rig.SideQuestionOf(id)
	var rewrites bool
	if err := rig.Database.Pool.QueryRow(t.Context(), `select coalesce(`+store.RewrittenAskSQL("c.body")+` = $2::uuid, false) and c.issue_key is null and c.artifact_id is null
		from comments c where c.id = $1::uuid`, question, id).Scan(&rewrites); err != nil || !rewrites {
		t.Fatalf("the side question %s is no direct post that names ask %s to write again (%v): the test no longer writes the post it is about", question, id, err)
	}
	apitest.DrainSearchItems(t, t.Context(), rig.Database)
	rows := func(kind, id string) int64 {
		return apitest.CountRows(t, rig.Database, `select count(*) from search_items where kind = $1 and id = $2`, kind, id)
	}
	if held := rows("ask", id); held != 1 {
		t.Fatalf("ask %s has %d rows of the search index after the drain, want 1: the test no longer shows that the drain ran", id, held)
	}
	if held := rows("comment", question); held != 0 {
		t.Errorf("the side question %s, a direct post with the second project of its ask, has %d rows of the search index, want none", question, held)
	}
}
