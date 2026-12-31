//go:build !race && testhooks

package issues_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	appendCostEach    = 50
	appendCostWriters = 10
)

// TestTheStoredPairTriggerKeepsEachConcurrentAppend changes member issue titles
// from concurrent writers and checks every stored pair against the walk and
// every copied field against its issue.
func TestTheStoredPairTriggerKeepsEachConcurrentAppend(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	seedSmallPriorityWriteFixture(t, handler, database)
	if _, err := database.Pool.Exec(t.Context(), `alter table issues disable trigger issues_priority_members_pair`); err != nil {
		t.Fatalf("disable the pair's trigger: %v", err)
	}
	appends := &appendCostClients{handler: handler, keys: appendTargets(t, database)}
	var writers sync.WaitGroup
	for writer := range appendCostWriters {
		writers.Go(func() {
			for n := range appendCostEach {
				appends.one(t, appends.keys[(writer+n*appendCostWriters)%len(appends.keys)])
			}
		})
	}
	writers.Wait()
	census := readCorpusCensusOf(t, database)
	if census.storedDiffering != 0 || census.fieldsDiffering != 0 {
		t.Errorf("after %d concurrent appends, %d pairs are held otherwise than the walk and %d rows store values that are not their issue's; want 0 and 0",
			appendCostWriters*appendCostEach, census.storedDiffering, census.fieldsDiffering)
	}
}

func appendTargets(t *testing.T, database *store.Store) []string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select m.issue_key from priority_members m join issues i on i.key = m.issue_key
		where i.closed_at is null
		group by m.issue_key order by count(*) desc, m.issue_key limit 40`)
	if err != nil {
		t.Fatalf("read the issues with the most rows: %v", err)
	}
	var keys []string
	for rows.Next() {
		var key string
		if err := rows.Scan(&key); err != nil {
			t.Fatalf("read an issue key: %v", err)
		}
		keys = append(keys, key)
	}
	if err := rows.Err(); err != nil || len(keys) == 0 {
		t.Fatalf("read the issues with the most rows: %d keys, %v", len(keys), err)
	}
	return keys
}

type appendCostClients struct {
	handler http.Handler
	keys    []string
	titles  atomic.Int64
}

func (c *appendCostClients) one(t *testing.T, key string) {
	title := c.titles.Add(1)
	request := apitest.NewDispatchRequest(t, http.MethodPatch, "/api/v1/issues/"+key,
		map[string]string{"title": fmt.Sprintf("Appended %d", title)}, "alice")
	response := httptest.NewRecorder()
	c.handler.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Errorf("append to %s: status=%d body=%.300s", key, response.Code, response.Body.String())
	}
}
