package prioritystore

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/platform/keyset"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// ActOrder is the order of a priority's acts: the number that the store gave each act, which never changes.
var ActOrder = keyset.Order{Name: "at", Fixed: true, Columns: []keyset.Column{{SQL: "stated.seq", Type: keyset.Integer}}}

// ActWindow is the part of a priority's acts that a read asks for: the page's Fetch first acts in Order,
// behind the page's place and Offset acts more.
type ActWindow struct {
	keyset.Page
	Order  keyset.Order
	Offset int
}

// ActsRead is one window of a priority's acts. Total counts each act of the priority that the caller may
// see. Reader is what the statement resolved of the caller (access.KeepArgument).
type ActsRead struct {
	Acts   []Tuple
	Total  int
	Reader []byte
}

func actsStatement(order keyset.Order, later bool) string {
	const reader = `(select viewer from reading)`
	behind := ""
	if later {
		behind = ` where ` + order.After(5)
	}
	acts := func(stated string) string {
		return `
			select ` + tupleColumns + `
			from priority_tuples stated
			where ` + stated
	}
	actsOf := func(stated, issue string) string {
		return acts(stated) + ` and (` + access.EveryRowSeen(reader) + ` or not ` + access.IssueKeyHiddenClause(issue, reader) + `)`
	}
	const own = `stated.from_kind = '` + KindPriority + `' and stated.from_id = $1`
	terms := ` order by ` + order.Terms()
	return `
		with reading as materialized (select ` + access.ResolveArgumentSQL("$2") + ` as viewer),
		seen as (` +
		acts(own+` and stated.to_kind = '`+KindValue+`'`) + `
			union all` +
		actsOf(own+` and stated.to_kind <> '`+KindValue+`'`, `stated.to_id`) + `
			union all` +
		actsOf(`stated.to_kind = '`+KindPriority+`' and stated.to_id = $1 and stated.kind = '`+RelationAdvances+`'`, `stated.from_id`) + `
		)
		select ` + reader + `, (select count(*) from seen), (
			select coalesce(json_agg(stated` + terms + `), '[]')
			from (select * from seen stated` + behind + terms + ` limit $3 offset $4) stated
		)
		from priority_nodes
		where kind = '` + KindPriority + `' and id = $1`
}

// ReadActs reads the window of the acts of the priority id that the caller of credential
// (access.CredentialArgument) may see, or false for an id that no priority has. A deleted priority has its
// acts.
func ReadActs(ctx context.Context, q store.Queryer, id string, credential []byte, window ActWindow) (ActsRead, bool, error) {
	arguments := []any{id, credential, window.Fetch(), window.Offset}
	if window.After != nil {
		arguments = append(arguments, window.Order.Arguments(window.After)...)
	}
	var read ActsRead
	err := q.QueryRow(ctx, actsStatement(window.Order, window.After != nil), arguments...).Scan(&read.Reader, &read.Total, &read.Acts)
	if errors.Is(err, pgx.ErrNoRows) {
		return ActsRead{}, false, nil
	}
	if err != nil {
		return ActsRead{}, false, fmt.Errorf("read the acts of priority %s: %w", id, err)
	}
	return read, true, nil
}
