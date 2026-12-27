package refs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = declareNodeKind(graphstore.KindInteraction, credentialAuthoredKind(loadInteractionNodes))

func loadInteractionNodes(read nodeRead, _ string, _ bool, ids []string, nodes map[[2]string]resolvedNode) error {
	return read.query(graphstore.KindInteraction, `
		select id, made_by, made_at, state, visibility, project_key, coalesce(attributes->>'`+graphstore.AttributeWords+`', '')
		from graph_nodes held
		where kind = $1 and id = any($2) and state <> $3 and `+VisibleKindRow(graphstore.KindInteraction, "held", "$4"),
		func(rows pgx.Rows) error { return scanInteractionNodes(rows, nodes) },
		graphstore.KindInteraction, ids, graphstore.StateGone, read.credential)
}

func scanInteractionNodes(rows pgx.Rows, nodes map[[2]string]resolvedNode) error {
	for rows.Next() {
		node := model.GraphNode{Kind: graphstore.KindInteraction}
		var madeBy []byte
		var madeAt time.Time
		var project *string
		var words string
		if err := rows.Scan(&node.ID, &madeBy, &madeAt, &node.State, &node.Visibility, &project, &words); err != nil {
			return fmt.Errorf("scan interaction node: %w", err)
		}
		node.Ref = StoreRef(graphstore.KindInteraction, node.ID)
		if project != nil {
			node.Project = *project
		}
		if err := setMadeAndChanged(&node, madeBy, madeAt, nil, nil, storedActors); err != nil {
			return err
		}
		nodes[[2]string{graphstore.KindInteraction, node.ID}] = resolvedNode{GraphNode: node, text: words, wholeText: true}
	}
	return rows.Err()
}

var interactionWithdrawalSequence = `coalesce(` + graphstore.RunEndingSQL("run.id") + `, ` + graphstore.RunNextSequenceSQL("run.id") + `)`

var interactionFramesOf = `case when ` + graphstore.RunRowGoneSQL("run.id") + ` then null
		when ` + graphstore.RunWithdrawnSQL("run.id") + `
		then jsonb_build_array(` + graphstore.FrameValueSQL(interactionWithdrawalSequence, "$6::text", "$7::jsonb") + `::jsonb)
		else (select jsonb_agg(frame.to_id::jsonb order by (frame.to_id::jsonb ->> 'sequence')::integer, frame.seq)
		      from graph_tuples frame
		      where frame.from_kind = held.kind and frame.from_id = held.id and frame.kind = $5
		        and frame.to_kind = '` + graphstore.KindValue + `' and frame.asserted)
		end`

func interactionFrames(ctx context.Context, q store.Queryer, who model.Actor, id string) ([]model.GraphFrame, error) {
	var frames *string
	err := q.QueryRow(ctx, `
		select (`+interactionFramesOf+`)::text
		from graph_nodes held
		cross join lateral (select `+store.CanonicalUUID("held.id")+` as id) run
		where held.kind = $1 and held.id = $2 and held.state <> $3
			and held.attributes->>'`+graphstore.AttributeSource+`' is distinct from '`+graphstore.InteractionSourceAgentRun+`'
			and `+VisibleKindRow(graphstore.KindInteraction, "held", "$4"),
		graphstore.KindInteraction, id, graphstore.StateGone, VisibilityArg(who), graphstore.AttributeFrame,
		graphstore.RunWithdrawal.Name, graphstore.RunWithdrawalData).Scan(&frames)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read the frames of interaction %s: %w", id, err)
	}
	if frames == nil {
		return nil, nil
	}
	var decoded []model.GraphFrame
	decoder := json.NewDecoder(strings.NewReader(*frames))
	decoder.UseNumber()
	if err := decoder.Decode(&decoded); err != nil {
		return nil, fmt.Errorf("decode the frames of interaction %s: %w", id, err)
	}
	return decoded, nil
}
