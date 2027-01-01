//go:build testhooks

package routes_test

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// PROBE ONLY: not for merge. Sums the time of named spans per top-level test.
var probeTimes = struct {
	sync.Mutex
	d map[string]map[string]time.Duration
	n map[string]map[string]int
}{d: map[string]map[string]time.Duration{}, n: map[string]map[string]int{}}

func probeTop(t testing.TB) string {
	name, _, _ := strings.Cut(t.Name(), "/")
	return name
}

func probeAdd(t testing.TB, what string, d time.Duration) {
	top := probeTop(t)
	probeTimes.Lock()
	defer probeTimes.Unlock()
	if probeTimes.d[top] == nil {
		probeTimes.d[top], probeTimes.n[top] = map[string]time.Duration{}, map[string]int{}
	}
	probeTimes.d[top][what] += d
	probeTimes.n[top][what]++
}

func probeSpan(t testing.TB, what string) func() {
	began := time.Now()
	return func() { probeAdd(t, what, time.Since(began)) }
}

func probeDump(t testing.TB) {
	top := probeTop(t)
	probeTimes.Lock()
	defer probeTimes.Unlock()
	names := make([]string, 0, len(probeTimes.d[top]))
	for name := range probeTimes.d[top] {
		names = append(names, name)
	}
	slices.Sort(names)
	var b strings.Builder
	for _, name := range names {
		fmt.Fprintf(&b, "\nPROBE %s | %-40s %8.2fs n=%d", top, name, probeTimes.d[top][name].Seconds(), probeTimes.n[top][name])
	}
	t.Log(b.String())
}

func probeSettle(t *testing.T, served *api.ServerForTest, database *store.Store) []string {
	t.Helper()
	end := probeSpan(t, "settle.background")
	testserver.AwaitBackgroundWrites(t, served)
	end()
	end = probeSpan(t, "settle.relay1")
	testserver.AwaitRelayAndOutboxIdle(t, database)
	end()
	end = probeSpan(t, "settle.resume")
	resumed := resumeSideBySideSettlements(t, served, database)
	end()
	end = probeSpan(t, "settle.documents")
	testserver.AwaitSettledDocuments(t, database)
	end()
	end = probeSpan(t, "settle.relay2")
	testserver.AwaitRelayAndOutboxIdle(t, database)
	end()
	end = probeSpan(t, "settle.drain")
	apitest.DrainSearchItems(t, context.Background(), database)
	end()
	return resumed
}
