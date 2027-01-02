package graphstore

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const supertagKind = "supertag"

var ErrSupertagNotHeld = errors.New("the store holds no type of that name")

type SupertagNotHeldError struct{ Supertags []string }

func (e *SupertagNotHeldError) Error() string {
	return fmt.Sprintf("the store holds no type %s, so it takes no node of it: a type is a supertag node of the store, "+
		"and a node of a type the store does not hold is refused", strings.Join(e.Supertags, ", "))
}

func (e *SupertagNotHeldError) Unwrap() error { return ErrSupertagNotHeld }

func queueSupertagCheck(b *store.WriteBatch, nodes []Node) {
	supertags := make([]string, 0, 2)
	for index := range nodes {
		if supertag := nodes[index].Type.Supertag(); !slices.Contains(supertags, supertag) {
			supertags = append(supertags, supertag)
		}
	}
	// The types stand side by side in the key, so that a read by the list goes down the index once for all of them.
	const what = "read the types of the nodes written"
	store.QueueAsOwner(b, store.OwnerStatesDerivedGraph, func(b *store.WriteBatch) {
		b.Queue(what, `
		select named.id from unnest($1::text[]) as named(id)
		where named.id not in (
			select held.id from graph_nodes held
			where held.kind = '`+supertagKind+`' and held.id = any($1::text[]) and held.state <> '`+StateGone+`')
		order by named.id`, supertags).Query(func(rows pgx.Rows) error {
			missing, err := pgx.CollectRows(rows, pgx.RowTo[string])
			if err != nil {
				return fmt.Errorf("%s: %w", what, err)
			}
			if len(missing) > 0 {
				return &SupertagNotHeldError{Supertags: missing}
			}
			return nil
		})
	})
}
