//go:build testhooks

package rest_test

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestTextDerivesTheSameReferencesAcrossProjectPolicies(t *testing.T) {
	t.Parallel()
	for _, spelling := range []string{"bare", "dispatch"} {
		t.Run(spelling, func(t *testing.T) {
			handler, database, deps, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
			f := testserver.AccessFixture{Handler: handler, Database: database, Deps: deps}
			testserver.SeedMember(t, database, deps, apitest.AccessFull, "full", "")
			visible, hidden := f.Project(t, "PUB"), f.Project(t, "PRIV")
			f.MakePrivate(t, "PRIV")
			cited := hidden
			if spelling == "dispatch" {
				cited = "dispatch://" + hidden
			}
			for _, kind := range []string{"comments", "asks"} {
				field, source := "body", "comment"
				if kind == "asks" {
					field, source = "question", "ask"
				}
				response := f.Send(t, http.MethodPost, "/api/v1/issues/"+visible+"/"+kind, map[string]any{field: "Read " + cited + "."}, apitest.AccessFull)
				apitest.RequireTaken(t, "write a text citing a hidden issue", response, http.StatusCreated)
				item := apitest.DecodeBody[struct {
					ID string `json:"id"`
				}](t, response)
				var count, unstamped int
				if err := database.Pool.QueryRow(t.Context(), `select count(*), count(*) filter (where source_seq is null)
					from refs where from_kind = $1 and from_id = $2 and to_kind = 'issue' and to_id = $3`, source, item.ID, hidden).Scan(&count, &unstamped); err != nil || count != 1 || unstamped != 0 {
					t.Fatalf("%s: references=%d unstamped=%d, error=%v; want one stamped reference", kind, count, unstamped, err)
				}
			}
			created := f.Send(t, http.MethodPost, "/api/v1/issues/"+visible+"/artifacts", map[string]any{"name": "references.md", "content": "Read " + cited + ".\n"}, apitest.AccessFull)
			apitest.RequireTaken(t, "write a document citing a hidden issue", created, http.StatusCreated)
			document := apitest.DecodeBody[struct {
				Artifact model.Artifact `json:"artifact"`
			}](t, created).Artifact
			var count int
			if err := database.Pool.QueryRow(t.Context(), `select count(*) from refs where from_kind = 'artifact' and from_id = $1 and to_kind = 'issue' and to_id = $2`, document.ID, hidden).Scan(&count); err != nil || count != 1 {
				t.Fatalf("document references=%d, error=%v; want one", count, err)
			}
			replaced := f.Send(t, http.MethodPost, "/api/v1/issues/"+visible+"/artifacts", map[string]any{"name": "references.md", "content": "No citation remains.\n"}, apitest.AccessFull)
			apitest.RequireTaken(t, "remove the hidden citation", replaced, http.StatusCreated)
			if err := database.Pool.QueryRow(t.Context(), `select count(*) from refs where from_kind = 'artifact' and from_id = $1 and to_kind = 'issue' and to_id = $2`, document.ID, hidden).Scan(&count); err != nil || count != 0 {
				t.Fatalf("removed document references=%d, error=%v; want none", count, err)
			}
		})
	}
}
