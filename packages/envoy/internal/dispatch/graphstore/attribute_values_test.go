package graphstore

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore/graphstoretest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestTheStoreRefusesAStateOrVisibilityOutsideItsValues(t *testing.T) {
	database := storetest.Open(t)
	ctx := context.Background()
	at := time.Date(2026, 11, 16, 0, 0, 0, 0, time.UTC)
	who := model.Actor{Kind: "user", ID: "alice"}
	const (
		misspelledState      = "propsed"
		misspelledVisibility = "public"
	)

	if want := []string{"live", "gone", "proposed", "settled", "overtaken"}; !slices.Equal(nodeStates[:], want) {
		t.Fatalf("nodeStates = %v, want %v", nodeStates, want)
	}

	misstated := func(node Node) Node {
		node.State = misspelledState
		return node
	}
	stateTuple := func(node Node, value string) Tuple {
		return Tuple{
			FromKind: node.Type.Kind(), FromID: node.ID, Attribute: AttributeState, ToKind: KindValue, ToID: value,
			At: at, Who: who, SourceEvent: NoEvent, Asserted: true,
		}
	}
	runArms := func(ctx context.Context, tx pgx.Tx, nodes []Node, tuples []Tuple, claims []Claim) error {
		arms, params, err := WriteArms(1, nodes, tuples, claims)
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, "with "+arms+" select 1", params...)
		return err
	}

	for index, refused := range []struct {
		name      string
		attribute string
		value     string
		write     func(context.Context, pgx.Tx, Node) error
	}{
		{"Write, a node at a state it does not take", AttributeState, misspelledState,
			func(ctx context.Context, tx pgx.Tx, node Node) error {
				return Write(ctx, tx, []Node{misstated(node)}, nil)
			}},
		{"Write, a node at a visibility it does not take", AttributeVisibility, misspelledVisibility,
			func(ctx context.Context, tx pgx.Tx, node Node) error {
				node.Visibility = misspelledVisibility
				return Write(ctx, tx, []Node{node}, nil)
			}},
		{"Write, a state tuple its writer states beside the node", AttributeState, misspelledState,
			func(ctx context.Context, tx pgx.Tx, node Node) error {
				return Write(ctx, tx, []Node{node}, []Tuple{stateTuple(node, misspelledState)})
			}},
		{"Write, a state tuple its writer states with no node", AttributeState, misspelledState,
			func(ctx context.Context, tx pgx.Tx, node Node) error {
				return Write(ctx, tx, nil, []Tuple{stateTuple(node, misspelledState)})
			}},
		{"PlanUncaused and QueueNodes, a node at a state it does not take", AttributeState, misspelledState,
			func(ctx context.Context, tx pgx.Tx, node Node) error {
				write := PlanUncaused([]Node{misstated(node)}, nil)
				if err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
					QueueNodes(b, write)
					return nil
				}); err != nil {
					return err
				}
				return Caused(ctx, tx, write, NoEvent)
			}},
		{"Caused, a state tuple its writer holds for the cause", AttributeState, misspelledState,
			func(ctx context.Context, tx pgx.Tx, node Node) error {
				return Caused(ctx, tx, Uncaused{Tuples: []UncausedTuple{{Tuple: stateTuple(node, misspelledState)}}}, NoEvent)
			}},
		{"WriteArms, a node at a state it does not take", AttributeState, misspelledState,
			func(ctx context.Context, tx pgx.Tx, node Node) error {
				return runArms(ctx, tx, []Node{misstated(node)}, nil, nil)
			}},
		{"WriteArms, a state tuple its writer states", AttributeState, misspelledState,
			func(ctx context.Context, tx pgx.Tx, node Node) error {
				return runArms(ctx, tx, []Node{node}, []Tuple{stateTuple(node, misspelledState)}, nil)
			}},
	} {
		t.Run(refused.name, func(t *testing.T) {
			node := IssueNode("REFUSED-"+string(rune('A'+index)), "CORE", who, at)
			tx, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin: %v", err)
			}
			defer tx.Rollback(ctx)
			err = refused.write(ctx, tx, node)
			requireValueRefused(t, err, refused.attribute, refused.value)
			if err := tx.Commit(ctx); err != nil {
				t.Fatalf("the transaction of the refused write does not commit, so the write sent a statement: %v", err)
			}
			requireNoNode(t, ctx, database, node.Type.Kind(), node.ID)
		})
	}
	var carrying int
	if err := database.Pool.QueryRow(ctx,
		`select count(*) from graph_tuples where to_kind = $1 and to_id = any($2)`,
		KindValue, []string{misspelledState, misspelledVisibility}).Scan(&carrying); err != nil {
		t.Fatalf("count the tuples carrying a refused value: %v", err)
	}
	if carrying != 0 {
		t.Errorf("%d tuples carry %q or %q, want none", carrying, misspelledState, misspelledVisibility)
	}

	t.Run("WriteArms, a claim that points at a value", func(t *testing.T) {
		claim := Claim{
			FromKind: KindIssue, FromID: "REFUSED-CLAIM", Kind: LinkPartOf, ToKind: KindValue, ToID: StateLive,
			At: at, Who: who, SourceEvent: NoEvent,
		}
		if _, _, err := WriteArms(1, nil, nil, []Claim{claim}); !errors.Is(err, errClaimOfAValue) {
			t.Errorf("WriteArms of a claim that points at the value %q = %v, want errClaimOfAValue", StateLive, err)
		}
		if _, _, _, err := WriteArmsUncaused(1, nil, nil, []Claim{claim}); !errors.Is(err, errClaimOfAValue) {
			t.Errorf("WriteArmsUncaused of a claim that points at the value %q = %v, want errClaimOfAValue", StateLive, err)
		}
	})

	t.Run("VisibilityFor, a visibility the store does not hold", func(t *testing.T) {
		visibility, err := VisibilityFor(misspelledVisibility, who)
		if visibility != "" {
			t.Errorf("VisibilityFor(%q) = %q, want none", misspelledVisibility, visibility)
		}
		requireValueRefused(t, err, AttributeVisibility, misspelledVisibility)
	})

	for _, state := range nodeStates {
		t.Run("a node written "+state, func(t *testing.T) {
			node := IssueNode("STATE-"+state, "CORE", who, at)
			node.State = state
			writeNode(t, ctx, database, node)
			held, found, err := ReadNode[NoAttributes](ctx, database.Pool, node.Type.Kind(), node.ID)
			if err != nil || !found || held.State != state {
				t.Errorf("the row of a node written %s reads %q (found %t, %v)", state, held.State, found, err)
			}
			logged, stated, err := graphstoretest.CurrentValue(ctx, database.Pool, node.Type.Kind(), node.ID, AttributeState)
			if err != nil || !stated || logged != state {
				t.Errorf("the log of a node written %s reads %q (stated %t, %v)", state, logged, stated, err)
			}
		})
	}
}

func requireValueRefused(t *testing.T, err error, attribute, value string) {
	t.Helper()
	if !errors.Is(err, ErrInvalidAttributeValue) {
		t.Fatalf("the write answered %v, want ErrInvalidAttributeValue", err)
	}
	var refusal *InvalidAttributeValueError
	if !errors.As(err, &refusal) {
		t.Fatalf("the write answered %v, which is no InvalidAttributeValueError", err)
	}
	if refusal.Attribute != attribute || refusal.Value != value {
		t.Errorf("the refusal names %s %q, want %s %q", refusal.Attribute, refusal.Value, attribute, value)
	}
	if names := append([]string{attribute, value}, attributeValues(attribute)...); !graphstoretest.NamesAsAWord(refusal.Error(), names...) {
		t.Errorf("the refusal reads %q, want it to name %q", refusal.Error(), names)
	}
}

func requireNoNode(t *testing.T, ctx context.Context, database *store.Store, kind, id string) {
	t.Helper()
	var rows, tuples int
	if err := database.Pool.QueryRow(ctx, `
		select (select count(*) from graph_nodes where kind = $1 and id = $2),
		       (select count(*) from graph_tuples
		        where (from_kind = $1 and from_id = $2) or (to_kind = $1 and to_id = $2))`,
		kind, id).Scan(&rows, &tuples); err != nil {
		t.Fatalf("read what the store holds of %s/%s: %v", kind, id, err)
	}
	if rows != 0 || tuples != 0 {
		t.Errorf("the store holds %d rows and %d tuples of %s/%s after its write was refused, want none", rows, tuples, kind, id)
	}
}
