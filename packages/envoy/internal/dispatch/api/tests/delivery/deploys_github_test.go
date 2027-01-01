//go:build testhooks

package delivery_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
)

func TestARepeatedDeployAsksGitHubNothing(t *testing.T) {
	t.Parallel()
	const (
		c1 = "c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1"
		c2 = "c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2"
		c3 = "c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3"
		c4 = "c4c4c4c4c4c4c4c4c4c4c4c4c4c4c4c4c4c4c4c4"
	)
	handler, _, _, fake := testserver.ReadThroughGitHub(t, "acme/widgets")
	fake.HoldsCommits()
	requireAsks := func(t *testing.T, what, sha string, want int) {
		t.Helper()
		if got := fake.CommitAsks(sha); got != want {
			t.Errorf("%s: GitHub was asked for commit %s %d times, want %d", what, sha, got, want)
		}
	}
	atGeneration := func(program, commit string, generation int64) map[string]any {
		body := apitest.DeployBody(program, commit)
		body["generation"] = generation
		return body
	}
	requireUnknown := func(t *testing.T, what string, body map[string]any) {
		t.Helper()
		response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/deploys", body, "alice")
		if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), "DEPLOY_COMMIT_UNKNOWN") {
			t.Fatalf("%s answered HTTP %d %s, want 400 DEPLOY_COMMIT_UNKNOWN", what, response.Code, response.Body)
		}
	}
	var renderer, worker apitest.ObservedDeploy

	t.Run("a. the current commit again asks nothing", func(t *testing.T) {
		renderer = apitest.PostDeploy(t, handler, apitest.DeployBody("renderer", c1), http.StatusCreated)
		requireAsks(t, "a new deploy", c1, 1)
		again := apitest.PostDeploy(t, handler, apitest.DeployBody("renderer", c1), http.StatusOK)
		if again.ID != renderer.ID || again.Commit != c1 {
			t.Errorf("the current commit again answered %+v, want the stored deploy %+v", again, renderer)
		}
		requireAsks(t, "the current commit again", c1, 1)
	})

	t.Run("b. a generation again at its own commit asks nothing", func(t *testing.T) {
		worker = apitest.PostDeploy(t, handler, atGeneration("worker", c2, 3), http.StatusCreated)
		requireAsks(t, "a new generation", c2, 1)
		again := apitest.PostDeploy(t, handler, atGeneration("worker", c2, 3), http.StatusOK)
		if again.ID != worker.ID || again.Commit != c2 {
			t.Errorf("generation 3 again answered %+v, want the stored deploy %+v", again, worker)
		}
		requireAsks(t, "generation 3 again", c2, 1)
	})

	t.Run("c. a generation again at another commit asks GitHub first", func(t *testing.T) {
		stored := apitest.PostDeploy(t, handler, atGeneration("worker", c3, 3), http.StatusOK)
		if stored.ID != worker.ID || stored.Commit != c2 {
			t.Errorf("generation 3 at another commit answered %+v, want generation 3's stored deploy %+v", stored, worker)
		}
		requireAsks(t, "generation 3 at another commit", c3, 1)
	})

	t.Run("d. the current commit again answers its row once GitHub no longer holds it", func(t *testing.T) {
		fake.GoneAt(c1)
		again := apitest.PostDeploy(t, handler, apitest.DeployBody("renderer", c1), http.StatusOK)
		if again.ID != renderer.ID || again.Commit != c1 {
			t.Errorf("the current commit again, gone from GitHub, answered %+v, want the stored deploy %+v", again, renderer)
		}
		requireAsks(t, "the current commit again, gone from GitHub", c1, 1)
	})

	t.Run("e. a new commit GitHub does not hold is refused", func(t *testing.T) {
		fake.GoneAt(c4)
		requireUnknown(t, "a new commit GitHub does not hold", apitest.DeployBody("renderer", c4))
		requireAsks(t, "a new commit GitHub does not hold", c4, 1)
	})
}
