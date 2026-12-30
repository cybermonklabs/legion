//go:build !race && testhooks

package issues_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	appendCostEnv            = "DISPATCH_APPEND_COST"
	appendCostRounds         = 8
	appendCostEach           = 50
	appendCostWriters        = 10
	appendCostRate           = 50
	appendCostConcurrentRuns = 5
	appendCostSpan           = 10 * time.Second
	appendCostBusiestRate    = 5
	appendCostBusiestSpan    = 60 * time.Second
	appendCostSlow           = 100 * time.Millisecond
)

//nolint:paralleltest // it times appends against each other in wall-clock time, which the parallel tests' load on the same server would stretch unevenly.
func TestTheStoredPairTriggerKeepsEachAppendAndPrintsItsCost(t *testing.T) {
	if os.Getenv(appendCostEnv) != "1" {
		t.Skipf("set %s=1 to run the append-cost measurement, minutes of wall clock", appendCostEnv)
	}
	corpus := seedPrioritiesReadCorpus(t)
	corpus.census.Hold(t)
	database := corpus.database
	handler, _, _, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Store: database, Identity: apitest.HeaderIdentity(database)})
	keys := appendTargets(t, database)
	appends := &appendCostClients{handler: handler, keys: keys}

	serial := map[bool][]time.Duration{}
	for round := range appendCostRounds {
		with := round%2 == 1
		setPairTrigger(t, database, with)
		for range appendCostEach {
			serial[with] = append(serial[with], appends.one(t, keys[len(serial[with])%len(keys)]))
		}
	}
	fmt.Printf("append-cost: serial p90 difference %.2f ms\n", readMilliseconds(printAppendCostPair("serial", "", serial)))

	concurrentArms(t, database, appends, "concurrent", appendCostRate, appendCostSpan)
	concurrentArms(t, database, appends, "concurrent5", appendCostBusiestRate, appendCostBusiestSpan)

	census := readCorpusCensusOf(t, database)
	if census.storedDiffering != 0 || census.fieldsDiffering != 0 {
		t.Errorf("after the appends, %d pairs are held otherwise than the walk and %d rows store values that are not their issue's; want 0 and 0",
			census.storedDiffering, census.fieldsDiffering)
	}
}

// TestTheStoredPairTriggerKeepsEachConcurrentAppend is the measurement's check on the small
// fixture the read's writers are held on (seedSmallPriorityWriteFixture), with the trigger as
// deployed: appendCostWriters writers append to its member issues at once, appendCostEach appends
// each, as title changes, and then no pair of priority_members is held otherwise than the walk and no
// row stores values that are not its issue's.
func TestTheStoredPairTriggerKeepsEachConcurrentAppend(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	seedSmallPriorityWriteFixture(t, handler, database)
	setPairTrigger(t, database, false)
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

func (c *appendCostClients) one(t *testing.T, key string) time.Duration {
	title := c.titles.Add(1)
	request := apitest.NewDispatchRequest(t, http.MethodPatch, "/api/v1/issues/"+key,
		map[string]string{"title": fmt.Sprintf("Appended %d", title)}, "alice")
	response := httptest.NewRecorder()
	began := time.Now()
	c.handler.ServeHTTP(response, request)
	took := time.Since(began)
	if response.Code != http.StatusOK {
		t.Errorf("append to %s: status=%d body=%.300s", key, response.Code, response.Body.String())
	}
	return took
}

func (c *appendCostClients) atRate(t *testing.T, rate int, more func(time.Duration) bool) []time.Duration {
	t.Helper()
	var (
		mu   sync.Mutex
		took []time.Duration
		stop bool
	)
	began := time.Now()
	keepGoing := func() bool {
		mu.Lock()
		defer mu.Unlock()
		if !stop && !more(time.Since(began)) {
			stop = true
		}
		return !stop
	}
	period := time.Second * appendCostWriters / time.Duration(rate)
	var writers sync.WaitGroup
	for writer := range appendCostWriters {
		writers.Add(1)
		go func() {
			defer writers.Done()
			ticker := time.NewTicker(period)
			defer ticker.Stop()
			for n := 0; keepGoing(); n++ {
				d := c.one(t, c.keys[(writer+n*appendCostWriters)%len(c.keys)])
				mu.Lock()
				took = append(took, d)
				mu.Unlock()
				<-ticker.C
			}
		}()
	}
	writers.Wait()
	if len(took) == 0 {
		t.Fatal("no append was made")
	}
	return took
}

func concurrentArms(t *testing.T, database *store.Store, appends *appendCostClients, kind string, rate int, span time.Duration) {
	t.Helper()
	pooled := map[bool][]time.Duration{}
	var grew []time.Duration
	for run := range appendCostConcurrentRuns {
		arms := map[bool][]time.Duration{}
		for _, with := range alternateArms(run) {
			setPairTrigger(t, database, with)
			arms[with] = appends.atRate(t, rate, func(elapsed time.Duration) bool { return elapsed < span })
			pooled[with] = append(pooled[with], arms[with]...)
		}
		difference := printAppendCostPair(kind, fmt.Sprintf(" run=%d", run+1), arms)
		fmt.Printf("append-cost: %s run=%d first=%s p90 difference %.2f ms\n",
			kind, run+1, appendArm(kind, alternateArms(run)[0]), readMilliseconds(difference))
		grew = append(grew, difference)
	}
	printAppendCostPair(kind, " all", pooled)
	for _, with := range []bool{false, true} {
		slow := 0
		for _, took := range pooled[with] {
			if took > appendCostSlow {
				slow++
			}
		}
		fmt.Printf("append-cost: arm=%s all %d of %d appends took more than %s\n", appendArm(kind, with), slow, len(pooled[with]), appendCostSlow)
	}
	slices.Sort(grew)
	differences := make([]string, len(grew))
	for at, d := range grew {
		differences[at] = fmt.Sprintf("%.2f", readMilliseconds(d))
	}
	fmt.Printf("append-cost: %s p90 differences, sorted, [%s] ms; median %.2f ms\n",
		kind, strings.Join(differences, " "), readMilliseconds(grew[len(grew)/2]))
}

func setPairTrigger(t *testing.T, database *store.Store, on bool) {
	t.Helper()
	toggle := "disable"
	if on {
		toggle = "enable"
	}
	if _, err := database.Pool.Exec(context.Background(), `alter table issues `+toggle+` trigger issues_priority_members_pair`); err != nil {
		t.Fatalf("%s the pair's trigger: %v", toggle, err)
	}
}

func printAppendCostPair(kind, suffix string, arms map[bool][]time.Duration) time.Duration {
	without := printAppendCost(appendArm(kind, false)+suffix, arms[false])
	with := printAppendCost(appendArm(kind, true)+suffix, arms[true])
	return with - without
}

func printAppendCost(arm string, took []time.Duration) time.Duration {
	sorted := slices.Clone(took)
	slices.Sort(sorted)
	p90 := nearestRank(sorted, 0.9)
	fmt.Printf("append-cost: arm=%s appends=%d p50=%.2f p90=%.2f p99=%.2f max=%.2f\n", arm, len(sorted),
		readMilliseconds(nearestRank(sorted, 0.5)), readMilliseconds(p90), readMilliseconds(nearestRank(sorted, 0.99)),
		readMilliseconds(sorted[len(sorted)-1]))
	return p90
}

func alternateArms(run int) []bool {
	if run%2 == 1 {
		return []bool{true, false}
	}
	return []bool{false, true}
}

func appendArm(kind string, with bool) string {
	if with {
		return kind + "-with"
	}
	return kind + "-without"
}
