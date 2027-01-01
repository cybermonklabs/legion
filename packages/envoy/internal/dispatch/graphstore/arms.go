package graphstore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type Claim struct {
	FromKind, FromID string
	Kind             LinkKind
	ToKind, ToID     string
	At               time.Time
	Who              model.Actor
	SourceEvent      int64
}

func WriteArms(ctx context.Context, first int, nodes []Node, tuples []Tuple, claims []Claim) (string, []any, error) {
	return WriteArmsWhere(ctx, first, nodes, tuples, claims, ConditionalTuples{})
}

// ConditionalTuples are relations a statement appends only where Where is true: an SQL condition over
// the statement's own arms, so that what it reads and the append are one act.
type ConditionalTuples struct {
	Where  string
	Tuples []Tuple
}

// WriteArmsWhere is WriteArms with conditional's tuples beside the others.
func WriteArmsWhere(ctx context.Context, first int, nodes []Node, tuples []Tuple, claims []Claim, conditional ConditionalTuples) (string, []any, error) {
	sql, params, _, err := writeArms(first, nodes, tuples, claims, conditional, true, store.GraphSourceLocksOmitted(ctx))
	return sql, params, err
}

// LockedArms are the arms of a statement that runs after Locks, a statement of its own in the same transaction.
type LockedArms struct {
	Arms, Locks        string
	Params, LockParams []any
}

// WriteArmsAfterLocks is WriteArmsWhere for a transaction that takes rows before the statement with the arms runs. Locks
// takes the sources of what the arms write, and goes before those rows are taken: a holder of a source can want one of them.
// Without anything to write, both statements are empty.
func WriteArmsAfterLocks(ctx context.Context, first int, nodes []Node, tuples []Tuple, claims []Claim, conditional ConditionalTuples) (LockedArms, error) {
	arms, params, _, err := writeArms(first, nodes, tuples, claims, conditional, true, true)
	if err != nil || arms == "" || store.GraphSourceLocksOmitted(ctx) {
		return LockedArms{Arms: arms, Params: params}, err
	}
	locks, lockParams, err := sourceLockArms(1, nodes, slices.Concat(tuples, conditional.Tuples), claims)
	return LockedArms{
		Arms: arms, Params: params, LockParams: lockParams,
		Locks: "with " + strings.Join(locks, ",\n") + "\nselect count(*) from graph_sources_locked",
	}, err
}

func WriteArmsUncaused(ctx context.Context, first int, nodes []Node) (string, []any, Uncaused, error) {
	return writeArms(first, nodes, nil, nil, ConditionalTuples{}, false, store.GraphSourceLocksOmitted(ctx))
}

func writeArms(first int, nodes []Node, tuples []Tuple, claims []Claim, conditional ConditionalTuples, states, omitLocks bool) (string, []any, Uncaused, error) {
	stated := slices.Concat(tuples, conditional.Tuples)
	if err := checkBaseValues(nodes, stated, claims); err != nil {
		return "", nil, Uncaused{}, err
	}
	if err := refusePointersInArms(stated, claims); err != nil {
		return "", nil, Uncaused{}, err
	}
	if err := refuseConversationInArms(nodes, tuples, claims); err != nil {
		return "", nil, Uncaused{}, err
	}
	relations, values := splitTuples(tuples)
	if _, attributes := splitTuples(conditional.Tuples); len(attributes) > 0 || len(conditional.Tuples) > 0 && conditional.Where == "" {
		return "", nil, Uncaused{}, errors.New("graphstore: conditional tuples are relations with a condition")
	}
	if len(nodes) == 0 && len(stated) == 0 && len(claims) == 0 {
		return "", nil, Uncaused{}, nil
	}
	var arms []string
	var params []any
	var held Uncaused
	add := func(arm func(first int) string, args []any) {
		arms = append(arms, arm(first+len(params)))
		params = append(params, args...)
	}
	if !omitLocks {
		locked, args, err := sourceLockArms(first, nodes, stated, claims)
		if err != nil {
			return "", nil, Uncaused{}, err
		}
		arms, params = locked, args
	} else {
		if len(claims) > 0 {
			args, err := claimParams(claims)
			if err != nil {
				return "", nil, Uncaused{}, err
			}
			add(claimReadArms, args)
		}
		arms = append(arms, graphSourceLocksOmitted)
	}
	after := sourcesLocked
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
	` + tupleInsert(at, after) + repeatKey + `
)`
		}, args)
	}
	if len(conditional.Tuples) > 0 {
		args, err := tupleParams(conditional.Tuples)
		if err != nil {
			return "", nil, Uncaused{}, err
		}
		where := conditional.Where
		if after != "" {
			where = after + " and (" + where + ")"
		}
		add(func(at int) string {
			return `graph_conditional_relations_appended as (
	` + tupleInsert(at, where) + repeatKey + `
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
	` + tupleInsert(at, after) + repeatKey + `
)`
		}, args)
	}
	if len(claims) > 0 {
		arms = append(arms, claimWriteArms(after))
	}
	return strings.Join(arms, ",\n"), params, held, nil
}

func sourceLockArms(first int, nodes []Node, stated []Tuple, claims []Claim) ([]string, []any, error) {
	var locks store.GraphSourceLockInputs
	if err := appendSourceLocks(&locks, nodes, len(stated), func(index int) Tuple { return stated[index] }, "", nil); err != nil {
		return nil, nil, err
	}
	params := []any{
		locks.NodeKinds, locks.NodeIDs, locks.NodeProjects,
		locks.TupleFromKinds, locks.TupleFromIDs, locks.TupleKinds, locks.TupleToKinds, locks.TupleToIDs,
	}
	var arms []string
	if len(claims) > 0 {
		args, err := claimParams(claims)
		if err != nil {
			return nil, nil, err
		}
		arms = append(arms, claimReadArms(first+len(params)))
		params = append(params, args...)
	}
	return append(arms, graphSourceLockArm(first, len(claims) > 0)), params, nil
}

func refuseConversationInArms(nodes []Node, tuples []Tuple, claims []Claim) error {
	const how = "the arms of a caller's statement"
	for index := range nodes {
		if node := &nodes[index]; IsConversationKind(node.Type.Kind()) {
			return conversationOutsideWrite(node.Type.Kind(), node.ID, how)
		}
	}
	for index := range tuples {
		if tuple := &tuples[index]; IsConversationKind(tuple.FromKind) {
			return conversationOutsideWrite(tuple.FromKind, tuple.FromID, how)
		}
	}
	for index := range claims {
		if claim := &claims[index]; IsConversationKind(claim.FromKind) {
			return conversationOutsideWrite(claim.FromKind, claim.FromID, how)
		}
	}
	return nil
}

const nodesWrittenFirst = `(select count(*) from graph_nodes_written) >= 0`

const sourcesLocked = `(select count(*) from graph_sources_locked) >= 0`

const graphSourceLocksOmitted = `graph_sources_locked as (select 1)`

func graphSourceLockArm(first int, claims bool) string {
	parameter := func(offset int) string { return "$" + strconv.Itoa(first+offset) + "::text[]" }
	args := make([]string, 0, 24)
	for offset := range 8 {
		args = append(args, parameter(offset))
	}
	if claims {
		columns := []string{"from_kind", "from_id", "kind", "to_kind", "to_id"}
		for index, column := range columns {
			args[index+3] = `(select coalesce(array_agg(input.` + column + `), '{}'::text[]) from graph_lock_tuples input)`
		}
	}
	for range 4 {
		args = append(args, "null::text[]")
	}
	for range 4 {
		args = append(args, "null::uuid[]", "null::text[]", "null::text[]")
	}
	input := ""
	if claims {
		input = `graph_lock_tuples as materialized (
	select * from unnest(` + strings.Join([]string{parameter(3), parameter(4), parameter(5), parameter(6), parameter(7)}, ", ") + `)
		as input(from_kind, from_id, kind, to_kind, to_id)
	union all
	select from_kind, from_id, kind, to_kind, to_id from graph_claims
	union all
	select from_kind, from_id, kind, held_kind, held_id from graph_claims_held where held_asserted
),
`
	}
	return input + `graph_sources_locked as materialized (
	select public.dispatch_lock_graph_inputs(` + strings.Join(args, ", ") + `)
)`
}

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
	where ` + sourcesLocked + `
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
	select ` + storedTupleColumns + ` from ` + storedTuples(`select written.kind as from_kind, written.id as from_id, attribute.kind, '`+KindValue+`' as to_kind, attribute.value as to_id,
			       written.made_at as at, written.made_by as who, written.source_event, null::bigint as legacy_source_seq, true as asserted,
			       written.project_key as project
			from graph_nodes_written written
			cross join lateral (values
				('`+AttributeVisibility+`', written.visibility), ('`+AttributeState+`', written.state),
				('`+AttributeProject+`', written.project_key), ('`+AttributeParties+`', array_to_string(written.parties, ' ')))
				as attribute(kind, value)
			where attribute.value is not null`, projectInRow) + `
	order by from_kind, from_id, kind` + repeatKey + `
)`
}

func claimReadArms(first int) string {
	return `graph_claims as materialized (
	select claim.from_kind, claim.from_id, claim.kind, claim.to_kind, claim.to_id, claim.at, claim.who,
	       ` + causeOf("claim.source_event") + ` as source_event, claim.position
	from unnest(` + claimArrays(first) + `)
		with ordinality as claim(from_kind, from_id, kind, to_kind, to_id, at, who, source_event, position)
),
graph_claims_held as materialized (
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
)
`
}

func claimWriteArms(where string) string {
	if where != "" {
		where = "\n\t\t\t  and " + where
	}
	return `graph_claims_stated (` + tupleWriteColumns + `, position, step) as (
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
	select ` + storedTupleColumns + ` from ` + storedTuples(`select stated.* from (
				select stated.*, bool_or(exists (
					select 1 from graph_tuples once
					where once.from_kind = stated.from_kind and once.from_id = stated.from_id
						and once.kind = stated.kind and once.to_kind = stated.to_kind and once.to_id = stated.to_id
						and once.source_event = stated.source_event and once.asserted = stated.asserted
						and `+repeatDigest("once.")+` = `+repeatDigest("stated.")+`
						and once.to_kind <> '`+KindValue+`' and once.source_event <> 0
					offset 0
				)) over (partition by stated.position) as restated
				from graph_claims_stated stated
			) stated
			where not stated.restated`+where, projectOfNode) + `
	order by position, step` + repeatKey + `
)`
}

const tupleWriteColumns = `from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted`

const repeatKey = `
	on conflict do nothing`

// RepeatIndex is the unique index that stores a fact of an event once.
const RepeatIndex = "graph_tuples_repeat_key"

// RepeatIndexSQL builds RepeatIndex, on the event and a digest of the fact's other columns. The
// digest reads the columns' lengths before their texts: without them, two facts that differ only in
// where one column ends and the next begins would be one, and the second would be dropped unseen.
var RepeatIndexSQL = `create unique index concurrently if not exists ` + RepeatIndex + ` on graph_tuples (source_event, ` + repeatDigest("") + `) where source_event <> 0`

func repeatDigest(row string) string {
	texts := []string{"from_kind", "from_id", "kind", "to_kind", "to_id"}
	lengths := make([]string, len(texts)-1)
	for index := range texts {
		texts[index] = row + texts[index]
		if index < len(lengths) {
			lengths[index] = `octet_length(` + texts[index] + `)::text || ' ' || `
		}
	}
	return `(md5(` + strings.Join(lengths, "") + row + `asserted::text || ' ' || ` + strings.Join(texts, " || ") + `)::uuid)`
}

var nodeArrayTypes = []string{"text", "text", "text", "text", "text", "jsonb", "timestamptz", "jsonb", "bigint", "text", "text"}

func nodeArrays(first int) string {
	return arrayList(first, nodeArrayTypes...)
}

func tupleInsert(first int, where string) string {
	if where != "" {
		where = "\n\t\t\twhere " + where
	}
	return `insert into graph_tuples (` + tupleWriteColumns + `)
	select ` + storedTupleColumns + ` from ` + storedTuples(`select `+tupleSelect+`, position
			from unnest(`+tupleArrays(first)+`)
				with ordinality as tuple(`+tupleWriteColumns+`, position)`+where, projectOfNode) + `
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
		encoded, err := encodeAttributes(node.Type.Supertag(), node.Attributes)
		if err != nil {
			return nil, fmt.Errorf("encode attributes of node %s/%s: %w", node.Type.Kind(), node.ID, err)
		}
		madeBy, err := writers.encode(node.MadeBy)
		if err != nil {
			return nil, fmt.Errorf("encode writer of node %s/%s: %w", node.Type.Kind(), node.ID, err)
		}
		kinds[index], ids[index] = node.Type.Kind(), node.ID
		supertags[index], visibilities[index], states[index] = node.Type.Supertag(), node.Visibility, node.State
		attributes[index], madeAts[index], madeBys[index] = encoded, node.MadeAt, madeBy
		sourceEvents[index] = node.SourceEvent
		if projects[index], parties[index], err = scopeColumns(&nodes[index].Project, node.Parties); err != nil {
			return nil, fmt.Errorf("node %s/%s: %w", node.Type.Kind(), node.ID, err)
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
			return nil, fmt.Errorf("encode writer of %s %s: %w", tuple.Name(), tuple.FromID, err)
		}
		fromKinds[index], fromIDs[index], kinds[index] = tuple.FromKind, tuple.FromID, tuple.Name()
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
			return nil, fmt.Errorf("encode writer of %s %s: %w", claim.Kind.String(), claim.FromID, err)
		}
		fromKinds[index], fromIDs[index], kinds[index] = claim.FromKind, claim.FromID, claim.Kind.String()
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
