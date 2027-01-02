package conversationnodes

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

var servesSeenSQL = `
	select key.id, not exists (
		select 1 from graph_nodes n
		where n.kind = '` + graphstore.KindRequirement + `' and n.id = key.id and n.state <> '` + graphstore.StateGone + `'
		  and n.visibility = '` + graphstore.VisibilityProject + `' and coalesce(cardinality(n.parties), 0) = 0
		  and ` + refs.VisibleRow("n", "$4") + `
		  and exists (
			select 1 from graph_tuples o
			where o.from_kind = '` + graphstore.KindRequirement + `' and o.from_id = n.id and o.kind = '` + graphstore.TupleOfIssue + `'
			  and o.to_kind = '` + graphstore.KindIssue + `' and o.asserted and o.to_id = any($3::text[]))) as refused
	from unnest($1::text[]) with ordinality as key(id, position)
	where not exists (
		select 1 from graph_nodes n
		where n.kind = '` + graphstore.KindRequirement + `' and n.id = key.id and n.state <> '` + graphstore.StateGone + `'
		  and exists (
			select 1 from graph_tuples o
			where o.from_kind = '` + graphstore.KindRequirement + `' and o.from_id = n.id and o.kind = '` + graphstore.TupleOfIssue + `'
			  and o.to_kind = '` + graphstore.KindIssue + `' and o.asserted and o.to_id = $2))
	order by refused desc, key.position
	limit 1`

func (b *batch) mayServe(ctx context.Context, key nodeKey, requirements []string) error {
	if len(requirements) == 0 {
		return nil
	}
	above, err := b.issuesAbove(ctx)
	if err != nil {
		return err
	}
	var named string
	var refused bool
	stop := access.Span(ctx)
	err = b.tx.QueryRow(ctx, servesSeenSQL, requirements, b.issue, above, refs.VisibilityArg(b.writer)).Scan(&named, &refused)
	stop()
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return nil
	case err != nil:
		return fmt.Errorf("read the requirements the check serves: %w", err)
	case !refused && ServesAboveOpen(ctx):
		return nil
	case !refused:
		return refuse(apicode.NodeOperationInput,
			"issue %s takes no check that serves a requirement of an issue above it yet, and requirement %s is of one: "+
				"serve a requirement of this issue", b.issue, named)
	}
	return &graphstore.ConversationLinkError{
		Kind: key.kind, ID: key.id, Link: graphstore.TupleServes,
		ToKind: graphstore.KindRequirement, ToID: named,
	}
}

func (b *batch) issuesAbove(ctx context.Context) ([]string, error) {
	if b.above != nil {
		return b.above, nil
	}
	ancestors, err := refs.IssueAncestors(ctx, b.tx, b.issue)
	if err != nil {
		return nil, err
	}
	readable, err := refs.ReadableIssues(ctx, b.tx, b.writer, ancestors)
	if err != nil {
		return nil, err
	}
	b.above = []string{}
	if len(readable) > 0 {
		b.above = readable
	}
	return b.above, nil
}
