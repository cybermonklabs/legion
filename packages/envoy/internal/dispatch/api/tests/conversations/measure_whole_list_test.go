//go:build testhooks

package conversations_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestMeasureWholeCommentList(t *testing.T) {
	const reps = 5
	handler, database, _, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Store: storetest.Open(t)})
	apitest.CreateTestProject(t, handler, "PAGES")
	paragraph := strings.Repeat("The reader of this list wants the same rows in the same order, and `code` with a [link](https://example.com/a). ", 3)
	type list struct {
		name, key string
		size      int
	}
	lists := []list{{name: "ordinary", size: 40}, {name: "busy", size: 3700}, {name: "largest", size: 15947}}
	var seeds []string
	for i := range lists {
		l := &lists[i]
		l.key = apitest.CreateIssue(t, handler, map[string]string{"project": "PAGES", "title": l.name, "spec": "The spec.\n"}, "alice").Key
		id := func(n string) string { return `md5('` + l.name + ` ' || ` + n + `)::uuid` }
		seeds = append(seeds, fmt.Sprintf(`
			insert into comments (id, issue_key, author, body, reply_to, created_at)
			select %s, '%s', '{"kind":"user","id":"alice"}', 'Comment ' || n || E'\n\n%s\n\n%s\n\n- one\n- two',
			       case when n %% 3 <> 0 and n > 20 then %s end, timestamptz '2026-01-01' + n * interval '1 minute'
			from generate_series(1, %d) n`, id("n"), l.key, paragraph, paragraph, id("(n / 20 * 3 + 3)"), l.size),
			fmt.Sprintf(`
			insert into comment_mentions (comment_id, target, delivery)
			select %s, 'session:s' || n, 'steer' from generate_series(4, %d, 4) n`, id("n"), l.size),
			fmt.Sprintf(`
			insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state)
			select %s, 'session:s' || n, attempt, 'steer', 's' || n, case attempt when 1 then 'failed' else 'sent' end
			from generate_series(4, %d, 4) n cross join generate_series(1, 2) attempt`, id("n"), l.size))
	}
	seeds = append(seeds, `
		insert into comments (issue_key, author, body) select 'SMALL-' || n, '{"kind":"user","id":"alice"}', 'Beside the lists.'
		from generate_series(1, 20000) n, generate_series(1, 50)`)
	seedComments(t, database, seeds...)
	apitest.VacuumUntilAllVisible(t, database, "comments")
	if _, err := database.Pool.Exec(t.Context(), `analyze`); err != nil {
		t.Fatal(err)
	}
	var invalid int
	if err := database.Pool.QueryRow(t.Context(), `select count(*) from pg_index where not indisvalid`).Scan(&invalid); err != nil {
		t.Fatal(err)
	}
	t.Logf("MEASURE indexes that are not valid: %d", invalid)

	get := func(target string) (time.Duration, int) {
		request := httptest.NewRequest(http.MethodGet, target, nil)
		request.Header.Set("X-Dispatch-User", "alice")
		request.Header.Set("Dispatch-Trees", "1")
		request.Header.Set("Accept-Encoding", "gzip")
		response := httptest.NewRecorder()
		started := time.Now()
		handler.ServeHTTP(response, request)
		took := time.Since(started)
		if response.Code != http.StatusOK {
			t.Errorf("GET %s: %d %s", target, response.Code, response.Body.String())
		}
		return took, response.Body.Len()
	}
	type way struct {
		name    string
		limit   int
		workers int
	}
	ways := []way{{"old, whole list", 0, 1}}
	for _, limit := range []int{200, 1000, 5000} {
		ways = append(ways, way{fmt.Sprintf("v2, %d a page, 4 at once", limit), limit, 4}, way{fmt.Sprintf("v2, %d a page, one after the other", limit), limit, 1})
	}
	read := func(l list, w way, size int) (whole, first, last time.Duration, requests, largest int) {
		if w.limit == 0 {
			took, bytes := get("/api/v1/issues/" + l.key + "/comments")
			return took, took, took, 1, bytes
		}
		page := func(offset int) (time.Duration, int) {
			return get(fmt.Sprintf("/api/v2/issues/%s/comments?limit=%d&offset=%d", l.key, w.limit, offset))
		}
		var offsets []int
		for offset := w.limit - 1; offset+1 < size; offset += w.limit - 1 {
			offsets = append(offsets, offset)
		}
		started := time.Now()
		first, largest = page(0)
		requests = 1 + len(offsets)
		var mu sync.Mutex
		var group sync.WaitGroup
		queue := make(chan int)
		for range w.workers {
			group.Go(func() {
				for offset := range queue {
					took, bytes := page(offset)
					mu.Lock()
					largest, last = max(largest, bytes), took
					mu.Unlock()
				}
			})
		}
		for _, offset := range offsets {
			queue <- offset
		}
		close(queue)
		group.Wait()
		return time.Since(started), first, last, requests, largest
	}
	median := func(times []time.Duration) string {
		slices.Sort(times)
		return fmt.Sprintf("%.1f ms (%.1f to %.1f)", float64(times[len(times)/2].Microseconds())/1000, float64(times[0].Microseconds())/1000, float64(times[len(times)-1].Microseconds())/1000)
	}
	for _, l := range lists {
		size := l.size
		results := map[string]map[string][]time.Duration{}
		requests, largest := map[string]int{}, map[string]int{}
		for rep := range reps {
			order := slices.Clone(ways)
			if rep%2 == 1 {
				slices.Reverse(order)
			}
			for _, w := range order {
				if results[w.name] == nil {
					results[w.name] = map[string][]time.Duration{}
				}
				apitest.WantStatus(t, "comment", apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+l.key+"/comments", map[string]any{"body": "One more."}, "alice"), http.StatusCreated)
				size++
				after, first, _, n, bytes := read(l, w, size)
				again, _, _, _, _ := read(l, w, size)
				results[w.name]["after one new comment"] = append(results[w.name]["after one new comment"], after)
				results[w.name]["first page after it"] = append(results[w.name]["first page after it"], first)
				results[w.name]["again, nothing new"] = append(results[w.name]["again, nothing new"], again)
				requests[w.name], largest[w.name] = n, max(largest[w.name], bytes)
			}
		}
		for _, w := range ways {
			for _, state := range []string{"after one new comment", "first page after it", "again, nothing new"} {
				t.Logf("MEASURE %s (%d comments) | %s | %s | %s | %d requests | largest answer %.2f MB gzip", l.name, l.size, w.name, state, median(results[w.name][state]), requests[w.name], float64(largest[w.name])/1e6)
			}
		}
	}
}
