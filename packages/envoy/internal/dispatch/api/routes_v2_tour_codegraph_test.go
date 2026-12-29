//go:build testhooks

package api

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/google/uuid"
)

const codegraphTourProject = "CGTOUR"
const codegraphTourProbePath = "/api/v2/codegraph-fetch-probes"

func init() { addTourSteps("codegraph", codegraphTourSteps) }

func codegraphTourSteps() []tourStep {
	alice := tourPerson("alice")
	post := func(path string, status int, body func(*testing.T, *routeTour) any) tourStep {
		return tourStep{Method: http.MethodPost, Pattern: path, Status: status,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				tour.ensureCodegraphProject(t)
				return tourRequest{Body: body(t, tour), As: alice}
			}}
	}
	readList := func(path string) tourStep {
		return tourStep{Method: http.MethodGet, Pattern: path, Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				tour.ensureCodegraphProject(t)
				return tourRequest{As: alice, Query: url.Values{"test": {"true"}}}
			}}
	}
	engineSelection := func(state string) func(*testing.T, *routeTour) any {
		return func(t *testing.T, tour *routeTour) any {
			engine := codegraphTourEngine()
			assertCodegraphStatus(t, dispatchRequest(t, tour.handler, http.MethodPost, "/api/v2/codegraph-engines", engine, "alice"), http.StatusNoContent)
			if state == "broken" {
				if _, err := tour.database.Pool.Exec(t.Context(), `update codegraph_engines set state = 'broken' where test and hash = $1`, engine.Hash); err != nil {
					t.Fatal(err)
				}
			}
			return codegraphEngineSelection{Hash: engine.Hash, Test: true}
		}
	}
	return []tourStep{
		readList("/codegraph-sources"),
		readList("/codegraph-engines"),
		post("/codegraph-sources", http.StatusNoContent, func(*testing.T, *routeTour) any { return codegraphTourSource() }),
		post("/codegraph-source-removals", http.StatusNoContent, func(t *testing.T, tour *routeTour) any {
			source := seedCodegraphTourSource(t, tour.handler)
			return codegraphSourceRemoval{Repo: source.Repo, Test: true}
		}),
		post("/codegraph-source-faults", http.StatusNoContent, func(t *testing.T, tour *routeTour) any {
			source := seedCodegraphTourSource(t, tour.handler)
			return codegraphFaultInput{Repo: source.Repo, Kind: "invariant"}
		}),
		post("/codegraph-withdrawals", http.StatusNoContent, func(*testing.T, *routeTour) any {
			return codegraphWithdrawal{Generation: uuid.NewString(), Test: true}
		}),
		post("/codegraph-engines", http.StatusNoContent, func(*testing.T, *routeTour) any { return codegraphTourEngine() }),
		post("/codegraph-engine-activations", http.StatusNoContent, engineSelection("preparing")),
		post("/codegraph-engine-retries", http.StatusNoContent, engineSelection("broken")),
		post("/codegraph-engine-retirements", http.StatusNoContent, engineSelection("preparing")),
		post("/codegraph-fetch-probes", http.StatusAccepted, func(t *testing.T, tour *routeTour) any {
			return seedCodegraphTourProbeChain(t, tour.handler)
		}),
		{Method: http.MethodGet, Pattern: "/codegraph-fetch-probes/{job}", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				tour.ensureCodegraphProject(t)
				return tourRequest{As: alice, Path: map[string]string{"job": seedCodegraphTourProbe(t, tour.handler)}}
			}},
	}
}

func (tour *routeTour) ensureCodegraphProject(t *testing.T) {
	t.Helper()
	var exists bool
	if err := tour.database.Pool.QueryRow(t.Context(), `select exists (select 1 from projects where key = $1)`, codegraphTourProject).Scan(&exists); err != nil {
		t.Fatal(err)
	}
	if !exists {
		createTestProject(t, tour.handler, codegraphTourProject)
	}
}

func codegraphTourSource() codegraphSourceInput {
	return codegraphSourceInput{Repo: "github.com/example/codegraph-" + uuid.NewString(), Branch: "main", Test: true}
}

func codegraphTourEngine() codegraphEngineInput {
	engine := codegraphTestEngine(true)
	version := strings.TrimPrefix(engine.Release, "v")
	engine.Release += "+" + strings.ReplaceAll(uuid.NewString(), "-", "")
	engine.Engine = bytes.Replace(engine.Engine, []byte(version), []byte(strings.TrimPrefix(engine.Release, "v")), 1)
	engine.Hash = fmt.Sprintf("%x", sha256.Sum256(engine.Engine))
	return engine
}

func seedCodegraphTourSource(t *testing.T, handler http.Handler) codegraphSourceInput {
	t.Helper()
	source := codegraphTourSource()
	assertCodegraphStatus(t, dispatchRequest(t, handler, http.MethodPost, "/api/v2/codegraph-sources", source, "alice"), http.StatusNoContent)
	return source
}

func seedCodegraphTourProbeChain(t *testing.T, handler http.Handler) codegraphProbeInput {
	t.Helper()
	source := seedCodegraphTourSource(t, handler)
	assertCodegraphStatus(t, dispatchRequest(t, handler, http.MethodPost, "/api/v2/codegraph-engines", codegraphTourEngine(), "alice"), http.StatusNoContent)
	return codegraphProbeInput{Repo: source.Repo, Worker: "fixture-worker", Test: true}
}

func seedCodegraphTourProbe(t *testing.T, handler http.Handler) string {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodPost, codegraphTourProbePath, seedCodegraphTourProbeChain(t, handler), "alice")
	assertCodegraphStatus(t, response, http.StatusAccepted)
	job := decodeBody[codegraphProbeReceipt](t, response).Job
	if job == "" {
		t.Fatalf("scheduler request returned no Job name: %s", response.Body)
	}
	return job
}
