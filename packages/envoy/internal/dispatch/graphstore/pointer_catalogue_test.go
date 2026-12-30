package graphstore

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestAHiddenLensKindStillRefusesASecondKind(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := t.Context()
	if _, err := database.Pool.Exec(ctx, `insert into projects (key, name, default_assignee) values ('ONEKIND', 'Single-kind invariant', 'alice')`); err != nil {
		t.Fatal(err)
	}
	const lens = "catalogue-single-kind"
	const hidden = "catalogue-retired-kind"
	const admitted = "catalogue-current-kind"
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		for _, id := range []string{hidden, admitted} {
			if _, err := AddLensKind(ctx, tx, LensKind{ID: id, Words: id, Source: "A primary source", Reference: "A source reference"}, time.Now().UTC()); err != nil {
				return err
			}
		}
		return Write(ctx, tx, []Node{{Kind: KindLens, ID: lens, Supertag: KindLens, Project: "ONEKIND",
			Visibility: VisibilityProject, State: StateLive, MadeBy: model.Actor{Kind: "user", ID: "alice"}, MadeAt: time.Now().UTC()}},
			[]Tuple{{FromKind: KindLens, FromID: lens, Kind: TupleHasKind, ToKind: KindLensKind, ToID: hidden,
				At: time.Now().UTC(), Who: model.Actor{Kind: "user", ID: "alice"}, Asserted: true}})
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(ctx, `update graph_nodes set state = 'gone' where kind = 'lens_kind' and id = $1`, hidden); err != nil {
		t.Fatal(err)
	}
	request := storetest.Request(t, database)
	read := store.WithOwnerRules(store.WithViewer(ctx, store.Viewer{Person: "alice", Sees: []string{"ONEKIND"}}),
		"POST /single-kind", []store.OwnerRule{store.OwnerStatesDerivedGraph})
	sees := 1
	if storetest.PolicyOn(t, request.Pool, "graph_tuples") {
		sees = 0
	}
	var visible int
	if err := request.Pool.QueryRow(read, `select count(*) from graph_tuples where from_kind = 'lens' and from_id = $1 and kind = 'has_kind'`, lens).Scan(&visible); err != nil || visible != sees {
		t.Fatalf("retired kind relation: visible=%d error=%v, want %d", visible, err, sees)
	}
	var before string
	const state = `select coalesce(jsonb_agg(to_jsonb(t) order by seq), '[]')::text from graph_tuples t where from_kind = 'lens' and from_id = $1`
	if err := database.Pool.QueryRow(ctx, state, lens).Scan(&before); err != nil {
		t.Fatal(err)
	}
	for _, caused := range []bool{false, true} {
		t.Run(map[bool]string{false: "Write", true: "Caused"}[caused], func(t *testing.T) {
			tx, err := request.Pool.Begin(read)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(ctx)
			tuple := Tuple{FromKind: KindLens, FromID: lens, Kind: TupleHasKind, ToKind: KindLensKind, ToID: admitted,
				At: time.Now().UTC(), Who: model.Actor{Kind: "user", ID: "alice"}, Asserted: true}
			if caused {
				err = Caused(read, tx, PlanUncaused(nil, []Tuple{tuple}), NoEvent)
			} else {
				err = Write(read, tx, nil, []Tuple{tuple})
			}
			if !errors.Is(err, ErrLensKindAsserted) || strings.Contains(err.Error(), hidden) {
				t.Fatalf("hidden kind allowed a second kind or disclosed its identity: %v", err)
			}
			var after string
			if err := database.Pool.QueryRow(ctx, state, lens).Scan(&after); err != nil || after != before {
				t.Fatalf("refused write changed lens tuples: before=%s after=%s error=%v", before, after, err)
			}
		})
	}
}
