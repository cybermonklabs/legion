package conversationnodes

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	askrows "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asks/rows"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/text"
)

func servedRequirements(kind string, addresses []string, create bool) ([]string, error) {
	if kind != graphstore.KindCheck {
		if len(addresses) > 0 {
			return nil, refuse(apicode.NodeOperationInput, "only a check serves requirements")
		}
		return nil, nil
	}
	if len(addresses) == 0 && (create || addresses != nil) {
		return nil, refuse(apicode.NodeOperationInput, "a check serves at least one requirement")
	}
	var ids []string
	for _, address := range addresses {
		requirement, ok := parseNodeAddress(address)
		if !ok || requirement.kind != graphstore.KindRequirement {
			return nil, refuse(apicode.NodeOperationInput, "serves names %q, which is no requirement's address", address)
		}
		if !slices.Contains(ids, requirement.id) {
			ids = append(ids, requirement.id)
		}
	}
	return ids, nil
}

func (b *batch) servesChanges(ctx context.Context, key nodeKey, addresses []string) ([]graphstore.Tuple, error) {
	wanted, err := servedRequirements(key.kind, addresses, false)
	if err != nil {
		return nil, err
	}
	served, err := graphstore.CurrentOut(ctx, b.tx, key.kind, key.id, []string{graphstore.TupleServes})
	if err != nil {
		return nil, err
	}
	var changes []graphstore.Tuple
	var kept []string
	for _, was := range served {
		if slices.Contains(wanted, was.ToID) {
			kept = append(kept, was.ToID)
			continue
		}
		changes = append(changes, b.tuple(key, graphstore.TupleServes, was.ToKind, was.ToID, false))
	}
	for _, requirement := range wanted {
		if !slices.Contains(kept, requirement) {
			changes = append(changes, b.tuple(key, graphstore.TupleServes, graphstore.KindRequirement, requirement, true))
		}
	}
	return changes, nil
}

var informedByKinds = []string{graphstore.KindAsk, graphstore.KindComment, graphstore.KindMessage, graphstore.KindConstraint}

var informedBySQL = `
	select key.kind, key.id
	from unnest($1::text[], $2::text[]) with ordinality as key(kind, id, position)
	where not exists (
		select 1 from graph_nodes n
		where n.kind = key.kind and n.id = key.id and n.state <> '` + graphstore.StateGone + `'
		  and ` + refs.VisibleRow("n", "$4") + `
		  and case key.kind
			when '` + graphstore.KindAsk + `' then exists (
				select 1 from ` + askrows.Judged(askrows.ID, askrows.IssueKey) + ` a where a.id = key.id::uuid and a.issue_key = $3)
			when '` + graphstore.KindComment + `' then exists (
				select 1 from comments c where c.id = key.id::uuid and c.issue_key = $3 and c.deleted_at is null)
			when '` + graphstore.KindMessage + `' then exists (
				select 1 from messages m where m.id = key.id::uuid and m.issue_key = $3 and m.deleted_at is null)
			else coalesce((
				select p.asserted from graph_tuples p
				where p.from_kind = n.kind and p.from_id = n.id and p.kind = '` + graphstore.TuplePartOf + `'
				  and p.to_kind = '` + graphstore.KindIssue + `' and p.to_id = $3
				order by p.seq desc limit 1), false)
		  end)
	order by key.position
	limit 1`

func (b *batch) informedByAddress(source nodeKey) string {
	if source.kind == graphstore.KindConstraint {
		return Address(source.kind, source.id)
	}
	return "dispatch://" + b.issue + "/" + source.kind + "/" + source.id
}

func (b *batch) unreadable(address string) error {
	return refuse(apicode.InformedByUnreadable,
		"informed_by names %s, which is no ask, comment, message or constraint of issue %s that this writer reads", address, b.issue)
}

func (b *batch) informedBy(ctx context.Context, key nodeKey, addresses []string) ([]nodeKey, error) {
	if key.kind != graphstore.KindRequirement {
		if addresses != nil {
			return nil, refuse(apicode.NodeOperationInput, "only a requirement takes informed_by")
		}
		return nil, nil
	}
	var sources []nodeKey
	for _, address := range addresses {
		ref, ok := text.ParseRef(address, text.Origins{})
		id, err := uuid.Parse(ref.ID)
		if !ok || err != nil || ref.Block != "" || ref.Document != "" || !slices.Contains(informedByKinds, ref.Kind) {
			return nil, refuse(apicode.NodeOperationInput,
				"informed_by names %q, which is no address of an ask, a comment, a message or a constraint", address)
		}
		if ref.Kind != graphstore.KindConstraint && ref.IssueKey != b.issue {
			return nil, b.unreadable(address)
		}
		if source := (nodeKey{kind: ref.Kind, id: id.String()}); !slices.Contains(sources, source) {
			sources = append(sources, source)
		}
	}
	if len(sources) == 0 {
		return nil, nil
	}
	kinds, ids := make([]string, len(sources)), make([]string, len(sources))
	for index, source := range sources {
		kinds[index], ids[index] = source.kind, source.id
	}
	var unseen nodeKey
	stop := access.Span(ctx)
	err := b.tx.QueryRow(ctx, informedBySQL, kinds, ids, b.issue, refs.VisibilityArg(b.writer)).Scan(&unseen.kind, &unseen.id)
	stop()
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return sources, nil
	case err != nil:
		return nil, fmt.Errorf("read the nodes informed_by names: %w", err)
	}
	return nil, b.unreadable(b.informedByAddress(unseen))
}

func (b *batch) informedByChanges(ctx context.Context, key nodeKey, addresses []string) ([]graphstore.Tuple, error) {
	wanted, err := b.informedBy(ctx, key, addresses)
	if err != nil {
		return nil, err
	}
	held, err := graphstore.CurrentOut(ctx, b.tx, key.kind, key.id, []string{graphstore.TupleInformedBy})
	if err != nil {
		return nil, err
	}
	var changes []graphstore.Tuple
	var kept []nodeKey
	for _, was := range held {
		if source := (nodeKey{kind: was.ToKind, id: was.ToID}); slices.Contains(wanted, source) {
			kept = append(kept, source)
			continue
		}
		changes = append(changes, b.tuple(key, graphstore.TupleInformedBy, was.ToKind, was.ToID, false))
	}
	for _, source := range wanted {
		if !slices.Contains(kept, source) {
			changes = append(changes, b.tuple(key, graphstore.TupleInformedBy, source.kind, source.id, true))
		}
	}
	return changes, nil
}
