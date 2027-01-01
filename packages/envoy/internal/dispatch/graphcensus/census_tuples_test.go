package graphcensus

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore/graphseedtest"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func deleteTuples(t *testing.T, database *store.Store, fromKind, fromID, kind string) {
	t.Helper()
	tag, err := database.Pool.Exec(context.Background(), `
		delete from graph_tuples where from_kind = $1 and from_id = $2 and kind = $3
	`, fromKind, fromID, kind)
	if err != nil || tag.RowsAffected() == 0 {
		t.Fatalf("delete the %s tuples out of %s %s: %d rows, %v", kind, fromKind, fromID, tag.RowsAffected(), err)
	}
}

func appendTuple(t *testing.T, database *store.Store, tuple graphstore.Tuple) {
	t.Helper()
	ctx := context.Background()
	tuple.At, tuple.Who, tuple.SourceEvent = time.Now().UTC(), censusWriter, graphstore.NoEvent
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the tuple's write: %v", err)
	}
	defer tx.Rollback(ctx)
	if err := graphstore.Write(ctx, tx, nil, []graphstore.Tuple{tuple}); err != nil {
		t.Fatalf("append %s %s %s -> %s %s: %v", tuple.FromKind, tuple.FromID, tuple.Name(), tuple.ToKind, tuple.ToID, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the tuple's write: %v", err)
	}
}

func TestTheStoreCensusHoldsEachRowToTheTuplesThatAnswerIt(t *testing.T) {
	for _, test := range []struct {
		name string
		kind string
		at   func(seeded agreeingStore) string
		lose func(t *testing.T, database *store.Store, seeded agreeingStore)
		node bool
	}{{
		name: "a block whose in_document tuple is missing",
		kind: "block",
		at:   func(seeded agreeingStore) string { return "block " + seeded.outer },
		lose: func(t *testing.T, database *store.Store, seeded agreeingStore) {
			deleteTuples(t, database, refs.BlockNodeKind, seeded.outer, graphstore.TupleInDocument)
		},
	}, {
		name: "a comment whose owned_by is retracted",
		kind: "comment",
		at:   func(seeded agreeingStore) string { return "comment " + seeded.comment },
		lose: func(t *testing.T, database *store.Store, seeded agreeingStore) {
			appendTuple(t, database, graphstore.Tuple{
				FromKind: graphstore.KindComment, FromID: seeded.comment, Kind: graphstore.LinkOwnedBy,
				ToKind: "artifact", ToID: seeded.document.refKey, Asserted: false,
			})
		},
	}, {
		name: "a comment whose anchored_to is retracted",
		kind: "comment",
		at:   func(seeded agreeingStore) string { return "comment " + seeded.comment },
		lose: func(t *testing.T, database *store.Store, seeded agreeingStore) {
			appendTuple(t, database, graphstore.Tuple{
				FromKind: graphstore.KindComment, FromID: seeded.comment, Kind: graphstore.LinkAnchoredTo,
				ToKind: "artifact", ToID: seeded.document.refKey, Asserted: false,
			})
		},
	}, {
		name: "a comment whose authored_by is retracted",
		kind: "comment",
		at:   func(seeded agreeingStore) string { return "comment " + seeded.comment },
		lose: func(t *testing.T, database *store.Store, seeded agreeingStore) {
			appendTuple(t, database, graphstore.Tuple{
				FromKind: graphstore.KindComment, FromID: seeded.comment, Kind: graphstore.LinkAuthoredBy,
				ToKind: graphstore.KindPerson, ToID: "alice", Asserted: false,
			})
		},
	}, {
		name: "a block reference whose link tuple is missing",
		kind: "block_ref",
		at:   func(seeded agreeingStore) string { return seeded.mention },
		lose: func(t *testing.T, database *store.Store, seeded agreeingStore) {
			deleteTuples(t, database, refs.BlockNodeKind, seeded.inner, "mentions")
		},
	}, {
		name: "a block's link that no block reference row names",
		kind: "block_ref",
		at:   func(seeded agreeingStore) string { return seeded.mention },
		lose: func(t *testing.T, database *store.Store, seeded agreeingStore) {
			appendTuple(t, database, graphstore.Tuple{
				FromKind: refs.BlockNodeKind, FromID: seeded.inner, Kind: graphstore.LinkMentions,
				ToKind: "issue", ToID: "CORE-2", Asserted: true,
			})
		},
	}, {
		name: "a block's link on a block no block reference row names",
		kind: "block_ref",
		at:   func(seeded agreeingStore) string { return refs.BlockNodeKind + " " + seeded.outer },
		lose: func(t *testing.T, database *store.Store, seeded agreeingStore) {
			appendTuple(t, database, graphstore.Tuple{
				FromKind: refs.BlockNodeKind, FromID: seeded.outer, Kind: graphstore.LinkMentions,
				ToKind: "issue", ToID: "CORE-2", Asserted: true,
			})
		},
		node: true,
	}} {
		t.Run(test.name, func(t *testing.T) {
			database := storetest.Open(t)
			seeded := seedAgreeingStore(t, database)
			test.lose(t, database, seeded)
			report := storeCensusOf(t, database)
			wantAt := test.at(seeded)
			for _, kind := range report.Kinds {
				t.Logf("kind=%s rows=%d nodes=%d row differences=%d node differences=%d %+v %+v",
					kind.Kind, kind.Rows, kind.Nodes, kind.RowDifferences, kind.NodeDifferences, kind.ReportedRows, kind.ReportedNodes)
				if kind.Kind != test.kind {
					if kind.RowDifferences != 0 || kind.NodeDifferences != 0 {
						t.Errorf("%s: the census reads %d row and %d node difference(s) of kind %s (%+v %+v), want none there",
							test.name, kind.RowDifferences, kind.NodeDifferences, kind.Kind, kind.ReportedRows, kind.ReportedNodes)
					}
					continue
				}
				if test.node {
					if kind.NodeDifferences != 1 || len(kind.ReportedNodes) != 1 || kind.ReportedNodes[0].At != wantAt ||
						kind.ReportedNodes[0].Cause != "a live node no row projects" || kind.RowDifferences != 0 {
						t.Fatalf("%s: the census reads %d node difference(s) %+v and %d row difference(s) of kind %s, want the one live node at %s that no row projects: the census does not read the store's links against the rows",
							test.name, kind.NodeDifferences, kind.ReportedNodes, kind.RowDifferences, kind.Kind, wantAt)
					}
					t.Logf("%s: the census reads kind %s at %s: %s", test.name, kind.Kind, kind.ReportedNodes[0].At, kind.ReportedNodes[0].Cause)
					continue
				}
				if kind.RowDifferences != 1 || len(kind.ReportedRows) != 1 || kind.ReportedRows[0].At != wantAt ||
					!strings.HasPrefix(kind.ReportedRows[0].Cause, "the row and its node disagree") || kind.NodeDifferences != 0 {
					t.Fatalf("%s: the census reads %d row difference(s) %+v and %d node difference(s) of kind %s, want the one at %s, whose node and row disagree: the census does not hold that row to the tuple that answers it",
						test.name, kind.RowDifferences, kind.ReportedRows, kind.NodeDifferences, kind.Kind, wantAt)
				}
				t.Logf("%s: the census reads kind %s at %s: %s", test.name, kind.Kind, kind.ReportedRows[0].At, kind.ReportedRows[0].Cause)
			}
			if !report.Refused() {
				t.Errorf("%s: the census does not refuse a store that lost a link", test.name)
			}
		})
	}
}

func TestTheBlockCensusReadsNoFindingAndNoTupleTheBlockIndexDoesNotProject(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	seeded := seedAgreeingStore(t, database)
	const (
		constraintID = "00000000-0000-4000-8000-0000000000c1"
		lensID       = "00000000-0000-4000-8000-0000000000c2"
	)
	finding := graphstore.KindLens + "/" + lensID + "#b-x"
	at := time.Now().UTC()
	node := func(kind, id, supertag string) graphstore.Node {
		return graphstore.Node{
			Type: graphseedtest.Type(kind, supertag), ID: id,
			Visibility: graphstore.VisibilityProject, State: graphstore.StateLive, Project: "CORE",
			MadeAt: at, MadeBy: censusWriter, SourceEvent: graphstore.NoEvent,
		}
	}
	tuple := func(fromID, kind, toKind, toID string) graphstore.Tuple {
		return graphseedtest.Named(kind, graphstore.Tuple{
			FromKind: refs.BlockNodeKind, FromID: fromID, ToKind: toKind, ToID: toID,
			At: at, Who: censusWriter, SourceEvent: graphstore.NoEvent, Asserted: true,
		})
	}
	if tag, err := database.Pool.Exec(ctx, `update document_blocks set type = 'requirement' where node_id = $1`, seeded.inner); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("make the inner block a requirement: %d rows, %v", tag.RowsAffected(), err)
	}
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the constraint's and the finding's write: %v", err)
	}
	defer tx.Rollback(ctx)
	if err := graphstore.Write(ctx, tx, []graphstore.Node{
		node(graphstore.KindConstraint, constraintID, graphstore.KindConstraint),
		node(graphstore.KindLens, lensID, graphstore.KindLens),
		node(refs.BlockNodeKind, finding, refs.BlockSupertag),
	}, []graphstore.Tuple{
		tuple(seeded.inner, graphstore.TupleConstrainedBy, graphstore.KindConstraint, constraintID),
		tuple(finding, graphstore.TuplePartOf, graphstore.KindLens, lensID),
		tuple(finding, graphstore.TupleAuthoredBy, graphstore.KindPerson, "alice"),
	}); err != nil {
		t.Fatalf("write the constraint, the lens and its finding: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the constraint's and the finding's write: %v", err)
	}
	t.Logf("the inner block %s states constrained_by constraint:%s, and the finding %s is part_of lens:%s",
		seeded.inner, constraintID, finding, lensID)

	report := storeCensusOf(t, database)
	requireTheCensusAgrees(t, "the census beside a constrained_by out of a block and a lens's finding", report)
	var rows int64
	if err := database.Pool.QueryRow(ctx, `select count(*) from document_blocks`).Scan(&rows); err != nil {
		t.Fatalf("count the document_blocks rows: %v", err)
	}
	if blocks := censusKind(t, report, "block"); blocks.Rows != rows || blocks.Nodes != rows {
		t.Fatalf("the census checked %d block rows against %d present block nodes, want both the %d rows document_blocks holds: a lens's finding is no block a document holds",
			blocks.Rows, blocks.Nodes, rows)
	}
}

func TestTheStoreCensusReportsARowWhoseNodeIsGone(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	seeded := seedAgreeingStore(t, database)

	node, held, err := graphstore.ReadNode[graphstore.NoAttributes](ctx, database.Pool, refs.BlockNodeKind, seeded.outer)
	if err != nil || !held || node.State != graphstore.StateLive {
		t.Fatalf("read the outer block's node: held %t, state %q, %v; want it live", held, node.State, err)
	}
	node.State, node.MadeAt, node.MadeBy = graphstore.StateGone, time.Now().UTC(), censusWriter
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the node's write: %v", err)
	}
	defer tx.Rollback(ctx)
	if err := graphstore.Write(ctx, tx, []graphstore.Node{node}, nil); err != nil {
		t.Fatalf("write the outer block's node gone: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the node's write: %v", err)
	}
	var state string
	if err := database.Pool.QueryRow(ctx, `
		select n.state from document_blocks d
		join graph_nodes n on n.kind = d.node_kind and n.id = d.node_address
		where d.artifact_id = $1::uuid and d.block_id = 'outer'
	`, seeded.document.artifactID).Scan(&state); err != nil || state != graphstore.StateGone {
		t.Fatalf("the outer block's row names a node whose state is %q (%v), want a row still naming its gone node", state, err)
	}

	report := storeCensusOf(t, database)
	const wantCause = "the row names a node the store holds gone"
	wantAt := "block " + seeded.outer
	for _, kind := range report.Kinds {
		t.Logf("kind=%s rows=%d nodes=%d row differences=%d node differences=%d %+v %+v",
			kind.Kind, kind.Rows, kind.Nodes, kind.RowDifferences, kind.NodeDifferences, kind.ReportedRows, kind.ReportedNodes)
		if kind.Kind == "block" {
			continue
		}
		if kind.RowDifferences != 0 || kind.NodeDifferences != 0 {
			t.Errorf("the census reads %d row and %d node difference(s) of kind %s (%+v %+v), want none there",
				kind.RowDifferences, kind.NodeDifferences, kind.Kind, kind.ReportedRows, kind.ReportedNodes)
		}
	}
	block := censusKind(t, report, "block")
	if block.RowDifferences != 1 || len(block.ReportedRows) != 1 || block.ReportedRows[0].At != wantAt ||
		block.ReportedRows[0].Cause != wantCause || block.NodeDifferences != 0 {
		t.Fatalf("the census reads %d row difference(s) %+v and %d node difference(s) of kind block, want the one row at %s under %q: the census does not report a row whose node is gone by its own cause",
			block.RowDifferences, block.ReportedRows, block.NodeDifferences, wantAt, wantCause)
	}
	t.Logf("the census reads kind block at %s: %s", block.ReportedRows[0].At, block.ReportedRows[0].Cause)
	if !report.Refused() {
		t.Errorf("the census does not refuse a store whose block row names a gone node")
	}
}
