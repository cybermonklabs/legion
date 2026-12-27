package refs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = declareNodeKind(graphstore.KindInteraction, credentialAuthoredKind(loadInteractionNodes))

type interactionStatements struct {
	everyRow, bare, viewed string
}

// The sources of a short answer are stored with its going_requests row, so without that row nobody can judge whether a
// reader may see them. Only a reader from whom nothing is hidden still gets a run whose row is gone. Of a reader whose
// viewer the caller does not give, the connection's own role and settings say so.
var interactionNodesStatements = sync.OnceValue(func() interactionStatements {
	everyRow := `
		select id, made_by, made_at, state, visibility, project_key, coalesce(attributes->>'` + graphstore.AttributeWords + `', '')
		from graph_nodes held
		where kind = $1 and id = any($2) and state <> $3 and ` + VisibleKindRow(graphstore.KindInteraction, "held", "$4")
	held := everyRow + `
			and (held.attributes->>'` + graphstore.AttributeSource + `' is distinct from '` + graphstore.SourceGoingRequests + `'
				or exists (select from (select ` + store.CanonicalUUID("held.id") + ` as id offset 0) run
					join going_requests r on r.id = run.id
					where ` + graphstore.AuthorCredentialIsSQL("r.author", "$4")
	return interactionStatements{
		everyRow: everyRow,
		bare: held + `)
				or not (select public.dispatch_request_role())
				or ((select public.dispatch_viewer_open()) and (select public.dispatch_search_sees_every_project())))`,
		viewed: held + ` and ` + shortCardStoredReadable("going_requests", "r", "$5") + `))`,
	}
})

// Edges carry no frames because their unpaged answers must not grow with a run's entire output.
// A read of the run's own address loads its frames separately under the replay predicate.
func loadInteractionNodes(ctx context.Context, q store.Queryer, who model.Actor, _ string, _ bool, _ nodeScopes, ids []string, nodes map[[2]string]resolvedNode) error {
	statements := interactionNodesStatements()
	statement := statements.bare
	args := []any{graphstore.KindInteraction, ids, graphstore.StateGone, VisibilityArg(who)}
	switch {
	case who.Viewer != nil && who.Viewer.SeesEveryRow():
		statement = statements.everyRow
	case who.Viewer != nil:
		statement = statements.viewed
		args = append(args, access.VisibilityArgument(*who.Viewer))
	}
	rows, err := q.Query(ctx, statement, args...)
	if err != nil {
		return fmt.Errorf("load interaction nodes: %w", err)
	}
	defer rows.Close()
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

type interactionFrameStatements struct {
	everyRow, viewed string
}

var interactionFramesStatements = sync.OnceValue(func() interactionFrameStatements {
	return interactionFrameStatements{
		everyRow: interactionFramesSQL(graphstore.RunWithdrawnSQL("run.id"),
			`coalesce(`+graphstore.RunEndingSQL("run.id")+`, `+graphstore.RunNextSequenceSQL("run.id")+`)`),
		viewed: interactionFramesSQL(`not (`+shortCardSourcesReadable("run.id", "$8", "$4", "$9")+`)`, "$10::integer"),
	}
})

func interactionFramesSQL(withdrawn, ending string) string {
	return `
		select (case when ` + graphstore.RunRowGoneSQL("run.id") + ` then null
		when ` + withdrawn + `
		then jsonb_build_array(` + graphstore.FrameValueSQL(ending, "$6::text", "$7::jsonb") + `::jsonb)
		else (select jsonb_agg(frame.to_id::jsonb order by (frame.to_id::jsonb ->> 'sequence')::integer, frame.seq)
		      from graph_tuples frame
		      where frame.from_kind = held.kind and frame.from_id = held.id and frame.kind = $5
		        and frame.to_kind = '` + graphstore.KindValue + `' and frame.asserted)
		end)::text
		from graph_nodes held
		cross join lateral (select ` + store.CanonicalUUID("held.id") + ` as id offset 0) run
		where held.kind = $1 and held.id = $2 and held.state <> $3
			and held.attributes->>'` + graphstore.AttributeSource + `' is distinct from '` + graphstore.InteractionSourceAgentRun + `'
			and ` + VisibleKindRow(graphstore.KindInteraction, "held", "$4")
}

// Inputs may be quoted without citations, so a denied input withdraws every saved frame. From a reader who sees every
// row no input is hidden, and a deleted post alone withdraws them.
// The caller-role item verdict and frame selection must remain one statement.
func interactionFrames(ctx context.Context, q store.Queryer, who model.Actor, id string) ([]model.GraphFrame, error) {
	if who.Viewer == nil {
		return nil, store.ErrNoViewer
	}
	var frames *string
	read := func(ctx context.Context, q store.Queryer, statement string, who model.Actor, args ...any) error {
		err := q.QueryRow(ctx, statement, append([]any{
			graphstore.KindInteraction, id, graphstore.StateGone, VisibilityArg(who), graphstore.AttributeFrame,
			graphstore.RunWithdrawal.Name, graphstore.RunWithdrawalData,
		}, args...)...).Scan(&frames)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		return err
	}
	var err error
	if who.Viewer.SeesEveryRow() {
		err = read(ctx, q, interactionFramesStatements().everyRow, who)
	} else {
		err = inShortCardSnapshot(ctx, q, who, func(ctx context.Context, q store.Queryer, who model.Actor) error {
			sources, ending, admitted, err := shortCardEvidence(ctx, q, who, id)
			if err != nil || !admitted {
				return err
			}
			return read(ctx, q, interactionFramesStatements().viewed, who, sources, access.VisibilityArgument(*who.Viewer), ending)
		})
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
