//go:build testhooks

package search_test

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/search/searchkit"
)

func TestMeasureTheNamedKeyCheck(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{SearchItemsWorkerRuns: true})
	var keys []string
	for i := range 60 {
		title := fmt.Sprintf("Harbour rota %d", i)
		if i%3 == 0 {
			title = fmt.Sprintf("Lantern quorum survey %d", i)
		}
		if i == 0 {
			keys = append(keys, apitest.CreateInteractionIssue(t, handler, "RCOST", title, "").Key)
			continue
		}
		keys = append(keys, apitest.CreateIssue(t, handler, map[string]string{"project": "RCOST", "title": title}, "alice").Key)
	}
	apitest.DrainSearchItems(t, t.Context(), database)
	conn, err := database.Pool.Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	viewer := access.VisibilityArgument(apitest.EveryProjectViewer)
	measure := func(name string, run func(i int) error) {
		var took []time.Duration
		for i := range 400 {
			started := time.Now()
			if err := run(i); err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			if i >= 50 {
				took = append(took, time.Since(started))
			}
		}
		slices.Sort(took)
		t.Logf("COST %s: n=%d median=%s p90=%s p99=%s", name, len(took), took[len(took)/2], took[len(took)*9/10], took[len(took)*99/100])
	}
	measure("select 1", func(int) error {
		var one int
		return conn.QueryRow(t.Context(), "select 1").Scan(&one)
	})
	for _, named := range []int{1, 3} {
		measure(fmt.Sprintf("named-key check, %d keys", named), func(i int) error {
			picked := make([]string, named)
			for k := range picked {
				picked[k] = keys[(i*named+k)%len(keys)]
			}
			text := fmt.Sprintf(`%s "lantern quorum"`, picked[0])
			var meeting []string
			return conn.QueryRow(t.Context(), searchkit.SearchNamedMeetingSQLForTest, text, picked, viewer).Scan(&meeting)
		})
	}
}
