package graphstore

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// A run of the command bar (api/going/going.go) is an interaction node of this store
// (spec requirement r-interaction), addressed `dispatch://interaction/<uuid>` by the
// run's own uuid. Its `going_requests` row repeats only the author and the project of the node, which
// the row's protection needs. Each frame of its stream is a frame value of the node, and has no row.
// The server of the release before also writes the other columns, and a `going_events` row per frame.
// These are the facts of one run in the shape in which the going POST's record states them.

// The attributes of an interaction beside its words (AttributeWords), as the tuple that states
// each value spells it and as migrations 20261123174710 and 20261122230406 declare them on the
// interaction type: the moment the run is over, each frame of its stream, and the table that
// projects the node. Its project is the base attribute project, which no attribute node declares.
const (
	AttributeEndsAt = "ends_at"
	AttributeFrame  = "frame"
	AttributeSource = "source"
)

// SourceGoingRequests identifies a short answer, whose one-hour sweep leaves other sources alone.
const SourceGoingRequests = "going_requests"

// InteractionSourceAgentRun identifies a command-bar run, with one node per going_runs row.
const InteractionSourceAgentRun = "going_runs"

// AttributeConversation holds the first run's ID, or this run's ID when it starts a conversation.
const AttributeConversation = "conversation"

// RowlessRunSQL is true of the graph_nodes row n that is an interaction node of the source
// going_requests (SourceGoingRequests), not gone, whose run's going_requests row is no longer
// there (RunRowGoneSQL): a run whose rows a process of the release before deleted an hour old,
// during a roll or after a rollback, which leaves the node live. The backfill reads every one
// (graphcensus' backfillGoneRuns) and states the node gone, as the sweep does with each live node
// an hour old (api's goRunsPastTheHour). The kind, the state and the
// source are the literals graph_nodes_interaction_live is partial on (migration 20261122230407),
// so a read bound by it can read that index. Every writer of an interaction keys it by its run's
// uuid as Postgres writes it, and an id of any other shape is read as a run with no row rather
// than cast (store.CanonicalUUID), so no node can fail the read.
var RowlessRunSQL = `n.kind = '` + KindInteraction + `' and n.state <> '` + StateGone + `'
		  and n.attributes->>'` + AttributeSource + `' = '` + SourceGoingRequests + `'
		  and ` + RunRowGoneSQL(store.CanonicalUUID("n.id"))

// RunRowGoneSQL is true of the run whose uuid is the SQL expression run once its going_requests
// row is no longer there. The sweep removes that row an hour after the run was asked, in the
// transaction that states its node gone (api's goRunGone). A process of the release before
// removes it too, and leaves the node live. The run's going_request_posts and going_events rows
// go with the row. It is the one test of a run with no row. RowlessRunSQL reads it of a node, and
// the graph read of the run's own address reads it to answer no frame of such a run (refs'
// interactionFrames). Where run is null, no row answers it, and the test is true.
func RunRowGoneSQL(run string) string {
	return `not exists (select 1 from going_requests r where r.id = ` + run + `)`
}

// Interaction is one run of the command bar as the store holds it: ID, the run's own uuid in the
// lowercase form Postgres writes it; Author, the whole credential the POST proved, recorded
// (model.Actor.Recorded), which is the node's made_by and which going_requests.author projects;
// the project the run was asked under, the empty string for every project, which states no
// project; the words of the question; At, when it was asked; and EndsAt, when its window closes.
type Interaction struct {
	ID      string
	Author  model.Actor
	Project string
	Words   string
	At      time.Time
	EndsAt  time.Time
}

// InteractionFacts is what the store holds of one run: its interaction node, then the author's
// own nodes, and its tuples. The node is live and reserved for its author whoever that is, since
// a run is read by the credential that asked it and by nobody else, and a run whose author names
// no credential (NamesCredential) - the shared bearer's empty author - is read by nobody, as the
// stream reads it (api's GoingRunIsTheCallers). It carries its words, the moment it ends and its
// source, SourceGoingRequests, each also stated as a value tuple, and the run's project where it
// names one. Where AuthorOf names somebody of the author, the run also states its authored_by
// tuple, with that author's own person or session node and the aliases the server proved of them
// (AuthorFacts).
//
// ends_at is written in UTC as RFC 3339 with its fraction of a second, a timestamp attribute's
// text, so the node's attribute and its value tuple read the same instant the run's row holds.
// Every fact is made by the author, at the moment the run was asked, and caused by no event: a
// run appends none.
func InteractionFacts(run Interaction) ([]Node, []Tuple) {
	return interactionFacts(run.ID, run.Author, run.Project, run.At, InteractionAttributes{
		Words: run.Words, EndsAt: run.EndsAt.UTC().Format(time.RFC3339Nano), Source: SourceGoingRequests,
	})
}

// AgentInteraction is the graph projection of a going_runs row. It carries neither the request
// text nor the streamed frames.
type AgentInteraction struct {
	ID           string
	Author       model.Actor
	Project      string
	Conversation string
	At           time.Time
}

// AgentInteractionFacts records a private run node, its author, and the source and conversation
// value tuples. It uses the creation time of the run and no source event.
func AgentInteractionFacts(run AgentInteraction) ([]Node, []Tuple) {
	return interactionFacts(run.ID, run.Author, run.Project, run.At, InteractionAttributes{
		Source: InteractionSourceAgentRun, Conversation: run.Conversation,
	})
}

// AgentRunAuthor returns the person the run row names, independent of the original credential.
func AgentRunAuthor(login string) model.Actor {
	return model.Actor{Kind: "user", ID: model.CanonicalLogin(login), Proven: true}
}

// AgentRunSweepWriter identifies the system actor that expires a command-bar run.
func AgentRunSweepWriter() model.Actor {
	return model.Actor{Kind: "system", ID: "going-sweep"}
}

func interactionFacts(id string, author model.Actor, project string, at time.Time, attributes InteractionAttributes) ([]Node, []Tuple) {
	authors, authored, _ := AuthorFacts(KindInteraction, id, author, at, NoEvent)
	node := Node{
		Type: TypeInteraction, ID: id,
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

// FrameWriter is who every frame value tuple is stated by: the server answering the run - the
// answer, a reader that ends the run at its deadline, or the sweep - which acts for no person, as
// the command that adds a lens kind does (lensKindWriter). The run's author asked the question;
// no frame is their writing.
var FrameWriter = model.Actor{Kind: "system", ID: "going"}

// NodeRowLockSQL takes one node's graph_nodes row `for no key update`, $1 its kind and $2 its id:
// the lock a writer takes of the one node whose own facts it reads and then appends to, so two
// such writes of one node queue at its row and the second reads what the first appended. The
// frame path, the sweep and the backfill's pass over runs whose rows are gone take the
// interaction row first (LockInteraction). Retarget takes the row of the node
// whose pointer it moves.
const NodeRowLockSQL = `select 1 from graph_nodes where kind = $1 and id = $2 for no key update`

// TryNodeRowLockSQL is NodeRowLockSQL that answers no row where another transaction holds it.
const TryNodeRowLockSQL = NodeRowLockSQL + ` skip locked`

// LockInteraction takes the interaction node row of the run whose id is run (NodeRowLockSQL), and
// answers whether the store held that row to take. Frames and the sweep (api's lockGoingRun)
// and the backfill's pass over runs whose rows are gone (graphcensus' writeGoneRun) take that
// row first. The wait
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

// FrameValueSQL is the value of one frame tuple as SQL over the frame's sequence, name and data,
// each an SQL expression: the JSON object {"sequence": <integer>, "name": <text>, "data": <the
// frame's payload>}, written as Postgres writes jsonb as text, so its keys stand in jsonb's own
// order ("data", "name", "sequence") and its spacing is jsonb's. A frame's value is computed in
// SQL rather than in Go because the frame path reads the sequence it takes in the same statement.
// The text is the
// value tuple's far end, which no repeat key or read index bounds; a reader orders a run's frames
// by `(to_id::jsonb ->> 'sequence')::integer`.
func FrameValueSQL(sequence, name, data string) string {
	return `(jsonb_build_object('sequence', ` + sequence + `, 'name', ` + name + `, 'data', ` + data + `)::text)`
}

// FrameTuple is one frame of the run whose id is run, stated as a value tuple of its interaction
// node: value is the frame's text (FrameValueSQL), and at the moment the frame is written. It is
// stated by FrameWriter and caused by no event.
func FrameTuple(run, value string, at time.Time) Tuple {
	return Tuple{
		FromKind: KindInteraction, FromID: run, Attribute: AttributeFrame, ToKind: KindValue, ToID: value,
		At: at, Who: FrameWriter, SourceEvent: NoEvent, Asserted: true,
	}
}

// QueueFrameTuple queues on batch the append Write makes of tuple, one frame value of a run
// (FrameTuple): one insert of a value tuple under its repeat key (queueAppend). It is Write for
// that one tuple, for the frame path (api's appendGoingEvent), which sends nothing beside it: a
// frame value is no base attribute a value is refused for, no
// pointer a type rule holds and no change of its node (Tuple.Changes), so Write reads nothing and
// appends nothing else for it, whatever run its write phase is made for. Any other tuple is
// refused and nothing is queued: it goes through Write, which holds it to whatever applies.
func QueueFrameTuple(batch *pgx.Batch, tuple Tuple) error {
	if tuple.FromKind != KindInteraction || tuple.Name() != AttributeFrame || tuple.ToKind != KindValue || tuple.Changes {
		return fmt.Errorf("the %s tuple out of %s %s is no frame value of a run, which is all a queued append takes: append it through Write",
			tuple.Name(), tuple.FromKind, tuple.FromID)
	}
	args, err := tupleParams([]Tuple{tuple})
	if err != nil {
		return err
	}
	batch.Queue(tupleInsert(1, "")+repeatKey, args...)
	return nil
}

// RunFactsSQL is the row of going_request_facts of the run whose uuid is the SQL expression run, and no
// row for a run that is gone. The offset keeps the test of the state out of the read of the node, which
// then has the node's primary key alone. Inside the read that test also admits the index
// graph_nodes_interaction_live, which finds one run by reading every run that is not gone, and which the
// planner takes as the cheaper one where the statistics are from a time with few such runs.
func RunFactsSQL(run string) string {
	return `(select * from (select * from going_request_nodes where id = (` + run + `)::text offset 0) node where state <> '` + StateGone + `')`
}

// LiveRunsSQL reads id, created_at and ends_at of the live short answers whose graph_nodes row node meets the SQL condition
// where, which an order by can follow. The read names no kind and tests it outside, so that only
// graph_nodes_short_answer_live fits. With the kind in it, the planner can take graph_nodes_pkey and read every interaction.
func LiveRunsSQL(where string) string {
	return `(select id, made_at as created_at, (attributes ->> '` + AttributeEndsAt + `')::timestamptz as ends_at
		from (select node.kind, node.id, node.made_at, node.attributes from graph_nodes node
			where node.attributes ->> '` + AttributeSource + `' = '` + SourceGoingRequests + `' and node.state <> '` + StateGone + `' and ` + where + ` offset 0) node
		where kind = '` + KindInteraction + `')`
}

// CardPersonSQL is the person of a short answer's writer, the jsonb SQL expression madeBy, as the view going_request_nodes
// gives it in card_person. The index graph_nodes_short_answer_live holds this expression.
func CardPersonSQL(madeBy string) string {
	return `coalesce(lower(btrim(case when ` + madeBy + ` ->> 'kind' = 'user' then ` + madeBy + ` ->> 'id' else ` + madeBy + ` ->> 'owner' end,
		E' \t\n\x0b\f\r\u0085\u00a0\u1680\u2000\u2001\u2002\u2003\u2004\u2005\u2006\u2007\u2008\u2009\u200a\u2028\u2029\u202f\u205f\u3000') collate "C"),
		coalesce(` + madeBy + ` ->> 'kind', '') || ':' || coalesce(` + madeBy + ` ->> 'id', ''))`
}

// TerminalFrameNamesSQL is the SQL list of the two frame names that end a run's stream
// (going.Event.Terminal). The stream (api/going/going.go) and the graph read of a run's own address
// (refs' interactionFrames) read the run's ending by it.
var TerminalFrameNamesSQL = store.QuoteLiterals([]string{contracts.GoingEventEnd, contracts.GoingEventError})

// LastPartSQL reads columns of the newest part of the run whose uuid is the SQL expression run, and
// no row for a run that has stored none. No constraint of the graph keeps a run's parts apart, so a
// writer holds the run's node (LockInteraction) while it reads this and appends: then no two parts
// share a number, and the newest one is the only one that can end the run.
func LastPartSQL(columns, run string) string {
	return `select ` + columns + ` from going_request_parts part where part.request_id = (` + run + `)::text order by part.seq desc limit 1`
}

// RunEndingSQL is the sequence of the one terminal frame the run whose uuid is the SQL expression
// run has stored, null while it has stored none: the run's newest part, since nothing follows an
// ending (LastPartSQL). The stream reads it as the run's state (api's goingRunStateOf), and the
// graph read of a withdrawn run answers the withdrawal at it, as the stream writes it there (refs'
// interactionFrames, api's goingWithdrawal).
func RunEndingSQL(run string) string {
	return `(select last.sequence from (` + LastPartSQL("part.sequence, part.name", run) + `) last where last.name in (` + TerminalFrameNamesSQL + `))`
}

// RunNextSequenceSQL is the sequence the next frame of the run whose uuid is the SQL expression run
// takes: one past its newest (LastPartSQL), and 1 for a run that has stored none. The frame path
// reads it once it holds the run's node (api's goingNextFrame), so it is the sequence the run's
// ending takes where nothing is stored before it (api's endGoingRun); the graph read of a run
// withdrawn with no ending stored answers the withdrawal at it, and writes nothing (refs'
// interactionFrames).
func RunNextSequenceSQL(run string) string {
	return `coalesce((` + LastPartSQL("part.sequence", run) + `), 0) + 1`
}

// RunWithdrawnSQL is true of the run whose uuid is the SQL expression run once a post whose text it
// gave its model no longer stands: a going_request_posts row of the run (api's RecordGoingSources)
// whose comment no comments row answers with deleted_at unset, which is a deleted post and a post
// whose row is gone alike. A moved post is read through its comment alone: the bridge names it on
// a comment_id row beside the message_id row a build before this one wrote, and carries its
// delete to the comment. It is the one test of a withdrawn run (api's goingWithdrawal): the stream
// reads it on every poll (api's goingRunStateOf) and again with the run's sources (refs'
// ShortCardSourcesReadable), and the graph read of the run's own address reads it to answer what the stream answers (refs' interactionFrames). It reads no verdict of a
// run whose going_requests row is gone (RunRowGoneSQL): the run's going_request_posts rows went
// with the row. The graph read answers no frame of such a run, and reads this only of a run whose
// row is there.
func RunWithdrawnSQL(run string) string {
	return `exists (
	         select 1
	         from going_request_posts p
	         left join comments c on c.id = p.comment_id and c.deleted_at is null
	         where p.request_id = ` + run + ` and p.comment_id is not null and c.id is null
	       )`
}

// RunWithdrawal is the one frame a reader of a withdrawn run (RunWithdrawnSQL) is written, and all
// it is written from then on: an error frame carrying contracts.GoingErrorAnswerWithdrawn, at the
// sequence of the run's ending. The stream writes it, and stores it as the run's ending where the
// run has stored none (api's goingWithdrawal); the graph read of the run's own address answers it
// in place of every frame the run stored (refs' interactionFrames). Both read this one value, so
// the two views of a withdrawn run answer one frame.
var RunWithdrawal = going.Fault(contracts.GoingErrorAnswerWithdrawn)

// RunWithdrawalData is RunWithdrawal's payload as the frame path encodes every frame's for
// FrameValueSQL (api's appendGoingEvent): the JSON json.Marshal writes of it, encoded once, since
// going.ErrorData is one string, which json.Marshal cannot fail on. The graph read of a withdrawn
// run writes the frame's value from it (refs' interactionFrames), so the text it answers is the
// text the frame path writes of the withdrawal where the stream stores it as the run's ending.
var RunWithdrawalData = func() []byte {
	data, err := json.Marshal(RunWithdrawal.Data)
	if err != nil {
		panic(fmt.Sprintf("encode the payload of the withdrawal frame: %v", err))
	}
	return data
}()
