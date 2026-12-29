// Package specquery is an issue's spec query: its requirement and check nodes as the graph store
// holds them (Read), the canonical record of the settled ones (Record) and that record's digest
// (Digest). It is the one builder of the record, so every reader of the digest reads the bytes
// this package writes, and spec_query_heads holds the digest each write of the nodes left (Advance).
//
// The package imports no package of the graph store: the store's common writer calls Advance, so
// it reads the store's tables and names directly.
package specquery

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"slices"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// Definition names the query and the layout of its record. An approval records it beside the
// digest: a change of the nodes the query returns, of their order or of the bytes a node writes is
// a new definition.
const Definition = "spec-query/1"

const (
	kindRequirement = "requirement"
	kindCheck       = "check"
	kindValue       = "value"
	tuplePartOf     = "part_of"
	tupleServes     = "serves"
	attributeText   = "text"
	attributeRank   = "rank"
	stateSettled    = "settled"
	stateGone       = "gone"
)

var baseAttributes = []string{"visibility", "state", "project", "parties"}

// AttributeOrder is the order of a kind's values in Definition's record: the block schema's order
// of the requirement and check attributes the graph holds as values when the definition was set,
// so a later reorder of the schema moves no digest. A new attribute is appended, which leaves every
// record that holds no value of it as it was; any other change of this order is a new Definition.
// A check's `serves` is a tuple of the graph, which the record writes as one (RecordedTupleKinds).
func AttributeOrder(kind string) []string { return slices.Clone(attributeOrder[kind]) }

var attributeOrder = map[string][]string{
	kindRequirement: {"kind", "under", "supports", "about", "base", "removes"},
	kindCheck: {
		"surface", "run", "when", "negative_control", "ci_check", "subject", "program", "ci_repo", "branches",
		"statement", "procedure", "runner", "selector", "job", "time_limit", "base", "removes",
	},
}

// RecordedTupleKinds is the kinds of the tuples out of a node that Definition's record writes: a
// check's `serves` alone. The node's parent has a field of its own, and its issue, author and
// provenance tuples leave the record, so a change of them alone moves no digest.
func RecordedTupleKinds() []string { return slices.Clone(recordedTupleKinds) }

var recordedTupleKinds = []string{tupleServes}

// Value is one value a node holds now, by its attribute's name.
type Value struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

// Tuple is one tuple the store holds now out of a node: its kind and the node at its far end.
type Tuple struct{ Kind, ToKind, ToID string }

// Node is one requirement or check of an issue that is not gone, as the store holds it now: its
// state and supertag, the node it stands under, its rank among its siblings and its text, every
// other value it holds, in AttributeOrder and then by name, and every tuple out of it but its
// values, by kind, then far end. Created is the time of its of_issue tuple, which never changes,
// and ParentCreated the time its parent was made, nil where the store keeps none.
type Node struct {
	Kind, ID, State, Supertag string
	ParentKind, ParentID      string
	Rank, Text                string
	Values                    []Value
	Tuples                    []Tuple
	Created                   time.Time
	ParentCreated             *time.Time
}

// Serves is the requirements a check serves, by id, in its tuples' order.
func (n Node) Serves() []string {
	var served []string
	for _, tuple := range n.Tuples {
		if tuple.Kind == tupleServes && tuple.ToKind == kindRequirement {
			served = append(served, tuple.ToID)
		}
	}
	return served
}

// Query is an issue's requirement and check nodes that are not gone. Requirements run by their
// parent's creation time, then the parent's id, then their rank, then their own id. Checks run
// under the first requirement they serve, in that order, by creation time, then id, and a check
// that serves none of Requirements comes after the rest.
type Query struct {
	Issue        string
	Requirements []Node
	Checks       []Node
}

const nodesSQL = `
	with members as (
		select o.from_kind as kind, o.from_id as id, min(o.at) as created
		from graph_tuples o
		where o.to_kind = 'issue' and o.to_id = $1 and o.kind = 'of_issue'
		  and o.from_kind in ('` + kindRequirement + `', '` + kindCheck + `')
		group by o.from_kind, o.from_id
		having (array_agg(o.asserted order by o.seq desc))[1]
	)
	select m.kind, m.id, n.state, n.supertag, m.created, held.kind, held.to_kind, held.to_id
	from members m
	join graph_nodes n on n.kind = m.kind and n.id = m.id and n.state <> 'gone'
	cross join lateral (
		select r.kind, r.to_kind, r.to_id from (
			select distinct on (t.kind, t.to_kind, t.to_id) t.kind, t.to_kind, t.to_id, t.asserted
			from graph_tuples t
			where t.from_kind = m.kind and t.from_id = m.id and t.to_kind <> '` + kindValue + `'
			order by t.kind, t.to_kind, t.to_id, t.seq desc
		) r
		where r.asserted
		union all
		select v.kind, '` + kindValue + `', v.to_id from (
			select distinct on (t.kind) t.kind, t.to_id, t.asserted
			from graph_tuples t
			where t.from_kind = m.kind and t.from_id = m.id and t.to_kind = '` + kindValue + `'
			order by t.kind, t.seq desc
		) v
		where v.asserted
	) held`

const parentsMadeSQL = `
	select p.kind, p.id, coalesce(case p.kind
		when 'ask' then (select a.created_at from asks a where a.id = p.id::uuid)
		when 'comment' then (select c.created_at from comments c where c.id = p.id::uuid)
		when 'message' then (select m.created_at from messages m where m.id = p.id::uuid)
	end, (select min(t.at) from graph_tuples t where t.from_kind = p.kind and t.from_id = p.id))
	from unnest($1::text[], $2::text[]) as p(kind, id)`

type nodeKey struct{ kind, id string }

// Read reads the issue's query through q. Its nodes and their tuples come from one statement, so
// they stand at one moment; the parents' creation times, which never change, from a second.
func Read(ctx context.Context, q store.Queryer, issue string) (Query, error) {
	query := Query{Issue: issue}
	rows, err := q.Query(ctx, nodesSQL, issue)
	if err != nil {
		return query, fmt.Errorf("read the requirements and checks of %s: %w", issue, err)
	}
	nodes := map[nodeKey]*Node{}
	var order []nodeKey
	parts := map[nodeKey]int{}
	var kind, id, state, supertag, tupleKind, toKind, toID string
	var created time.Time
	if _, err := pgx.ForEachRow(rows, []any{&kind, &id, &state, &supertag, &created, &tupleKind, &toKind, &toID}, func() error {
		key := nodeKey{kind, id}
		node, held := nodes[key]
		if !held {
			node = &Node{Kind: kind, ID: id, State: state, Supertag: supertag, Created: created.UTC()}
			nodes[key] = node
			order = append(order, key)
		}
		switch {
		case toKind == kindValue && tupleKind == attributeText:
			node.Text = toID
		case toKind == kindValue && tupleKind == attributeRank:
			node.Rank = toID
		case toKind == kindValue && slices.Contains(baseAttributes, tupleKind):
		case toKind == kindValue:
			node.Values = append(node.Values, Value{Name: tupleKind, Value: toID})
		default:
			node.Tuples = append(node.Tuples, Tuple{Kind: tupleKind, ToKind: toKind, ToID: toID})
			if tupleKind == tuplePartOf {
				parts[key]++
				node.ParentKind, node.ParentID = toKind, toID
			}
		}
		return nil
	}); err != nil {
		return query, fmt.Errorf("read the requirements and checks of %s: %w", issue, err)
	}
	var parentKinds, parentIDs []string
	for _, key := range order {
		node := nodes[key]
		if parts[key] != 1 {
			return query, fmt.Errorf("the %s %s of %s stands under %d nodes, and one that is not gone stands under one", key.kind, key.id, issue, parts[key])
		}
		sortValues(node)
		slices.SortFunc(node.Tuples, func(a, b Tuple) int {
			return cmp.Or(cmp.Compare(a.Kind, b.Kind), cmp.Compare(a.ToID, b.ToID), cmp.Compare(a.ToKind, b.ToKind))
		})
		parentKinds, parentIDs = append(parentKinds, node.ParentKind), append(parentIDs, node.ParentID)
	}
	if len(order) == 0 {
		return query, nil
	}
	made, err := parentsMade(ctx, q, parentKinds, parentIDs)
	if err != nil {
		return query, fmt.Errorf("read the parents of the requirements and checks of %s: %w", issue, err)
	}
	for _, key := range order {
		node := nodes[key]
		if at, known := made[nodeKey{node.ParentKind, node.ParentID}]; known {
			node.ParentCreated = &at
		}
		switch node.Kind {
		case kindRequirement:
			query.Requirements = append(query.Requirements, *node)
		case kindCheck:
			query.Checks = append(query.Checks, *node)
		}
	}
	slices.SortFunc(query.Requirements, compareRequirements)
	sortChecks(query.Checks, query.Requirements)
	return query, nil
}

func parentsMade(ctx context.Context, q store.Queryer, kinds, ids []string) (map[nodeKey]time.Time, error) {
	rows, err := q.Query(ctx, parentsMadeSQL, kinds, ids)
	if err != nil {
		return nil, err
	}
	made := map[nodeKey]time.Time{}
	var kind, id string
	var at *time.Time
	if _, err := pgx.ForEachRow(rows, []any{&kind, &id, &at}, func() error {
		if at != nil {
			made[nodeKey{kind, id}] = at.UTC()
		}
		return nil
	}); err != nil {
		return nil, err
	}
	return made, nil
}

func sortValues(node *Node) {
	attributes := attributeOrder[node.Kind]
	place := func(name string) int {
		if index := slices.Index(attributes, name); index >= 0 {
			return index
		}
		return len(attributes)
	}
	slices.SortFunc(node.Values, func(a, b Value) int {
		return cmp.Or(cmp.Compare(place(a.Name), place(b.Name)), cmp.Compare(a.Name, b.Name))
	})
}

func compareRequirements(a, b Node) int {
	switch {
	case a.ParentCreated != nil && b.ParentCreated == nil:
		return -1
	case a.ParentCreated == nil && b.ParentCreated != nil:
		return 1
	case a.ParentCreated != nil:
		if order := a.ParentCreated.Compare(*b.ParentCreated); order != 0 {
			return order
		}
	}
	return cmp.Or(cmp.Compare(a.ParentID, b.ParentID), cmp.Compare(a.Rank, b.Rank), cmp.Compare(a.ID, b.ID))
}

func compareMade(a, b Node) int {
	return cmp.Or(a.Created.Compare(b.Created), cmp.Compare(a.ID, b.ID))
}

func sortChecks(checks, requirements []Node) {
	first := func(check Node) int {
		served := check.Serves()
		for index, requirement := range requirements {
			if slices.Contains(served, requirement.ID) {
				return index
			}
		}
		return len(requirements)
	}
	slices.SortFunc(checks, func(a, b Node) int {
		return cmp.Or(cmp.Compare(first(a), first(b)), compareMade(a, b))
	})
}

// Record is the canonical record of the query's settled nodes: each settled requirement in the
// query's order, then each settled check, under the first settled requirement it serves, by
// creation time, then id, and then each settled check that serves no settled requirement, by
// creation time, then id. No proposal moves a settled node's place. Each node writes its id, its
// supertag, its parent's id, its rank, each of its values as its name and its value, its text, and
// each of its tuples of RecordedTupleKinds as its kind and the id at its far end. Each field is its
// length in bytes, one space, and its bytes.
func Record(query Query) []byte {
	var record []byte
	var checks []Node
	for _, check := range query.Checks {
		if check.State == stateSettled {
			checks = append(checks, check)
		}
	}
	slices.SortFunc(checks, compareMade)
	var settled []string
	for _, requirement := range query.Requirements {
		if requirement.State == stateSettled {
			record = appendNode(record, requirement)
			settled = append(settled, requirement.ID)
		}
	}
	written := make([]bool, len(checks))
	for _, requirement := range settled {
		for index, check := range checks {
			if !written[index] && slices.Contains(check.Serves(), requirement) {
				record = appendNode(record, check)
				written[index] = true
			}
		}
	}
	for index, check := range checks {
		if !written[index] {
			record = appendNode(record, check)
		}
	}
	return record
}

func appendNode(record []byte, node Node) []byte {
	record = appendField(record, node.ID)
	record = appendField(record, node.Supertag)
	record = appendField(record, node.ParentID)
	record = appendField(record, node.Rank)
	for _, value := range node.Values {
		record = appendField(record, value.Name)
		record = appendField(record, value.Value)
	}
	record = appendField(record, node.Text)
	for _, tuple := range node.Tuples {
		if slices.Contains(recordedTupleKinds, tuple.Kind) {
			record = appendField(record, tuple.Kind)
			record = appendField(record, tuple.ToID)
		}
	}
	return record
}

func appendField(record []byte, field string) []byte {
	record = strconv.AppendInt(record, int64(len(field)), 10)
	record = append(record, ' ')
	return append(record, field...)
}

// Digest is the sha256 of record, in lower-case hex.
func Digest(record []byte) string {
	sum := sha256.Sum256(record)
	return hex.EncodeToString(sum[:])
}
