package graphcensus

import (
	"context"
	"crypto/md5"
	"encoding/hex"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestTheCensusHoldsEachNodesVisibilityAndStateToItsNewestTuples(t *testing.T) {
	database := storetest.Open(t)
	ctx := context.Background()
	alice := model.Actor{Kind: "user", ID: "alice"}
	run := olderPodRun(t, database, alice, "", "who answers this?", "Half an ")
	giveRunItsNode(t, database, run)
	const (
		lens       = "00000000-0000-4000-8000-0000000002a1"
		risk       = "00000000-0000-4000-8000-0000000002a2"
		constraint = "00000000-0000-4000-8000-0000000002a3"
		proposed   = "00000000-0000-4000-8000-0000000002a4"
		overtaken  = "00000000-0000-4000-8000-0000000002a5"
	)
	at := time.Date(2026, 11, 16, 0, 0, 0, 0, time.UTC)
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the lens: %v", err)
	}
	if err := graphstore.Write(ctx, tx, []graphstore.Node{{
		Kind: graphstore.KindLens, ID: lens, Supertag: graphstore.KindLens,
		Visibility: graphstore.VisibilityProject, State: graphstore.StateLive, Project: "CORE",
		MadeAt: at, MadeBy: alice, SourceEvent: graphstore.NoEvent,
	}}, nil); err != nil {
		_ = tx.Rollback(ctx)
		t.Fatalf("write the lens: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the lens: %v", err)
	}

	seedDocument(t, database, orphanIssue, 1, "premortem-md", proposed)
	settled := seedBeneath(t, database, proposed, overtaken)
	for _, moved := range []struct {
		kind, id string
		states   []string
	}{
		{graphstore.KindLens, proposed, []string{graphstore.StateProposed}},
		{refs.BlockNodeKind, settled, []string{graphstore.StateProposed, graphstore.StateSettled}},
		{graphstore.KindRisk, overtaken, []string{graphstore.StateOvertaken}},
	} {
		for _, state := range moved.states {
			if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
				node, _, err := graphstore.ReadAnyNode(ctx, tx, moved.kind, moved.id)
				if err != nil {
					return err
				}
				_, err = graphstore.WriteState(ctx, tx, []graphstore.Node{node}, state, time.Now().UTC(), alice)
				return err
			}); err != nil {
				t.Fatalf("move %s/%s to %s: %v", moved.kind, moved.id, state, err)
			}
		}
		want := moved.states[len(moved.states)-1]
		if node, held, err := graphstore.ReadAnyNode(ctx, database.Pool, moved.kind, moved.id); err != nil || !held || node.State != want {
			t.Fatalf("the node %s/%s is %+v (held %t, %v), want it %s", moved.kind, moved.id, node, held, err, want)
		}
	}

	agreed := storeCensusOf(t, database)
	for _, want := range []checkedKind{
		{"interaction_visibility_state", 1, 1},
		{"lens_visibility_state", 2, 2},
		{"finding_visibility_state", 1, 1},
		{"risk_visibility_state", 1, 1},
	} {
		if held := censusKind(t, agreed, want.name); held.Rows != want.rows || held.Nodes != want.nodes || held.RowDifferences+held.NodeDifferences != 0 {
			t.Fatalf("the census of the agreeing store reads %s at %d rows, %d nodes, %+v and %+v, want %d and %d and no difference",
				want.name, held.Rows, held.Nodes, held.ReportedRows, held.ReportedNodes, want.rows, want.nodes)
		}
	}
	for _, name := range []string{"lens_kind_visibility_state", "constraint_visibility_state"} {
		if held := censusKind(t, agreed, name); held.Rows == 0 || held.RowDifferences+held.NodeDifferences != 0 {
			t.Fatalf("the census reads the catalogue's %s at %d rows, %+v and %+v, want its seeded nodes and no difference",
				name, held.Rows, held.ReportedRows, held.ReportedNodes)
		}
	}

	exec := func(what, statement string, args ...any) {
		t.Helper()
		if _, err := database.Pool.Exec(ctx, statement, args...); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}
	exec("move the lens to settled on its row alone",
		`update graph_nodes set state = 'settled' where kind = $1 and id = $2`, graphstore.KindLens, lens)
	exec("state the run project-visible and move its row there",
		`insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
		 values ($1, $2, 'visibility', 'value', 'project', now(), '{"kind": "user", "id": "alice"}', 0, true)`,
		graphstore.KindInteraction, run)
	exec("move the run's row to project", `update graph_nodes set visibility = 'project' where kind = $1 and id = $2`,
		graphstore.KindInteraction, run)
	exec("write a risk row no tuple stands behind",
		`insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
		 values ($1, $2, $1, 'project', 'live', '{}', now(), '{"kind": "user", "id": "alice"}', 0)`, graphstore.KindRisk, risk)
	exec("state a constraint's state with no node row",
		`insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
		 values ($1, $2, 'state', 'value', 'live', now(), '{"kind": "user", "id": "alice"}', 0, true)`,
		graphstore.KindConstraint, constraint)

	broken := storeCensusOf(t, database)
	digestOf := func(attribute, value string) string {
		sum := md5.Sum([]byte(value))
		return attribute + ":" + hex.EncodeToString(sum[:])
	}
	stateAlone := digestOf(graphstore.AttributeState, graphstore.StateLive) + " and the node " +
		digestOf(graphstore.AttributeVisibility, graphstore.VisibilityProject) + " " + digestOf(graphstore.AttributeState, "settled")
	for _, want := range []struct {
		kind, at, cause, carries string
		row                      bool
	}{
		{"lens_visibility_state", "lens " + lens, "the row and its node disagree", stateAlone, true},
		{"interaction_visibility_state", "interaction " + run, "the row and its node disagree", "visibility_fixed:broken", true},
		{"risk_visibility_state", "risk " + risk, "a live node no row projects", "", false},
		{"constraint_visibility_state", "constraint " + constraint, "the row names a node the store does not hold", "", true},
	} {
		held := censusKind(t, broken, want.kind)
		found := held.ReportedNodes
		if want.row {
			found = held.ReportedRows
		}
		if !hasDifference(found, want.at, want.cause) {
			t.Errorf("the census reads %s differences %+v and %+v, want one at %s: %s", want.kind, held.ReportedRows, held.ReportedNodes, want.at, want.cause)
			continue
		}
		for _, difference := range found {
			if difference.At == want.at && !strings.Contains(difference.Cause, want.carries) {
				t.Errorf("the census names %s at %s with %q, which does not name %q", want.kind, want.at, difference.Cause, want.carries)
			}
			if difference.At == want.at {
				t.Logf("%s: %s: %s", want.kind, difference.At, difference.Cause)
			}
		}
		if held.RowDifferences+held.NodeDifferences != 1 {
			t.Errorf("the census reads %d differences of %s, want the one break", held.RowDifferences+held.NodeDifferences, want.kind)
		}
	}
}

const orphanIssue = "ORPH-1"

func seedDocument(t *testing.T, database *store.Store, issue string, number int, slug string, lenses ...string) string {
	t.Helper()
	ctx := context.Background()
	alice := model.Actor{Kind: "user", ID: "alice"}
	ref := issue + "/" + slug
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `
			insert into projects (key, name, default_assignee) values ('ORPH', 'Orphans', 'alice') on conflict do nothing
		`); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
			insert into issues (key, project_key, number, title, created_by, rank)
			values ($1, 'ORPH', $2, $1, '{"kind":"user","id":"alice"}', $3) on conflict do nothing
		`, issue, number, string(rune('T'+number))); err != nil {
			return err
		}
		if err := graphstore.Write(ctx, tx, []graphstore.Node{
			graphstore.IssueNode(issue, "ORPH", alice, time.Now().UTC()),
			graphstore.ArtifactNode(ref, "ORPH", "", alice, time.Now().UTC()),
		}, nil); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
			insert into artifacts (issue_key, project_key, slug, name, kind, created_by)
			values ($1, 'ORPH', $2, $2, 'doc', '{"kind":"user","id":"alice"}')
		`, issue, slug); err != nil {
			return err
		}
		at := time.Now().UTC()
		var placed []graphstore.Node
		var placements []graphstore.Tuple
		for _, lens := range lenses {
			placed = append(placed, graphstore.Node{Kind: graphstore.KindLens, ID: lens, Supertag: graphstore.KindLens,
				Visibility: graphstore.VisibilityProject, State: graphstore.StateLive, Project: "ORPH",
				MadeAt: at, MadeBy: alice, SourceEvent: graphstore.NoEvent})
			placements = append(placements, graphstore.Tuple{FromKind: graphstore.KindLens, FromID: lens,
				Kind: graphstore.TuplePartOf, ToKind: graphstore.KindArtifact, ToID: ref,
				At: at, Who: alice, SourceEvent: graphstore.NoEvent, Asserted: true})
		}
		if len(placed) == 0 {
			return nil
		}
		return graphstore.Write(ctx, tx, placed, placements)
	}); err != nil {
		t.Fatalf("seed the document %s: %v", ref, err)
	}
	return ref
}

func seedBeneath(t *testing.T, database *store.Store, lens, risk string) string {
	t.Helper()
	ctx := context.Background()
	alice := model.Actor{Kind: "user", ID: "alice"}
	at := time.Now().UTC()
	finding := graphstore.FindingID(lens, "first")
	var nodes []graphstore.Node
	tuples := []graphstore.Tuple{{FromKind: graphstore.KindLens, FromID: lens,
		Kind: graphstore.TupleHasKind, ToKind: graphstore.KindLensKind, ToID: graphstore.LensKindPreMortem,
		At: at, Who: alice, SourceEvent: graphstore.NoEvent, Asserted: true}}
	for _, beneath := range []struct{ kind, id string }{{refs.BlockNodeKind, finding}, {graphstore.KindRisk, risk}} {
		nodes = append(nodes, graphstore.Node{Kind: beneath.kind, ID: beneath.id, Supertag: beneath.kind,
			Visibility: graphstore.VisibilityProject, State: graphstore.StateLive, Project: "ORPH",
			MadeAt: at, MadeBy: alice, SourceEvent: graphstore.NoEvent})
		tuples = append(tuples, graphstore.Tuple{FromKind: beneath.kind, FromID: beneath.id,
			Kind: graphstore.TuplePartOf, ToKind: graphstore.KindLens, ToID: lens,
			At: at, Who: alice, SourceEvent: graphstore.NoEvent, Asserted: true})
	}
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		return graphstore.Write(ctx, tx, nodes, tuples)
	}); err != nil {
		t.Fatalf("seed a finding and a risk under lens %s: %v", lens, err)
	}
	return finding
}
