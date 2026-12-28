package refs

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = declareNodeKind(graphstore.KindLensKind, resolvedKind(loadLensKindNodes).withAccess(everyReader))

func loadLensKindNodes(ctx context.Context, q store.Queryer, who model.Actor, _ string, _ bool, _ nodeScopes, ids []string, nodes map[[2]string]resolvedNode) error {
	args := []any{graphstore.KindLensKind, ids, graphstore.StateGone, VisibilityArg(who)}
	readable, err := heldAccess(&args, who, graphstore.KindLensKind, "held.id", false)
	if err != nil {
		return err
	}
	rows, err := q.Query(ctx, `
		select id, made_by, made_at, state, visibility, coalesce(attributes->>'`+graphstore.AttributeWords+`', '')
		from graph_nodes held
		where kind = $1 and id = any($2) and state <> $3 and `+VisibleKindRow(graphstore.KindLensKind, "held", "$4")+readable, args...)
	if err != nil {
		return fmt.Errorf("load lens_kind nodes: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		node := model.GraphNode{Kind: graphstore.KindLensKind}
		var madeBy []byte
		var madeAt time.Time
		var words string
		if err := rows.Scan(&node.ID, &madeBy, &madeAt, &node.State, &node.Visibility, &words); err != nil {
			return fmt.Errorf("scan lens_kind node: %w", err)
		}
		node.Ref = StoreRef(graphstore.KindLensKind, node.ID)
		if err := setMadeAndChanged(&node, madeBy, madeAt, nil, nil, storedActors); err != nil {
			return err
		}
		nodes[[2]string{graphstore.KindLensKind, node.ID}] = resolvedNode{GraphNode: node, text: words}
	}
	return rows.Err()
}

var _ = declareNodeKind(graphstore.KindConstraint, authoredKind(loadConstraintNodes).withAccess(storeSourceReadable(graphstore.KindConstraint)))

var constraintPlacementSQL = `select newest.to_id from (
				` + graphstore.CurrentTupleRead(`t.to_kind, t.to_id`, `t.to_id, t.asserted`,
	`t.from_kind = '`+graphstore.KindConstraint+`' and t.from_id = held.id and t.kind = '`+graphstore.TuplePartOf+`'
					and t.to_kind = '`+graphstore.KindIssue+`' and t.to_kind <> '`+graphstore.KindValue+`'`) + `
			) newest
			where newest.asserted
			order by newest.to_id
			limit 1`

// ConstraintAppliesTo reports whether the constraint id may be named from issue: it stands on that
// issue or on none. A node's IssueKey cannot answer this, because it is empty both for a constraint
// on no issue and for one on an issue its reader may not see. Read the node as its reader first.
func ConstraintAppliesTo(ctx context.Context, q store.Queryer, id, issue string) (bool, error) {
	var applies bool
	if err := store.AsOwnerIn(ctx, q, store.OwnerChecksConstraintPlacement, func(q store.Queryer) error {
		return q.QueryRow(ctx, `
			select exists (
				select 1 from graph_nodes held
				where held.kind = '`+graphstore.KindConstraint+`' and held.id = $1 and held.state <> '`+graphstore.StateGone+`'
				  and coalesce((`+constraintPlacementSQL+`) = $2, true)
			)`, id, issue).Scan(&applies)
	}); err != nil {
		return false, fmt.Errorf("read which issue the constraint %s stands on: %w", id, err)
	}
	return applies, nil
}

func loadConstraintNodes(ctx context.Context, q store.Queryer, who model.Actor, _ string, _ bool, _ nodeScopes, ids []string, nodes map[[2]string]resolvedNode) error {
	args := []any{graphstore.KindConstraint, ids, graphstore.StateGone, VisibilityArg(who)}
	readable, err := heldAccess(&args, who, graphstore.KindConstraint, "held.id", false)
	if err != nil {
		return err
	}
	rows, err := q.Query(ctx, `
		select id, made_by, made_at, state, visibility, project_key,
		       `+standingText[graphstore.KindConstraint]("held", "$4")+`,
		       placed.to_id,
		       placed.to_id is null or `+VisibleKind("issue", "placed.to_id", "$4")+`
		from graph_nodes held
		left join lateral (
			`+constraintPlacementSQL+`
		) placed on true
		where kind = $1 and id = any($2) and state <> $3 and `+VisibleKindRow(graphstore.KindConstraint, "held", "$4")+readable, args...)
	if err != nil {
		return fmt.Errorf("load constraint nodes: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		node := model.GraphNode{Kind: graphstore.KindConstraint}
		var madeBy []byte
		var madeAt time.Time
		var project *string
		var text string
		var issueSeen bool
		if err := rows.Scan(&node.ID, &madeBy, &madeAt, &node.State, &node.Visibility, &project, &text, &node.IssueKey, &issueSeen); err != nil {
			return fmt.Errorf("scan constraint node: %w", err)
		}
		node.Ref = StoreRef(graphstore.KindConstraint, node.ID)
		if project != nil {
			node.Project = *project
		}
		node.Parent = issueParent(node.IssueKey)
		projectNodeParent(&node, issueSeen, issueSeen)
		if err := setMadeAndChanged(&node, madeBy, madeAt, nil, nil, storedActors); err != nil {
			return err
		}
		nodes[[2]string{graphstore.KindConstraint, node.ID}] = resolvedNode{GraphNode: node, text: text}
	}
	return rows.Err()
}

type CatalogueKind struct {
	ID      string
	Words   string
	Sources []CatalogueSource
}

type CatalogueSource struct {
	ID        string `json:"id"`
	Standard  string `json:"standard"`
	Reference string `json:"reference"`
}

func LensCatalogue(ctx context.Context, q store.Queryer, who model.Actor) ([]CatalogueKind, error) {
	rows, err := q.Query(ctx, `
		select catalogued.id, coalesce(catalogued.attributes->>'`+graphstore.AttributeWords+`', ''), coalesce(tied.sources, '[]')
		from graph_nodes catalogued
		left join lateral (
			select jsonb_agg(jsonb_build_object(
				'id', source.id,
				'standard', coalesce(source.attributes->>'`+graphstore.AttributeStandard+`', ''),
				'reference', coalesce(source.attributes->>'`+graphstore.AttributeReference+`', ''))
				order by source.id) as sources
			from (
				`+graphstore.CurrentTupleRead(`t.to_kind, t.to_id`, `t.to_kind, t.to_id, t.asserted`,
		`t.from_kind = catalogued.kind and t.from_id = catalogued.id and t.kind = '`+graphstore.TupleConstrainedBy+`'
					and t.to_kind = '`+graphstore.KindConstraint+`' and t.to_kind <> '`+graphstore.KindValue+`'`)+`
			) newest
			join graph_nodes source on source.kind = newest.to_kind and source.id = newest.to_id
			where newest.asserted and source.state <> $2 and `+VisibleKindRow(graphstore.KindConstraint, "source", "$3")+`
		) tied on true
		where catalogued.kind = $1 and catalogued.state <> $2 and `+VisibleKindRow(graphstore.KindLensKind, "catalogued", "$3")+`
		order by catalogued.id`,
		graphstore.KindLensKind, graphstore.StateGone, VisibilityArg(who))
	if err != nil {
		return nil, fmt.Errorf("read the lens catalogue: %w", err)
	}
	defer rows.Close()
	var kinds []CatalogueKind
	for rows.Next() {
		var kind CatalogueKind
		var sources []byte
		if err := rows.Scan(&kind.ID, &kind.Words, &sources); err != nil {
			return nil, fmt.Errorf("scan a kind of the lens catalogue: %w", err)
		}
		if err := json.Unmarshal(sources, &kind.Sources); err != nil {
			return nil, fmt.Errorf("read the sources of lens kind %s: %w", kind.ID, err)
		}
		kinds = append(kinds, kind)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the lens catalogue: %w", err)
	}
	return kinds, nil
}
