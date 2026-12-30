//go:build testhooks

package search_test

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/explaintest"
)

const labelCrowd = 30

func newLabelWorld(t *testing.T) *store.Store {
	t.Helper()
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	scope := apitest.CreateInteractionIssue(t, handler, "SCOPE", "Orrery calibration", "The orrery drifts by a degree.")
	testserver.CreateProjectIssue(t, handler, "SCOPE", "Orrery gear train", "The orrery's gears need oiling.")
	apitest.SearchComment(t, handler, scope.Key, "alice", "The orrery case is cracked.")
	apitest.CreateInteractionIssue(t, handler, "OTHER", "Orrery crowd 0", "An orrery, one of many.")
	for i := 1; i < labelCrowd; i++ {
		testserver.CreateProjectIssue(t, handler, "OTHER", fmt.Sprintf("Orrery crowd %d", i), fmt.Sprintf("Orrery number %d of the crowd.", i))
	}
	apitest.CreateInteractionIssue(t, handler, "THIRD", "Orrery museum", "The museum's orrery.")
	testserver.AwaitBackgroundWrites(t, served)
	apitest.DrainSearchItems(t, context.Background(), database)
	return database
}

func withoutLabel(t *testing.T, read string, parameters core.SearchParametersForTest) string {
	t.Helper()
	label := core.SearchBM25LabelForTest(core.SearchParametersProjectScopeForTest(parameters)) + " and "
	scans := strings.Count(read, "from search_items s\n")
	if labels := strings.Count(read, label); labels != scans || scans == 0 {
		t.Fatalf("the read tests the project label %d times in its %d candidate scans of search_items, want once in each: %s", labels, scans, read)
	}
	return strings.ReplaceAll(read, label, "")
}

func TestTheBM25ReadOfAProjectRejectsAnotherProjectsRowsBeforeItsOwnerProbes(t *testing.T) {
	t.Parallel()
	database := newLabelWorld(t)
	ctx := context.Background()
	parameters := *core.NewSearchParametersForTest(core.SearchParametersFieldsForTest{Text: "orrery", Project: "SCOPE", Limit: core.SearchDefaultLimitForTest,
		Who: model.Actor{Kind: "user", ID: "alice"}, Viewer: apitest.EveryProjectViewer})
	for path := range core.SearchBM25PathsForTest {
		probes := func(read string) float64 {
			var loops float64
			for _, node := range explaintest.Nodes(t, testserver.ExplainBM25Read(t, ctx, database, "explain (analyze, format json) ", read, path, parameters)) {
				if node.Relation == "issues" && node.Alias == "i" {
					loops += node.Loops
				}
			}
			return loops
		}
		read := testserver.Bm25ReadOn(parameters, path)
		if control := probes(withoutLabel(t, read, parameters)); control < labelCrowd {
			t.Fatalf("on path %d the read without the label probed issues' owners %v times, want at least OTHER's %d: the fixture reaches no probe", path, control, labelCrowd)
		}
		if got := probes(read); got >= labelCrowd {
			t.Errorf("on path %d the read probed issues' owners %v times, want fewer than OTHER's %d issues: another project's rows reach the probes", path, got, labelCrowd)
		}
	}
}
