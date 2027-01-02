package graphcensus

import (
	"context"
	"io"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func TestTheBackfillGivesEveryRoleTheCensusNamesItsNodeAndItsPage(t *testing.T) {
	const (
		routedFirst = "backfill-route-first"
		routedNow   = "backfill-route-now"
		messaged    = "backfill-message-target"
		mentioned   = "backfill-comment-mention"
		rowOnly     = "backfill-row-only"
	)
	ctx := context.Background()
	writes := newAddressingWrites(t)
	alice := model.Actor{Kind: "user", ID: "alice"}

	writes.createIssue(t, "CENS-1", 1, "U", alice)
	first := writes.route(t, "CENS-1", routedFirst, alice)
	now := writes.route(t, "CENS-1", routedNow, alice)
	message := writes.targetMessage(t, "CENS-1", messaged, alice)
	_, comment := writes.mentionRole(t, "CENS-1", mentioned, "ses_backfill_mention_reader", alice)
	if _, err := writes.database.Pool.Exec(ctx, `
		insert into issues (key, project_key, number, title, route, created_by, rank)
		values ('CENS-2', 'CENS', 2, 'Routed by a row alone', $1, '{"kind":"user","id":"alice"}', 'V')
	`, "role:"+rowOnly); err != nil {
		t.Fatalf("write the issue routed by a row alone: %v", err)
	}
	// The database writes a controller feed for each issue created in project CENS, and no row
	// and no other event names the project's controller role, so only the feed addresses it.
	controller := contracts.ControllerRoleToken("cens")
	causes := map[string]int64{
		routedFirst: first.ID, routedNow: now.ID, messaged: message.ID, mentioned: comment.ID,
		rowOnly: graphstore.NoEvent, controller: firstControllerFeed(t, writes.database, "CENS"),
	}

	before := storeCensusOf(t, writes.database)
	named := map[string]string{}
	for _, difference := range censusKind(t, before, graphstore.KindRole).ReportedRows {
		named[difference.At] = difference.Cause
	}
	for role := range causes {
		if cause := named["role "+role]; cause != "the row names a node the store does not hold" {
			t.Fatalf("the census before the backfill reads role %s as %q, want a row with no node: the fixture holds what an older database holds",
				role, cause)
		}
	}

	report, err := Backfill(ctx, writes.database, io.Discard)
	if err != nil {
		t.Fatalf("backfill the store: %v", err)
	}
	requireRoleHistoryOnly(t, writes.database, routedFirst)
	requireRoleHistoryOnly(t, writes.database, controller)
	requireTheRoleCensusAgrees(t, writes.database, routedFirst, routedNow, messaged, mentioned, rowOnly, controller)
	for role, cause := range causes {
		requireBackfilledRole(t, writes.database, role, cause)
	}
	done := backfilledRoles(t, report)
	if done.Rows != int64(len(causes)) || done.Nodes != 2*int64(len(causes)) || done.Remaining != 0 || !done.Complete {
		t.Fatalf("the backfill reports roles %+v, want %d roles given %d nodes and none remaining",
			done, len(causes), 2*len(causes))
	}

	nodes, tuples := storeSize(t, writes.database)
	again, err := Backfill(ctx, writes.database, io.Discard)
	if err != nil {
		t.Fatalf("backfill the store again: %v", err)
	}
	if done := backfilledRoles(t, again); done.Rows != 0 || done.Nodes != 0 {
		t.Fatalf("a second backfill reports roles %+v, want nothing written", done)
	}
	if againNodes, againTuples := storeSize(t, writes.database); againNodes != nodes || againTuples != tuples {
		t.Fatalf("a second backfill took the store from %d nodes and %d tuples to %d and %d, want no change",
			nodes, tuples, againNodes, againTuples)
	}
}

func backfilledRoles(t *testing.T, report BackfillReport) KindBackfill {
	t.Helper()
	for _, done := range report.Kinds {
		if done.Kind == graphstore.KindRole {
			return done
		}
	}
	t.Fatalf("the backfill reports no %s kind: %#v", graphstore.KindRole, report)
	return KindBackfill{}
}

func requireBackfilledRole(t *testing.T, database *store.Store, role string, cause int64) {
	t.Helper()
	ctx := context.Background()
	page := graphstore.RolePageID(role)
	for _, node := range []struct{ kind, id string }{{graphstore.KindRole, role}, {graphstore.KindPage, page}} {
		held, found, err := graphstore.ReadNode[graphstore.NoAttributes](ctx, database.Pool, node.kind, node.id)
		if err != nil || !found {
			t.Fatalf("read node %s %s: found %t, %v", node.kind, node.id, found, err)
		}
		if held.SourceEvent != cause || !held.MadeBy.SameAs(backfillActor) {
			t.Fatalf("node %s %s was made by %+v under event %d, want the backfill under event %d",
				node.kind, node.id, held.MadeBy, held.SourceEvent, cause)
		}
	}
	parts, err := graphstore.History(ctx, database.Pool, graphstore.KindPage, page, graphstore.TuplePartOf)
	if err != nil {
		t.Fatalf("read the part_of history of %s: %v", page, err)
	}
	if len(parts) != 1 || parts[0].ToKind != graphstore.KindRole || parts[0].ToID != role || !parts[0].Asserted ||
		parts[0].SourceEvent != cause || !parts[0].Who.SameAs(backfillActor) {
		t.Fatalf("the page %s hangs under %+v, want the role %s alone, by the backfill under event %d", page, parts, role, cause)
	}
}

// firstControllerFeed answers the first controller.feed event the database wrote for project, the
// event the census dates the project's controller role by.
func firstControllerFeed(t *testing.T, database *store.Store, project string) int64 {
	t.Helper()
	var first *int64
	if err := database.Pool.QueryRow(context.Background(),
		`select min(id) from events where type = $1 and project_key = $2`, model.ControllerFeedEventType, project).Scan(&first); err != nil {
		t.Fatalf("read the first controller feed of project %s: %v", project, err)
	}
	if first == nil {
		t.Fatalf("the database wrote no controller feed for project %s, so no event addresses its controller role", project)
	}
	return *first
}

func storeSize(t *testing.T, database *store.Store) (nodes, tuples int64) {
	t.Helper()
	if err := database.Pool.QueryRow(context.Background(), `
		select (select count(*) from graph_nodes), (select count(*) from graph_tuples)
	`).Scan(&nodes, &tuples); err != nil {
		t.Fatalf("count the store's rows: %v", err)
	}
	return nodes, tuples
}
