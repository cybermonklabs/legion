package refs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func loadInteractionNodes(ctx context.Context, q store.Queryer, who model.Actor, _ string, _ bool, ids []string, nodes map[[2]string]resolvedNode) error {
	rows, err := q.Query(ctx, `
		select id, made_by, made_at, state, visibility, project_key, coalesce(attributes->>'`+graphstore.AttributeWords+`', '')
		from graph_nodes held
		where kind = $1 and id = any($2) and state <> $3 and `+VisibleKindRow(graphstore.KindInteraction, "held", "$4"),
		graphstore.KindInteraction, ids, graphstore.StateGone, VisibilityArg(who))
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

var interactionWithdrawalSequence = `coalesce(` + graphstore.RunEndingSQL("run.id") + `, ` + graphstore.RunNextSequenceSQL("run.id") + `)`

var interactionWithdrawal = `jsonb_build_array(` + graphstore.FrameValueSQL(interactionWithdrawalSequence, "$6::text", "$7::jsonb") + `::jsonb)`

var interactionFramesOf = `case when ` + graphstore.RunRowGoneSQL("run.id") + ` then null
		when ` + graphstore.RunWithdrawnSQL("run.id") + ` then ` + interactionWithdrawal + `
		else (select jsonb_agg(frame.to_id::jsonb order by (frame.to_id::jsonb ->> 'sequence')::integer, frame.seq)
		      from graph_tuples frame
		      where frame.from_kind = held.kind and frame.from_id = held.id and frame.kind = $5
		        and frame.to_kind = '` + graphstore.KindValue + `' and frame.asserted)
		end`

var runSources = `select data->>'kind', data->>'id' from going_events
	where request_id = ` + store.CanonicalUUID("$1::text") + ` and name = $2
	union select 'comment', comment_id::text from going_request_posts
	where request_id = ` + store.CanonicalUUID("$1::text") + ` and comment_id is not null
	union select 'message', message_id::text from going_request_posts
	where request_id = ` + store.CanonicalUUID("$1::text") + ` and message_id is not null`

// RunSourcesSeen reports whether who can still read every item the short answer run id used, by
// each item's read route's own test (access.SeesItems) for who as access.Resolve resolves them. A
// run that used no item is seen. The answer's text can quote or name any of them, and its
// citations name them, so a reader who cannot read one reads none of the answer. A caller reads
// the frames it answers and this check from one snapshot, such as one read-only transaction at
// REPEATABLE READ: a running answer can commit a citation between two reads, and a check made
// before it did not see that citation.
func RunSourcesSeen(ctx context.Context, q store.Queryer, id string, who model.Actor) (bool, error) {
	rows, err := q.Query(ctx, runSources, id, contracts.GoingEventItem)
	if err != nil {
		return false, err
	}
	type source struct{ kind, id *string }
	sources, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (source, error) {
		var item source
		err := row.Scan(&item.kind, &item.id)
		return item, err
	})
	if err != nil || len(sources) == 0 {
		return err == nil, err
	}
	items := make([]access.Item, 0, len(sources))
	for _, item := range sources {
		if item.kind == nil || item.id == nil {
			return false, nil
		}
		items = append(items, access.Item{Kind: *item.kind, ID: *item.id})
	}
	viewer, err := access.Resolve(ctx, q, who)
	if err != nil {
		return false, err
	}
	return access.SeesItems(ctx, q, viewer, items)
}

var betweenInteractionReads func()

type snapshotBeginner interface {
	BeginTx(ctx context.Context, options pgx.TxOptions) (pgx.Tx, error)
}

func interactionFrames(ctx context.Context, q store.Queryer, who model.Actor, id string) ([]model.GraphFrame, error) {
	if pool, ok := q.(snapshotBeginner); ok {
		tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
		if err != nil {
			return nil, fmt.Errorf("open the read of interaction %s: %w", id, err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		q = tx
	}
	var frames, withdrawal *string
	var gone bool
	err := q.QueryRow(ctx, `
		select (`+interactionFramesOf+`)::text, (`+interactionWithdrawal+`)::text, `+graphstore.RunRowGoneSQL("run.id")+`
		from graph_nodes held
		cross join lateral (select `+store.CanonicalUUID("held.id")+` as id) run
		where held.kind = $1 and held.id = $2 and held.state <> $3
			and held.attributes->>'`+graphstore.AttributeSource+`' is distinct from '`+graphstore.InteractionSourceAgentRun+`'
			and `+VisibleKindRow(graphstore.KindInteraction, "held", "$4"),
		graphstore.KindInteraction, id, graphstore.StateGone, VisibilityArg(who), graphstore.AttributeFrame,
		graphstore.RunWithdrawal.Name, graphstore.RunWithdrawalData).Scan(&frames, &withdrawal, &gone)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read the frames of interaction %s: %w", id, err)
	}
	if gone {
		return nil, nil
	}
	if betweenInteractionReads != nil {
		betweenInteractionReads()
	}
	seen, err := RunSourcesSeen(ctx, q, id, who)
	if err != nil {
		return nil, fmt.Errorf("check the sources of interaction %s: %w", id, err)
	}
	if !seen {
		frames = withdrawal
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
