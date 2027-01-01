//go:build testhooks

package issuestate_test

import (
	"net/http"
	"slices"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func publishDesignGates(t *testing.T, handler http.Handler, issueKey string, gates []core.IssueDesignGateForTest) issues.IssueDesignGatesForTest {
	t.Helper()
	response := apitest.PublishDesignGatesResponse(t, handler, issueKey, map[string]any{"gates": gates, "actor": apitest.SessionActor()})
	if response.Code != http.StatusOK {
		t.Fatalf("publish %v on %s: status=%d body=%s", gates, issueKey, response.Code, response.Body.String())
	}
	return apitest.DecodeBody[issues.IssueDesignGatesForTest](t, response)
}

func TestTwoDesignGatePublishesOfOneIssueAtOnceLeaveOneWholeSet(t *testing.T) {
	t.Parallel()
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	apitest.CreateAdviceProject(t, handler, "DGATE")
	issue := testserver.CreateAdviceIssue(t, handler, "DGATE", "Racing publishes", nil).Key
	sets := [][]core.IssueDesignGateForTest{
		{{Step: model.GatedStepCriteria, ArtifactID: "artifact-a"}},
		{{Step: model.GatedStepSpec, ArtifactID: "artifact-b"}},
	}
	for round := range 20 {
		publishDesignGates(t, handler, issue, []core.IssueDesignGateForTest{
			{Step: model.GatedStepCriteria, ArtifactID: "artifact-z"},
			{Step: model.GatedStepSpec, ArtifactID: "artifact-z"},
		})
		codes := make([]int, 2)
		answers := make([][]core.IssueDesignGateForTest, 2)
		var start, done sync.WaitGroup
		start.Add(1)
		for index, set := range sets {
			done.Add(1)
			go func() {
				defer done.Done()
				start.Wait()
				response := apitest.PublishDesignGatesResponse(t, handler, issue, map[string]any{"gates": set, "actor": apitest.SessionActor()})
				codes[index] = response.Code
				if response.Code == http.StatusOK {
					answers[index] = apitest.DecodeBody[issues.IssueDesignGatesForTest](t, response).Gates
				}
			}()
		}
		start.Done()
		done.Wait()
		stored := testserver.RecordedDesignGates(t, handler, issue)
		if !slices.Equal(stored, sets[0]) && !slices.Equal(stored, sets[1]) {
			t.Errorf("round %d: the issue records %v, want exactly %v or %v", round+1, stored, sets[0], sets[1])
		}
		for index, set := range sets {
			if codes[index] != http.StatusOK {
				t.Errorf("round %d: publish %d answered %d, want 200", round+1, index, codes[index])
			} else if !slices.Equal(answers[index], set) {
				t.Errorf("round %d: publish %d of %v answered %v, want the set it stored", round+1, index, set, answers[index])
			}
		}
	}
}

// A daemon may still publish a gate of the retired `decisions` step, and one unknown step refuses the whole set, so the
// publish takes that gate and stores the set without it.
func TestADesignGatesPublishTakesTheDecisionsStepAndStoresTheSetWithoutIt(t *testing.T) {
	t.Parallel()
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	apitest.CreateAdviceProject(t, handler, "DROW")
	spec := "# Design\n\nThe design, as approved.\n"
	issue := testserver.CreateAdviceIssue(t, handler, "DROW", "Gated before the release", &spec)
	specOnly := []core.IssueDesignGateForTest{{Step: model.GatedStepSpec, ArtifactID: issue.PrimaryArtifactID}}
	published := publishDesignGates(t, handler, issue.Key, append([]core.IssueDesignGateForTest{{Step: "decisions", ArtifactID: issue.PrimaryArtifactID}}, specOnly...))
	if recorded := testserver.RecordedDesignGates(t, handler, issue.Key); !slices.Equal(published.Gates, specOnly) || !slices.Equal(recorded, specOnly) {
		t.Fatalf("a publish of the decisions step beside the spec answered %#v and stored %#v, want %#v", published.Gates, recorded, specOnly)
	}
}
