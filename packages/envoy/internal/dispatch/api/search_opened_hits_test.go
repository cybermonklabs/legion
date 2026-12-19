package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// The opened-hit route (search_opened_hits.go): POST /api/v1/search-records/{id}/opened-hits and
// its /api/v2 path store one row of search_opened_hits for a hit a person opened from a search's
// answer, only for the caller's own search and only where the search's record holds that hit at
// that rank, and refuse every other with a code of its own, storing nothing. Each test reads the
// rows back from the store itself.

// storedOpenedHit is one row of search_opened_hits as a test reads it.
type storedOpenedHit struct {
	Rank   int
	Kind   string
	ItemID string
}

// openedHitsOf is every opened hit database holds for the search search, in the order they were
// stored.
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

// requireOpenedHits fails t unless database holds exactly want as the opened hits of search.
func requireOpenedHits(t *testing.T, database *store.Store, what, search string, want ...storedOpenedHit) {
	t.Helper()
	if got := openedHitsOf(t, database, search); !slices.Equal(got, want) {
		t.Fatalf("%s: the opened hits of the search are %+v, want %+v", what, got, want)
	}
}

// openedHitOf is the body the command bar sends for hit, opened at rank.
func openedHitOf(hit displaymodel.SearchResult, rank int) map[string]any {
	return map[string]any{"kind": hit.Kind, "id": hit.ID, "rank": rank}
}

// openHit posts body as an opened hit of the search search through version's path ("/api/v1" or
// "/api/v2"), as the person login, under the Idempotency-Key key, as the command bar sends one.
func openHit(t *testing.T, handler http.Handler, version, search, login, key string, body map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	return keyedRequest(t, handler, http.MethodPost, version+"/search-records/"+search+"/opened-hits", body, login, key)
}

// requireOpenedHitRefused fails t unless response is code's refusal at its status.
func requireOpenedHitRefused(t *testing.T, what string, response *httptest.ResponseRecorder, code apicode.Code) {
	t.Helper()
	if got, _ := refusalOf(t, response); response.Code != code.Status() || got != code.Name() {
		t.Fatalf("%s answered %d %s, want %d %s", what, response.Code, response.Body.String(), code.Status(), code.Name())
	}
}

// createSixIssuesNaming makes a project of six issues whose titles and specs all name word, so a
// search for it has more than one page of three.
func createSixIssuesNaming(t *testing.T, handler http.Handler, project, word string) {
	t.Helper()
	if created := dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{"key": project, "name": project}, "alice"); created.Code != http.StatusCreated {
		t.Fatalf("create the project: status=%d body=%s", created.Code, created.Body.String())
	}
	for _, topic := range []string{"harbour wall", "tide tables", "pelican census", "storm shutters", "lamp oil", "fog signal"} {
		title := word + " " + topic
		if issue := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{"project": project, "title": title, "spec": "Notes on " + strings.ToLower(title) + "."}, "alice"); issue.Code != http.StatusCreated {
			t.Fatalf("create %q: status=%d body=%s", title, issue.Code, issue.Body.String())
		}
	}
}

// searchPage is alice's search at target, its record's id and its hits, failing t for a page of
// fewer than want hits.
func searchPage(t *testing.T, handler http.Handler, target string, want int) (string, []displaymodel.SearchResult) {
	t.Helper()
	response := serveSearch(handler, searchAs(target, "alice", ""))
	id := searchIDOf(t, target, response)
	page := decodeBody[displaymodel.SearchResponse](t, response)
	if len(page.Results) < want {
		t.Fatalf("%s answered %d hits, want %d at least", target, len(page.Results), want)
	}
	return id, page.Results
}

// An opened hit is stored only for the caller's own search, and only where the search's record
// holds that hit at that rank, the hit's place in the answer's results plus the answer's offset:
// alice's own search with its second hit at rank 2 is 201, the stored row, and one row. Bob's post
// of the same hit to alice's search is 403 SEARCH_RECORD_NOT_YOURS; the first hit's kind and id at
// rank 2, and the fourth hit of the search at rank 4 on the record of its first page of three, are
// 409 OPENED_HIT_NOT_AT_RANK; and an id no record has is 404 SEARCH_RECORD_NOT_FOUND. After each
// refusal the search still holds its one row. A search read at offset=3 takes its first hit at rank
// 4, through the /api/v2 path, and refuses it at rank 1, its place on the page.
func TestAnOpenedHitIsStoredOnlyForTheCallersOwnSearchAtItsRank(t *testing.T) {
	t.Parallel()
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{})
	createSixIssuesNaming(t, handler, "OPENED", "Lanternwick")
	search, hits := searchPage(t, handler, "/api/v1/search?q=lanternwick&limit=3", 3)
	later, laterHits := searchPage(t, handler, "/api/v1/search?q=lanternwick&offset=3&limit=3", 1)
	served.detached.Wait()

	opened := openHit(t, handler, "/api/v1", search, "alice", uuid.NewString(), openedHitOf(hits[1], 2))
	if opened.Code != http.StatusCreated {
		t.Fatalf("alice's own second hit at rank 2 answered %d %s, want 201", opened.Code, opened.Body.String())
	}
	answer := decodeBody[searchOpenedHit](t, opened)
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

// A hit opened before its search's record is stored is refused as an unknown search, and stored
// when it is sent again once the record is: while a transaction holds search_records in share
// mode, alice's search answers and its record's insert waits on the lock, and the opened hit she
// posts under a first Idempotency-Key is 404 SEARCH_RECORD_NOT_FOUND and stores nothing. Once the
// lock is released and the record stored, the same body under a new key, as the command bar's
// retry sends it, is 201 and stores one row; sent again under that key it is replayed and stores
// none, and the same body under the first key replays the first answer's 404, since the keyed
// layer keeps a 4xx under its key. Share mode keeps every insert out and lets the route's read of
// the record through. The order of those events is the proof; no time is read. The search runs on
// a server of its own whose store is one connection (oneConnectionServer), the connection its
// record's insert runs on too, so the wait watches that backend alone queue behind the lock
// (storetest.WaitForQueuedBehind).
func TestAnOpenedHitBeforeItsSearchIsStoredIsStoredOnTheRetry(t *testing.T) {
	t.Parallel()
	handler, database, deps, served := newRegisteredTestServer(t, testServerOptions{})
	createSixIssuesNaming(t, handler, "EARLY", "Lanternwick")
	searchHandler, searching, searchPID := oneConnectionServer(t, deps)
	holder, release := holdLockTx(t, database, "lock table search_records in share mode")
	search, hits := searchPage(t, searchHandler, "/api/v1/search?q=lanternwick&limit=3", 1)
	storetest.WaitForQueuedBehind(t, holder, searchPID, make(chan struct{}))
	body := openedHitOf(hits[0], 1)

	first := uuid.NewString()
	requireOpenedHitRefused(t, "the hit opened while the record waits", openHit(t, handler, "/api/v1", search, "alice", first, body), apicode.SearchRecordNotFound)
	requireOpenedHits(t, database, "the hit opened while the record waits", search)

	release()
	searching.detached.Wait()
	served.detached.Wait()
	oneSearchRecord(t, database, "id = $1::uuid", search)

	retry := uuid.NewString()
	stored := storedOpenedHit{Rank: 1, Kind: hits[0].Kind, ItemID: hits[0].ID}
	for attempt := range 2 {
		what := fmt.Sprintf("the retry under a new key, sent %d time(s)", attempt+1)
		response := openHit(t, handler, "/api/v1", search, "alice", retry, body)
		if response.Code != http.StatusCreated || replayed(response) != (attempt > 0) {
			t.Fatalf("%s answered %d %s (replayed %v), want 201", what, response.Code, response.Body.String(), replayed(response))
		}
		requireOpenedHits(t, database, what, search, stored)
	}

	again := openHit(t, handler, "/api/v1", search, "alice", first, body)
	requireOpenedHitRefused(t, "the same body under the first key", again, apicode.SearchRecordNotFound)
	if !replayed(again) {
		t.Errorf("the same body under the first key answered its 404 afresh, want the first answer replayed")
	}
	requireOpenedHits(t, database, "the same body under the first key", search, stored)
}
