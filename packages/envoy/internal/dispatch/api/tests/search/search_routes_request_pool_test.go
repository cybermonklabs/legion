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

	"github.com/sjawhar/envoy/internal/contracts"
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

type keywordPath struct {
	name    string
	oneList bool
	options apitest.SearchTestOptions
}

// limitedMemberPaths are the two keyword paths of a member who is limited and names no project: the one keyword list, and
// the list of each kind, which production sends them.
var limitedMemberPaths = []keywordPath{
	{"on the one keyword list", true, apitest.SearchTestOptions{SearchOneKeywordList: true, SearchOneListRestricted: true}},
	{"on the list of each kind", false, apitest.SearchTestOptions{SearchOneKeywordList: true}},
}

const (
	quayComment   = "The marlinspike lies in the long shed by the north quay."
	betterComment = "marlinspike marlinspike marlinspike"
)

// commentHits is what the two pages of a search of comments hold.
type commentHits struct {
	ids              []string
	total, reachable int
	capped           bool
}

// seedComments stores count comments of alice's of body on issue.
func (w *searchRoutesWorld) seedComments(t *testing.T, issue string, count int, body string) []string {
	t.Helper()
	ids := make([]string, count)
	for at := range ids {
		ids[at] = uuid.NewString()
	}
	apitest.SeedExec(t, w.f.Database, "comments on "+issue, `insert into comments (id, issue_key, author, body)
		select id, $2, '{"kind":"user","id":"alice"}', $3 from unnest($1::uuid[]) id`, ids, issue, body)
	return ids
}

// seedOwnSessionComment stores a comment of body on a file of a conversation in OPEN that rita owns: it has no issue and
// no project.
func (w *searchRoutesWorld) seedOwnSessionComment(t *testing.T, body string) string {
	t.Helper()
	const session = "session-fedcba9876543210"
	apitest.SeedExec(t, w.f.Database, "place the conversation's session in OPEN and tie it to rita", `
		with placed as (
			insert into session_projects (session_id, project_key) values ($1, 'OPEN')
		), tied as (
			insert into session_owners (session_id, login) values ($1, '`+searchRoutesRestricted+`')
		)
		insert into session_projects_filled default values on conflict do nothing`, session)
	comment := uuid.NewString()
	apitest.SeedExec(t, w.f.Database, "a comment on a conversation's file", `
		with file as (
			insert into artifacts (session_id, slug, name, kind, created_by)
			values ($1, 'quay-png', 'quay.png', 'image', jsonb_build_object('kind', 'session', 'id', $1::text))
			returning id
		)
		insert into comments (id, artifact_id, author, body)
		select $2::uuid, id, jsonb_build_object('kind', 'session', 'id', $1::text), $3 from file`, session, comment, body)
	if indexed, err := refs.IndexOwedItemBlocks(t.Context(), w.f.Database.Pool.Begin, refs.OwedItemBlock{Kind: refs.ItemComment, ID: comment}, apitest.TestOrigins); err != nil || !indexed {
		t.Fatalf("index the parts of the comment on the conversation's file = %v (%v), want them indexed", indexed, err)
	}
	return comment
}

// limitedWithRowSecurity limits rita to OPEN and turns row security on, and answers the state to send her searches in.
func (w *searchRoutesWorld) limitedWithRowSecurity(t *testing.T) (on testserver.RowSecurityState) {
	t.Helper()
	apitest.DrainSearchItems(t, t.Context(), w.f.Database)
	testserver.InEachRowSecurityState(t, w.f.Database, &w.roles, w.limit(t), func(state testserver.RowSecurityState) { on = state })
	return on
}

// commentSearch reads login's two pages of the comments that a search by keywords alone finds for word, in the state on.
// Where path is named, each page has to have read on it.
func (w *searchRoutesWorld) commentSearch(t *testing.T, on testserver.RowSecurityState, path *keywordPath, login, word string) commentHits {
	t.Helper()
	var found commentHits
	for _, offset := range []int{0, 50} {
		target := fmt.Sprintf("/api/v2/search-results?q=%s&kind=comment&keywords_only=true&limit=50&offset=%d", word, offset)
		on.RequireRole(t, "GET "+target, func() {
			response := apitest.ServeSearch(w.f.Handler, apitest.SearchAs(target, login, "dispatch/1.4.0 (routes)"))
			if response.Code != http.StatusOK {
				t.Fatalf("%s's search answered %d %s, want 200", login, response.Code, response.Body)
			}
			page := apitest.DecodeBody[struct {
				SearchID string `json:"search_id"`
				Items    []struct {
					ID string `json:"id"`
				} `json:"items"`
				Total     int  `json:"total"`
				Reachable int  `json:"reachable"`
				Capped    bool `json:"total_capped"`
			}](t, response)
			for _, item := range page.Items {
				found.ids = append(found.ids, item.ID)
			}
			found.total, found.reachable, found.capped = page.Total, page.Reachable, page.Capped
			if path == nil {
				return
			}
			api.ServerDetachedForTest(w.f.Served).Wait()
			record := oneSearchRecord(t, w.f.Database, "id = $1::uuid", page.SearchID)
			if !slices.ContainsFunc(record.Steps, func(step searchkit.SearchStep) bool {
				return step.Name == searchkit.SearchStepBM25ReadForTest && strings.HasPrefix(step.Path, searchkit.SearchKeywordListPathPrefix) == path.oneList
			}) {
				t.Errorf("%s's search record holds the steps %+v, want its keywords read %s", login, record.Steps, path.name)
			}
		})
	}
	slices.Sort(found.ids)
	return found
}

func requireCommentHits(t *testing.T, got commentHits, ids []string, total int) {
	t.Helper()
	want := slices.Sorted(slices.Values(ids))
	if !slices.Equal(got.ids, want) {
		missing := slices.DeleteFunc(slices.Clone(want), func(id string) bool { return slices.Contains(got.ids, id) })
		extra := slices.DeleteFunc(slices.Clone(got.ids), func(id string) bool { return slices.Contains(want, id) })
		t.Errorf("the pages hold %d comments, want %d: missing %v, and not wanted %v", len(got.ids), len(want), missing, extra)
	}
	if got.total != total || got.reachable != len(want) || got.capped {
		t.Errorf("the search counts total %d, reachable %d, total_capped %t, want %d, %d, false", got.total, got.reachable, got.capped, total, len(want))
	}
}

// TestACommentOfAHiddenProjectThatMatchesBetterNeitherShowsNorCountsNorTakesAPlace: rita, limited to OPEN, searches as
// many comments of OPEN as a list of a kind holds, beside a comment of VAULT that matches better than all of them. She
// finds every one of OPEN's and no other, and they are all that the search counts.
func TestACommentOfAHiddenProjectThatMatchesBetterNeitherShowsNorCountsNorTakesAPlace(t *testing.T) {
	t.Parallel()
	for _, path := range limitedMemberPaths {
		t.Run(path.name, func(t *testing.T) {
			t.Parallel()
			w := newSearchRoutesWorld(t, path.options)
			visible := w.seedComments(t, "OPEN-1", contracts.SearchKindDepth, quayComment)
			hidden := w.seedComments(t, "VAULT-1", 1, betterComment)[0]
			on := w.limitedWithRowSecurity(t)
			if alice := w.commentSearch(t, on, nil, "alice", "marlinspike"); !slices.Contains(alice.ids, hidden) {
				t.Fatalf("control: alice, who reads VAULT, does not find its comment %s, so the test proves nothing about it", hidden)
			}
			requireCommentHits(t, w.commentSearch(t, on, &path, searchRoutesRestricted, "marlinspike"), visible, len(visible))
		})
	}
}

// TestACommentOnASessionFileThatTheCallersRoleDoesNotReadChangesNoAnswer: rita, limited to OPEN, searches as many
// comments of OPEN as a list of a kind holds, beside a comment on a file of her own session, with no project, that matches
// better than all of them. That comment is then hidden from every read of the role of requests but the keyword picks, as
// where the server's own check of a pick lets a row through that its caller does not read. She finds every comment of OPEN
// and not that one, and the search counts and reaches the comments of OPEN alone: the pick is sent again without the row
// that the caller's role dropped, so it takes no other comment's place.
func TestACommentOnASessionFileThatTheCallersRoleDoesNotReadChangesNoAnswer(t *testing.T) {
	t.Parallel()
	for _, path := range limitedMemberPaths {
		t.Run(path.name, func(t *testing.T) {
			t.Parallel()
			w := newSearchRoutesWorld(t, path.options)
			visible := w.seedComments(t, "OPEN-1", contracts.SearchKindDepth, quayComment)
			hidden := w.seedOwnSessionComment(t, betterComment)
			on := w.limitedWithRowSecurity(t)
			if before := w.commentSearch(t, on, &path, searchRoutesRestricted, "marlinspike"); !slices.Contains(before.ids, hidden) || before.reachable != len(visible) {
				t.Fatalf("control: before it is hidden, rita's search holds the comment on her session's file = %t and reaches %d, want true and %d",
					slices.Contains(before.ids, hidden), before.reachable, len(visible))
			}
			storetest.HideFromRequests(t, w.f.Database, "comments",
				`id = '`+hidden+`'::uuid and strpos(current_query(), `+store.QuoteLiteral(searchkit.SearchBM25LooseForTest)+`) = 0`)
			requireCommentHits(t, w.commentSearch(t, on, &path, searchRoutesRestricted, "marlinspike"), visible, len(visible))
		})
	}
}

// TestAKeywordPageWhoseOnlyHitIsACommentOnASessionFileCountsOne: rita, limited to OPEN, searches for a word that one
// comment holds, on a file of her own session, with no project. The page holds it and counts one.
func TestAKeywordPageWhoseOnlyHitIsACommentOnASessionFileCountsOne(t *testing.T) {
	t.Parallel()
	for _, path := range limitedMemberPaths {
		t.Run(path.name, func(t *testing.T) {
			t.Parallel()
			w := newSearchRoutesWorld(t, path.options)
			own := w.seedOwnSessionComment(t, "The holystone sits in the east shed.")
			on := w.limitedWithRowSecurity(t)
			requireCommentHits(t, w.commentSearch(t, on, &path, searchRoutesRestricted, "holystone"), []string{own}, 1)
		})
	}
}
