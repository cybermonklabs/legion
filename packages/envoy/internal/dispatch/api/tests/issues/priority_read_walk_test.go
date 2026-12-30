//go:build !race && testhooks

package issues_test

import (
	"bytes"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

func TestThePrioritiesReadAnswersAsTheWalkOnTheCorpus(t *testing.T) {
	t.Parallel()
	corpus := seedPrioritiesReadCorpus(t)
	corpus.census.Hold(t)
	trace := &testserver.SpeedTrace{}
	handler, _, _, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Store: corpus.database, Tracer: trace, Identity: apitest.HeaderIdentity(corpus.database)})
	largest := readCorpusLargestProjects(t, corpus.database, 1)
	for _, form := range prioritiesReadForms {
		for _, projects := range [][]string{{}, largest} {
			target := form.Target(projects)
			got, want := readStoredPriorities(t, handler, trace, target, form.summary), walkedPrioritiesBytes(t, corpus.database, projects, form.summary)
			if !bytes.Equal(got, want) {
				t.Errorf("GET %s over priority_members answers %d bytes, want the walk's %d byte for byte: %s", target, len(got), len(want), apitest.BodyDifference(string(got), string(want)))
			}
		}
	}
}
