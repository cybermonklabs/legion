package refs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

var _ = declareNodeKind(graphstore.KindInteraction, credentialAuthoredKind(loadInteractionNodes).withAccess(storeSourceReadable(graphstore.KindInteraction)))

// loadInteractionNodes resolves interaction nodes: each one run of the command bar
// (spec requirement r-interaction), addressed `dispatch://interaction/<uuid>` by the
// run's own uuid and written by the going POST (api's recordGoingRequest). A run stands under no
// issue and on no node, so it answers no IssueKey and no Parent, and a route of
// `/issues/{key}/nodes/{id}/…` finds none under any issue; its Project is the project it was asked
// under, none for a run asked of every project. Its text is the words of the question, which its
// row carries (graphstore.AttributeWords), so an edge at it shows the head of what was asked, cut
// at excerptRunes as every edge's excerpt is, and a read of the run's own address answers every
// word of them as the node's Text (Node, resolvedNode's wholeText), through the same predicate.
//
// The words of a question are visible to the credential that asked it, where every personal token of
// a person counts as one: a second token that sees the question's project reads them. The answer to
// the question is held closer (interactionFrames). The node of a command-bar run holds none of the
// run's words, and is visible to credentials that prove the run's own person and hold the person
// scope. Both also ask for the node's project, or, where it has none, for the rule of an unplaced
// question (access.StoreNodeClause). Who reads the run itself is goingrun's to say (visibleRun). A
// gone node is absent.
//
// The loader reads no frame of a run: an edge whose far end is a run - the authored_by of every
// run a person asked, the changed_by_run of every node a run changed - carries the run's excerpt
// and no frames, since a run holds as many frames as its answer wrote and a read of edges has no
// paging. Only a read of the run's own address answers them (Node, interactionFrames). A run is
// readable for one hour; then the sweep states its node gone (api's sweepGoingRequests), and every
// read here answers it as absent.
func loadInteractionNodes(read *nodeRead, _ string, _ bool, ids []string, nodes map[[2]string]resolvedNode) error {
	args := []any{graphstore.KindInteraction, ids, graphstore.StateGone, VisibilityArg(read.who)}
	readable, err := heldAccess(&args, read.who, graphstore.KindInteraction, "held.id", false)
	if err != nil {
		return err
	}
	load := read.queue(graphstore.KindInteraction, `
		select id, made_by, made_at, state, visibility, project_key, coalesce(attributes->>'`+graphstore.AttributeWords+`', '')
		from graph_nodes held
		where kind = $1 and id = any($2) and state <> $3 and `+VisibleKindRow(graphstore.KindInteraction, "held", "$4")+readable, args, func(row pgx.CollectableRow) error {
		node := model.GraphNode{Kind: graphstore.KindInteraction}
		var madeBy []byte
		var madeAt time.Time
		var project *string
		var words string
		if err := row.Scan(&node.ID, &madeBy, &madeAt, &node.State, &node.Visibility, &project, &words); err != nil {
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
		return nil
	})
	load.identity = rowIs(graphstore.KindInteraction, `node_id, _, _, _, _, node_project`)
	return nil
}

// interactionWithdrawalSequence is the sequence the stream writes the withdrawal of the run whose
// uuid is run.id at (api's goingWithdrawal): its stored ending's (graphstore.RunEndingSQL), or,
// where it has stored none, the one its ending takes when the stream stores it
// (graphstore.RunNextSequenceSQL, through api's endGoingRun).
var interactionWithdrawalSequence = `coalesce(` + graphstore.RunEndingSQL("run.id") + `, ` + graphstore.RunNextSequenceSQL("run.id") + `)`

var (
	interactionFramesOf     = sync.OnceValue(func() string { return interactionFramesFor(nil) })
	heldInteractionFramesOf = sync.OnceValue(func() string { return interactionFramesFor(func() string { return "$8" }) })
)

func interactionFramesFor(viewer func() string) string {
	return `case when ` + graphstore.RunRowGoneSQL("run.id") + ` then null
		when ` + graphstore.RunWithdrawnSQL("run.id") + ` or not (` + shortCardSourcesReadable("run.id", viewer) + `)
		then jsonb_build_array(` + graphstore.FrameValueSQL(interactionWithdrawalSequence, "$6::text", "$7::jsonb") + `::jsonb)
		else (select jsonb_agg(frame.to_id::jsonb order by (frame.to_id::jsonb ->> 'sequence')::integer, frame.seq)
		      from graph_tuples frame
		      where frame.from_kind = held.kind and frame.from_id = held.id and frame.kind = $5
		        and frame.to_kind = '` + graphstore.KindValue + `' and frame.asserted)
		end`
}

// interactionFrames is the frames of the run whose uuid is id, for who, which a read of the run's
// own address answers as the node's Frames (Node): its `frame` value tuples
// (graphstore.FrameTuple), in the order of their sequence, each value the text
// graphstore.FrameValueSQL wrote, decoded with its numbers kept as written. They are read through
// the run's own predicate over its row, as the loader reads the run, so a reader the run is not
// answered to reads none of them. The stream reads the same frames from going_events, their
// projection (`GET /api/v2/going-requests/{id}/stream`, under the same whole-credential test). Once
// a project is private, a personal token reads them only of a run that it asked itself: the
// credential test takes every personal token of a person for one.
//
// A run's saved answer can quote an input without citing it. A deleted post or a source
// the current viewer cannot read therefore withdraws every frame, using the stream's
// stored ending sequence or its next sequence without writing a new frame.
// Source access, deletion, ending and frame payload are read in one statement snapshot.
//
// A run whose going_requests row is gone answers no frame (graphstore.RunRowGoneSQL). A process of
// the release before removes that row an hour after the run was asked, and leaves the node live.
// Its stream answers 404 GOING_REQUEST_NOT_FOUND for it. Its going_request_posts rows went with the
// row, so no verdict on its posts can be read (graphstore.RunWithdrawnSQL). None of the frames it
// stored, which may quote a deleted post, is answered. Its node stays live until this build's
// sweep reads it as rowless (api's goingRowlessRuns) and states it gone.
func interactionFrames(ctx context.Context, q store.Queryer, who model.Actor, id string) ([]model.GraphFrame, error) {
	argument, err := readerAccess(who)
	if err != nil {
		return nil, err
	}
	args := []any{graphstore.KindInteraction, id, graphstore.StateGone, VisibilityArg(who), graphstore.AttributeFrame,
		graphstore.RunWithdrawal.Name, graphstore.RunWithdrawalData}
	framesOf := interactionFramesOf()
	if argument != nil {
		args = append(args, argument)
		framesOf = heldInteractionFramesOf()
	}
	asked := ""
	if mark := access.TokenMark(who); mark != nil && who.Viewer.AnyPrivate {
		args = append(args, *mark)
		asked = ` and exists (select 1 from going_requests asked where asked.id = run.id and asked.asked_by = $` + strconv.Itoa(len(args)) + `)`
	}
	var frames *string
	err = q.QueryRow(ctx, `
		select (`+framesOf+`)::text
		from graph_nodes held
		cross join lateral (select `+store.CanonicalUUID("held.id")+` as id) run
		where held.kind = $1 and held.id = $2 and held.state <> $3
			and held.attributes->>'`+graphstore.AttributeSource+`' is distinct from '`+graphstore.InteractionSourceAgentRun+`'
			and `+VisibleKindRow(graphstore.KindInteraction, "held", "$4")+asked, args...).Scan(&frames)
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
