//go:build testhooks

package access_test

import (
	"context"
	"fmt"
	"net/http"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/graph"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore/graphseedtest"
)

func TestAPersonPageDecidesAndListsInOneSnapshot(t *testing.T) {
	t.Parallel()
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	issue := apitest.CreateInteractionIssue(t, handler, "SNAP", "A person's page", "# Spec\n\nA passage.\n")
	const person, reader = "alice", "bob"
	created := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments",
		map[string]any{"body": "Alice wrote this for everyone."}, person)
	if created.Code != http.StatusCreated {
		t.Fatalf("write %s's comment: status=%d body=%s", person, created.Code, created.Body.String())
	}
	comment := apitest.DecodeBody[struct {
		ID string `json:"id"`
	}](t, created).ID
	page := "/api/v2/nodes?person=" + person

	ctx := context.Background()
	reserved := 0
	(*api.ServerBetweenPersonPageReadsForTest(served)) = func() {
		reserved++
		if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
			node, found, err := graphstore.ReadNode[graphstore.NoAttributes](ctx, tx, graphstore.KindComment, comment)
			if err != nil {
				return err
			}
			if !found {
				return fmt.Errorf("the store holds no node of the comment")
			}
			return graphseedtest.SeedAuthorOnly(ctx, tx, node)
		}); err != nil {
			t.Errorf("reserve %s's comment %s for her between the route's two reads: %v", person, comment, err)
		}
	}
	answered := apitest.DispatchRequest(t, handler, http.MethodGet, page, nil, reader)
	(*api.ServerBetweenPersonPageReadsForTest(served)) = nil
	t.Logf("%s reads %s's page with her comment reserved for her between the two reads: %d %s",
		reader, person, answered.Code, answered.Body.String())
	if reserved != 1 {
		t.Fatalf("the route ran the seam between its two reads %d times, want once: %d %s",
			reserved, answered.Code, answered.Body.String())
	}
	if answered.Code != http.StatusOK {
		t.Fatalf("%s reads %s's page as %d %s, want 200: the route decides before the write, in a snapshot in which %s may see her comment %s",
			reader, person, answered.Code, answered.Body.String(), reader, comment)
	}
	read := apitest.DecodeBody[core.PageForTest[graph.PersonNodeForTest]](t, answered)
	if len(read.Items) == 0 {
		t.Fatalf("%s reads %s's page as 200 with no rows (%s): the route decided on one snapshot that %s holds a node %s may see, and listed her rows on another, in which the write reserving her comment %s for her had committed",
			reader, person, answered.Body.String(), person, reader, comment)
	}
	if read.Total != 1 || len(read.Items) != 1 || read.Items[0].ID != comment {
		t.Errorf("%s reads %s's page as %+v, want her one comment %s on its row, as the page stood when the route decided",
			reader, person, read, comment)
	}

	after := apitest.DispatchRequest(t, handler, http.MethodGet, page, nil, reader)
	if listed := apitest.DecodeBody[core.PageForTest[graph.PersonNodeForTest]](t, after); after.Code != http.StatusOK || listed.Total != 0 || len(listed.Items) != 0 {
		t.Fatalf("once the write has committed, %s reads %s's page as %d %s, want 200 with no row: the write did not take her comment %s out of his view, so the read before it proved nothing",
			reader, person, after.Code, after.Body.String(), comment)
	}
}
