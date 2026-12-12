package api

import (
	"net/http"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

func testCopiedTupleReaders(t *testing.T) {
	t.Run("the_all_public_api_create_repairs_the_tuple", func(t *testing.T) {
		t.Parallel()
		handler, database, _ := newTestServer(t, testServerOptions{settle: pastTheRun})
		answer := dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{"key": "ACME", "name": "ACME"}, "alice")
		if answer.Code != http.StatusCreated {
			t.Fatalf("project: %d %s", answer.Code, answer.Body.String())
		}
		w := newRuleProjectFillWorld(t, database)
		seq := copiedProjectTuple(t, w, "issue", "ACME-1", "issue", "ACME-1")
		answer = dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{"project": "ACME", "title": "A node after its tuple", "spec": "# Spec\n", "unassigned": true}, "alice")
		if answer.Code != http.StatusCreated {
			t.Fatalf("issue: %d %s", answer.Code, answer.Body.String())
		}
		if got := w.text(`select from_rule_project || '|' || to_rule_project from graph_tuples where seq = $1`, seq); got != "ACME|ACME" {
			t.Fatalf("all-public create left %q before any fill", got)
		}
		request, err := store.OpenRequestPool(t.Context(), database.Pool)
		if err != nil {
			t.Fatal(err)
		}
		testcleanup.Add(t, request.Close)
		control := copiedProjectTuple(t, w, "issue", "ACME-1", "issue", "ACME-2")
		w.exec(`insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event, project_key)
			values ('issue', 'ACME-2', 'issue', 'project', 'live', '{}', '2026-01-01', '{}', 0, 'ACME')`)
		ctx := store.WithViewer(t.Context(), model.Viewer{Open: true})
		if err := pgx.BeginFunc(ctx, request, func(tx pgx.Tx) error {
			return store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
				store.QueueAsOwner(b, func(b *store.WriteBatch) {
					b.Queue("the conditional owner switch control", `update graph_tuples
						set to_rule_project = dispatch_rule_project_of_node(to_kind, to_id) where seq = $1`, control)
				})
				return nil
			})
		}); err != nil {
			t.Fatal(err)
		}
		if got := w.text(`select to_rule_project from graph_tuples where seq = $1`, control); got != "" {
			t.Fatalf("QueueAsOwner control unexpectedly repaired %q on the fast path", got)
		}
	})

	t.Run("a_hidden_other_end_reaches_no_request_answer", func(t *testing.T) {
		t.Parallel()
		w := newRuleProjectFillWorld(t, storetest.Open(t))
		w.project("ACME")
		w.project("BETA")
		copiedProjectNode(t, w, graphstore.IssueNode("BETA-1", "BETA", copiedProjectActor, time.Now().UTC()))
		seq := copiedProjectTuple(t, w, "issue", "BETA-1", "issue", "ACME-1")
		address := "issue/ACME-1#b"
		w.exec(`insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
			values ('comment_block', $1, 'block', 'project', 'live', '{}', '2026-01-01', '{}', 0)`, address)
		blockSeq := copiedProjectTuple(t, w, "issue", "BETA-1", "comment_block", address)
		request, err := store.OpenRequestPool(t.Context(), w.database.Pool)
		if err != nil {
			t.Fatal(err)
		}
		testcleanup.Add(t, request.Close)
		ctx := store.WithViewer(t.Context(), model.Viewer{Sees: []string{"ACME"}})
		var role string
		if err := pgx.BeginFunc(ctx, request, func(tx pgx.Tx) error {
			if err := graphstore.Write(ctx, tx, []graphstore.Node{graphstore.IssueNode("ACME-1", "ACME", copiedProjectActor, time.Now().UTC())}, nil); err != nil {
				return err
			}
			return tx.QueryRow(ctx, `select current_user::text`).Scan(&role)
		}); err != nil {
			t.Fatal(err)
		}
		if role != store.RequestRole {
			t.Fatalf("repair left the transaction running as %q", role)
		}
		if got := w.text(`select from_rule_project || '|' || to_rule_project from graph_tuples where seq = $1`, seq); got != "BETA|ACME" {
			t.Fatalf("cross-project tuple holds %q", got)
		}
		if got := w.text(`select rule_project from graph_nodes where kind = 'comment_block' and id = $1`, address); got != "ACME" {
			t.Fatalf("the request's node write left its stored item block at %q", got)
		}
		if got := w.text(`select from_rule_project || '|' || to_rule_project from graph_tuples where seq = $1`, blockSeq); got != "BETA|ACME" {
			t.Fatalf("the cross-project item-block tuple holds %q", got)
		}
		var visible int
		if err := request.QueryRow(ctx, `select count(*) from graph_tuples where seq = any($1::bigint[])`, []int64{seq, blockSeq}).Scan(&visible); err != nil {
			t.Fatal(err)
		}
		if visible != 0 {
			t.Fatal("the node's writer can read the tuple's hidden other end")
		}
	})
}
