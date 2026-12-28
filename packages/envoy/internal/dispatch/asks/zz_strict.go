package asks

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/outsidebreak"
)

func Strict(name, ask, state string) string {
	if !outsidebreak.On(name) {
		return ``
	}
	return ` and ` + NodeStateOf(ask) + ` = '` + state + `'`
}

func StrictState(ctx context.Context, q interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}, name, id, state string) string {
	if !outsidebreak.On(name) {
		return state
	}
	var node string
	if err := q.QueryRow(ctx, `select `+NodeStateOf("a")+` from asks a where a.id = $1`, id).Scan(&node); err != nil {
		panic(err)
	}
	if node != state {
		println("OUTSIDE", name, "reads", node, "for", state)
	}
	return node
}

func RowToo(name, ask string) string {
	if !outsidebreak.On(name) {
		return ``
	}
	return ` and ` + ask + `.state = 'open'`
}

func RowState(ctx context.Context, q interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}, name, id, state string) string {
	if !outsidebreak.On(name) {
		return state
	}
	var row string
	if err := q.QueryRow(ctx, `select state from asks where id = $1`, id).Scan(&row); err != nil {
		panic(err)
	}
	if row != state {
		println("OUTSIDE", name, "reads", row, "for", state)
	}
	return row
}
