package refs

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore/graphseedtest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var censusAuthorKinds = []string{
	graphstore.KindConstraint, graphstore.KindInteraction, graphstore.KindLens, graphstore.KindLensBlock, graphstore.KindRisk,
}

func requireEachAuthorKindAnswersItsAuthorAlone(t *testing.T, ctx context.Context, database *store.Store) {
	t.Helper()
	for _, kind := range VisibilityKinds() {
		flagged, want := nodeRegistry[kind].authorOnly, slices.Contains(censusAuthorKinds, kind)
		t.Logf("the registry's author flag of %s is %t", kind, flagged)
		if flagged != want {
			t.Errorf("the registry's author flag of %s is %t, want %t: it is on for exactly %v", kind, flagged, want, censusAuthorKinds)
		}
	}
	if handed := authorOnlyKinds(); !slices.Equal(handed, censusAuthorKinds) {
		t.Errorf("the registry hands the store the author-only kinds %v, want exactly %v", handed, censusAuthorKinds)
	}
	for _, kind := range censusAuthorKinds {
		if !slices.Contains(graphstore.AuthorOnlyKinds(), kind) {
			t.Errorf("the store takes no node of %s reserved for its author: it takes %v", kind, graphstore.AuthorOnlyKinds())
		}
	}

	alice, bob := model.Actor{Kind: "user", ID: "alice"}, model.Actor{Kind: "user", ID: "bob"}
	at := time.Date(2026, 11, 16, 1, 0, 0, 0, time.UTC)
	const issue = "CENSUS-1"
	node := func(kind, id, visibility string, attributes graphstore.Attributes) graphstore.Node {
		return graphstore.Node{
			Type: graphseedtest.Type(kind, kind), ID: id, Visibility: visibility, State: graphstore.StateLive,
			Project: "CENSUS", Attributes: attributes, MadeAt: at, MadeBy: alice, SourceEvent: graphstore.NoEvent,
		}
	}
	tuple := func(fromKind, fromID, kind, toKind, toID string) graphstore.Tuple {
		return graphseedtest.Named(kind, graphstore.Tuple{
			FromKind: fromKind, FromID: fromID, ToKind: toKind, ToID: toID,
			At: at, Who: alice, SourceEvent: graphstore.NoEvent, Asserted: true,
		})
	}
	write := func(nodes []graphstore.Node, tuples []graphstore.Tuple) error {
		return pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error { return graphstore.Write(ctx, tx, nodes, tuples) })
	}

	type written struct{ kind, id, visibility string }
	var reads []written
	for index, visibility := range []string{graphstore.VisibilityProject, graphstore.VisibilityAuthor} {
		lens := fmt.Sprintf("ce051000-1e45-4000-8000-00000000000%d", index+1)
		risk := fmt.Sprintf("ce052000-1e45-4000-8000-00000000000%d", index+1)
		constraint := fmt.Sprintf("ce053000-1e45-4000-8000-00000000000%d", index+1)
		finding := graphstore.KindLens + "/" + lens + "#" + visibility + "-finding"
		nodes := []graphstore.Node{
			node(graphstore.KindConstraint, constraint, visibility, graphstore.ConstraintAttributes{Standard: "The " + visibility + " standard."}),
			node(graphstore.KindLens, lens, visibility, nil),
			node(graphstore.KindRisk, risk, visibility, graphstore.RiskAttributes{Heading: "The " + visibility + " risk."}),
			node(BlockNodeKind, finding, visibility, nil),
		}
		tuples := []graphstore.Tuple{
			tuple(graphstore.KindLens, lens, graphstore.TuplePartOf, graphstore.KindIssue, issue),
			tuple(graphstore.KindLens, lens, graphstore.TupleHasKind, graphstore.KindLensKind, graphstore.LensKindPreMortem),
			tuple(BlockNodeKind, finding, graphstore.TuplePartOf, graphstore.KindLens, lens),
			tuple(BlockNodeKind, finding, graphstore.AttributeText, graphstore.KindValue, "The "+visibility+" finding."),
			tuple(graphstore.KindRisk, risk, graphstore.TuplePartOf, graphstore.KindLens, lens),
			tuple(graphstore.KindConstraint, constraint, graphstore.TuplePartOf, graphstore.KindIssue, issue),
		}
		if err := write(nodes, tuples); err != nil {
			t.Fatalf("write a lens, its finding, its risk and a constraint at %s through the store's writer: %v", visibility, err)
		}
		reads = append(reads,
			written{graphstore.KindLens, lens, visibility},
			written{graphstore.KindLensBlock, finding, visibility},
			written{graphstore.KindRisk, risk, visibility},
			written{graphstore.KindConstraint, constraint, visibility})
	}
	run := graphstore.Interaction{
		ID: "ce054000-1e45-4000-8000-000000000001", Author: alice, Project: "CENSUS",
		Words: "Which census node is alice's alone?", At: at, EndsAt: at.Add(30 * time.Second),
	}
	runNodes, runTuples := graphstore.InteractionFacts(run)
	if err := write(runNodes, runTuples); err != nil {
		t.Fatalf("write a run of the command bar through the store's writer: %v", err)
	}
	reads = append(reads, written{graphstore.KindInteraction, run.ID, graphstore.VisibilityAuthor})

	const catalogued, reserved = "census-kind", "census-kind-reserved"
	if err := write([]graphstore.Node{
		node(graphstore.KindLensKind, catalogued, graphstore.VisibilityProject, graphstore.LensKindAttributes{Words: "The census kind."}),
	}, nil); err != nil {
		t.Fatalf("write a lens kind at project through the store's writer: %v", err)
	}
	reads = append(reads, written{graphstore.KindLensKind, catalogued, graphstore.VisibilityProject})
	err := write([]graphstore.Node{
		node(graphstore.KindLensKind, reserved, graphstore.VisibilityAuthor, graphstore.LensKindAttributes{Words: "The reserved census kind."}),
	}, nil)
	t.Logf("the write of a lens_kind at author answers: %v", err)
	var refused *graphstore.VisibilityNotAdmittedError
	if !errors.As(err, &refused) || refused.Kind != graphstore.KindLensKind {
		t.Errorf("the write of a lens_kind at author answers %v, want the refusal naming the kind %s", err, graphstore.KindLensKind)
	}
	if _, held, err := graphstore.ReadNode[graphstore.LensKindAttributes](ctx, database.Pool, graphstore.KindLensKind, reserved); err != nil || held {
		t.Errorf("the refused lens_kind is held %t (%v), want nothing of it stored", held, err)
	}

	ids := make([]string, 0, len(reads))
	for _, wrote := range reads {
		ids = append(ids, wrote.id)
	}
	rows, err := database.Pool.Query(ctx, `
		select case when kind = $1 then $2 else kind end, id, visibility from graph_nodes
		where (kind = any($3) or (kind = $1 and id like $4))
		  and made_by->>'kind' = 'user' and made_by->>'id' = $5 and not (id = any($6))
		order by kind, id`,
		BlockNodeKind, graphstore.KindLensBlock, []string{graphstore.KindConstraint, graphstore.KindInteraction, graphstore.KindLens, graphstore.KindRisk},
		graphstore.KindLens+"/%#%", alice.ID, ids)
	if err != nil {
		t.Fatalf("read the nodes the seed wrote for alice: %v", err)
	}
	seeded, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (written, error) {
		var wrote written
		return wrote, row.Scan(&wrote.kind, &wrote.id, &wrote.visibility)
	})
	if err != nil {
		t.Fatalf("read the nodes the seed wrote for alice: %v", err)
	}
	t.Logf("the seed's writers wrote for alice %+v", seeded)
	reads = append(reads, seeded...)

	for _, wrote := range reads {
		for _, reader := range []struct {
			name string
			who  model.Actor
		}{{"the second person bob", bob}, {"its author alice", alice}} {
			got, found, err := Node(ctx, database.Pool, recordedReader(t, database.Pool, reader.who), wrote.kind, wrote.id, true)
			if err != nil {
				t.Fatalf("read the %s node %s as %s: %v", wrote.kind, wrote.id, reader.name, err)
			}
			t.Logf("%s at %s, %s: %s reads found=%t kind=%q id=%q visibility=%q ref=%q",
				wrote.kind, wrote.visibility, wrote.id, reader.name, found, got.Kind, got.ID, got.Visibility, got.Ref)
			want := wrote.visibility == graphstore.VisibilityProject || reader.who.SameCredential(alice)
			switch {
			case found && !want:
				t.Errorf("%s: the second person bob was served the node %s that its author alice reserved for herself: %+v",
					wrote.kind, wrote.id, got)
			case !found && want:
				t.Errorf("%s: %s was served nothing of the %s node %s, which is %s to read", wrote.kind, reader.name,
					wrote.visibility, wrote.id, reader.name)
			case found && (got.Kind != graphstore.StoredLinkKind(wrote.kind) || got.Visibility != wrote.visibility):
				t.Errorf("%s: %s read the node %s as kind %q at %q, want kind %q at %q", wrote.kind, reader.name, wrote.id,
					got.Kind, got.Visibility, graphstore.StoredLinkKind(wrote.kind), wrote.visibility)
			}
		}
	}
}
