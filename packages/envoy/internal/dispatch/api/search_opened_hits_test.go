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
	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/internal/testwait"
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
	return keyedRequest(t, handler, http.MethodPost, version+"/search-records/"+search+"/opened-hits", body, login, key)
}

func requireOpenedHitRefused(t *testing.T, what string, response *httptest.ResponseRecorder, code apicode.Code) {
	t.Helper()
	if got, _ := refusalOf(t, response); response.Code != code.Status() || got != code.Name() {
		t.Fatalf("%s answered %d %s, want %d %s", what, response.Code, response.Body.String(), code.Status(), code.Name())
	}
}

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

func TestAnOpenedHitBeforeItsSearchIsStoredIsStoredOnTheRetry(t *testing.T) {
	t.Parallel()
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{})
	createSixIssuesNaming(t, handler, "EARLY", "Lanternwick")
	var maintenance <-chan error
	t.Run("the case owner holds statistics without blocking search writes", func(t *testing.T) {
		ctx := t.Context()
		if _, err := database.Pool.Exec(ctx, `update people set last_request_at = now() - interval '2 hours' where email = 'alice'`); err != nil {
			t.Fatal(err)
		}
		sampler := holdCutPlannerInputs(t, database)
		var ownerPID int32
		if err := database.Pool.QueryRow(ctx, `select pid from pg_stat_activity
			where datname = current_database() and application_name = 'test-cut-planner-inputs'`).Scan(&ownerPID); err != nil {
			t.Fatal(err)
		}
		connection, err := database.Pool.Acquire(ctx)
		if err != nil {
			t.Fatal(err)
		}
		pid := int32(connection.Conn().PgConn().PID())
		done := make(chan error, 1)
		maintenance = done
		go func() {
			defer connection.Release()
			_, err := connection.Exec(context.WithoutCancel(ctx), "analyze public.issues")
			done <- err
		}()
		testwait.Until(t, "ANALYZE of issues to wait for the case owner", func() ([]int32, bool) {
			select {
			case err := <-done:
				maintenance = nil
				t.Fatalf("ANALYZE finished before the case owner released the statistics fence: %v", err)
			default:
			}
			var blockers []int32
			if err := database.Pool.QueryRow(ctx, `select pg_blocking_pids($1)`, pid).Scan(&blockers); err != nil {
				t.Fatal(err)
			}
			return blockers, slices.Contains(blockers, ownerPID)
		})
		record, _ := searchPage(t, handler, "/api/v1/search?q=lanternwick&limit=3", 1)
		served.detached.Wait()
		oneSearchRecord(t, database, "id = $1::uuid", record)
		var refreshed bool
		if err := database.Pool.QueryRow(ctx, `select last_request_at > now() - interval '5 minutes' from people where email = 'alice'`).Scan(&refreshed); err != nil {
			t.Fatal(err)
		}
		if !refreshed {
			t.Fatal("the search did not record Alice's activity while the planner fence was held")
		}
		plan, counts := explainSearchSamplesWithPlannerFence(t, sampler.database, explaintest.Statement{
			SQL: `select key from public.issues where key = 'EARLY-1'`,
		}, nil, "analyze, buffers, timing off", "issue read with the case owner held", 1, 2, sampler.inputsHeld)
		if nodes := explaintest.Nodes(t, plan); len(nodes) == 0 || nodes[0].Rows != 1 || len(counts) != 2 {
			t.Fatal("the sampler did not finish two counted reads of the issue while ANALYZE waited")
		}
		t.Log("the sampler, the activity update, and the audit write all completed with ANALYZE still fenced")
	})
	if maintenance != nil {
		if err := testwait.Receive(t, "ANALYZE to finish after the case cleanup", maintenance); err != nil {
			t.Fatal(err)
		}
	}
	release := holdLock(t, database, "lock table search_records in share mode")
	search, hits := searchPage(t, handler, "/api/v1/search?q=lanternwick&limit=3", 1)
	awaitLockWaiters(t, database, 1)
	body := openedHitOf(hits[0], 1)

	first := uuid.NewString()
	requireOpenedHitRefused(t, "the hit opened while the record waits", openHit(t, handler, "/api/v1", search, "alice", first, body), apicode.SearchRecordNotFound)
	requireOpenedHits(t, database, "the hit opened while the record waits", search)

	release()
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
