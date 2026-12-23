package graphstore

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// Claim is one single-valued relation as its writer reads it now: the far end FromKind/FromID
// holds under Kind, or none at all when ToID is empty. The store keeps appending only, so a
// claim is written as the facts it changes - a retraction of every far end the node holds under
// that kind and is no longer at, and an assertion of the new one where the node is not at it
// already - and a claim that restates what the store already holds writes nothing. That is what
// a role's holder needs: the publisher resolves it on every batch, and a held_by tuple appended
// per batch would be the same fact stated thousands of times, while a role read unclaimed has to
// end the relation rather than leave it standing.
//
// One claim per (FromKind, FromID, Kind) in a call: two are the caller's mistake, and both read
// the store as it was before the statement, so both would be asserted.
type Claim struct {
	FromKind, FromID string
	Kind             string
	ToKind, ToID     string
	At               time.Time
	Who              model.Actor
	SourceEvent      int64
}

// WriteArms is this store's write as arms of a statement the caller owns, for the writer that
// cannot hand its work to Write: outbox.recordBatch writes what a batch of events came to on a
// pooled connection with no transaction of its own, and is retried, so what that record states
// about the store has to commit with the record and be safe to state again. The arms are text
// rather than a run statement so the caller keeps its one statement, and they are built here
// rather than written out there so this package stays the only place in the tree that writes
// graph_nodes and graph_tuples.
//
// The caller splices sql into its own `with` list: it is a comma-separated list of
// data-modifying common-table expressions, each of which Postgres runs once and to completion
// whether or not the statement reads it, and it ends with no comma. Its parameters are bound
// from $first on, in the order params answers them, after the caller's own. Nothing to write is
// the empty string and no parameter, which leaves the caller's statement exactly as it was.
//
// Each arm is repeat-safe on its own: the nodes are upserted `do nothing`, since a node another
// write already made is that write's to describe, and the tuples take the two partial repeat
// keys (20261109013400), under which a second run of one event's record appends nothing.
//
// The arms keep the store's lock order: the node rows are written first, in ascending (kind, id),
// and every tuple after them, because each tuple arm of a write that has nodes reads the node
// arm before its first row (nodesWrittenFirst).
//
// No arm holds its nodes to the types the store holds, as queueNodes does (queueSupertagCheck):
// the arms are spliced into their caller's one statement - the publisher's record of a batch
// above all - and a refusal decided before that statement runs has no statement of its own to run
// in, while one decided inside it would end the record of a batch already sent. Every node an arm
// writes is a person, a session, a role or a page (QueueAuthored, QueueSessionRecorded,
// QueueReached, asks' Follow and the publisher's own), each of a supertag the store seeds
// (20261109051232) and no migration removes, so no arm writes a node of a type the store does
// not hold.
//
// A node's or a tuple's SourceEvent may be LatestEvent, for a record whose event its write phase
// appends right before this statement: every cause column is read through causeOf.
func WriteArms(first int, nodes []Node, tuples []Tuple, claims []Claim) (string, []any, error) {
	sql, params, _, err := writeArms(first, nodes, tuples, claims, true)
	return sql, params, err
}

// WriteArmsUncaused is WriteArms for a writer whose cause is appended after these arms run: the
// nodes it makes state no base attribute here and are made at the sentinel, marked as made
// (nodeMarks), and the write it answers holds them for that event, which QueueCaused moves them
// onto and appends their base attributes under, read off that mark. No tuple may be updated to
// learn its cause, and the node row moves onto the event, so a node made at the sentinel whose
// base attributes were stated here would be a row naming one event and base tuples naming
// another. A node the arm found there is another write's and is neither marked nor caused.
func WriteArmsUncaused(first int, nodes []Node, tuples []Tuple, claims []Claim) (string, []any, Uncaused, error) {
	return writeArms(first, nodes, tuples, claims, false)
}

func writeArms(first int, nodes []Node, tuples []Tuple, claims []Claim, states bool) (string, []any, Uncaused, error) {
	if err := checkBaseValues(nodes, tuples, claims); err != nil {
		return "", nil, Uncaused{}, err
	}
	if err := refusePointersInArms(tuples, claims); err != nil {
		return "", nil, Uncaused{}, err
	}
	relations, values := splitTuples(tuples)
	if len(nodes) == 0 && len(relations) == 0 && len(values) == 0 && len(claims) == 0 {
		return "", nil, Uncaused{}, nil
	}
	var arms []string
	var params []any
	var held Uncaused
	add := func(arm func(first int) string, args []any) {
		arms = append(arms, arm(first+len(params)))
		params = append(params, args...)
	}
	after := ""
	if len(nodes) > 0 {
		args, err := nodeParams(nodes)
		if err != nil {
			return "", nil, Uncaused{}, err
		}
		mark := int64(0)
		if !states {
			mark = nextNodeMark()
			args = append(args, mark)
			uncaused := make([]Node, len(nodes))
			for index, node := range nodes {
				node.SourceEvent = NoEvent
				uncaused[index] = node
			}
			held = Uncaused{Nodes: uncaused, mark: mark}
		}
		add(func(at int) string { return nodeArm(at, states) }, args)
		after = nodesWrittenFirst
	}
	if len(relations) > 0 {
		args, err := tupleParams(relations)
		if err != nil {
			return "", nil, Uncaused{}, err
		}
		add(func(at int) string {
			return `graph_relations_appended as (
	` + tupleInsert(at, after) + relationRepeatKey + `
)`
		}, args)
	}
	if len(values) > 0 {
		args, err := tupleParams(values)
		if err != nil {
			return "", nil, Uncaused{}, err
		}
		add(func(at int) string {
			return `graph_values_appended as (
	` + tupleInsert(at, after) + valueRepeatKey + `
)`
		}, args)
	}
	if len(claims) > 0 {
		args, err := claimParams(claims)
		if err != nil {
			return "", nil, Uncaused{}, err
		}
		add(func(at int) string { return claimArms(at, after) }, args)
	}
	return strings.Join(arms, ",\n"), params, held, nil
}

const nodesWrittenFirst = `(select count(*) from graph_nodes_written) >= 0`

func nodeArm(first int, states bool) string {
	source := causeOf("source_event")
	if !states {
		source = markSQL("$"+strconv.Itoa(first+len(nodeArrayTypes)), markMade)
	}
	written := `graph_nodes_written as (
	insert into graph_nodes (` + nodeColumns + `)
	select kind, id, supertag, visibility, state, attributes, made_at, made_by, ` + source + `,
	       project_key, string_to_array(parties, ' ')
	from unnest(` + nodeArrays(first) + `) as node(` + nodeColumns + `)
	order by kind, id
	on conflict (kind, id) do nothing
	returning kind, id, visibility, state, project_key, parties, made_at, made_by, source_event
)`
	if !states {
		return written
	}
	return written + `,
graph_node_attributes as (
	insert into graph_tuples (` + tupleWriteColumns + `)
	select written.kind, written.id, attribute.kind, '` + KindValue + `', attribute.value,
	       written.made_at, written.made_by, written.source_event, null, true
	from graph_nodes_written written
	cross join lateral (values
		('` + AttributeVisibility + `', written.visibility), ('` + AttributeState + `', written.state),
		('` + AttributeProject + `', written.project_key), ('` + AttributeParties + `', array_to_string(written.parties, ' ')))
		as attribute(kind, value)
	where attribute.value is not null
	order by written.kind, written.id, attribute.kind` + valueRepeatKey + `
)`
}

func claimArms(first int, where string) string {
	if where != "" {
		where = "\n\t  and " + where
	}
	return `graph_claims as (
	select claim.from_kind, claim.from_id, claim.kind, claim.to_kind, claim.to_id, claim.at, claim.who,
	       ` + causeOf("claim.source_event") + ` as source_event, claim.position
	from unnest(` + claimArrays(first) + `)
		with ordinality as claim(from_kind, from_id, kind, to_kind, to_id, at, who, source_event, position)
),
graph_claims_held as (
	select claim.from_kind, claim.from_id, claim.kind, claim.to_kind, claim.to_id, claim.at, claim.who,
	       claim.source_event, claim.position, held.to_kind as held_kind, held.to_id as held_id,
	       held.asserted as held_asserted,
	       bool_or(held.asserted and held.to_kind = claim.to_kind and held.to_id = claim.to_id)
	           over (partition by claim.position) as held_at_far_end,
	       bool_or(claim.source_event <> 0 and held.at > claim.at)
	           over (partition by claim.position) as stated_by_newer,
	       row_number() over (partition by claim.position) as nth
	from graph_claims claim
	left join lateral (
		` + CurrentTupleRead(`t.to_kind, t.to_id`, `t.to_kind, t.to_id, t.asserted, t.at`,
		`t.from_kind = claim.from_kind and t.from_id = claim.from_id
			and t.kind = claim.kind and t.to_kind <> '`+KindValue+`'`) + `
	) held on true
),
graph_claims_stated (` + tupleWriteColumns + `, position, step) as (
	select from_kind, from_id, kind, held_kind, held_id, at, who,
	       source_event, null::bigint, false, position, 0
	from graph_claims_held
	where held_asserted and (held_kind, held_id) <> (to_kind, to_id)
	  and not coalesce(stated_by_newer, false)
	union all
	select from_kind, from_id, kind, to_kind, to_id, at, who,
	       source_event, null::bigint, true, position, 1
	from graph_claims_held
	where nth = 1 and to_id <> '' and not coalesce(held_at_far_end, false)
	  and not coalesce(stated_by_newer, false)
),
graph_claims_written as (
	insert into graph_tuples (` + tupleWriteColumns + `)
	select ` + tupleWriteColumns + ` from (
		select stated.*, bool_or(exists (
			select 1 from graph_tuples once
			where once.from_kind = stated.from_kind and once.from_id = stated.from_id
				and once.kind = stated.kind and once.to_kind = stated.to_kind and once.to_id = stated.to_id
				and once.source_event = stated.source_event and once.asserted = stated.asserted
				and once.to_kind <> '` + KindValue + `' and once.source_event <> 0
			offset 0
		)) over (partition by stated.position) as restated
		from graph_claims_stated stated
	) stated
	where not stated.restated` + where + `
	order by position, step` + relationRepeatKey + `
)`
}

const tupleWriteColumns = `from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted`

const (
	relationRepeatKey = `
	on conflict (from_kind, from_id, kind, to_kind, to_id, source_event, asserted)
		where to_kind <> '` + KindValue + `' and source_event <> 0
	do nothing`
	valueRepeatKey = `
	on conflict (from_kind, from_id, kind, md5(to_id), source_event, asserted)
		where to_kind = '` + KindValue + `' and source_event <> 0
	do nothing`
)

var nodeArrayTypes = []string{"text", "text", "text", "text", "text", "jsonb", "timestamptz", "jsonb", "bigint", "text", "text"}

func nodeArrays(first int) string {
	return arrayList(first, nodeArrayTypes...)
}

func tupleInsert(first int, where string) string {
	if where != "" {
		where = "\n\twhere " + where
	}
	return `insert into graph_tuples (` + tupleWriteColumns + `)
	select ` + tupleSelect + `
	from unnest(` + tupleArrays(first) + `)
		with ordinality as tuple(` + tupleWriteColumns + `, position)` + where + `
	order by position`
}

func claimArrays(first int) string {
	return arrayList(first, "text", "text", "text", "text", "text", "timestamptz", "jsonb", "bigint")
}

func arrayList(first int, types ...string) string {
	cast := make([]string, len(types))
	for index, kind := range types {
		cast[index] = "$" + strconv.Itoa(first+index) + "::" + kind + "[]"
	}
	return strings.Join(cast, ", ")
}

func splitTuples(tuples []Tuple) (relations, values []Tuple) {
	attributes := 0
	for _, tuple := range tuples {
		if tuple.ToKind == KindValue {
			attributes++
		}
	}
	if attributes < len(tuples) {
		relations = make([]Tuple, 0, len(tuples)-attributes)
	}
	if attributes > 0 {
		values = make([]Tuple, 0, attributes)
	}
	for _, tuple := range tuples {
		if tuple.ToKind == KindValue {
			values = append(values, tuple)
		} else {
			relations = append(relations, tuple)
		}
	}
	return relations, values
}

func nodeParams(nodes []Node) ([]any, error) {
	kinds := make([]string, len(nodes))
	ids := make([]string, len(nodes))
	supertags := make([]string, len(nodes))
	visibilities := make([]string, len(nodes))
	states := make([]string, len(nodes))
	attributes := make([][]byte, len(nodes))
	madeAts := make([]time.Time, len(nodes))
	madeBys := make([][]byte, len(nodes))
	sourceEvents := make([]int64, len(nodes))
	projects := make([]*string, len(nodes))
	parties := make([]*string, len(nodes))
	var writers writerEncoder
	for index, node := range nodes {
		encoded, err := encodeAttributes(node.Supertag, node.Attributes)
		if err != nil {
			return nil, fmt.Errorf("encode attributes of node %s/%s: %w", node.Kind, node.ID, err)
		}
		madeBy, err := writers.encode(node.MadeBy)
		if err != nil {
			return nil, fmt.Errorf("encode writer of node %s/%s: %w", node.Kind, node.ID, err)
		}
		kinds[index], ids[index] = node.Kind, node.ID
		supertags[index], visibilities[index], states[index] = node.Supertag, node.Visibility, node.State
		attributes[index], madeAts[index], madeBys[index] = encoded, node.MadeAt, madeBy
		sourceEvents[index] = node.SourceEvent
		if projects[index], parties[index], err = scopeColumns(&nodes[index].Project, node.Parties); err != nil {
			return nil, fmt.Errorf("node %s/%s: %w", node.Kind, node.ID, err)
		}
	}
	return []any{kinds, ids, supertags, visibilities, states, attributes, madeAts, madeBys, sourceEvents, projects, parties}, nil
}

func tupleParams(tuples []Tuple) ([]any, error) {
	return tupleParamsOf(len(tuples), func(index int) Tuple { return tuples[index] })
}

func tupleParamsOf(count int, nth func(index int) Tuple) ([]any, error) {
	fromKinds := make([]string, count)
	fromIDs := make([]string, count)
	kinds := make([]string, count)
	toKinds := make([]string, count)
	toIDs := make([]string, count)
	ats := make([]time.Time, count)
	whos := make([][]byte, count)
	sourceEvents := make([]int64, count)
	legacySeqs := make([]*int64, count)
	asserted := make([]bool, count)
	var writers writerEncoder
	for index := range count {
		tuple := nth(index)
		who, err := writers.encode(tuple.Who)
		if err != nil {
			return nil, fmt.Errorf("encode writer of %s %s: %w", tuple.Kind, tuple.FromID, err)
		}
		fromKinds[index], fromIDs[index], kinds[index] = tuple.FromKind, tuple.FromID, tuple.Kind
		toKinds[index], toIDs[index], ats[index] = tuple.ToKind, tuple.ToID, tuple.At
		whos[index], sourceEvents[index] = who, tuple.SourceEvent
		legacySeqs[index], asserted[index] = tuple.LegacySourceSeq, tuple.Asserted
	}
	return []any{fromKinds, fromIDs, kinds, toKinds, toIDs, ats, whos, sourceEvents, legacySeqs, asserted}, nil
}

func claimParams(claims []Claim) ([]any, error) {
	fromKinds := make([]string, len(claims))
	fromIDs := make([]string, len(claims))
	kinds := make([]string, len(claims))
	toKinds := make([]string, len(claims))
	toIDs := make([]string, len(claims))
	ats := make([]time.Time, len(claims))
	whos := make([][]byte, len(claims))
	sourceEvents := make([]int64, len(claims))
	var writers writerEncoder
	for index, claim := range claims {
		who, err := writers.encode(claim.Who)
		if err != nil {
			return nil, fmt.Errorf("encode writer of %s %s: %w", claim.Kind, claim.FromID, err)
		}
		fromKinds[index], fromIDs[index], kinds[index] = claim.FromKind, claim.FromID, claim.Kind
		toKinds[index], toIDs[index], ats[index] = claim.ToKind, claim.ToID, claim.At
		whos[index], sourceEvents[index] = who, claim.SourceEvent
	}
	return []any{fromKinds, fromIDs, kinds, toKinds, toIDs, ats, whos, sourceEvents}, nil
}

type writerEncoder struct {
	last    model.Actor
	encoded []byte
}

func (e *writerEncoder) encode(writer model.Actor) ([]byte, error) {
	recorded := writer.Recorded()
	if e.encoded != nil && recorded == e.last {
		return e.encoded, nil
	}
	encoded, err := json.Marshal(recorded)
	if err != nil {
		return nil, err
	}
	e.last, e.encoded = recorded, encoded
	return encoded, nil
}
