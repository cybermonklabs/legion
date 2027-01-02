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

func TestAWriteTakesANodeOnlyOfATypeTheStoreHolds(t *testing.T) {
	database := storetest.Open(t)
	ctx := context.Background()
	at := time.Date(2026, 11, 16, 0, 0, 0, 0, time.UTC)
	who := model.Actor{Kind: "user", ID: "alice"}
	const unheld, alsoUnheld = unheldTestType, "graphstore_type_also_unheld"
	node := func(supertag, id string) Node {
		return Node{
			Type: NodeType{kind: supertag, supertag: supertag}, ID: id, Visibility: VisibilityProject, State: StateLive,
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
				requireNoNode(t, ctx, database, written.Type.Kind(), written.ID)
			}
		}
	}

	refused(t, []Node{held, typed}, unheld)
	refused(t, []Node{other, held, typed}, alsoUnheld, unheld)

	seedSupertags(t, ctx, database, unheld)
	refused(t, []Node{held, typed, other}, alsoUnheld)
	writeNode(t, ctx, database, typed)
	if stored, found, err := ReadNode[unheldTestAttributes](ctx, database.Pool, typed.Type.Kind(), typed.ID); err != nil || !found || stored.Type.Supertag() != unheld {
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

// TestANewRunLooksUpEachNodeNoMoreThanItMust counts the reads of graph_nodes by a run's own statements: one for its two types,
// and for each of its two nodes one to move it and one to append its facts.
func TestANewRunLooksUpEachNodeNoMoreThanItMust(t *testing.T) {
	database := storetest.Open(t)
	ctx := t.Context()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	for _, setting := range []string{`set local session_replication_role = replica`, `set local enable_seqscan = off`} {
		if _, err := tx.Exec(ctx, setting); err != nil {
			t.Fatal(err)
		}
	}
	reads := func() (count int64) {
		t.Helper()
		if err := tx.QueryRow(ctx, `select coalesce(seq_scan, 0) + coalesce(idx_scan, 0) from pg_stat_xact_user_tables
			where relid = 'graph_nodes'::regclass`).Scan(&count); err != nil {
			t.Fatal(err)
		}
		return count
	}
	at := time.Date(2026, 11, 16, 0, 0, 0, 0, time.UTC)
	nodes, tuples := InteractionFacts(Interaction{
		ID: "5b0f3c9e-4d1b-4c55-9f0e-6a1c2d3e4f50", Author: model.Actor{Kind: "user", ID: "alice"}, Words: "why", At: at, EndsAt: at,
	})
	if len(nodes) != 2 {
		t.Fatalf("a run has %d nodes, want its own and its person's", len(nodes))
	}
	before := reads()
	if err := Write(ctx, tx, nodes, tuples); err != nil {
		t.Fatal(err)
	}
	if got, want := reads()-before, int64(1+2+2); got != want {
		t.Errorf("the write reads graph_nodes %d times, want %d", got, want)
	}
	var waiting int
	if err := tx.QueryRow(ctx, `select count(*) from graph_nodes where source_event < 0`).Scan(&waiting); err != nil {
		t.Fatal(err)
	}
	if waiting != 0 {
		t.Errorf("%d nodes keep the mark of the write, want none", waiting)
	}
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
