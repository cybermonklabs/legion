package graphstore

import (
	"context"
	"errors"
	"fmt"
	"iter"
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

const LatestEvent int64 = -1

func causeOf(column string) string {
	return `(case when ` + column + ` = ` + strconv.FormatInt(LatestEvent, 10) + ` then ` + store.LatestEventID + ` else ` + column + ` end)`
}

// Write writes nodes and tuples in tx. A requirement or a check it writes is held to the rules of
// those kinds (queueConversationRules) and the write is judged by the end it leaves
// (queueConversationEnd). A caller that writes either kind holds the owner lock of the node's
// issue (store.IssueOwner) for its whole transaction, as the node-operations route and the v1
// state and settle routes do: the rules read the node without a row lock, so two writers of one
// node never judge it at once. A write of either kind also writes the node of each issue it is of,
// in its own node statement (conversationIssues.take), so it holds the issue's row before any
// requirement row, and then runs the hook OnConversationWritten set for those issues in tx.
func Write(ctx context.Context, tx pgx.Tx, nodes []Node, tuples []Tuple) error {
	return writeHooked(ctx, tx, nodes, tuples, nil)
}

// WriteCounted is Write, and answers how many rows its tuples and its nodes' base attributes added to
// graph_tuples: one that is stored already adds none. The rows of a node that keeps its cause and of a
// lens's document are written by statements of their own, which it does not count.
func WriteCounted(ctx context.Context, tx pgx.Tx, nodes []Node, tuples []Tuple) (int64, error) {
	var appended int64
	err := writeHooked(ctx, tx, nodes, tuples, &appended)
	return appended, err
}

func writeHooked(ctx context.Context, tx pgx.Tx, nodes []Node, tuples []Tuple, appended *int64) error {
	taken := conversationIssues{}
	issues, err := taken.take(ctx, tx, nodes, tuples)
	if err != nil {
		return err
	}
	var changed []conversationChange
	if err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
		changed = queueWrite(b, withIssues(issues, nodes), tuples, appended)
		queueConversationEnd(b, changed)
		return nil
	}); err != nil {
		return err
	}
	return conversationWrote(ctx, tx, changed, taken)
}

// WriteFunc is one write of WriteEach: a Write but for the end, which WriteEach judges once.
type WriteFunc func(nodes []Node, tuples []Tuple) error

// WriteEach runs writes, which writes through write, and judges the end of them all once, as Write
// judges the end of one: every check they change stands under no requirement it does not serve,
// and every check of an issue they change serves a requirement that is not gone. A batch passes
// through states one Write refuses, a requirement gone before the checks that serve it alone, and
// is refused only for the state it ends in. Each write writes the node of each issue it is of that
// no write before it took, as Write does, and WriteEach then runs the hook OnConversationWritten
// set once, for every issue they took.
func WriteEach(ctx context.Context, tx pgx.Tx, writes func(write WriteFunc) error) error {
	taken := conversationIssues{}
	var changed []conversationChange
	if err := writes(func(nodes []Node, tuples []Tuple) error {
		issues, err := taken.take(ctx, tx, nodes, tuples)
		if err != nil {
			return err
		}
		return store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
			changed = append(changed, queueWrite(b, withIssues(issues, nodes), tuples, nil)...)
			return nil
		})
	}); err != nil {
		return err
	}
	if len(changed) == 0 {
		return nil
	}
	if err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
		queueConversationEnd(b, changed)
		return nil
	}); err != nil {
		return err
	}
	return conversationWrote(ctx, tx, changed, taken)
}

// WrittenIssue is an issue whose requirements or checks a write changed. Settled is whether one of
// them was settled before the write or is after it: a write that changes no such node leaves the
// issue's settled nodes as they were.
type WrittenIssue struct {
	Key     string
	Settled bool
}

// ConversationWritten runs in the transaction tx of a write of requirements and checks, once the
// write is sent, for the issues they are of, whose node rows tx holds, in key order.
type ConversationWritten func(ctx context.Context, tx pgx.Tx, issues []WrittenIssue) error

var conversationWritten atomic.Pointer[ConversationWritten]

// OnConversationWritten sets what Write and WriteEach run after a write of a requirement or a
// check: specquery sets it when it is imported, so the spec revision of each node's issue moves
// in the transaction of the write, while the store imports nothing above it. Unset, they run
// nothing.
func OnConversationWritten(hook ConversationWritten) { conversationWritten.Store(&hook) }

func conversationWrote(ctx context.Context, tx pgx.Tx, changed []conversationChange, taken conversationIssues) error {
	hook := conversationWritten.Load()
	if len(changed) == 0 || len(taken) == 0 || hook == nil {
		return nil
	}
	return (*hook)(ctx, tx, writtenIssues(changed, taken))
}

func writtenIssues(changed []conversationChange, taken conversationIssues) []WrittenIssue {
	settled := map[string]bool{}
	for _, change := range changed {
		if change.touch != nil && change.touch.settled {
			for _, issue := range change.touch.issues {
				settled[issue] = true
			}
		}
	}
	keys := taken.keys()
	issues := make([]WrittenIssue, len(keys))
	for index, key := range keys {
		issues[index] = WrittenIssue{Key: key, Settled: settled[key]}
	}
	return issues
}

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

// QueueWrite queues a write of nodes and tuples on b, a batch its caller sends. It refuses a
// requirement or a check: Write and WriteEach run OnConversationWritten's hook once their batch is
// sent, which a write in its caller's batch cannot.
func QueueWrite(b *store.WriteBatch, nodes []Node, tuples []Tuple) {
	if err := refuseConversation("a write queued on its caller's batch", nodes, tuples, nil); err != nil {
		queueRefusal(b, err)
		return
	}
	queueWrite(b, nodes, tuples, nil)
}

func queueWrite(b *store.WriteBatch, nodes []Node, tuples []Tuple, appended *int64) []conversationChange {
	if err := checkBaseValues(nodes, tuples, nil); err != nil {
		queueRefusal(b, err)
		return nil
	}
	check, err := planPointerCheck(nodes, tuples, true)
	if err != nil {
		queueRefusal(b, err)
		return nil
	}
	conversation, ok := queueConversationRules(b, nodes, tuples)
	if !ok {
		return nil
	}
	mark := int64(0)
	if len(nodes) > 0 {
		mark = nextNodeMark()
	}
	queueNodes(b, nodes, mark, len(tuples), func(index int) Tuple { return tuples[index] })
	check.queue(b)
	queueLensArtifactIDs(b, tuples)
	queueAppend(b, appending{
		tuples: len(tuples), tuple: func(index int) Tuple { return tuples[index] }, nodes: nodes, mark: mark, appended: appended,
		run: b.Run(), changes: changedByRunMarks(b.Run(), nodes, nil, tuples),
	})
	queueConversationShape(b, conversation)
	return conversation
}

type Uncaused struct {
	Nodes    []Node
	Tuples   []UncausedTuple
	changes  []runChange
	mark     int64
	baseAt   int
	sentinel bool
	appended *int64
}

func Counting(write Uncaused, appended *int64) Uncaused {
	write.appended = appended
	return write
}

// UncausedTuple is a tuple of a write whose event is not written yet. Derived marks a fact that the
// server draws from a text or from the removal of a document. It is stated as the tables' owner, since the writer may not
// see its other end.
type UncausedTuple struct {
	Tuple
	LegacyFromCause bool
	KeepsCause      bool
	Derived         bool
}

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

func QueueNodes(b *store.WriteBatch, write Uncaused) {
	if err := checkBaseValues(write.Nodes, nil, nil); err != nil {
		queueRefusal(b, err)
		return
	}
	if err := uncausedConversation(write); err != nil {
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

func uncausedConversation(write Uncaused) error {
	for _, node := range write.Nodes {
		if IsConversationKind(node.Type.Kind()) {
			return conversationOutsideWrite(node.Type.Kind(), node.ID, "an uncaused write")
		}
	}
	for _, held := range write.Tuples {
		if IsConversationKind(held.FromKind) {
			return conversationOutsideWrite(held.FromKind, held.FromID, "an uncaused write")
		}
	}
	return nil
}

func conversationOutsideWrite(kind, id, how string) error {
	return fmt.Errorf("the %s %s is written by Write, whose guard holds the rules of requirements and checks, never by %s", kind, id, how)
}

func heldTuplesRead(held []UncausedTuple) bool {
	for index := range held {
		tuple := &held[index].Tuple
		if tuple.Changes || readInWritePhase(tuple.Name(), tuple.FromKind, tuple.ToKind, tuple.ToID) {
			return true
		}
	}
	return false
}

func Caused(ctx context.Context, tx pgx.Tx, write Uncaused, event int64) error {
	return store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
		QueueCaused(b, write, event)
		return nil
	})
}

func QueueCaused(b *store.WriteBatch, write Uncaused, event int64) {
	if err := checkHeldValues(write.Tuples); err != nil {
		queueRefusal(b, err)
		return
	}
	if err := uncausedConversation(write); err != nil {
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
		run: b.Run(), changes: changes, derived: func(index int) bool { return write.Tuples[index].Derived },
	})
}

func actorNodes(nodes []Node) (others, actors []Node) {
	if !slices.ContainsFunc(nodes, func(node Node) bool { return isActor(node.Type.Kind()) }) {
		return nodes, nil
	}
	for _, node := range nodes {
		if isActor(node.Type.Kind()) {
			actors = append(actors, node)
		} else {
			others = append(others, node)
		}
	}
	return others, actors
}

func isActor(kind string) bool { return kind == KindPerson || kind == KindSession }

var personLinkKinds = []LinkKind{LinkAliasOf, LinkAnsweredBy, LinkAuthoredBy, LinkDecidedBy, LinkKeptBy, LinkRemovedBy}

func actorFact(tuple Tuple) bool {
	return isActor(tuple.FromKind) ||
		isActor(tuple.ToKind) && (tuple.Kind == LinkFollowedBy || slices.Contains(personLinkKinds, tuple.Kind))
}

const (
	AttributeVisibility = "visibility"
	AttributeState      = "state"
	AttributeProject    = "project"
	AttributeParties    = "parties"
)

var baseAttributes = [...]string{AttributeVisibility, AttributeState, AttributeProject, AttributeParties}

var ErrProjectMoved = errors.New("a node's project never moves")

func IsBaseAttribute(kind string) bool { return slices.Contains(baseAttributes[:], kind) }

const (
	markVisibility = 1 << iota
	markState
	markProject
	markParties
	markNew
	markPlaced
)

var markMade = strconv.Itoa(markVisibility|markState) +
	` + case when project_key is not null then ` + strconv.Itoa(markProject) + ` else 0 end` +
	` + case when parties is not null then ` + strconv.Itoa(markParties) + ` else 0 end`

const documentHeld = `(select held from documents) -> (case when kind = '` + blockKind + `' and strpos(id, '#') > 0 then split_part(id, '#', 1) end)`

var markInserted = `((` + markMade + `)` +
	` & ~(case when visibility = ` + documentHeld + ` ->> 'visibility' then ` + strconv.Itoa(markVisibility) + ` else 0 end` +
	` + case when project_key = ` + documentHeld + ` ->> 'project' then ` + strconv.Itoa(markProject) + ` else 0 end))` +
	` + ` + strconv.Itoa(markNew) + ` + case when placed then ` + strconv.Itoa(markPlaced) + ` else 0 end`

var nodeMarks atomic.Int64

func nextNodeMark() int64 {
	return nodeMarks.Add(1)%(1<<40) + 1
}

const markSpan = markPlaced << 1

func markSQL(markParam, attributes string) string {
	return `-(` + markParam + `::bigint * ` + strconv.Itoa(markSpan) + ` + ` + attributes + `)`
}

func markedBy(row, markParam string) string {
	return `(` + row + `.source_event < 0 and (-` + row + `.source_event) / ` + strconv.Itoa(markSpan) + ` = ` + markParam + `::bigint)`
}

func markAttributes(row string) string {
	return `((-` + row + `.source_event) % ` + strconv.Itoa(markSpan) + `)::integer`
}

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
	others, actors := actorNodes(nodes)
	queueNodeRows(b, others, mark, stated, tuple)
	if len(actors) > 0 {
		store.QueueAsOwner(b, store.OwnerStatesDerivedGraph, func(b *store.WriteBatch) { queueNodeRows(b, actors, mark, stated, tuple) })
	}
}

func queueNodeRows(b *store.WriteBatch, nodes []Node, mark int64, stated int, tuple func(index int) Tuple) {
	if len(nodes) == 0 {
		return
	}
	queueSupertagCheck(b, nodes)
	keepsCause := slices.ContainsFunc(nodes, func(node Node) bool { return node.KeepsCause })
	var shared, projectArgs, scopeArgs, provenance []any
	markParam := "$" + strconv.Itoa(len(nodeArrayTypes)+1)
	placedParam, documentsParam := "$"+strconv.Itoa(len(nodeArrayTypes)+2), "$"+strconv.Itoa(len(nodeArrayTypes)+3)
	b.QueueBuilt("write graph nodes", `
		insert into graph_nodes (`+nodeColumns+`)
		with documents (held) as materialized (
			select jsonb_object_agg(document.id, jsonb_build_object('visibility', document.visibility, 'project', document.project_key))
			from unnest(`+documentsParam+`::text[]) as named(id)
			cross join lateral (
				select g.id, g.visibility, g.project_key from graph_nodes g
				where g.kind = '`+KindArtifact+`' and g.id = named.id
				offset 0
			) document
		)
		select kind, id, supertag, visibility, state, attributes, made_at, made_by, `+markSQL(markParam, markInserted)+`,
		       project_key, string_to_array(parties, ' ')
		from unnest(`+nodeArrays(1)+`, `+placedParam+`::boolean[]) as node(`+nodeColumns+`, placed)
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
		return append(args, mark, placedBlocks(nodes, stated, tuple), BlockDocuments(blockIDs(nodes))), nil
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
			skip := ownedAttributes(own, node.Type.Kind(), node.ID)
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

func placedBlocks(nodes []Node, stated int, tuple func(index int) Tuple) []bool {
	placements, joins := map[string]int{}, map[string]int{}
	for index := range stated {
		held := tuple(index)
		if held.FromKind != blockKind {
			continue
		}
		into := joins
		if document, _, _ := strings.Cut(held.FromID, "#"); held.Kind == LinkPartOf && held.ToKind != KindValue {
			into = placements
		} else if held.Kind != LinkInDocument || held.ToKind != KindArtifact || held.ToID != document || !held.Asserted {
			continue
		}
		if _, known := into[held.FromID]; !known {
			into[held.FromID] = index
		}
	}
	own := statedAttributes(stated, tuple)
	placed := make([]bool, len(nodes))
	for index := range nodes {
		node := &nodes[index]
		placement, hasPlacement := placements[node.ID]
		join, hasJoin := joins[node.ID]
		if node.Type.Kind() != blockKind || node.State != StateLive || !hasPlacement || !hasJoin {
			continue
		}
		if _, states := own[baseAttribute{node.Type.Kind(), node.ID, AttributeState}]; states {
			continue
		}
		first, joined := tuple(placement), tuple(join)
		placed[index] = first.Asserted && first.SourceEvent == node.SourceEvent && joined.SourceEvent == node.SourceEvent &&
			first.At.Equal(node.MadeAt) && first.Who.Recorded() == node.MadeBy.Recorded()
	}
	return placed
}

func blockIDs(nodes []Node) iter.Seq[string] {
	return func(yield func(string) bool) {
		for index := range nodes {
			if nodes[index].Type.Kind() == blockKind && !yield(nodes[index].ID) {
				return
			}
		}
	}
}

// BlockDocuments is the ref_key of the document that each block node id of ids names, each once: the
// part of the id before its first '#', since a ref_key holds none. An id without a '#' is no block's
// address and names none.
func BlockDocuments(ids iter.Seq[string]) []string {
	documents := []string{}
	named := map[string]struct{}{}
	for id := range ids {
		document, _, isBlock := strings.Cut(id, "#")
		if !isBlock {
			continue
		}
		if _, held := named[document]; !held {
			named[document] = struct{}{}
			documents = append(documents, document)
		}
	}
	return documents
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
		select ` + storedTupleColumns + ` from ` + storedTuples(`select moved.kind as from_kind, moved.id as from_id, attribute.kind, '`+KindValue+`' as to_kind, attribute.value as to_id,
			       moved.made_at as at, moved.made_by as who, `+causeOf("moved.cause")+` as source_event, null::bigint as legacy_source_seq, true as asserted,
			       moved.project_key as project, moved.position, attribute.ordinal
			from moved
			cross join lateral (values
			`+BaseAttributeValues(
			[...]string{`moved.visibility`, `moved.state`, `moved.project_key`, `moved.parties`},
			[...]string{`moved.kept_visibility`, `moved.kept_state`, `moved.kept_project`, `moved.kept_parties`})+`
			) as attribute(bit, ordinal, kind, value, kept)
			where moved.keeps_cause and attribute.value is distinct from attribute.kept and attribute.value is not null
			  and moved.skip & attribute.bit = 0`, projectInRow) + `
		order by position, ordinal` + repeatKey + `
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

func storedState(held, written string, restates bool) string {
	if restates && held != "" && written != StateGone && held != StateGone {
		return held
	}
	return written
}

func valueTupleOf(node Node, attribute, value string) Tuple {
	return Tuple{
		FromKind: node.Type.Kind(), FromID: node.ID, Attribute: attribute,
		ToKind: KindValue, ToID: value,
		At: node.MadeAt, Who: node.MadeBy, SourceEvent: node.SourceEvent, Asserted: true,
	}
}

func AttributeTuples(node Node) ([]Tuple, error) {
	carried, err := carriedValues(node.Type.Supertag(), node.Attributes)
	if err != nil {
		return nil, fmt.Errorf("state the attributes of node %s/%s: %w", node.Type.Kind(), node.ID, err)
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
