//go:build testhooks

package routes_test

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/codegraphsched"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const codegraphTourProbePath = "/api/v2/codegraph-fetch-probes"

func init() { testserver.AddTourSteps("codegraph", codegraphTourSteps) }

func codegraphTourSteps() []testserver.TourStep {
	alice := testserver.TourPerson("alice")
	post := func(path string, status int, body func(*testing.T, *testserver.RouteTour) any) testserver.TourStep {
		return testserver.TourStep{Method: http.MethodPost, Pattern: path, Status: status,
			Setup: func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
				ensureCodegraphProject(t, tour)
				return testserver.TourRequest{Body: body(t, tour), As: alice}
			}}
	}
	readList := func(path string) testserver.TourStep {
		return testserver.TourStep{Method: http.MethodGet, Pattern: path, Status: http.StatusOK,
			Setup: func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
				ensureCodegraphProject(t, tour)
				return testserver.TourRequest{As: alice, Query: url.Values{"test": {"true"}}}
			}}
	}
	engineSelection := func(state string) func(*testing.T, *testserver.RouteTour) any {
		return func(t *testing.T, tour *testserver.RouteTour) any {
			engine := codegraphTourEngine()
			assertCodegraphStatus(t, apitest.DispatchRequest(t, tour.Handler, http.MethodPost, "/api/v2/codegraph-engines", engine, "alice"), http.StatusNoContent)
			if state == "broken" {
				if _, err := tour.Database.Pool.Exec(t.Context(), `update codegraph_engines set state = 'broken' where test and hash = $1`, engine.Hash); err != nil {
					t.Fatal(err)
				}
			}
			return codegraphEngineSelection{Hash: engine.Hash, Test: true}
		}
	}
	return []testserver.TourStep{
		readList("/codegraph-sources"),
		readList("/codegraph-engines"),
		post("/codegraph-sources", http.StatusNoContent, func(*testing.T, *testserver.RouteTour) any { return codegraphTourSource() }),
		post("/codegraph-source-removals", http.StatusNoContent, func(t *testing.T, tour *testserver.RouteTour) any {
			source := seedCodegraphTourSource(t, tour.Handler)
			return codegraphSourceRemoval{Repo: source.Repo, Test: true}
		}),
		post("/codegraph-source-faults", http.StatusNoContent, func(t *testing.T, tour *testserver.RouteTour) any {
			source := seedCodegraphTourSource(t, tour.Handler)
			return codegraphFaultInput{Repo: source.Repo, Kind: "invariant"}
		}),
		post("/codegraph-withdrawals", http.StatusNoContent, func(*testing.T, *testserver.RouteTour) any {
			return codegraphWithdrawal{Generation: uuid.NewString(), Test: true}
		}),
		post("/codegraph-engines", http.StatusNoContent, func(*testing.T, *testserver.RouteTour) any { return codegraphTourEngine() }),
		post("/codegraph-engine-activations", http.StatusNoContent, engineSelection("preparing")),
		post("/codegraph-engine-retries", http.StatusNoContent, engineSelection("broken")),
		post("/codegraph-engine-retirements", http.StatusNoContent, engineSelection("preparing")),
		post("/codegraph-fetch-probes", http.StatusAccepted, func(t *testing.T, tour *testserver.RouteTour) any {
			return seedCodegraphTourProbeChain(t, tour.Handler)
		}),
		{Method: http.MethodGet, Pattern: "/codegraph-fetch-probes/{job}", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
				ensureCodegraphProject(t, tour)
				return testserver.TourRequest{As: alice, Path: map[string]string{"job": seedCodegraphTourProbe(t, tour.Handler)}}
			}},
		post("/codegraph-test-holds", http.StatusNoContent, func(t *testing.T, tour *testserver.RouteTour) any {
			return codegraphHoldInput{HoldScope: seedCodegraphTourHold(t, tour.Database), Seconds: 3600}
		}),
		post("/codegraph-test-hold-clears", http.StatusNoContent, func(t *testing.T, tour *testserver.RouteTour) any {
			return seedCodegraphTourHold(t, tour.Database)
		}),
		{Method: http.MethodGet, Pattern: "/codegraph-test-hold-status", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
				ensureCodegraphProject(t, tour)
				return testserver.TourRequest{As: alice, Query: codegraphTourHoldQuery(seedCodegraphTourHold(t, tour.Database))}
			}},
	}
}

func ensureCodegraphProject(t *testing.T, tour *testserver.RouteTour) {
	t.Helper()
	var exists bool
	if err := tour.Database.Pool.QueryRow(t.Context(), `select exists (select 1 from projects where key = $1)`, apitest.CodegraphTourProject).Scan(&exists); err != nil {
		t.Fatal(err)
	}
	if !exists {
		apitest.CreateTestProject(t, tour.Handler, apitest.CodegraphTourProject)
	}
}

func codegraphTourSource() codegraphSourceInput {
	return codegraphSourceInput{Repo: "github.com/example/codegraph-" + uuid.NewString(), Branch: "main", Test: true}
}

func codegraphTourEngine() codegraphEngineInput {
	engine := codegraphTestEngine(true)
	version := strings.TrimPrefix(engine.Release, "v")
	engine.Release += "-" + uuid.NewString()
	engine.Engine = bytes.Replace(engine.Engine, []byte(version), []byte(strings.TrimPrefix(engine.Release, "v")), 1)
	engine.Hash = fmt.Sprintf("%x", sha256.Sum256(engine.Engine))
	return engine
}

func seedCodegraphTourSource(t *testing.T, handler http.Handler) codegraphSourceInput {
	t.Helper()
	source := codegraphTourSource()
	assertCodegraphStatus(t, apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/codegraph-sources", source, "alice"), http.StatusNoContent)
	return source
}

func seedCodegraphTourProbeChain(t *testing.T, handler http.Handler) codegraphProbeInput {
	t.Helper()
	source := seedCodegraphTourSource(t, handler)
	assertCodegraphStatus(t, apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/codegraph-engines", codegraphTourEngine(), "alice"), http.StatusNoContent)
	return codegraphProbeInput{Repo: source.Repo, Worker: "fixture-worker", Test: true}
}

func seedCodegraphTourProbe(t *testing.T, handler http.Handler) string {
	t.Helper()
	response := apitest.DispatchRequest(t, handler, http.MethodPost, codegraphTourProbePath, seedCodegraphTourProbeChain(t, handler), "alice")
	assertCodegraphStatus(t, response, http.StatusAccepted)
	job := apitest.DecodeBody[codegraphProbeReceipt](t, response).Job
	if job == "" {
		t.Fatalf("scheduler request returned no Job name: %s", response.Body)
	}
	return job
}

func seedCodegraphTourHold(t *testing.T, database *store.Store) codegraphsched.HoldScope {
	t.Helper()
	source := codegraphTourSource()
	id := apitest.CodegraphTourRepositoryID(strings.TrimPrefix(source.Repo, "github.com/"))
	admin := codegraphsched.NewAdmin(database.Pool, nil)
	if err := admin.AddSource(t.Context(), codegraphsched.Source{Repo: source.Repo, RepositoryID: id, DefaultBranch: "main", Test: true}); err != nil {
		t.Fatal(err)
	}
	engine := seedCodegraphTourEngine(t, database)
	return codegraphsched.HoldScope{Kind: codegraphsched.HoldReplacement, Test: true, RepositoryID: id, EngineHash: engine.Hash}
}

func seedCodegraphTourEngine(t *testing.T, database *store.Store) codegraphEngineInput {
	t.Helper()
	engine := codegraphTourEngine()
	if err := codegraphsched.NewAdmin(database.Pool, nil).AddEngine(t.Context(), codegraphsched.Engine{
		Hash: engine.Hash, Release: engine.Release, ArchiveSHA256: engine.ArchiveSHA256, JSON: engine.Engine, Settings: engine.Settings, Test: true,
	}); err != nil {
		t.Fatal(err)
	}
	return engine
}

func codegraphTourHoldQuery(scope codegraphsched.HoldScope) url.Values {
	return url.Values{"kind": {scope.Kind}, "test": {"true"}, "engine_hash": {scope.EngineHash},
		"repository_id": {strconv.FormatInt(scope.RepositoryID, 10)}}
}
