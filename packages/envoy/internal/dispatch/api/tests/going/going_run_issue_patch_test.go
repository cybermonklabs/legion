//go:build testhooks

package going_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore/graphstoretest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestAPatchForARunThatChangesNoFieldNamesNoChange(t *testing.T) {
	t.Parallel()
	handler, database, deps, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	server := testserver.DirectServer(deps)
	ctx := context.Background()
	issue := testserver.CreateTestIssue(t, handler, "RNC", "The issue a run sends its own labels to")
	held := []string{"held"}
	labelled := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue, map[string]any{"labels": held}, "alice")
	if labelled.Code != http.StatusOK {
		t.Fatalf("label the issue: status=%d body=%s", labelled.Code, labelled.Body.String())
	}
	sequence := apitest.DecodeBody[model.Issue](t, labelled).LastSeq
	run, err := api.ServerRecordGoingRequestForTest(server, ctx, model.Actor{Kind: "user", ID: "alice"}, "", "Label the issue as it is labelled.")
	if err != nil {
		t.Fatalf("record alice's run: %v", err)
	}
	apitest.RunWindowAhead(t, database, run.ID)

	resent := apitest.RequestForRun(t, handler, http.MethodPatch, "/api/v1/issues/"+issue, map[string]any{"labels": held}, "alice", run.ID)
	t.Logf("alice's PATCH of the labels the issue holds, under the run: status=%d body=%s", resent.Code, resent.Body.String())
	if resent.Code != http.StatusOK {
		t.Fatalf("send the issue's own labels under the run's header: status=%d body=%s", resent.Code, resent.Body.String())
	}
	if got := apitest.DecodeBody[model.Issue](t, resent); !slices.Equal(got.Labels, held) || got.LastSeq <= sequence {
		t.Fatalf("the PATCH under the run answers the labels %v at sequence %d, want %v past %d: it appended no issue.updated",
			got.Labels, got.LastSeq, held, sequence)
	}
	if count := apitest.ChangedByRunCount(t, database, graphstore.KindIssue, issue, run.ID); count != 0 {
		t.Errorf("the issue holds %d changed_by_run tuples to the run after a PATCH that changed no field of it, want none", count)
	}
	if count := apitest.TuplesIntoRun(t, database, run.ID); count != 0 {
		t.Errorf("%d tuples point at the run after a PATCH that changed nothing, want none", count)
	}

	moved := apitest.RequestForRun(t, handler, http.MethodPatch, "/api/v1/issues/"+issue, map[string]any{"labels": []string{"moved"}}, "alice", run.ID)
	if moved.Code != http.StatusOK {
		t.Fatalf("change the issue's labels under the run's header: status=%d body=%s", moved.Code, moved.Body.String())
	}
	if count := apitest.ChangedByRunCount(t, database, graphstore.KindIssue, issue, run.ID); count != 1 {
		t.Errorf("the issue holds %d changed_by_run tuples to the run after a PATCH that changed its labels, want the one it names", count)
	}
}

func TestAPatchForARunGivesAnIssueWithNoNodeTheNodeOfItsRow(t *testing.T) {
	t.Parallel()
	handler, database, deps, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	server := testserver.DirectServer(deps)
	ctx := context.Background()
	issue := testserver.CreateTestIssue(t, handler, "RON", "The issue an older pod wrote")
	alice, bob := model.Actor{Kind: "user", ID: "alice"}, model.Actor{Kind: "user", ID: "bob"}
	run, err := api.ServerRecordGoingRequestForTest(server, ctx, bob, "", "Label the issue an older pod wrote.")
	if err != nil {
		t.Fatalf("record bob's run: %v", err)
	}
	apitest.RunWindowAhead(t, database, run.ID)

	takeNode := func(why string) {
		t.Helper()
		if _, err := database.Pool.Exec(ctx, `delete from graph_tuples where from_kind = $1 and from_id = $2`, graphstore.KindIssue, issue); err != nil {
			t.Fatalf("take the tuples out of the issue away %s: %v", why, err)
		}
		tag, err := database.Pool.Exec(ctx, `delete from graph_nodes where kind = $1 and id = $2`, graphstore.KindIssue, issue)
		if err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("take the issue's node away %s: %d rows, %v", why, tag.RowsAffected(), err)
		}
	}
	shape := func(what string) (graphstore.Node, string, int) {
		t.Helper()
		node, found, err := graphstore.ReadNode[graphstore.NoAttributes](ctx, database.Pool, graphstore.KindIssue, issue)
		if err != nil || !found {
			t.Fatalf("read the issue's node %s: found %t, %v", what, found, err)
		}
		encode := func(who model.Actor) string {
			data, err := json.Marshal(who)
			if err != nil {
				t.Fatalf("encode the writer %+v: %v", who, err)
			}
			return string(data)
		}
		var lines []string
		for _, attribute := range graphstoretest.BaseAttributes() {
			stated, err := graphstore.History(ctx, database.Pool, graphstore.KindIssue, issue, attribute)
			if err != nil {
				t.Fatalf("read the %s of the issue's node %s: %v", attribute, what, err)
			}
			for _, tuple := range stated {
				lines = append(lines, fmt.Sprintf("%s %s=%s asserted=%t at %s by %s", tuple.ToKind, tuple.Name(), tuple.ToID,
					tuple.Asserted, tuple.At.UTC().Format(time.RFC3339Nano), encode(tuple.Who)))
			}
		}
		slices.Sort(lines)
		row := fmt.Sprintf("%s/%s supertag=%s visibility=%s state=%s project=%s parties=%v attributes=%v made at %s by %s",
			node.Type.Kind(), node.ID, node.Type.Supertag(), node.Visibility, node.State, node.Project, node.Parties, node.Attributes,
			node.MadeAt.UTC().Format(time.RFC3339Nano), encode(node.MadeBy))
		return node, strings.Join(append([]string{row}, lines...), "\n"), len(lines)
	}

	takeNode("before the node of its row is written")
	var creator model.Actor
	var createdAt time.Time
	if err := database.Pool.QueryRow(ctx, `select created_by, created_at from issues where key = $1`, issue).Scan(&creator, &createdAt); err != nil {
		t.Fatalf("read who created the issue and when: %v", err)
	}
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		return graphstore.Write(ctx, tx, []graphstore.Node{graphstore.IssueNode(issue, "RON", creator, createdAt)}, nil)
	}); err != nil {
		t.Fatalf("write the node of the issue's row: %v", err)
	}
	ofRow, ofRowShape, stated := shape("of its row")
	t.Logf("the node of the issue's row:\n%s", ofRowShape)
	if !ofRow.MadeBy.SameAs(alice) || ofRow.SourceEvent != graphstore.NoEvent || stated != 3 {
		t.Fatalf("the node of the issue's row is made by %+v under event %d, stating %d base attributes, want alice, its creator, at the sentinel, stating its visibility, state and project",
			ofRow.MadeBy, ofRow.SourceEvent, stated)
	}
	takeNode("as the older pod left it")

	start := time.Now()
	patched := apitest.RequestForRun(t, handler, http.MethodPatch, "/api/v1/issues/"+issue, map[string]any{"labels": []string{"patched"}}, bob.ID, run.ID)
	end := time.Now()
	t.Logf("bob's PATCH of the issue's labels under his run: status=%d body=%s", patched.Code, patched.Body.String())
	if patched.Code != http.StatusOK {
		t.Fatalf("change the labels of the issue with no node under the run's header: status=%d body=%s", patched.Code, patched.Body.String())
	}
	node, patchedShape, _ := shape("the PATCH wrote")
	t.Logf("the issue's node as the PATCH writes it:\n%s", patchedShape)
	if patchedShape != ofRowShape {
		t.Errorf("the PATCH under the run made the issue's node\n%s\nwant the node of its row\n%s", patchedShape, ofRowShape)
	}
	if node.SourceEvent == graphstore.NoEvent {
		t.Errorf("the PATCH left the issue's node at the sentinel, want it caused by the PATCH's issue.updated")
	}

	changed, err := graphstore.CurrentOut(ctx, database.Pool, graphstore.KindIssue, issue, []string{graphstore.TupleChangedByRun})
	if err != nil {
		t.Fatalf("read the issue's changed_by_run: %v", err)
	}
	t.Logf("the issue's changed_by_run: %+v", changed)
	if len(changed) != 1 || changed[0].ToKind != graphstore.KindInteraction || changed[0].ToID != run.ID {
		t.Fatalf("the issue holds the changed_by_run %+v, want one to the interaction of run %s", changed, run.ID)
	}
	if mark := changed[0]; !mark.Who.SameAs(bob) || mark.At.Before(start.Truncate(time.Microsecond)) || mark.At.After(end) ||
		mark.SourceEvent != node.SourceEvent {
		t.Errorf("the changed_by_run is signed by %+v at %s under event %d, want bob, the PATCH's writer, between %s and %s, under the PATCH's event %d",
			mark.Who, mark.At.Format(time.RFC3339Nano), mark.SourceEvent, start.Format(time.RFC3339Nano), end.Format(time.RFC3339Nano), node.SourceEvent)
	}

	again := apitest.RequestForRun(t, handler, http.MethodPatch, "/api/v1/issues/"+issue, map[string]any{"labels": []string{"patched-again"}}, bob.ID, run.ID)
	if again.Code != http.StatusOK {
		t.Fatalf("change the issue's labels again under the run's header: status=%d body=%s", again.Code, again.Body.String())
	}
	if kept, keptShape, _ := shape("a second PATCH rewrote"); keptShape != patchedShape || kept.SourceEvent != node.SourceEvent {
		t.Errorf("a second PATCH for the run left the issue's node under event %d\n%s\nwant it as the first left it, under event %d\n%s",
			kept.SourceEvent, keptShape, node.SourceEvent, patchedShape)
	}
	if count := apitest.ChangedByRunCount(t, database, graphstore.KindIssue, issue, run.ID); count != 1 {
		t.Errorf("the issue holds %d changed_by_run tuples to the run after two PATCHes for it, want one", count)
	}
}
