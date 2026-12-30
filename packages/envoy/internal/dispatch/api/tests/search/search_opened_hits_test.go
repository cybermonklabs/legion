//go:build testhooks

package search_test

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type storedOpenedHit struct {
	Rank   int
	Kind   string
	ItemID string
}

func openedHitsOf(t *testing.T, database *store.Store, search string) []storedOpenedHit {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select rank, kind, item_id from search_opened_hits where search_id = $1::uuid order by opened_at, id`, search)
	if err != nil {
		t.Fatalf("read the opened hits of %s: %v", search, err)
	}
	defer rows.Close()
	var hits []storedOpenedHit
	for rows.Next() {
		var hit storedOpenedHit
		if err := rows.Scan(&hit.Rank, &hit.Kind, &hit.ItemID); err != nil {
			t.Fatalf("scan an opened hit: %v", err)
		}
		hits = append(hits, hit)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the opened hits of %s: %v", search, err)
	}
	return hits
}

func requireOpenedHits(t *testing.T, database *store.Store, what, search string, want ...storedOpenedHit) {
	t.Helper()
	if got := openedHitsOf(t, database, search); !slices.Equal(got, want) {
		t.Fatalf("%s: the opened hits of the search are %+v, want %+v", what, got, want)
	}
}

func openedHitOf(hit displaymodel.SearchResult, rank int) map[string]any {
	return map[string]any{"kind": hit.Kind, "id": hit.ID, "rank": rank}
}

func openHit(t *testing.T, handler http.Handler, version, search, login, key string, body map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	return apitest.KeyedRequest(t, handler, http.MethodPost, version+"/search-records/"+search+"/opened-hits", body, login, key)
}

func requireOpenedHitRefused(t *testing.T, what string, response *httptest.ResponseRecorder, code apicode.Code) {
	t.Helper()
	if got, _ := testserver.RefusalOf(t, response); response.Code != code.Status() || got != code.Name() {
		t.Fatalf("%s answered %d %s, want %d %s", what, response.Code, response.Body.String(), code.Status(), code.Name())
	}
}

func openPageHit(t *testing.T, handler http.Handler, search string, page []displaymodel.SearchResult, kind, id string) *httptest.ResponseRecorder {
	t.Helper()
	return openHit(t, handler, "/api/v2", search, "alice", uuid.NewString(), openedHitOf(displaymodel.SearchResult{Kind: kind, ID: id}, rankOnPage(t, page, kind, id)))
}

func rankOnPage(t *testing.T, page []displaymodel.SearchResult, kind, id string) int {
	t.Helper()
	place := slices.IndexFunc(page, func(hit displaymodel.SearchResult) bool { return hit.Kind == kind && hit.ID == id })
	if place < 0 {
		t.Fatalf("the search answered %v, want %s %s among its hits", resultKinds(page), kind, id)
	}
	return place + 1
}

func createSixIssuesNaming(t *testing.T, handler http.Handler, project, word string) {
	t.Helper()
	if created := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{"key": project, "name": project}, "alice"); created.Code != http.StatusCreated {
		t.Fatalf("create the project: status=%d body=%s", created.Code, created.Body.String())
	}
	for _, topic := range []string{"harbour wall", "tide tables", "pelican census", "storm shutters", "lamp oil", "fog signal"} {
		title := word + " " + topic
		if issue := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{"project": project, "title": title, "spec": "Notes on " + strings.ToLower(title) + "."}, "alice"); issue.Code != http.StatusCreated {
			t.Fatalf("create %q: status=%d body=%s", title, issue.Code, issue.Body.String())
		}
	}
}

func searchPage(t *testing.T, handler http.Handler, target string, want int) (string, []displaymodel.SearchResult) {
	t.Helper()
	response := apitest.ServeSearch(handler, apitest.SearchAs(target, "alice", ""))
	id := apitest.SearchIDOf(t, target, response)
	page := apitest.DecodeBody[displaymodel.SearchResponse](t, response)
	if len(page.Results) < want {
		t.Fatalf("%s answered %d hits, want %d at least", target, len(page.Results), want)
	}
	return id, page.Results
}

func TestAnOpenedHitIsStoredOnlyForTheCallersOwnSearchAtItsRank(t *testing.T) {
	t.Parallel()
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	createSixIssuesNaming(t, handler, "OPENED", "Lanternwick")
	search, hits := searchPage(t, handler, "/api/v1/search?q=lanternwick&limit=3", 3)
	later, laterHits := searchPage(t, handler, "/api/v1/search?q=lanternwick&offset=3&limit=3", 1)
	api.ServerDetachedForTest(served).Wait()

	opened := openHit(t, handler, "/api/v1", search, "alice", uuid.NewString(), openedHitOf(hits[1], 2))
	if opened.Code != http.StatusCreated {
		t.Fatalf("alice's own second hit at rank 2 answered %d %s, want 201", opened.Code, opened.Body.String())
	}
	answer := apitest.DecodeBody[api.SearchOpenedHitForTest](t, opened)
	if answer.SearchID != search || answer.Rank != 2 || answer.Kind != hits[1].Kind || answer.ID != hits[1].ID || answer.OpenedAt.IsZero() {
		t.Errorf("the stored hit is answered %+v, want search %s, rank 2, %s %s and the time it was opened", answer, search, hits[1].Kind, hits[1].ID)
	}
	stored := storedOpenedHit{Rank: 2, Kind: hits[1].Kind, ItemID: hits[1].ID}
	requireOpenedHits(t, database, "alice's own hit at its rank", search, stored)

	for _, row := range []struct {
		name   string
		search string
		login  string
		body   map[string]any
		code   apicode.Code
	}{
		{"another person's search", search, "bob", openedHitOf(hits[1], 2), apicode.SearchRecordNotYours},
		{"a kind and id not at that rank", search, "alice", openedHitOf(hits[0], 2), apicode.OpenedHitNotAtRank},
		{"a rank past the page", search, "alice", openedHitOf(laterHits[0], 4), apicode.OpenedHitNotAtRank},
		{"an id no search record has", uuid.NewString(), "alice", openedHitOf(hits[1], 2), apicode.SearchRecordNotFound},
	} {
		t.Run(row.name, func(t *testing.T) {
			response := openHit(t, handler, "/api/v1", row.search, row.login, uuid.NewString(), row.body)
			requireOpenedHitRefused(t, row.name, response, row.code)
			requireOpenedHits(t, database, "after "+row.name, search, stored)
			if row.search != search {
				requireOpenedHits(t, database, "after "+row.name, row.search)
			}
		})
	}

	t.Run("a search read at offset 3", func(t *testing.T) {
		requireOpenedHitRefused(t, "its first hit at rank 1, its place on the page",
			openHit(t, handler, "/api/v2", later, "alice", uuid.NewString(), openedHitOf(laterHits[0], 1)), apicode.OpenedHitNotAtRank)
		requireOpenedHits(t, database, "its first hit at rank 1", later)
		if response := openHit(t, handler, "/api/v2", later, "alice", uuid.NewString(), openedHitOf(laterHits[0], 4)); response.Code != http.StatusCreated {
			t.Fatalf("its first hit at rank 4 answered %d %s, want 201", response.Code, response.Body.String())
		}
		requireOpenedHits(t, database, "its first hit at rank 4", later, storedOpenedHit{Rank: 4, Kind: laterHits[0].Kind, ItemID: laterHits[0].ID})
	})
}

// TestEachFullCallerOpensAHitOfItsOwnSearch: with every project public, a caller whose credential names no person stores
// its hit as a person does, and so does each caller of a search that was stored before its record had keys.
func TestEachFullCallerOpensAHitOfItsOwnSearch(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	rig.Issue(t, apitest.BrokerTestProject, "Lanternwick harbour wall", nil)
	const jobToken, accountToken = "a-job-token-held-to-one-project", "an-account-token-without-a-project"
	rig.Broker.Says(jobToken, apitest.LiveJobNamedToken(rig.Caller.Jkt))
	rig.Broker.Says(accountToken, apitest.PersonlessAccountToken(rig.Caller.Jkt))
	under := func(token string) func(t *testing.T, method, path string, body map[string]any) *httptest.ResponseRecorder {
		return func(t *testing.T, method, path string, body map[string]any) *httptest.ResponseRecorder {
			return rig.Send(t, token, method, path, body)
		}
	}
	callers := []struct {
		name, maker string
		send        func(t *testing.T, method, path string, body map[string]any) *httptest.ResponseRecorder
	}{
		{"alice", "alice", func(t *testing.T, method, path string, body map[string]any) *httptest.ResponseRecorder {
			return apitest.DispatchRequest(t, rig.Handler, method, path, body, "alice")
		}},
		{"the shared token", "the shared token", func(t *testing.T, method, path string, body map[string]any) *httptest.ResponseRecorder {
			return apitest.BearerRequest(t, rig.Handler, method, path, body)
		}},
		{"the shared token naming a session", "the shared token", func(t *testing.T, method, path string, body map[string]any) *httptest.ResponseRecorder {
			named := maps.Clone(body)
			if named != nil {
				named["actor"] = map[string]any{"kind": "session", "id": "session-that-a-shared-token-names"}
			}
			return apitest.BearerRequest(t, rig.Handler, method, path, named)
		}},
		{"a job's token held to one project", "the job", under(jobToken)},
		{"the token of a service's account", "the account", under(accountToken)},
	}
	for _, caller := range callers {
		for _, version := range []string{"/api/v1", "/api/v2"} {
			for _, keys := range []bool{true, false} {
				t.Run(fmt.Sprintf("%s %s keys=%t", caller.name, version, keys), func(t *testing.T) {
					found := caller.send(t, http.MethodGet, "/api/v1/search?q=lanternwick", nil)
					search := apitest.SearchIDOf(t, "the search of "+caller.name, found)
					hits := apitest.DecodeBody[displaymodel.SearchResponse](t, found).Results
					if len(hits) == 0 {
						t.Fatalf("%s finds nothing: %s", caller.name, found.Body)
					}
					api.ServerDetachedForTest(rig.Served).Wait()
					if !keys {
						takeSearchRecordKeys(t, rig.Database, search)
					}
					path, body := version+"/search-records/"+search+"/opened-hits", openedHitOf(hits[0], 1)
					for _, other := range callers {
						if other.maker != caller.maker {
							requireOpenedHitRefused(t, other.name+" opens a hit of "+caller.name, other.send(t, http.MethodPost, path, body), apicode.SearchRecordNotYours)
						}
					}
					requireOpenedHits(t, rig.Database, "after the refused hits", search)
					apitest.RequireTaken(t, caller.name+" opens a hit of its own search", caller.send(t, http.MethodPost, path, body), http.StatusCreated)
					requireOpenedHits(t, rig.Database, caller.name+"'s own hit", search, storedOpenedHit{Rank: 1, Kind: hits[0].Kind, ItemID: hits[0].ID})
				})
			}
		}
	}
}

func takeSearchRecordKeys(t *testing.T, database *store.Store, search string) {
	t.Helper()
	ctx := context.Background()
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `set local session_replication_role = replica`); err != nil {
			return err
		}
		taken, err := tx.Exec(ctx, `update search_records set filter_project_keys = null, filter_projects_truncated = null,
			names_project = null, maker_key = null, maker_project_key = null where id = $1::uuid and maker_key is not null`, search)
		if err == nil && taken.RowsAffected() != 1 {
			err = fmt.Errorf("%d records had a maker key, want 1", taken.RowsAffected())
		}
		return err
	}); err != nil {
		t.Fatalf("take the keys out of the search record %s: %v", search, err)
	}
}

func TestAnOpenedHitBeforeItsSearchIsStoredIsStoredOnTheRetry(t *testing.T) {
	t.Parallel()
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	createSixIssuesNaming(t, handler, "EARLY", "Lanternwick")
	release := apitest.HoldLock(t, database, "lock table search_records in share mode")
	search, hits := searchPage(t, handler, "/api/v1/search?q=lanternwick&limit=3", 1)
	apitest.AwaitLockWaiters(t, database, 1)
	body := openedHitOf(hits[0], 1)

	first := uuid.NewString()
	requireOpenedHitRefused(t, "the hit opened while the record waits", openHit(t, handler, "/api/v1", search, "alice", first, body), apicode.SearchRecordNotFound)
	requireOpenedHits(t, database, "the hit opened while the record waits", search)

	release()
	api.ServerDetachedForTest(served).Wait()
	oneSearchRecord(t, database, "id = $1::uuid", search)

	retry := uuid.NewString()
	stored := storedOpenedHit{Rank: 1, Kind: hits[0].Kind, ItemID: hits[0].ID}
	for attempt := range 2 {
		what := fmt.Sprintf("the retry under a new key, sent %d time(s)", attempt+1)
		response := openHit(t, handler, "/api/v1", search, "alice", retry, body)
		if response.Code != http.StatusCreated || apitest.Replayed(response) != (attempt > 0) {
			t.Fatalf("%s answered %d %s (replayed %v), want 201", what, response.Code, response.Body.String(), apitest.Replayed(response))
		}
		requireOpenedHits(t, database, what, search, stored)
	}

	again := openHit(t, handler, "/api/v1", search, "alice", first, body)
	requireOpenedHitRefused(t, "the same body under the first key", again, apicode.SearchRecordNotFound)
	if !apitest.Replayed(again) {
		t.Errorf("the same body under the first key answered its 404 afresh, want the first answer replayed")
	}
	requireOpenedHits(t, database, "the same body under the first key", search, stored)
}

type sendAs func(method, target string, body any) *httptest.ResponseRecorder

func holderOf(t *testing.T, rig *testserver.BrokerTokenRig, machine *testserver.BrokerCaller, token string) sendAs {
	t.Helper()
	return func(method, target string, body any) *httptest.ResponseRecorder {
		t.Helper()
		request := machine.Presenting(t, method, target, token, body)
		if method == http.MethodPost {
			request.Header.Set(contracts.IdempotencyKeyHeader, uuid.NewString())
		}
		return rig.Serve(request)
	}
}

func searchPageAs(t *testing.T, rig *testserver.BrokerTokenRig, send sendAs, target string) (string, []displaymodel.SearchResult) {
	t.Helper()
	response := send(http.MethodGet, target, nil)
	search := apitest.SearchIDOf(t, target, response)
	api.ServerDetachedForTest(rig.Served).Wait()
	return search, apitest.DecodeBody[displaymodel.SearchResponse](t, response).Results
}

func requireRefusedAsAWrongGuess(t *testing.T, rig *testserver.BrokerTokenRig, send sendAs, search, kind, id string, rank int) {
	t.Helper()
	hits := "/api/v2/search-records/" + search + "/opened-hits"
	wrong := send(http.MethodPost, hits, map[string]any{"kind": kind, "id": id + "-other", "rank": rank})
	requireOpenedHitRefused(t, "a wrong guess at the hidden hit's rank", wrong, apicode.OpenedHitNotAtRank)
	right := send(http.MethodPost, hits, map[string]any{"kind": kind, "id": id, "rank": rank})
	requireOpenedHitRefused(t, "the hidden hit at its rank", right, apicode.OpenedHitNotAtRank)
	_, wrongText := testserver.RefusalOf(t, wrong)
	if _, text := testserver.RefusalOf(t, right); text != wrongText {
		t.Errorf("the hidden hit is refused %q, want a wrong guess's %q", text, wrongText)
	}
	requireOpenedHits(t, rig.Database, "after a session that may not read the hit guessed twice", search)
}

func requireOpenedBy(t *testing.T, what string, send sendAs, search, kind, id string, rank int) {
	t.Helper()
	opened := send(http.MethodPost, "/api/v2/search-records/"+search+"/opened-hits", map[string]any{"kind": kind, "id": id, "rank": rank})
	if opened.Code != http.StatusCreated {
		t.Fatalf("%s answered %d %s, want 201", what, opened.Code, opened.Body.String())
	}
}

func TestAnOpenedHitTheCallersTokenMayNotReadIsRefusedAsAWrongGuess(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRig(t)
	seen := apitest.CreateInteractionIssue(t, rig.Handler, "SEEN", "Lanternwick harbour wall", "Notes on the harbour wall.")
	hidden := apitest.CreateInteractionIssue(t, rig.Handler, "HIDDEN", "Lanternwick tide tables", "Notes on the tide tables.")
	testserver.MakeProjectPrivate(t, rig.Database, rig.Deps, "HIDDEN")
	machine := testserver.NewBrokerCaller(t)
	listing := func(session, project string) sendAs {
		answer := apitest.PersonScopedTokenAnswer(machine.Jkt)
		answer.Session, answer.Projects = session, []string{project}
		rig.Broker.Says("a-token-of-"+session, answer)
		return holderOf(t, rig, machine, "a-token-of-"+session)
	}
	reads, readsNot := listing("ses_a1a1a1a1a1a1", "HIDDEN"), listing("ses_b2b2b2b2b2b2", "SEEN")
	search, page := searchPageAs(t, rig, reads, "/api/v1/search?q=lanternwick")
	hiddenRank, seenRank := rankOnPage(t, page, "issue", hidden.Key), rankOnPage(t, page, "issue", seen.Key)

	requireRefusedAsAWrongGuess(t, rig, readsNot, search, "issue", hidden.Key, hiddenRank)
	requireOpenedBy(t, "the hit of SEEN, for the session that may not read HIDDEN,", readsNot, search, "issue", seen.Key, seenRank)
	requireOpenedBy(t, "the hit of HIDDEN, for the session that reads it,", reads, search, "issue", hidden.Key, hiddenRank)
	requireOpenedHits(t, rig.Database, "each hit opened by a session that may read it", search,
		storedOpenedHit{Rank: seenRank, Kind: "issue", ItemID: seen.Key}, storedOpenedHit{Rank: hiddenRank, Kind: "issue", ItemID: hidden.Key})
}

func TestAnOpenedHitOfAConversationTheCallerMayNotReadIsRefusedAsAWrongGuess(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRig(t)
	for _, project := range []string{"HOME", "AWAY"} {
		apitest.CreateInteractionIssue(t, rig.Handler, project, project+" notes", "Notes.")
	}
	comment := apitest.SeedConversationFileComment(t, rig.Database)
	testserver.MakeProjectPrivate(t, rig.Database, rig.Deps, "HOME")
	machine := testserver.NewBrokerCaller(t)
	naming := func(session, project string) sendAs {
		answer := apitest.LiveNamedToken(machine.Jkt)
		answer.Session, answer.Projects = session, []string{project}
		rig.Broker.Says("a-token-of-"+session, answer)
		return holderOf(t, rig, machine, "a-token-of-"+session)
	}
	own, other := naming(apitest.ConversationSession, "HOME"), naming("ses_b2b2b2b2b2b2", "AWAY")
	search, page := searchPageAs(t, rig, own, "/api/v1/search?q=zebraquill&keywords_only=true")
	rank := rankOnPage(t, page, "comment", comment)

	requireRefusedAsAWrongGuess(t, rig, other, search, "comment", comment, rank)
	requireOpenedBy(t, "the comment on the conversation's file, for the conversation's session,", own, search, "comment", comment, rank)
	requireOpenedHits(t, rig.Database, "the hit opened by the conversation's session", search,
		storedOpenedHit{Rank: rank, Kind: "comment", ItemID: comment})
}

func TestAnOpenedHitOfEachKindIsStoredUntilItsItemIsGone(t *testing.T) {
	t.Parallel()
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	corpus := seedKindSearchCorpus(t, handler, "KIND", "Astrolabe survey")
	onNoProject := apitest.SeedConversationFileComment(t, database)
	search, page := searchPage(t, handler, "/api/v1/search?q=astrolabe", 5)
	projectless, projectlessPage := searchPage(t, handler, "/api/v1/search?q=zebraquill&keywords_only=true", 1)
	api.ServerDetachedForTest(served).Wait()

	for kind, id := range kindOf(corpus) {
		if opened := openPageHit(t, handler, search, page, kind, id); opened.Code != http.StatusCreated {
			t.Errorf("the hit %s %s answered %d %s, want 201", kind, id, opened.Code, opened.Body.String())
		}
	}
	if opened := openPageHit(t, handler, projectless, projectlessPage, "comment", onNoProject); opened.Code != http.StatusCreated {
		t.Errorf("a comment on a conversation's file, which belongs to no project, answered %d %s, want 201", opened.Code, opened.Body.String())
	}
	now := time.Now().UTC()
	listed := readSearchRecords(t, handler, "/api/v2/search-records?"+url.Values{
		"from": {now.Add(-time.Hour).Format(time.RFC3339Nano)}, "to": {now.Add(time.Hour).Format(time.RFC3339Nano)}}.Encode(), "alice")
	place := slices.Index(searchRecordIDs(listed), projectless)
	if place < 0 {
		t.Fatalf("alice reads the records %v, want her search %s among them", searchRecordIDs(listed), projectless)
	}
	record, rank := listed.Items[place], rankOnPage(t, projectlessPage, "comment", onNoProject)
	if len(record.Results) != len(projectlessPage) || len(record.OpenedHits) != 1 {
		t.Fatalf("her search is listed with %d results and %d opened hits, want %d and 1", len(record.Results), len(record.OpenedHits), len(projectlessPage))
	}
	if result, opened := memberNames(record.Results[rank-1]), memberNames(record.OpenedHits[0]); !slices.Equal(result, []string{"rank"}) || !slices.Equal(opened, []string{"opened_at", "rank"}) {
		t.Errorf("the list shows the comment that belongs to no project with %v, and its opened hit with %v, want its rank alone and the time it was opened", result, opened)
	}

	if removed := apitest.DispatchRequest(t, handler, http.MethodDelete, "/api/v1/comments/"+corpus.commentID, nil, "alice"); removed.Code != http.StatusOK {
		t.Fatalf("alice deletes her comment: %d %s", removed.Code, removed.Body.String())
	}
	stored := openedHitsOf(t, database, search)
	requireOpenedHitRefused(t, "the comment, deleted since the search",
		openPageHit(t, handler, search, page, "comment", corpus.commentID), apicode.OpenedHitNotAtRank)
	requireOpenedHits(t, database, "after the deleted comment", search, stored...)
}
