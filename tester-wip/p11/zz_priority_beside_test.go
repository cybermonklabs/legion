//go:build testhooks

package issues_test

import (
	"fmt"
	"net/http"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// Closes and reopens of issues that serve a priority, alone and then beside writes of that priority.
func TestZZClosesBesidePriorityWrites(t *testing.T) {
	handler, database := testserver.NewTestHandlerWithStore(t)
	projects := []string{"TEAM", "SIDE"}
	for _, project := range projects {
		apitest.CreateTestProject(t, handler, project)
	}
	apitest.PublishControllers(t, database, "TEAM")
	for _, id := range []string{"first", "board", "last"} {
		apitest.CreateTestPriority(t, handler, map[string]any{"id": id, "title": id}, "alice")
	}
	const closers = 6
	issues := make([][]string, closers)
	for i := range 60 {
		response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues",
			map[string]any{"project": projects[i%2], "title": fmt.Sprintf("Issue %d", i), "advances": []string{"board"}}, "alice")
		apitest.RequireTaken(t, "create an issue", response, http.StatusCreated)
		issues[i%closers] = append(issues[i%closers], apitest.DecodeBody[model.Issue](t, response).Key)
	}
	type answer struct {
		took   time.Duration
		status int
		body   string
	}
	for _, scene := range []string{"alone", "beside"} {
		var mu sync.Mutex
		answers := map[string][]answer{}
		send := func(kind, method, path string, body any) {
			began := time.Now()
			response := apitest.DispatchRequest(t, handler, method, path, body, "alice")
			mu.Lock()
			defer mu.Unlock()
			answers[kind] = append(answers[kind], answer{time.Since(began), response.Code, response.Body.String()})
		}
		end := time.Now().Add(40 * time.Second)
		var work sync.WaitGroup
		for closer := range closers {
			work.Go(func() {
				for n := 0; n%2 == 1 || time.Now().Before(end); n++ {
					key := issues[closer][n/2%len(issues[closer])]
					kind, status := "close", "done"
					if n%2 == 1 {
						kind, status = "reopen", "todo"
					}
					if closer%2 == 0 {
						send(kind, http.MethodPatch, "/api/v2/issues/"+key, map[string]any{"status": status})
					} else {
						send(kind, http.MethodPatch, "/api/v1/issues/"+key, map[string]any{"status": status})
					}
				}
			})
		}
		if scene == "beside" {
			for writer := range 3 {
				work.Go(func() {
					for n := 0; time.Now().Before(end); n++ {
						switch {
						case writer == 0:
							send("rename a priority", http.MethodPatch, "/api/v2/priorities/board", map[string]any{"title": fmt.Sprintf("Board %d", n)})
						case writer == 1 && n%2 == 0:
							send("move a priority", http.MethodPatch, "/api/v2/priorities/board", map[string]any{"rank": map[string]any{"before": "first"}})
						case writer == 1:
							send("move a priority", http.MethodPatch, "/api/v2/priorities/board", map[string]any{"rank": map[string]any{"after": "last"}})
						default:
							send("create beside", http.MethodPost, "/api/v1/issues",
								map[string]any{"project": "TEAM", "title": fmt.Sprintf("Beside %d of its own words %d", n, n*7919), "advances": []string{"board"}})
						}
					}
				})
			}
		}
		work.Wait()
		for kind, all := range answers {
			slices.SortFunc(all, func(a, b answer) int { return int(a.took - b.took) })
			statuses := map[int]int{}
			sample := ""
			for _, one := range all {
				statuses[one.status]++
				if one.status >= 300 && sample == "" {
					sample = one.body[:min(len(one.body), 260)]
				}
			}
			at := func(share float64) int64 { return all[int(share*float64(len(all)-1))].took.Milliseconds() }
			t.Logf("ZZPRIO %s | %s | n=%d p50=%d p95=%d p99=%d max=%d ms | %v %s", scene, kind, len(all), at(.5), at(.95), at(.99), at(1), statuses, sample)
			if (kind == "close" || kind == "reopen") && (at(1) > 2000 || len(statuses) != 1 || statuses[http.StatusOK] == 0) {
				t.Errorf("ZZBAD %s %s: max %d ms, statuses %v", scene, kind, at(1), statuses)
			}
		}
	}
}
