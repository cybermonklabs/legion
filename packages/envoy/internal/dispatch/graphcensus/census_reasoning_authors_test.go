package graphcensus

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore/graphseedtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

func TestTheCensusHoldsEachReasoningNodesAuthorToANode(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	at := time.Date(2026, 11, 16, 0, 0, 0, 0, time.UTC)
	owner := func(login string) *string { return &login }

	const (
		lens          = "00000000-0000-4000-8000-0000000001a1"
		risk          = "00000000-0000-4000-8000-0000000001a2"
		constraint    = "00000000-0000-4000-8000-0000000001a3"
		podConstraint = "00000000-0000-4000-8000-0000000001a4"
		proved        = "session-proved-carols"
		claimed       = "session-claimed-on-the-bearer"
		podSession    = "session-named-beside-a-pod"
	)
	finding := graphstore.KindLens + "/" + lens + "#first"
	for _, written := range []struct {
		kind, id, visibility string
		madeBy               model.Actor
		tuples               []graphstore.Tuple
	}{
		{kind: graphstore.KindLens, id: lens, visibility: graphstore.VisibilityProject,
			madeBy: model.Actor{Kind: "user", ID: "alice"},
			tuples: []graphstore.Tuple{
				{Kind: graphstore.TuplePartOf, ToKind: graphstore.KindIssue, ToID: "CORE-1"},
				{Kind: graphstore.TupleHasKind, ToKind: graphstore.KindLensKind, ToID: graphstore.LensKindPreMortem},
			}},
		{kind: graphstore.KindRisk, id: risk, visibility: graphstore.VisibilityProject,
			madeBy: model.Actor{Kind: "session", ID: proved, Owner: owner("carol"), Act: &model.ActorAct{Session: proved}},
			tuples: []graphstore.Tuple{{Kind: graphstore.TuplePartOf, ToKind: graphstore.KindLens, ToID: lens}}},
		{kind: refs.BlockNodeKind, id: finding, visibility: graphstore.VisibilityAuthor,
			madeBy: model.Actor{Kind: "session", Owner: owner("dave")},
			tuples: []graphstore.Tuple{{Kind: graphstore.TuplePartOf, ToKind: graphstore.KindLens, ToID: lens}}},
		{kind: graphstore.KindConstraint, id: constraint, visibility: graphstore.VisibilityProject,
			madeBy: model.Actor{Kind: "session", ID: claimed},
			tuples: []graphstore.Tuple{{Kind: graphstore.TuplePartOf, ToKind: graphstore.KindIssue, ToID: "CORE-1"}}},
		{kind: graphstore.KindConstraint, id: podConstraint, visibility: graphstore.VisibilityProject,
			madeBy: model.Actor{Kind: "session", ID: podSession, Service: owner("system:serviceaccount:legion:worker-a")},
			tuples: []graphstore.Tuple{{Kind: graphstore.TuplePartOf, ToKind: graphstore.KindIssue, ToID: "CORE-1"}}},
	} {
		node := graphstore.Node{
			Kind: written.kind, ID: written.id, Supertag: written.kind,
			Visibility: written.visibility, State: graphstore.StateLive, Project: "CORE",
			MadeAt: at, MadeBy: written.madeBy, SourceEvent: graphstore.NoEvent,
		}
		authors, tuples, err := graphseedtest.AuthoredFacts(node, written.tuples)
		if err != nil {
			t.Fatalf("state the author of %s/%s: %v", written.kind, written.id, err)
		}
		if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
			if written.visibility == graphstore.VisibilityAuthor {
				if err := graphseedtest.SeedAuthorOnly(ctx, tx, node); err != nil {
					return err
				}
				return graphstore.Write(ctx, tx, authors, tuples)
			}
			return graphstore.Write(ctx, tx, append([]graphstore.Node{node}, authors...), tuples)
		}); err != nil {
			t.Fatalf("write %s/%s: %v", written.kind, written.id, err)
		}
	}
	for _, session := range []string{claimed, podSession} {
		if _, held, err := graphstore.ReadNode[graphstore.NoAttributes](ctx, database.Pool, graphstore.KindSession, session); err != nil || !held {
			t.Fatalf("the write that names the session %s as its writer made no node of it (held %t, %v)", session, held, err)
		}
	}

	report := storeCensusOf(t, database)
	for _, kind := range report.Kinds {
		t.Logf("kind=%s rows=%d nodes=%d row differences=%d node differences=%d",
			kind.Kind, kind.Rows, kind.Nodes, kind.RowDifferences, kind.NodeDifferences)
		for _, difference := range append(append([]Difference{}, kind.ReportedRows...), kind.ReportedNodes...) {
			t.Errorf("the census reads a difference of kind %s at %s: %s", kind.Kind, difference.At, difference.Cause)
		}
	}
	if report.Differences() != 0 {
		t.Errorf("the census read %d difference(s), want none", report.Differences())
	}
	if people := censusKind(t, report, graphstore.KindPerson); people.Rows != 3 || people.Nodes != 3 {
		t.Errorf("the census checked %d people against %d person nodes, want alice, carol and dave on both sides",
			people.Rows, people.Nodes)
	}
	if sessions := censusKind(t, report, graphstore.KindSession); sessions.Rows != 3 || sessions.Nodes != 3 {
		t.Errorf("the census checked %d sessions against %d session nodes, want the proved session, the one the shared bearer's body named and the one beside the pod's workload on both sides",
			sessions.Rows, sessions.Nodes)
	}
}
