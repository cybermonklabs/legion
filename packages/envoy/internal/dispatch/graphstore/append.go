package graphstore

import (
	"fmt"
	"slices"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type appending struct {
	tuples   int
	tuple    func(index int) Tuple
	nodes    []Node
	mark     int64
	baseAt   int
	cause    *int64
	sentinel bool
	appended *int64
	run      string
	changes  []Tuple
	derived  func(index int) bool
}

func queueAppend(b *store.WriteBatch, write appending) {
	asWriter, asOwner := write.split()
	queueAppendPart(b, asWriter)
	if asOwner.tuples > 0 || len(asOwner.nodes) > 0 {
		store.QueueAsOwner(b, store.OwnerStatesDerivedGraph, func(b *store.WriteBatch) { queueAppendPart(b, asOwner) })
	}
}

func (w appending) split() (asWriter, asOwner appending) {
	nodes, actors := actorNodes(w.nodes)
	var kept, owned []int
	for index := range w.tuples {
		if w.derived != nil && w.derived(index) || actorFact(w.tuple(index)) {
			owned = append(owned, index)
		} else {
			kept = append(kept, index)
		}
	}
	if len(owned) == 0 && len(actors) == 0 {
		return w, appending{}
	}
	asWriter, asOwner = w.part(nodes, kept), w.part(actors, owned)
	asOwner.changes = nil
	return asWriter, asOwner
}

func (w appending) part(nodes []Node, tuples []int) appending {
	whole := w.tuple
	w.nodes, w.tuples = nodes, len(tuples)
	w.tuple = func(index int) Tuple { return whole(tuples[index]) }
	w.baseAt, _ = slices.BinarySearch(tuples, w.baseAt)
	return w
}

func queueAppendPart(b *store.WriteBatch, write appending) {
	if write.tuples == 0 && len(write.changes) == 0 && (len(write.nodes) == 0 || write.mark == 0 && !write.sentinel) {
		return
	}
	order, majors, before, baseSlot := appendOrder(write.tuples, write.tuple, write.baseAt)
	nodes := write.nodes
	if write.mark == 0 && !write.sentinel {
		nodes = nil
	}
	own := statedAttributes(write.tuples, write.tuple)
	restore := b.QueueStatementTimeout(appendStatementTimeout)
	for _, segment := range appendSegments(len(order), before, len(nodes)) {
		queueAppendStatement(b, order[segment.tuplesFrom:segment.tuplesTo], majors[segment.tuplesFrom:segment.tuplesTo],
			nodes[segment.nodesFrom:segment.nodesTo], write, own, baseSlot)
	}
	if len(write.changes) > 0 {
		queueChangedByRun(b, write.changes, write.run, write.appended)
	}
	restore()
}

const appendStatementTimeout = 140 * time.Second

const appendRows = 8192

var appendCut = appendRows

const (
	appendRelation = iota
	appendBlockState
	appendValue
	appendParts
)

func appendPart(tuple Tuple) int {
	switch {
	case tuple.ToKind != KindValue:
		return appendRelation
	case tuple.FromKind == blockKind && tuple.Attribute == AttributeState:
		return appendBlockState
	default:
		return appendValue
	}
}

func appendOrder(tuples int, tuple func(index int) Tuple, baseAt int) (order []int, majors []int64, before int, baseSlot int64) {
	var next [appendParts]int64
	for index := range tuples {
		for later := appendPart(tuple(index)) + 1; later < appendParts; later++ {
			next[later]++
		}
	}
	places := make([]int64, tuples)
	baseSlot = next[appendValue]
	for index := range tuples {
		if index == baseAt {
			baseSlot = next[appendValue]
			next[appendValue]++
		}
		part := appendPart(tuple(index))
		places[index] = next[part]
		next[part]++
	}
	if baseAt >= tuples {
		baseSlot = next[appendValue]
	}
	order = make([]int, tuples)
	majors = make([]int64, tuples)
	for index, major := range places {
		at := major
		if major > baseSlot {
			at--
		}
		order[at], majors[at] = index, major
	}
	return order, majors, int(baseSlot), baseSlot
}

type appendSegment struct{ tuplesFrom, tuplesTo, nodesFrom, nodesTo int }

func appendSegments(tuples, before, nodes int) []appendSegment {
	total := tuples + nodes
	var segments []appendSegment
	for start := 0; start < total; start += appendCut {
		end := min(start+appendCut, total)
		segments = append(segments, appendSegment{
			tuplesFrom: tupleAt(start, before, nodes), tuplesTo: tupleAt(end, before, nodes),
			nodesFrom: min(max(start-before, 0), nodes), nodesTo: min(max(end-before, 0), nodes),
		})
	}
	return segments
}

func tupleAt(at, before, nodes int) int {
	switch {
	case at <= before:
		return at
	case at <= before+nodes:
		return before
	default:
		return at - nodes
	}
}

var markedAttributeValues = BaseAttributeValues([...]string{`marked.visibility`, `marked.state`, `marked.project`, `marked.parties`})

func queueAppendStatement(b *store.WriteBatch, order []int, majors []int64, nodes []Node, write appending, own map[baseAttribute]struct{}, baseSlot int64) {
	build := func() ([]any, error) {
		params, err := tupleParamsOf(len(order), func(index int) Tuple { return write.tuple(order[index]) })
		if err != nil {
			return nil, err
		}
		params = append(params, majors)
		if len(nodes) == 0 {
			return params, nil
		}
		nodeArgs, err := appendedNodeParams(nodes, write.cause, own)
		if err != nil {
			return nil, err
		}
		return append(append(params, nodeArgs...), write.mark, baseSlot, write.sentinel), nil
	}
	stated := orderedTuples()
	if len(nodes) == 0 {
		counted(b.QueueBuilt("append graph tuples", `
			insert into graph_tuples (`+tupleWriteColumns+`)
			select `+storedTupleColumns+` from `+storedTuples(stated, projectOfNode)+`
			order by major, minor`+repeatKey, build), write.appended)
		return
	}
	at := tupleArrayCount + 2
	markParam := "$" + strconv.Itoa(at+appendedNodeArrays)
	baseParam, sentinelParam := "$"+strconv.Itoa(at+appendedNodeArrays+1), "$"+strconv.Itoa(at+appendedNodeArrays+2)
	// This transaction wrote each marked row, so no other one can have moved it, and settled finds it by its place without the
	// key. Another transaction can have replaced a row that waits for its cause, and only the key finds its new version.
	counted(b.QueueBuilt("append graph tuples", `
		with written as (
			select kind, id, visibility, state, project, parties, made_at, made_by, cause, skip, position
			from unnest(`+arrayList(at, "text", "text", "text", "text", "text", "text", "timestamptz", "jsonb", "bigint", "integer")+`)
				with ordinality as node(kind, id, visibility, state, project, parties, made_at, made_by, cause, skip, position)
		),
		held as materialized (
			select written.*, prior.source_event, prior.place
			from written
			cross join lateral (
				select g.source_event, g.ctid as place from graph_nodes g
				where g.kind = written.kind and g.id = written.id
				offset 0
			) prior
		),
		marked as (
			select held.*, `+markAttributes("held")+` & ~held.skip as attributes
			from held
			where `+markedBy("held", markParam)+`
		),
		based as (
			select marked.kind as from_kind, marked.id as from_id, attribute.kind, '`+KindValue+`' as to_kind,
			       attribute.value as to_id, marked.made_at as at, marked.made_by as who,
			       `+causeOf("marked.cause")+` as source_event, null::bigint as legacy_source_seq, true as asserted,
			       `+baseParam+`::bigint as major, marked.position * `+strconv.Itoa(len(baseAttributes))+` + attribute.ordinal as minor
			from marked
			cross join lateral (values
				`+markedAttributeValues+`
			) as attribute(bit, ordinal, kind, value)
			where marked.attributes & attribute.bit <> 0
		),
		settled as (
			update graph_nodes set source_event = `+causeOf("moved.cause")+`
			from (select held.place, held.cause from held where `+markedBy("held", markParam)+`) moved
			where graph_nodes.ctid = moved.place
		),
		caused as (
			update graph_nodes set source_event = `+causeOf("moved.cause")+`
			from (
				select held.kind, held.id, held.cause
				from held
				where `+sentinelParam+`::boolean and held.source_event = `+strconv.FormatInt(NoEvent, 10)+`
				  and held.cause <> `+strconv.FormatInt(NoEvent, 10)+`
			) moved
			where graph_nodes.kind = moved.kind and graph_nodes.id = moved.id
		)
		insert into graph_tuples (`+tupleWriteColumns+`)
		select `+storedTupleColumns+` from `+storedTuples(stated+`
			union all
			select `+tupleWriteColumns+`, major, minor from based`, projectOfNode)+`
		order by major, minor`+repeatKey, build), write.appended)
}

func queueChangedByRun(b *store.WriteBatch, changes []Tuple, run string, appended *int64) {
	runParam := "$" + strconv.Itoa(tupleMajorsParam+1)
	counted(b.QueueBuilt("append graph tuples", `
		with changes as (
			`+orderedTuples()+`
		),
		changes_held as (
			select from_kind, from_id from (
				`+CurrentTupleRead(`t.from_kind, t.from_id`, `t.from_kind, t.from_id, t.asserted`,
		`t.to_kind = '`+KindInteraction+`' and t.to_id = `+runParam+`::text and t.kind = '`+TupleChangedByRun+`'
					and (t.from_kind, t.from_id) in (select from_kind, from_id from changes)`)+`
			) newest
			where asserted
		)
		insert into graph_tuples (`+tupleWriteColumns+`)
		select `+storedTupleColumns+` from `+storedTuples(`select `+tupleWriteColumns+`, major, minor from changes change
			where not exists (
				select 1 from changes_held held where held.from_kind = change.from_kind and held.from_id = change.from_id)`, projectOfNode)+`
		order by major, minor`+repeatKey, func() ([]any, error) {
		params, err := tupleParams(changes)
		if err != nil {
			return nil, err
		}
		majors := make([]int64, len(changes))
		for index := range majors {
			majors[index] = int64(index)
		}
		return append(params, majors, run), nil
	}), appended)
}

const tupleMajorsParam = tupleArrayCount + 1

func orderedTuples() string {
	return `select ` + tupleSelect + `, major, 0::bigint as minor
		from unnest(` + tupleArrays(1) + `, $` + strconv.Itoa(tupleMajorsParam) + `::bigint[])
			as tuple(` + tupleWriteColumns + `, major)`
}

func counted(queued store.Queued, appended *int64) {
	if appended == nil {
		return
	}
	queued.Exec(func(tag pgconn.CommandTag) error {
		*appended += tag.RowsAffected()
		return nil
	})
}

func appendedNodeParams(nodes []Node, cause *int64, own map[baseAttribute]struct{}) ([]any, error) {
	kinds := make([]string, len(nodes))
	ids := make([]string, len(nodes))
	visibilities := make([]string, len(nodes))
	states := make([]string, len(nodes))
	projects := make([]string, len(nodes))
	parties := make([]string, len(nodes))
	madeAts := make([]time.Time, len(nodes))
	madeBys := make([][]byte, len(nodes))
	causes := make([]int64, len(nodes))
	skips := make([]int32, len(nodes))
	var writers writerEncoder
	for index, node := range nodes {
		madeBy, err := writers.encode(node.MadeBy)
		if err != nil {
			return nil, fmt.Errorf("encode writer of node %s/%s: %w", node.Type.Kind(), node.ID, err)
		}
		value, err := PartiesValue(node.Parties)
		if err != nil {
			return nil, fmt.Errorf("node %s/%s: %w", node.Type.Kind(), node.ID, err)
		}
		kinds[index], ids[index] = node.Type.Kind(), node.ID
		visibilities[index], states[index] = node.Visibility, node.State
		projects[index], parties[index] = node.Project, value
		madeAts[index], madeBys[index] = node.MadeAt, madeBy
		causes[index], skips[index] = node.SourceEvent, ownedAttributes(own, node.Type.Kind(), node.ID)
		if cause != nil {
			causes[index] = *cause
		}
	}
	return []any{kinds, ids, visibilities, states, projects, parties, madeAts, madeBys, causes, skips}, nil
}

const appendedNodeArrays = 10

type baseAttribute struct{ kind, id, attribute string }

func statedAttributes(tuples int, tuple func(index int) Tuple) map[baseAttribute]struct{} {
	stated := make(map[baseAttribute]struct{})
	for index := range tuples {
		held := tuple(index)
		if held.ToKind != KindValue || !IsBaseAttribute(held.Name()) {
			continue
		}
		stated[baseAttribute{held.FromKind, held.FromID, held.Name()}] = struct{}{}
	}
	return stated
}

func ownedAttributes(own map[baseAttribute]struct{}, kind, id string) int32 {
	var bits int32
	for bit, attribute := range baseAttributes {
		if _, held := own[baseAttribute{kind, id, attribute}]; held {
			bits |= 1 << bit
		}
	}
	return bits
}
