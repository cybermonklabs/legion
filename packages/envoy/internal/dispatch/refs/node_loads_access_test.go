package refs

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestAQueuedCommentIsHeldToItsReadersAccess(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	seedNodeAccess(t, ctx, database.Pool)
	for _, read := range []struct {
		who     model.Actor
		comment string
		found   bool
	}{
		{accessOutsider, accessPrivateComment, false},
		{accessOutsider, accessPublicComment, true},
		{accessInsider, accessPrivateComment, true},
		{model.ServerReader, accessPrivateComment, true},
	} {
		var batch pgx.Batch
		var got model.GraphNode
		if err := QueueCommentNode(&batch, read.who, read.comment, &got); err != nil {
			t.Fatalf("queue the comment %s for %q: %v", read.comment, read.who.ID, err)
		}
		err := database.Pool.SendBatchInOneTrip(ctx, &batch).Close()
		if !read.found {
			if !errors.Is(err, pgx.ErrNoRows) {
				t.Errorf("%q reads the hidden comment %s as %+v (%v), want no row", read.who.ID, read.comment, got, err)
			}
			continue
		}
		if err != nil {
			t.Fatalf("read the comment %s for %q: %v", read.comment, read.who.ID, err)
		}
		want, found, err := Node(ctx, database.Pool, read.who, graphstore.KindComment, read.comment, false)
		if err != nil || !found || !reflect.DeepEqual(got, want) {
			t.Errorf("%q reads the queued comment %+v, and through Node %+v (found %t, %v)", read.who.ID, got, want, found, err)
		}
	}
	var batch pgx.Batch
	var node model.GraphNode
	if err := QueueCommentNode(&batch, model.Actor{Kind: "user", ID: "alice"}, accessPublicComment, &node); !errors.Is(err, ErrNoViewer) || batch.Len() != 0 {
		t.Errorf("an actor with no viewer queues %d statements with the error %v, want none and ErrNoViewer", batch.Len(), err)
	}
}

func TestALensNamesNoParentThatItsReaderMayNotRead(t *testing.T) {
	t.Parallel()
	ctx := WithResultNodes(context.Background())
	database := storetest.Open(t)
	seedNodeAccess(t, ctx, database.Pool)
	type placement struct {
		lens, toKind, toID string
		hidden             bool
		outsider, insider  model.Actor
	}
	var placed []placement
	for _, kindCase := range nodeAccessCases() {
		if slices.Contains(standingKinds, kindCase.kind) || kindCase.kind == graphstore.KindArtifact && !kindCase.byRefKey {
			continue
		}
		for index, id := range slices.Concat(kindCase.hidden, kindCase.readable) {
			lens := fmt.Sprintf("acce5500-0000-4000-8000-%012x", 0x900+len(placed))
			placed = append(placed, placement{lens, kindCase.kind, id, index < len(kindCase.hidden), kindCase.outsider, kindCase.insider})
		}
	}
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		for _, on := range placed {
			execFixture(t, tx, "store the lens", `insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event, project_key)
				values ('lens', $1, 'lens', 'project', 'live', now(), '{"kind":"user","id":"alice"}', 0, 'PUB')`, on.lens)
			execFixture(t, tx, "place the lens", `insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
				values ('lens', $1, 'part_of', $2, $3, now(), '{"kind":"user","id":"alice"}', 0)`, on.lens, on.toKind, on.toID)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	requireParents := func(t *testing.T, answered func(who model.Actor, on placement) *model.NodeParent) {
		for _, on := range placed {
			for _, reader := range []struct {
				who    model.Actor
				parent bool
			}{{on.outsider, !on.hidden}, {on.insider, true}} {
				nodes, err := resolveNodes(ctx, database.Pool, reader.who, false, allScopes, []edgeRow{{otherKind: graphstore.KindLens, otherID: on.lens}})
				if err != nil {
					t.Fatal(err)
				}
				lens, found := nodes[[2]string{graphstore.KindLens, on.lens}]
				if !found {
					t.Fatalf("%s may read the lens on the %s %s, and it resolved to nothing", reader.who.ID, on.toKind, on.toID)
				}
				want := answered(reader.who, on)
				if (want != nil) != reader.parent {
					t.Fatalf("%s is answered the %s %s as %+v, want an answer %t", reader.who.ID, on.toKind, on.toID, want, reader.parent)
				}
				if !reflect.DeepEqual(lens.Parent, want) {
					t.Errorf("%s reads the lens on the %s %s with the parent %+v, want %+v", reader.who.ID, on.toKind, on.toID, lens.Parent, want)
				}
			}
		}
	}
	t.Run("standing parents", func(t *testing.T) {
		requireParents(t, func(who model.Actor, on placement) *model.NodeParent {
			loaded, err := resolveNodes(ctx, database.Pool, who, true, noScopes, []edgeRow{{otherKind: on.toKind, otherID: on.toID}})
			if err != nil {
				t.Fatal(err)
			}
			parent, readable := loaded[[2]string{on.toKind, on.toID}]
			if !readable {
				return nil
			}
			return &model.NodeParent{Kind: parent.Kind, ID: parent.ID, Ref: parent.Ref}
		})
	})
	if _, err := database.Pool.Exec(ctx, `insert into artifact_retirements (artifact_id) values ($1::uuid), ($2::uuid)`, accessPrivateDocument, accessPublicDocument); err != nil {
		t.Fatalf("retire the documents: %v", err)
	}
	t.Run("retired documents", func(t *testing.T) {
		requireParents(t, func(who model.Actor, on placement) *model.NodeParent {
			if on.hidden && who.ID == on.outsider.ID {
				return nil
			}
			nodes, err := resolveNodes(ctx, database.Pool, model.ServerReader, false, allScopes, []edgeRow{{otherKind: graphstore.KindLens, otherID: on.lens}})
			if err != nil {
				t.Fatal(err)
			}
			return nodes[[2]string{graphstore.KindLens, on.lens}].Parent
		})
	})
}
