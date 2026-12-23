package graphstore

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func queueRefusal(b *store.WriteBatch, err error) {
	b.QueueBuilt("", `select 1`, func() ([]any, error) { return nil, err })
}

// LatestEvent is the cause of a write whose event its write phase appends right before the
// write's own statements: no Go code reads that event's id before the batch is sent, so the
// statements name it as the events id sequence left it (store.LatestEventID), and nothing between
// the event's insert and them may append another event. A node or a tuple given it as its
// SourceEvent, or as its LegacySourceSeq, is written with that id.
const LatestEvent int64 = -1

func causeOf(column string) string {
	return `(case when ` + column + ` = ` + strconv.FormatInt(LatestEvent, 10) + ` then ` + store.LatestEventID + ` else ` + column + ` end)`
}

// Write writes every node and appends every tuple inside the caller's transaction, at once: its
// statements as one batch of their own (QueueWrite), built for ctx, so a write on a context that
// carries a run of the command bar (store.WithRun) is made for that run. It is for a writer with
// no write phase to queue them on: a backfill, a seed, a delivery's settle, a request's write of
// the reasoning nodes.
func Write(ctx context.Context, tx pgx.Tx, nodes []Node, tuples []Tuple) error {
	return store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
		QueueWrite(b, nodes, tuples)
		return nil
	})
}

// WriteState writes each of roots again at state, dated at and signed by who, in one Write in the
// caller's transaction, and answers the nodes it wrote. A write into gone takes everything beneath
// each root with it: where state is StateGone, each root is followed by every node that stands
// beneath it and is not gone yet (withBeneath), at every depth and whatever its kind, whoever may
// see it, so no read by its own address answers a node under a gone one live with nothing to stand
// on (spec requirement r-proposed); at any other state it writes the roots alone. Each node is
// written as the store holds it but for its state, which the write moves (Restates false), keeping
// the cause the store holds of it (KeepsCause), marked changed, and at the sentinel (NoEvent), so
// the write moves the row's state and appends one state tuple at the sentinel, dated at and signed
// by who. It answers the nodes in the order it read them, each root followed by what stands
// beneath it, so the first is the first root as written. With no node to write it writes nothing
// and answers none.
func WriteState(ctx context.Context, tx pgx.Tx, roots []Node, state string, at time.Time, who model.Actor) ([]Node, error) {
	var nodes []Node
	if state == StateGone {
		var err error
		if nodes, err = withBeneath(ctx, tx, roots); err != nil {
			return nil, err
		}
	} else {
		nodes = slices.Clone(roots)
	}
	if len(nodes) == 0 {
		return nil, nil
	}
	for index := range nodes {
		each := &nodes[index]
		each.State, each.Restates, each.KeepsCause, each.Changed = state, false, true, true
		each.MadeAt, each.MadeBy, each.SourceEvent = at, who, NoEvent
	}
	if err := Write(ctx, tx, nodes, nil); err != nil {
		return nil, err
	}
	return nodes, nil
}

// QueueWrite queues the write of every node and the append of every tuple on b. It appends only:
// no statement here updates or deletes a tuple row, so the log a read walks is whatever every
// writer before it appended, in the order they appended it.
//
// Each node is written once per call: two rows of nodes carrying one (kind, id) are the caller's
// mistake, and Postgres names it rather than this picking a winner.
//
// The base attributes are stated here and not by each writer, so that a node written through any
// writer of this store carries them: the block index, the comment path, the backfill and the seed
// all reach the store through this call. queueNodes says which nodes they are stated for, and
// they are appended with the caller's own tuples.
//
// This is the whole of the write for a caller that has its cause in hand, or none at all: a
// backfill, a seed, a publisher, or a request whose event its write phase appends just before
// (LatestEvent). A caller whose event is appended after the node row - the comment path and the
// block index, whose projection rows carry a foreign key into graph_nodes and must therefore
// follow the node - holds the write for its event instead (PlanUncaused, QueueNodes,
// QueueCaused), so that the base attributes are appended under that event rather than under the
// sentinel.
//
// A write stating a node's state or visibility at a value that attribute does not take - on a
// node, or in a value tuple of tuples - is refused with an InvalidAttributeValueError, and a node
// reserved for its author whose kind takes no such node with a VisibilityNotAdmittedError
// (checkBaseValues), as it is queued, so it queues its refusal alone (queueRefusal) and stores
// nothing. That holds for a write with no node too.
//
// Every relation the write appends whose kind the pointer type rules hold (pointerRules) is held
// to its rule, and every part_of it places at a kind that takes a node reserved for its author to
// the visibility of both its ends (pointerCheck), between its node write and its append: in Go as
// the write is queued where the write itself holds all the rule asks, and otherwise in statements
// of its own that read what the rule asks once the nodes are written. Beside those reads, each
// lens a part_of of the write places records the artifacts.id of the row at the address of the
// document it places it on, or retracts the one it held where the write places it on no document
// (queueLensArtifactIDs).
//
// On a batch made for a run (store.WriteBatch's Run), the append also states one changed_by_run
// tuple from each node the write marks changed (Node.Changed, Tuple.Changes) to that run's
// interaction, dated, signed and caused as the node's write or the fact that marked it, unless the
// node already stands changed by that run (queueChangedByRun), read once the node rows are held.
//
// Its statements build their arguments when the write phase sends them (store.WriteBatch's
// QueueBuilt), so a node or a writer that cannot be encoded fails Send rather than this call,
// which therefore answers nothing, as a refusal of a rule fails Send too.
func QueueWrite(b *store.WriteBatch, nodes []Node, tuples []Tuple) {
	if err := checkBaseValues(nodes, tuples, nil); err != nil {
		queueRefusal(b, err)
		return
	}
	check, err := planPointerCheck(nodes, tuples, true)
	if err != nil {
		queueRefusal(b, err)
		return
	}
	mark := int64(0)
	if len(nodes) > 0 {
		mark = nextNodeMark()
	}
	queueNodes(b, nodes, mark, len(tuples), func(index int) Tuple { return tuples[index] })
	check.queue(b)
	queueLensArtifactIDs(b, tuples)
	queueAppend(b, appending{
		tuples: len(tuples), tuple: func(index int) Tuple { return tuples[index] }, nodes: nodes, mark: mark,
		run: b.Run(), changes: changedByRunMarks(b.Run(), nodes, nil, tuples),
	})
}

// Uncaused is a write of this store whose cause did not exist while its node write was queued,
// held by its writer until it does. Such a writer orders itself node row, projection row, event,
// tuples: the node first because the projection row's foreign key names it, the event after both
// because it records what the request did, and the tuples last because each one holds the event
// that caused it and no tuple may be updated to learn it afterwards. So its nodes go in at the
// sentinel, marked with what the node write did to each (nodeMarks), and QueueCaused, queued after
// the event in the same transaction, moves them onto it and appends every fact of the write under
// it.
//
// It is the one shape of that write for every writer it applies to: a comment's request (api's
// commentStoreWrite), a version's block index (refs.BlockIndexing), a follow of an ask
// (asks.Followed) and the node a write made for a run names changed (PlanChangedForRun). A writer
// with nothing to state holds the zero Uncaused, for which Caused writes nothing.
type Uncaused struct {
	Nodes    []Node
	Tuples   []UncausedTuple
	changes  []runChange
	mark     int64
	baseAt   int
	sentinel bool
	appended *int64
}

// Counting answers write with its append counting into appended the tuples it appends once
// QueueCaused runs: the caller's own and the base attributes its node write stated, each once, and
// none a repeat key drops. It is for a writer that reports what it stated, as the backfill's
// object pass does, so the count is the store's own and no caller derives which attributes moved.
func Counting(write Uncaused, appended *int64) Uncaused {
	write.appended = appended
	return write
}

// UncausedTuple is one fact an Uncaused write holds for its cause. LegacyFromCause marks a fact
// whose projection row takes the cause's own id as its source_seq in the same transaction.
// A late index instead supplies its publication event as LegacySourceSeq, separately from the
// version's cause. KeepsCause preserves Tuple.SourceEvent when reasserting an unpublished
// tuple at its original cause.
type UncausedTuple struct {
	Tuple
	LegacyFromCause bool
	KeepsCause      bool
}

// PlanUncaused is a write whose nodes are written before the event that causes it exists, held
// for that event, and planned before anything is queued: the nodes, at the sentinel, the writer's
// own facts, stated, and the mark its node write will leave on the rows it makes or moves
// (nodeMarks), from which the statement QueueCaused queues derives the base attributes that node
// write states, after the writer's own. It writes nothing: the writer queues the node write where
// it makes it (QueueNodes), before the projection row that names the node, and QueueCaused after
// its event, and it holds the write between the two, in its read phase if it has one, so both
// steps are known before the write phase runs. The base attributes are facts of that same write,
// so they go in with the caller's own under the same event, which is what keeps a block a version
// stated gone carrying the event that deleted it. stated is read for one more thing besides: a
// base attribute the caller states itself is not stated twice.
//
// It takes nodes as its own: it sets each one's cause to the sentinel where it stands rather than
// copying a version's worth of nodes, so the caller does not use the slice again.
func PlanUncaused(nodes []Node, stated []Tuple) Uncaused {
	write := Uncaused{baseAt: len(stated), sentinel: true}
	if len(nodes) > 0 {
		for index := range nodes {
			nodes[index].SourceEvent = NoEvent
		}
		write.Nodes = nodes
		write.mark = nextNodeMark()
	}
	if len(stated) > 0 {
		write.Tuples = make([]UncausedTuple, 0, len(stated))
	}
	for _, tuple := range stated {
		write.Tuples = append(write.Tuples, UncausedTuple{Tuple: tuple})
	}
	return write
}

// QueueNodes queues the node write of write (PlanUncaused) on b: every node now, at the sentinel,
// each it makes or moves left marked for the append QueueCaused queues. It appends nothing. The
// nodes, and the tuples read for a base attribute the writer states itself, are read when the
// write phase sends the statements, so the writer does not change them after this call, and a
// node that cannot be encoded fails Send rather than this call, which answers nothing
// (QueueWrite). A node or a held tuple at a state or a visibility that attribute does not take,
// and a node reserved for its author of a kind that takes none, are refused as the write is
// queued (checkBaseValues, checkHeldValues), which queues the refusal alone (queueRefusal).
func QueueNodes(b *store.WriteBatch, write Uncaused) {
	if err := checkBaseValues(write.Nodes, nil, nil); err != nil {
		queueRefusal(b, err)
		return
	}
	if err := checkHeldValues(write.Tuples); err != nil {
		queueRefusal(b, err)
		return
	}
	queueNodes(b, write.Nodes, write.mark, len(write.Tuples), func(index int) Tuple {
		return write.Tuples[index].Tuple
	})
}

func heldTuplesRead(held []UncausedTuple) bool {
	for index := range held {
		tuple := &held[index].Tuple
		if tuple.Changes || readInWritePhase(tuple.Kind, tuple.FromKind, tuple.ToKind, tuple.ToID) {
			return true
		}
	}
	return false
}

// Caused is QueueCaused run at once, as a batch of its own built for ctx, for a writer with no
// write phase. Its error is the batch's: a statement that fails, a tuple that cannot be encoded,
// or a refusal of a rule fails Send.
func Caused(ctx context.Context, tx pgx.Tx, write Uncaused, event int64) error {
	return store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
		QueueCaused(b, write, event)
		return nil
	})
}

// QueueCaused queues the append of what write stated under event, the event that caused it, and
// the move of the nodes it wrote onto that event: a node row is the projection of its tuples and
// may be written again, while a tuple may not be updated, which is why the tuples waited for this
// call rather than being stamped after it. event is NoEvent where no event recorded the write, and
// such a tuple carries the sentinel and no legacy_source_seq, as its row carries no source_seq
// either; it is LatestEvent for an event the write phase appended right before this.
//
// It is a function of this package and not a method of Uncaused, so every call of it outside the
// package is a call of the store's writer by its package's name, which the register of this
// store's writers finds and holds to its lock steps (the code-rule analyzer storewriters,
// internal/lint/storewriters).
//
// The nodes are not written again: the statement moves the event onto the rows already written,
// over their addresses, as it reads what the node write left on each. Writing them again would pay
// a second node write per node for one column, and the upsert's own guard would refuse it, since
// nothing else about the node moved.
//
// Each tuple is stated under event as the append binds it, unless KeepsCause preserves its own
// SourceEvent. It is read from write where it stands when the write phase sends the statements,
// rather than copied here: a version's block index holds a tuple a block.
// The writer does not change write after this call, and a tuple that cannot be
// encoded fails Send rather than this call, which answers nothing (QueueWrite).
//
// A held tuple that states a node's state or visibility at a value that attribute does not take
// is refused (checkHeldValues) as the write is queued, which queues the refusal alone
// (queueRefusal): a writer appends facts of its own to what PlanUncaused answered (refs'
// BlockIndexing does), and those reach the store through here alone. For the same reason a held
// relation whose kind the pointer type rules hold is held to its rule here, and a held part_of to
// the visibility of its ends (pointerCheck), every end of either read from the store, before the
// append. Those checks, and the run, read the held tuples each stated under event, which are
// copied for them only where the write holds a tuple one of them reads (heldTuplesRead): a
// relation the pointer type rules hold, asserted or retracted, such as a prevented_by or a
// constrained_by a version's block index retracts; a part_of at a kind that takes a node reserved
// for its author or out of a lens; or a fact marked as changing its node (Tuple.Changes), on a
// batch made for no run too. A write that holds none of them copies nothing.
//
// On a batch made for a run (store.WriteBatch's Run), it appends with them one changed_by_run
// tuple from each node the write marks changed (Node.Changed, Tuple.Changes) or names changed
// (PlanChangedForRun) to that run's interaction, under event as every fact of the write is, unless
// the node already stands changed by that run. The run is the batch's, not the write's: the node
// write appends nothing, so a writer whose nodes went in on another batch still names the run its
// cause is appended for.
func QueueCaused(b *store.WriteBatch, write Uncaused, event int64) {
	if err := checkHeldValues(write.Tuples); err != nil {
		queueRefusal(b, err)
		return
	}
	legacy := event
	stated := func(index int) Tuple {
		held := write.Tuples[index]
		tuple := held.Tuple
		if !held.KeepsCause {
			tuple.SourceEvent = event
		}
		if held.LegacyFromCause && tuple.LegacySourceSeq == nil && event != NoEvent {
			tuple.LegacySourceSeq = &legacy
		}
		return tuple
	}
	var tuples []Tuple
	if heldTuplesRead(write.Tuples) {
		tuples = make([]Tuple, len(write.Tuples))
		for index := range tuples {
			tuples[index] = stated(index)
		}
	}
	check, err := planPointerCheck(write.Nodes, tuples, false)
	if err != nil {
		queueRefusal(b, err)
		return
	}
	check.queue(b)
	queueLensArtifactIDs(b, tuples)
	changes := changedByRunMarks(b.Run(), write.Nodes, write.changes, tuples)
	for index := range changes {
		changes[index].SourceEvent = event
	}
	queueAppend(b, appending{
		tuples: len(write.Tuples), tuple: stated,
		nodes: write.Nodes, mark: write.mark, baseAt: write.baseAt,
		cause: &event, sentinel: write.sentinel, appended: write.appended,
		run: b.Run(), changes: changes,
	})
}

// The base attributes, as the kind of the tuple that states each spells it. graph_nodes carries a
// column for each, which is that attribute's projection, and nodeArm states the same four for a
// node the publisher's record makes. Every node carries visibility and state; a node a project
// owns carries project, and one no project owns but parties do carries parties (Node).
const (
	AttributeVisibility = "visibility"
	AttributeState      = "state"
	AttributeProject    = "project"
	AttributeParties    = "parties"
)

var baseAttributes = [...]string{AttributeVisibility, AttributeState, AttributeProject, AttributeParties}

// ErrProjectMoved is a write that names a project for a node the store already holds in another:
// a node's project is what every read of it is limited by, so it never moves once stated, and the
// write is refused rather than the node read under two projects' rules over its life. A write
// that names no project moves nothing and is not refused.
var ErrProjectMoved = errors.New("a node's project never moves")

// IsBaseAttribute is whether kind is the tuple kind of a base attribute (baseAttributes).
func IsBaseAttribute(kind string) bool { return slices.Contains(baseAttributes[:], kind) }

const (
	markVisibility = 1 << iota
	markState
	markProject
	markParties
)

var markMade = strconv.Itoa(markVisibility|markState) +
	` + case when project_key is not null then ` + strconv.Itoa(markProject) + ` else 0 end` +
	` + case when parties is not null then ` + strconv.Itoa(markParties) + ` else 0 end`

var nodeMarks atomic.Int64

func nextNodeMark() int64 {
	return nodeMarks.Add(1)%(1<<40) + 1
}

const markSpan = (markVisibility | markState | markProject | markParties) + 1

func markSQL(markParam, attributes string) string {
	return `-(` + markParam + `::bigint * ` + strconv.Itoa(markSpan) + ` + ` + attributes + `)`
}

func markedBy(row, markParam string) string {
	return `(` + row + `.source_event < 0 and (-` + row + `.source_event) / ` + strconv.Itoa(markSpan) + ` = ` + markParam + `::bigint)`
}

func markAttributes(row string) string {
	return `((-` + row + `.source_event) % ` + strconv.Itoa(markSpan) + `)::integer`
}

// BaseAttributeValues is the rows of a `values` list that states a node's base attributes, one
// row for each in mark order (nodeMarks): the attribute's mark bit, its ordinal and its tuple kind,
// read as attribute(bit, ordinal, kind, ...), and then, for each list of columns, the SQL that
// reads that attribute's value off the row, in baseAttributes' order. baseAttributes is that
// order, so an attribute's bit is 1 << its index (markVisibility, markState, markProject,
// markParties). It is the one spelling of that list for every statement that states a node's base
// attributes off its row: the move of a write that keeps a node's cause (queueNodes), the append's
// based (queueAppend) and graphstoretest's SeedAuthorOnly.
func BaseAttributeValues(columns ...[len(baseAttributes)]string) string {
	rows := make([]string, len(baseAttributes))
	for ordinal, attribute := range baseAttributes {
		row := `(` + strconv.Itoa(1<<ordinal) + `, ` + strconv.Itoa(ordinal) + `, '` + attribute + `'`
		for _, values := range columns {
			row += `, ` + values[ordinal]
		}
		rows[ordinal] = row + `)`
	}
	return strings.Join(rows, `,
			`)
}

func queueNodes(b *store.WriteBatch, nodes []Node, mark int64, stated int, tuple func(index int) Tuple) {
	if len(nodes) == 0 {
		return
	}
	queueSupertagCheck(b, nodes)
	keepsCause := slices.ContainsFunc(nodes, func(node Node) bool { return node.KeepsCause })
	var shared, projectArgs, scopeArgs, provenance []any
	markParam := "$" + strconv.Itoa(len(nodeArrayTypes)+1)
	b.QueueBuilt("write graph nodes", `
		insert into graph_nodes (`+nodeColumns+`)
		select kind, id, supertag, visibility, state, attributes, made_at, made_by, `+markSQL(markParam, markMade)+`,
		       project_key, string_to_array(parties, ' ')
		from unnest(`+nodeArrays(1)+`) as node(`+nodeColumns+`)
		order by kind, id
		on conflict (kind, id) do update set source_event = graph_nodes.source_event
		where false
	`, func() ([]any, error) {
		args, err := nodeParams(nodes)
		if err != nil {
			return nil, err
		}
		shared = args[:6:6]
		projectArgs = []any{args[0], args[1], args[9]}
		scopeArgs = []any{args[9], args[10]}
		if keepsCause {
			provenance = args[6:9:9]
		}
		return append(args, mark), nil
	})
	if slices.ContainsFunc(nodes, func(node Node) bool { return node.Project != "" }) {
		b.QueueBuilt("write graph nodes", `
			select incoming.kind, incoming.id, incoming.project_key, held.project_key
			from unnest($1::text[], $2::text[], $3::text[]) as incoming(kind, id, project_key)
			cross join lateral (
				select g.project_key from graph_nodes g
				where g.kind = incoming.kind and g.id = incoming.id
				offset 0
			) held
			where incoming.project_key is not null and held.project_key <> incoming.project_key
			order by incoming.kind, incoming.id
			limit 1
		`, func() ([]any, error) {
			args := projectArgs
			projectArgs = nil
			if args != nil {
				return args, nil
			}
			all, err := nodeParams(nodes)
			if err != nil {
				return nil, err
			}
			return []any{all[0], all[1], all[9]}, nil
		}).QueryRow(func(row pgx.Row) error {
			var kind, id, named, held string
			switch err := row.Scan(&kind, &id, &named, &held); {
			case errors.Is(err, pgx.ErrNoRows):
				return nil
			case err != nil:
				return err
			}
			return fmt.Errorf("write graph node %s/%s in project %s, which the store holds in %s: %w",
				kind, id, named, held, ErrProjectMoved)
		})
	}
	move := nodeMove
	if keepsCause {
		move = keptCauseNodeMove
	}
	b.QueueBuilt("write graph nodes", move, func() ([]any, error) {
		compared, scopes, made := shared, scopeArgs, provenance
		shared, scopeArgs, provenance = nil, nil, nil
		if compared == nil || scopes == nil || keepsCause && made == nil {
			args, err := nodeParams(nodes)
			if err != nil {
				return nil, err
			}
			if compared == nil {
				compared = args[:6:6]
			}
			if scopes == nil {
				scopes = []any{args[9], args[10]}
			}
			if made == nil {
				made = args[6:9:9]
			}
		}
		own := statedAttributes(stated, tuple)
		restates := make([]bool, len(nodes))
		states := make([]bool, len(nodes))
		var keeps []bool
		var skips []int32
		if keepsCause {
			keeps, skips = make([]bool, len(nodes)), make([]int32, len(nodes))
		}
		for index := range nodes {
			node := &nodes[index]
			skip := ownedAttributes(own, node.Kind, node.ID)
			restates[index], states[index] = node.Restates, skip != 0
			if keepsCause {
				keeps[index], skips[index] = node.KeepsCause, skip
			}
		}
		args := append(compared, restates, mark, scopes[0], scopes[1], states)
		if !keepsCause {
			return args, nil
		}
		return append(args, keeps, made[0], made[1], made[2], skips), nil
	})
}

var nodeMove, keptCauseNodeMove = func() (string, string) {
	movedMark := markSQL("$8", `case when graph_nodes.visibility is distinct from `+writtenVisibility+` then `+strconv.Itoa(markVisibility)+` else 0 end
				+ case when graph_nodes.state is distinct from `+writtenState+` then `+strconv.Itoa(markState)+` else 0 end
				+ case when `+fillsProject+` then `+strconv.Itoa(markProject)+` else 0 end
				+ case when `+movesParties+` then `+strconv.Itoa(markParties)+` else 0 end`)
	move := `
		update graph_nodes set
			supertag = incoming.supertag,
			visibility = ` + writtenVisibility + `,
			state = ` + writtenState + `,
			attributes = ` + writtenAttributes + `,
			project_key = coalesce(graph_nodes.project_key, incoming.project_key),
			parties = coalesce(incoming.parties, graph_nodes.parties),
			source_event = %s
		from %s
		where graph_nodes.kind = incoming.kind and graph_nodes.id = incoming.id
		  and (graph_nodes.supertag is distinct from incoming.supertag
		       or graph_nodes.visibility is distinct from ` + writtenVisibility + `
		       or graph_nodes.state is distinct from ` + writtenState + `
		       or graph_nodes.attributes is distinct from ` + writtenAttributes + `
		       or ` + fillsProject + `
		       or ` + movesParties + `
		       or (incoming.states and not ` + markedBy("graph_nodes", "$8") + `))`
	return `
		with incoming as (
			select kind, id, supertag, visibility, state, attributes, restates, project_key,
			       string_to_array(parties, ' ') as parties, states
			from unnest($1::text[], $2::text[], $3::text[], $4::text[], $5::text[], $6::jsonb[], $7::boolean[], $9::text[], $10::text[], $11::boolean[])
				as node(kind, id, supertag, visibility, state, attributes, restates, project_key, parties, states)
		)` + fmt.Sprintf(move, movedMark, `incoming`), `
		with incoming as (
			select kind, id, supertag, visibility, state, attributes, restates, project_key,
			       string_to_array(parties, ' ') as parties, states, keeps_cause, made_at, made_by, cause, skip, position
			from unnest($1::text[], $2::text[], $3::text[], $4::text[], $5::text[], $6::jsonb[], $7::boolean[], $9::text[], $10::text[], $11::boolean[],
			            ` + arrayList(12, "boolean", "timestamptz", "jsonb", "bigint", "integer") + `) with ordinality
				as node(kind, id, supertag, visibility, state, attributes, restates, project_key, parties, states,
				        keeps_cause, made_at, made_by, cause, skip, position)
		),
		kept as (
			select held.kind, held.id, held.visibility, held.state, held.project_key, held.parties
			from graph_nodes held
			join incoming on incoming.kind = held.kind and incoming.id = held.id
			where incoming.keeps_cause
		),
		moved as (` + fmt.Sprintf(move, `case when incoming.keeps_cause then graph_nodes.source_event else `+movedMark+` end`,
			`incoming left join kept on kept.kind = incoming.kind and kept.id = incoming.id`) + `
			returning graph_nodes.kind, graph_nodes.id, graph_nodes.visibility, graph_nodes.state,
			          graph_nodes.project_key, array_to_string(graph_nodes.parties, ' ') as parties,
			          incoming.keeps_cause, incoming.made_at, incoming.made_by, incoming.cause, incoming.skip, incoming.position,
			          kept.visibility as kept_visibility, kept.state as kept_state,
			          kept.project_key as kept_project, array_to_string(kept.parties, ' ') as kept_parties
		)
		insert into graph_tuples (` + tupleWriteColumns + `)
		select moved.kind, moved.id, attribute.kind, '` + KindValue + `', attribute.value, moved.made_at, moved.made_by,
		       ` + causeOf("moved.cause") + `, null::bigint, true
		from moved
		cross join lateral (values
			` + BaseAttributeValues(
			[...]string{`moved.visibility`, `moved.state`, `moved.project_key`, `moved.parties`},
			[...]string{`moved.kept_visibility`, `moved.kept_state`, `moved.kept_project`, `moved.kept_parties`}) + `
		) as attribute(bit, ordinal, kind, value, kept)
		where moved.keeps_cause and attribute.value is distinct from attribute.kept and attribute.value is not null
		  and moved.skip & attribute.bit = 0
		order by moved.position, attribute.ordinal
		on conflict do nothing
	`
}()

const (
	fillsProject = `(graph_nodes.project_key is null and incoming.project_key is not null)`
	movesParties = `(incoming.parties is not null and graph_nodes.parties is distinct from incoming.parties)`
)

const (
	writtenVisibility = `case when incoming.restates then graph_nodes.visibility else incoming.visibility end`
	writtenState      = `case when incoming.restates and incoming.state <> '` + StateGone + `'
				and graph_nodes.state <> '` + StateGone + `'
			then graph_nodes.state else incoming.state end`
	writtenAttributes = `case when incoming.restates then graph_nodes.attributes else incoming.attributes end`
)

func valueTupleOf(node Node, attribute, value string) Tuple {
	return Tuple{
		FromKind: node.Kind, FromID: node.ID, Kind: attribute,
		ToKind: KindValue, ToID: value,
		At: node.MadeAt, Who: node.MadeBy, SourceEvent: node.SourceEvent, Asserted: true,
	}
}

// AttributeTuples is one value tuple of each attribute that node's row carries, in the attributes'
// name order, as the write that makes the node states it (valueTupleOf). A row is the projection
// of its own tuples (Node), so every writer that carries an attribute on a node's row states its
// value as a tuple of the node in the same write, which the history and the as-of reads answer:
// the going POST's run (InteractionFacts, which states its own in the order its type declares
// them), the catalogue's kinds (AddLensKind) and the reasoning nodes a request writes (api's
// writeReasoningNodes). What the row carries is the object its typed attributes encode to
// (encodeAttributes), so an attribute its struct leaves out of that object states nothing, and
// attributes that do not declare the node's supertag are refused. Every such attribute is a string
// attribute of its type, and a value that is no string is refused (carriedValues), so its value is
// the text itself.
func AttributeTuples(node Node) ([]Tuple, error) {
	carried, err := carriedValues(node.Supertag, node.Attributes)
	if err != nil {
		return nil, fmt.Errorf("state the attributes of node %s/%s: %w", node.Kind, node.ID, err)
	}
	tuples := make([]Tuple, 0, len(carried))
	for _, attribute := range slices.Sorted(maps.Keys(carried)) {
		tuples = append(tuples, valueTupleOf(node, attribute, carried[attribute]))
	}
	return tuples, nil
}

func tupleArrays(first int) string {
	return arrayList(first, "text", "text", "text", "text", "text", "timestamptz", "jsonb", "bigint", "bigint", "boolean")
}

const tupleArrayCount = 10

var tupleSelect = `from_kind, from_id, kind, to_kind, to_id, at, who, ` +
	causeOf("source_event") + ` as source_event, ` + causeOf("legacy_source_seq") + ` as legacy_source_seq, asserted`
