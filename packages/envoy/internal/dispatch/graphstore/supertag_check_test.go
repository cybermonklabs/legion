package graphstore

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func seedSupertags(t *testing.T, ctx context.Context, database *store.Store, names ...string) {
	t.Helper()
	if _, err := database.Pool.Exec(ctx, `
		insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
		select 'supertag', named.id, 'supertag', 'project', 'live', '{}', now(), '{"kind": "system", "id": "graphstore-test"}', 0
		from unnest($1::text[]) as named(id)
		on conflict (kind, id) do nothing`, names); err != nil {
		t.Fatalf("seed the supertags %v: %v", names, err)
	}
}

const unheldTestType = "graphstore_type_unheld"

type unheldTestAttributes struct{}

func (unheldTestAttributes) HasSupertag(name string) bool { return name == unheldTestType }

// TestAWriteTakesANodeOnlyOfATypeTheStoreHolds holds every node write to the types the store
// holds (spec requirement r-lens-catalogue): a node whose supertag has no `supertag`
// row, or one that is gone, refuses the whole write with ErrSupertagNotHeld, a
// SupertagNotHeldError naming each such type, with no statement of the write failing, and once its
// caller abandons the refused write's transaction the store holds nothing of it, the node of a
// held type written beside it included, through Write and through PlanUncaused with QueueNodes
// alike. Once the type's row is written, the same write is taken, with nothing restarted and
// nothing read again but the row: the store holds no copy of its types.
func TestAWriteTakesANodeOnlyOfATypeTheStoreHolds(t *testing.T) {
	database := storetest.Open(t)
	ctx := context.Background()
	at := time.Date(2026, 11, 16, 0, 0, 0, 0, time.UTC)
	who := model.Actor{Kind: "user", ID: "alice"}
	const unheld, alsoUnheld = unheldTestType, "graphstore_type_also_unheld"
	node := func(supertag, id string) Node {
		return Node{
			Kind: supertag, ID: id, Supertag: supertag, Visibility: VisibilityProject, State: StateLive,
			MadeAt: at, MadeBy: who, SourceEvent: NoEvent,
		}
	}
	held := node(blockKind, "TYPE/spec#held")
	typed := node(unheld, "typed")
	other := node(alsoUnheld, "other")
	writers := []struct {
		name  string
		write func(context.Context, pgx.Tx, []Node) error
	}{
		{"Write", func(ctx context.Context, tx pgx.Tx, nodes []Node) error {
			return Write(ctx, tx, nodes, nil)
		}},
		{"PlanUncaused and QueueNodes", func(ctx context.Context, tx pgx.Tx, nodes []Node) error {
			write := PlanUncaused(nodes, nil)
			if err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
				QueueNodes(b, write)
				return nil
			}); err != nil {
				return err
			}
			return Caused(ctx, tx, write, NoEvent)
		}},
	}
	refused := func(t *testing.T, nodes []Node, want ...string) {
		t.Helper()
		for _, writer := range writers {
			tx, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin: %v", err)
			}
			err = writer.write(ctx, tx, nodes)
			requireSupertagNotHeld(t, err, want...)
			abandonRefusedWrite(t, ctx, tx)
			for _, written := range nodes {
				requireNoNode(t, ctx, database, written.Kind, written.ID)
			}
		}
	}

	refused(t, []Node{held, typed}, unheld)
	refused(t, []Node{other, held, typed}, alsoUnheld, unheld)

	seedSupertags(t, ctx, database, unheld)
	refused(t, []Node{held, typed, other}, alsoUnheld)
	writeNode(t, ctx, database, typed)
	if stored, found, err := ReadNode[unheldTestAttributes](ctx, database.Pool, typed.Kind, typed.ID); err != nil || !found || stored.Supertag != unheld {
		t.Fatalf("the node of the type now held reads %+v (found %t, %v), want it written", stored, found, err)
	}

	if _, err := database.Pool.Exec(ctx, `update graph_nodes set state = $2 where kind = 'supertag' and id = $1`, unheld, StateGone); err != nil {
		t.Fatalf("mark the type gone: %v", err)
	}
	again := node(unheld, "again")
	refused(t, []Node{again}, unheld)
	if _, err := database.Pool.Exec(ctx, `update graph_nodes set state = $2 where kind = 'supertag' and id = $1`, unheld, StateLive); err != nil {
		t.Fatalf("mark the type live: %v", err)
	}
	writeNode(t, ctx, database, again)
}

func requireSupertagNotHeld(t *testing.T, err error, want ...string) {
	t.Helper()
	if !errors.Is(err, ErrSupertagNotHeld) {
		t.Fatalf("the write answered %v, want ErrSupertagNotHeld", err)
	}
	var refusal *SupertagNotHeldError
	if !errors.As(err, &refusal) {
		t.Fatalf("the refusal %v is no SupertagNotHeldError", err)
	}
	if !slices.Equal(refusal.Supertags, want) {
		t.Fatalf("the refusal names the types %v, want %v", refusal.Supertags, want)
	}
	for _, name := range want {
		if !strings.Contains(refusal.Error(), name) {
			t.Fatalf("the refusal %q does not name the type %s", refusal.Error(), name)
		}
	}
}
