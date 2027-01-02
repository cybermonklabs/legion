//go:build testhooks

package graphcensus_test

import (
	"bytes"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/graphcensus"
)

// TestNoFactFromARowOfAnItem: a row that has lost its node stays without one, and no program calls that a difference. The
// graph is the one source of who wrote an item and when, so a fact that came from a row could be wrong.
func TestNoFactFromARowOfAnItem(t *testing.T) {
	t.Parallel()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: time.Hour})
	documents := deps.Docs.(*docs.Service)
	issue := apitest.CreateInteractionIssue(t, handler, "NOFACT", "No fact from a row", "A spec").Key
	testserver.OneBackgroundRound(t, database, documents)

	server := testserver.DirectServer(deps)
	idOf := func(path string, body map[string]any) string {
		t.Helper()
		return apitest.DecodeBody[struct {
			ID string `json:"id"`
		}](t, apitest.WantStatus(t, "POST "+path, apitest.DispatchRequest(t, handler, http.MethodPost, path, body, "alice"), http.StatusCreated)).ID
	}
	items := func() map[string]string {
		t.Helper()
		written := map[string]string{
			"comment":    idOf("/api/v1/issues/"+issue+"/comments", map[string]any{"body": "A comment."}),
			"question":   idOf("/api/v1/issues/"+issue+"/asks", map[string]any{"question": "Does it ship?"}),
			"queued run": apitest.StartCommandBarRun(t, handler, "alice"),
		}
		run, err := api.ServerRecordGoingRequestForTest(server, t.Context(), apitest.GoingAsker, "NOFACT", "What is late?")
		if err != nil {
			t.Fatalf("ask for a short answer: %v", err)
		}
		written["short answer"] = run.ID
		return written
	}
	items()
	lost := items()
	testserver.OneBackgroundRound(t, database, documents)
	if _, err := graphcensus.Backfill(t.Context(), database, io.Discard); err != nil {
		t.Fatalf("the backfill before an item loses its node: %v", err)
	}

	census := func() (text string, found int64) {
		t.Helper()
		report, err := graphcensus.StoreCensus(t.Context(), database.Pool.Config().ConnString())
		if err != nil {
			t.Fatalf("the census: %v", err)
		}
		var printed bytes.Buffer
		report.Write(&printed)
		every, err := graphcensus.ProjectIncomplete(t.Context(), database.Pool, nil)
		if err != nil {
			t.Fatalf("the census of projects: %v", err)
		}
		return printed.String() + strings.Join(every, "\n"), report.Differences() + report.ProjectFindings() + report.Unresolved()
	}
	if text, found := census(); found != 0 {
		t.Fatalf("the census finds %d differences before an item loses its node, so this test proves nothing:\n%s", found, text)
	}

	ids := []string{}
	for _, id := range lost {
		ids = append(ids, id)
	}
	if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
		for _, statement := range []string{
			`set local session_replication_role = replica`,
			`delete from graph_tuples where from_id = any($1) or to_kind <> 'value' and to_id = any($1)`,
			`delete from graph_nodes where id = any($1)`,
			`update comments set node_kind = null, node_address = null where id::text = any($1)`,
			`update asks set node_kind = null, node_address = null where id::text = any($1)`,
		} {
			args := []any{ids}
			if !strings.Contains(statement, "$1") {
				args = nil
			}
			changed, err := tx.Exec(t.Context(), statement, args...)
			if err != nil {
				return err
			}
			if len(args) > 0 && changed.RowsAffected() == 0 {
				t.Errorf("this takes nothing away: %s", statement)
			}
		}
		_, err := tx.Exec(t.Context(), `update block_index_event_cursors set event_id = 0, event_at = null`)
		return err
	}); err != nil {
		t.Fatalf("take the nodes away: %v", err)
	}
	graph := func() (nodes, newest int64) {
		t.Helper()
		if err := database.Pool.QueryRow(t.Context(), `select (select count(*) from graph_nodes), (select max(seq) from graph_tuples)`).Scan(&nodes, &newest); err != nil {
			t.Fatal(err)
		}
		return nodes, newest
	}
	nodes, newest := graph()
	for _, program := range []struct {
		name string
		run  func()
	}{
		{"the census", func() {
			text, found := census()
			for kind, id := range lost {
				if strings.Contains(text, id) {
					t.Errorf("the census names the %s that has no node", kind)
				}
			}
			if found != 0 {
				t.Errorf("the census finds %d differences:\n%s", found, text)
			}
		}},
		{"the backfill", func() {
			if _, err := graphcensus.Backfill(t.Context(), database, io.Discard); err != nil {
				t.Errorf("the backfill: %v", err)
			}
		}},
		{"the background work", func() { testserver.OneBackgroundRound(t, database, documents) }},
	} {
		program.run()
		for kind, id := range lost {
			var back bool
			if err := database.Pool.QueryRow(t.Context(), `
				select exists (select from graph_nodes where id = $1) or exists (select from graph_tuples where from_id = $1)`, id).Scan(&back); err != nil {
				t.Fatal(err)
			}
			if back {
				t.Errorf("%s made facts of the %s from its row", program.name, kind)
			}
		}
		if nowNodes, nowNewest := graph(); nowNodes != nodes || nowNewest != newest {
			t.Errorf("%s left %d nodes and the fact %d as the newest, want %d and %d as before", program.name, nowNodes, nowNewest, nodes, newest)
		}
		nodes, newest = graph()
	}
}
