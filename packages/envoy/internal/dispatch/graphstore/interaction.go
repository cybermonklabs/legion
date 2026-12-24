package graphstore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	AttributeEndsAt = "ends_at"
	AttributeFrame  = "frame"
	AttributeSource = "source"
)

const SourceGoingRequests = "going_requests"

const InteractionSourceAgentRun = "going_runs"

const AttributeConversation = "conversation"

var RowlessRunSQL = `n.kind = '` + KindInteraction + `' and n.state <> '` + StateGone + `'
		  and n.attributes->>'` + AttributeSource + `' = '` + SourceGoingRequests + `'
		  and ` + RunRowGoneSQL(store.CanonicalUUID("n.id"))

func RunRowGoneSQL(run string) string {
	return `not exists (select 1 from going_requests r where r.id = ` + run + `)`
}

type Interaction struct {
	ID      string
	Author  model.Actor
	Project string
	Words   string
	At      time.Time
	EndsAt  time.Time
}

func InteractionFacts(run Interaction) ([]Node, []Tuple) {
	return interactionFacts(run.ID, run.Author, run.Project, run.At, InteractionAttributes{
		Words: run.Words, EndsAt: run.EndsAt.UTC().Format(time.RFC3339Nano), Source: SourceGoingRequests,
	})
}

type AgentInteraction struct {
	ID           string
	Author       model.Actor
	Project      string
	Conversation string
	At           time.Time
}

func AgentInteractionFacts(run AgentInteraction) ([]Node, []Tuple) {
	return interactionFacts(run.ID, run.Author, run.Project, run.At, InteractionAttributes{
		Source: InteractionSourceAgentRun, Conversation: run.Conversation,
	})
}

func AgentRunAuthor(login string) model.Actor {
	return model.Actor{Kind: "user", ID: model.CanonicalLogin(login), Proven: true}
}

func AgentRunSweepWriter() model.Actor {
	return model.Actor{Kind: "system", ID: "going-sweep"}
}

func interactionFacts(id string, author model.Actor, project string, at time.Time, attributes InteractionAttributes) ([]Node, []Tuple) {
	authors, authored, _ := AuthorFacts(KindInteraction, id, author, at, NoEvent)
	node := Node{
		Kind: KindInteraction, ID: id, Supertag: KindInteraction,
		Visibility: VisibilityAuthor, State: StateLive, Project: project,
		Attributes: attributes, MadeAt: at, MadeBy: author, SourceEvent: NoEvent,
	}
	var tuples []Tuple
	if attributes.Source == InteractionSourceAgentRun {
		tuples = make([]Tuple, 0, 2+len(authored))
		tuples = append(tuples, valueTupleOf(node, AttributeSource, attributes.Source),
			valueTupleOf(node, AttributeConversation, attributes.Conversation))
	} else {
		tuples = make([]Tuple, 0, 3+len(authored))
		tuples = append(tuples, valueTupleOf(node, AttributeWords, attributes.Words),
			valueTupleOf(node, AttributeEndsAt, attributes.EndsAt), valueTupleOf(node, AttributeSource, attributes.Source))
	}
	return append([]Node{node}, authors...), append(tuples, authored...)
}

var FrameWriter = model.Actor{Kind: "system", ID: "going"}

const NodeRowLockSQL = `select 1 from graph_nodes where kind = $1 and id = $2 for no key update`

// LockInteraction takes the interaction node row of the run whose id is run (NodeRowLockSQL), and
// answers whether the store held that row to take. Frames and the sweep (api's lockGoingRun)
// and the backfill's passes over frames and runs whose rows are gone (graphcensus' writeRunFrames
// and writeGoneRun) try to take that row first. The backfill of a run that has no node
// (graphcensus' writeOwedRun) takes the going_requests row first instead (WriteRun). The wait
// lifts the session's default statement_timeout for that statement alone and keeps any bound the
// transaction set of its own (store.ExecLockWaitTag), since a writer of the run ahead holds the
// row through its whole transaction.
func LockInteraction(ctx context.Context, tx pgx.Tx, run string) (bool, error) {
	tag, err := store.ExecLockWaitTag(ctx, tx, NodeRowLockSQL, KindInteraction, run)
	if err != nil {
		return false, fmt.Errorf("lock the interaction node of run %s: %w", run, err)
	}
	return tag.RowsAffected() == 1, nil
}

func FrameValueSQL(sequence, name, data string) string {
	return `(jsonb_build_object('sequence', ` + sequence + `, 'name', ` + name + `, 'data', ` + data + `)::text)`
}

func FrameTuple(run, value string, at time.Time) Tuple {
	return Tuple{
		FromKind: KindInteraction, FromID: run, Kind: AttributeFrame, ToKind: KindValue, ToID: value,
		At: at, Who: FrameWriter, SourceEvent: NoEvent, Asserted: true,
	}
}

func QueueFrameTuple(batch *pgx.Batch, tuple Tuple) error {
	if tuple.FromKind != KindInteraction || tuple.Kind != AttributeFrame || tuple.ToKind != KindValue || tuple.Changes {
		return fmt.Errorf("the %s tuple out of %s %s is no frame value of a run, which is all a queued append takes: append it through Write",
			tuple.Kind, tuple.FromKind, tuple.FromID)
	}
	args, err := tupleParams([]Tuple{tuple})
	if err != nil {
		return err
	}
	batch.Queue(tupleInsert(1, "")+valueRepeatKey, args...)
	return nil
}

const FrameHeldSQL = `exists (
		select 1 from graph_tuples t
		where t.from_kind = '` + KindInteraction + `' and t.from_id = e.request_id::text
		  and t.kind = '` + AttributeFrame + `' and t.to_kind = '` + KindValue + `' and t.asserted
		  and (t.to_id::jsonb->>'sequence')::integer = e.sequence)`

var terminalFrameNames = []string{contracts.GoingEventEnd, contracts.GoingEventError}

var TerminalFrameNamesSQL = store.QuoteLiterals(terminalFrameNames)

func RunEndingSQL(run string) string {
	return `(select e.sequence from going_events e where e.request_id = ` + run + ` and e.name in (` + TerminalFrameNamesSQL + `))`
}

func RunNextSequenceSQL(run string) string {
	return `coalesce((select max(e.sequence) from going_events e where e.request_id = ` + run + `), 0) + 1`
}

func RunWithdrawnSQL(run string) string {
	return `exists (
	         select 1
	         from going_request_posts p
	         left join comments c on c.id = p.comment_id and c.deleted_at is null
	         left join messages m on m.id = p.message_id and m.deleted_at is null
	         where p.request_id = ` + run + ` and c.id is null and m.id is null
	       )`
}

var RunWithdrawal = going.Fault(contracts.GoingErrorAnswerWithdrawn)

var RunWithdrawalData = func() []byte {
	data, err := json.Marshal(RunWithdrawal.Data)
	if err != nil {
		panic(fmt.Sprintf("encode the payload of the withdrawal frame: %v", err))
	}
	return data
}()

type RunWritten struct {
	Held          bool
	Nodes, Tuples int64
}

func WriteRun(ctx context.Context, tx pgx.Tx, id string) (RunWritten, error) {
	var run Interaction
	var author []byte
	err := tx.QueryRow(ctx, `
		select id::text, author, project, words, created_at, ends_at
		from going_requests
		where id = $1::uuid
		for no key update
	`, id).Scan(&run.ID, &author, &run.Project, &run.Words, &run.At, &run.EndsAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return RunWritten{}, nil
	}
	if err != nil {
		return RunWritten{}, fmt.Errorf("read run %s: %w", id, err)
	}
	_, stored, err := ReadNode[InteractionAttributes](ctx, tx, KindInteraction, run.ID)
	if err != nil {
		return RunWritten{}, err
	}
	if stored {
		return RunWritten{Held: true}, nil
	}
	if err := json.Unmarshal(author, &run.Author); err != nil {
		return RunWritten{}, fmt.Errorf("decode the author of run %s: %w", run.ID, err)
	}
	nodes, tuples := InteractionFacts(run)
	frames, err := ReadRunFrames(ctx, tx, run.ID, false)
	if err != nil {
		return RunWritten{}, err
	}
	if err := Write(ctx, tx, nodes, append(tuples, frames...)); err != nil {
		return RunWritten{}, fmt.Errorf("write the interaction node of run %s: %w", run.ID, err)
	}
	written := RunWritten{Held: true, Nodes: int64(len(nodes)), Tuples: int64(len(tuples) + len(frames))}
	for _, node := range nodes {
		written.Tuples += 2
		if node.Project != "" {
			written.Tuples++
		}
	}
	return written, nil
}

func ReadRunFrames(ctx context.Context, tx pgx.Tx, run string, owedOnly bool) ([]Tuple, error) {
	owed, problem := "", "read the frames of run %s: %w"
	if owedOnly {
		owed, problem = ` and not `+FrameHeldSQL, "read the frames of run %s the store holds no value of: %w"
	}
	rows, err := tx.Query(ctx, `
		select `+FrameValueSQL("e.sequence", "e.name", "e.data")+`, e.created_at
		from going_events e
		where e.request_id = $1::uuid`+owed+`
		order by e.sequence
	`, run)
	if err != nil {
		return nil, fmt.Errorf(problem, run, err)
	}
	frames, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (Tuple, error) {
		var value string
		var at time.Time
		if err := row.Scan(&value, &at); err != nil {
			return Tuple{}, err
		}
		return FrameTuple(run, value, at), nil
	})
	if err != nil {
		return nil, fmt.Errorf(problem, run, err)
	}
	return frames, nil
}
