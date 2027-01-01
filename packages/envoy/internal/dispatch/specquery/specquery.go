// Package specquery is an issue's spec query: its requirement and check nodes in the store, each
// in the version in force (Read), the canonical record of the settled ones (Record) and that
// record's digest (Digest). It is the one builder of the record, so every reader of the digest
// reads the bytes this package writes, and the issue's node holds, as two values, the spec
// revision each write of the nodes advances and the digest it left (Advance).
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

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// Definition names the query and the layout of its record, and is the record's first field. An
// approval records it beside the digest: a change of the nodes the query returns, of their order
// or of the bytes a node writes is a new definition.
const Definition = "spec-query/1"

// Value is one value a node holds, by its attribute's name.
type Value struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

// Node is one settled or proposed requirement or check of an issue, in one version: its state and
// supertag, the node it stands under, its order key among its siblings (the place a write gave
// it, else the place its time of making gives it, graphstore.SiblingPlaceSQL), its text, the
// values of its supertag's attributes other than serves, by name, and the requirements it serves,
// by id. Created is the time of its of_issue tuple, which never changes, and ParentCreated the time
// its parent was made, nil where the store keeps none.
type Node struct {
	Kind, ID, State, Supertag string
	ParentKind, ParentID      string
	Place, Text               string
	Values                    []Value
	Serves                    []string
	Created                   time.Time
	ParentCreated             *time.Time
}

// Address is the node's own address (dispatch://requirement/<uuid>, dispatch://check/<uuid>).
func (n Node) Address() string { return refs.StoreRef(n.Kind, n.ID) }

// ParentAddress is the address of the node at the far end of its part_of tuple.
func (n Node) ParentAddress() string { return refs.StoreRef(n.ParentKind, n.ParentID) }

// ServedAddresses is the addresses of the requirements the node serves, in byte order.
func (n Node) ServedAddresses() []string {
	served := make([]string, len(n.Serves))
	for index, id := range n.Serves {
		served[index] = refs.StoreRef(graphstore.KindRequirement, id)
	}
	slices.Sort(served)
	return served
}

// Held is a node of the query: the version in force and, beside it, the change that waits for a
// person, nil where none waits.
type Held struct {
	Node
	Change *Node
}

// Settled reports whether a person's word holds the version in force.
func (h Held) Settled() bool { return h.State == graphstore.StateSettled }

// Query is an issue's settled and proposed requirement and check nodes, in Values' order: the
// requirements by their parent's creation time, the parent's id, their order key and their id; the
// checks under the first requirement they serve, by creation time and id, and then the checks
// that serve none of Requirements, by the least address they serve, their order key and their id.
type Query struct {
	Issue        string
	Requirements []Held
	Checks       []Held
}

var nodesSQL = `
	with members as (
		select o.from_kind as kind, o.from_id as id, min(o.at) as created
		from graph_tuples o
		where o.to_kind = '` + graphstore.KindIssue + `' and o.to_id = $1 and o.kind = '` + graphstore.TupleOfIssue + `'
		  and o.from_kind in ('` + graphstore.KindRequirement + `', '` + graphstore.KindCheck + `')
		group by o.from_kind, o.from_id
		having (array_agg(o.asserted order by o.seq desc))[1]
	)
	select m.kind, m.id, n.state, n.supertag, m.created, n.made_at, held.kind, held.to_kind, held.to_id
	from members m
	join graph_nodes n on n.kind = m.kind and n.id = m.id and n.state in ('` + graphstore.StateProposed + `', '` + graphstore.StateSettled + `')
	cross join lateral (
		select r.kind, r.to_kind, r.to_id from (
			` + graphstore.CurrentTupleRead(heldKey, `t.kind, t.to_kind, t.to_id, t.asserted`,
	`t.from_kind = m.kind and t.from_id = m.id
			  and (t.to_kind <> '`+graphstore.KindValue+`' and t.kind in ('`+graphstore.TuplePartOf+`', '`+graphstore.TupleServes+`')
			       or t.to_kind = '`+graphstore.KindValue+`' and t.kind = any($2::text[]))`) + `
		) r
		where r.asserted
	) held`

// heldKey is what makes one tuple of a node current in nodesSQL: a relation by its far end, a value
// by its kind alone. One scan of each node's tuples reads both.
var heldKey = `t.kind, case when t.to_kind = '` + graphstore.KindValue + `' then '' else t.to_kind end,
	case when t.to_kind = '` + graphstore.KindValue + `' then '' else t.to_id end`

var parentsMadeSQL = `
	select p.kind, p.id, coalesce(case p.kind
		when '` + graphstore.KindAsk + `' then (select a.created_at from asks a where a.id = ` + store.CastableUUID(`p.id`) + `)
		when '` + graphstore.KindComment + `' then (select c.created_at from comments c where c.id = ` + store.CastableUUID(`p.id`) + `)
		when '` + graphstore.KindMessage + `' then (select m.created_at from messages m where m.id = ` + store.CastableUUID(`p.id`) + `)
	end, (select min(t.at) from graph_tuples t where t.from_kind = p.kind and t.from_id = p.id))
	from unnest($1::text[], $2::text[]) as p(kind, id)`

type nodeKey struct{ kind, id string }

// Read reads the issue's query through q. Its nodes and their tuples come from one statement, so
// they stand at one moment; the parents' creation times, which never change, from a second.
func Read(ctx context.Context, q store.Queryer, issue string) (Query, error) {
	query := Query{Issue: issue}
	rows, err := q.Query(ctx, nodesSQL, issue, valueKinds())
	if err != nil {
		return query, fmt.Errorf("read the requirements and checks of %s: %w", issue, err)
	}
	nodes := map[nodeKey]*Node{}
	var order []nodeKey
	parts := map[nodeKey]int{}
	var kind, id, state, supertag, tupleKind, toKind, toID string
	var created, made time.Time
	if _, err := pgx.ForEachRow(rows, []any{&kind, &id, &state, &supertag, &created, &made, &tupleKind, &toKind, &toID}, func() error {
		key := nodeKey{kind, id}
		node, held := nodes[key]
		if !held {
			node = &Node{Kind: kind, ID: id, State: state, Supertag: supertag, Created: created.UTC(), Place: graphstore.SiblingPlaceTime(made, id)}
			nodes[key] = node
			order = append(order, key)
		}
		switch {
		case toKind == graphstore.KindValue && tupleKind == graphstore.AttributeText:
			node.Text = toID
		case toKind == graphstore.KindValue && tupleKind == graphstore.AttributePlace:
			node.Place = toID
		case toKind == graphstore.KindValue:
			if recorded(kind, tupleKind) {
				node.Values = append(node.Values, Value{Name: tupleKind, Value: toID})
			}
		case tupleKind == graphstore.TuplePartOf:
			parts[key]++
			node.ParentKind, node.ParentID = toKind, toID
		case tupleKind == graphstore.TupleServes && toKind == graphstore.KindRequirement:
			node.Serves = append(node.Serves, toID)
		}
		return nil
	}); err != nil {
		return query, fmt.Errorf("read the requirements and checks of %s: %w", issue, err)
	}
	if len(order) == 0 {
		return query, nil
	}
	stored := make([]Node, 0, len(order))
	for _, key := range order {
		node := nodes[key]
		if parts[key] != 1 {
			return query, fmt.Errorf("the %s %s of %s stands under %d nodes, and a settled or proposed one stands under one", key.kind, key.id, issue, parts[key])
		}
		slices.SortFunc(node.Values, func(a, b Value) int { return cmp.Compare(a.Name, b.Name) })
		slices.Sort(node.Serves)
		stored = append(stored, *node)
	}
	held, err := inForce(ctx, q, stored)
	if err != nil {
		return query, err
	}
	if err := readParentsMade(ctx, q, held); err != nil {
		return query, fmt.Errorf("read the parents of the requirements and checks of %s: %w", issue, err)
	}
	for _, node := range held {
		switch node.Kind {
		case graphstore.KindRequirement:
			query.Requirements = append(query.Requirements, node)
		case graphstore.KindCheck:
			query.Checks = append(query.Checks, node)
		}
	}
	slices.SortFunc(query.Requirements, compareRequirements)
	sortChecks(query.Checks, query.Requirements)
	return query, nil
}

// inForce chooses which version of each stored node the query reads: the version in force, and
// the change that waits beside it for a person. It is the one place of that choice: a settled
// node's accepted version stays in force while a change of it waits (INFRA-1253 R3). Until the
// store keeps such a change beside the accepted version, a node holds one version, which is in
// force, and no change waits.
func inForce(_ context.Context, _ store.Queryer, stored []Node) ([]Held, error) {
	held := make([]Held, len(stored))
	for index, node := range stored {
		held[index] = Held{Node: node}
	}
	return held, nil
}

// valueKinds names the values Read reads of a node: its words, its place and each attribute the
// block schema declares for either kind (recorded), so the read leaves out the store's own values
// of a node, its visibility, state and project, which the node row holds.
func valueKinds() []string {
	kinds := []string{graphstore.AttributeText, graphstore.AttributePlace}
	for _, kind := range []string{graphstore.KindRequirement, graphstore.KindCheck} {
		attributes, _ := pmdoc.BlockTypeAttributes(kind)
		for _, attribute := range attributes {
			if attribute.Name != graphstore.TupleServes && !slices.Contains(kinds, attribute.Name) {
				kinds = append(kinds, attribute.Name)
			}
		}
	}
	return kinds
}

// recorded reports whether the value name of a node of kind is an attribute of its supertag that
// the record writes: every attribute of the kind's block but serves, which the record writes from
// the node's serves tuples.
func recorded(kind, name string) bool {
	attributes, known := pmdoc.BlockTypeAttributes(kind)
	if !known || name == graphstore.TupleServes {
		return false
	}
	_, declared := attributes.Lookup(name)
	return declared
}

func readParentsMade(ctx context.Context, q store.Queryer, held []Held) error {
	kinds, ids := make([]string, 0, len(held)), make([]string, 0, len(held))
	for _, node := range held {
		kinds, ids = append(kinds, node.ParentKind), append(ids, node.ParentID)
		if node.Change != nil {
			kinds, ids = append(kinds, node.Change.ParentKind), append(ids, node.Change.ParentID)
		}
	}
	rows, err := q.Query(ctx, parentsMadeSQL, kinds, ids)
	if err != nil {
		return err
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
		return err
	}
	for index := range held {
		node := &held[index]
		if at, known := made[nodeKey{node.ParentKind, node.ParentID}]; known {
			node.ParentCreated = &at
		}
		if change := node.Change; change != nil {
			if at, known := made[nodeKey{change.ParentKind, change.ParentID}]; known {
				change.ParentCreated = &at
			}
		}
	}
	return nil
}

func compareRequirements(a, b Held) int {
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
	return cmp.Or(cmp.Compare(a.ParentID, b.ParentID), cmp.Compare(a.Place, b.Place), cmp.Compare(a.ID, b.ID))
}

func compareMade(a, b Held) int {
	return cmp.Or(a.Created.Compare(b.Created), cmp.Compare(a.ID, b.ID))
}

// compareUnserving orders checks that serve no requirement of their list: by the least address
// they serve, their order key and their id.
func compareUnserving(a, b Held) int {
	return cmp.Or(cmp.Compare(leastServed(a.Node), leastServed(b.Node)), cmp.Compare(a.Place, b.Place), cmp.Compare(a.ID, b.ID))
}

func leastServed(node Node) string {
	if served := node.ServedAddresses(); len(served) > 0 {
		return served[0]
	}
	return ""
}

// firstServed is the index in requirements of the first one check serves, and len(requirements)
// where it serves none of them.
func firstServed(check Held, requirements []Held) int {
	for index, requirement := range requirements {
		if slices.Contains(check.Serves, requirement.ID) {
			return index
		}
	}
	return len(requirements)
}

func sortChecks(checks, requirements []Held) {
	slices.SortFunc(checks, func(a, b Held) int {
		first, second := firstServed(a, requirements), firstServed(b, requirements)
		if order := cmp.Compare(first, second); order != 0 || first < len(requirements) {
			return cmp.Or(order, compareMade(a, b))
		}
		return compareUnserving(a, b)
	})
}

// Record is the canonical record of the query's settled nodes (Values, "The digest's record"):
// the definition, then each node once in its version in force: each settled requirement in the
// query's order; each settled check that serves a settled requirement, under the first such
// requirement, by creation time and id; and each other settled check, by the least address it
// serves, its order key and its id. No proposal and no change that waits moves a settled node's
// place or bytes. A node writes its address, its supertag, its parent's address, its order key,
// the number of its values and each as its name and its value, its text, and the number of the
// requirements it serves and the address of each. A field is its length in bytes, one space and
// its bytes.
func Record(query Query) []byte {
	record := appendField(nil, Definition)
	var settled []Held
	for _, requirement := range query.Requirements {
		if requirement.Settled() {
			record = appendNode(record, requirement.Node)
			settled = append(settled, requirement)
		}
	}
	var checks []Held
	for _, check := range query.Checks {
		if check.Settled() {
			checks = append(checks, check)
		}
	}
	sortChecks(checks, settled)
	for _, check := range checks {
		record = appendNode(record, check.Node)
	}
	return record
}

func appendNode(record []byte, node Node) []byte {
	record = appendField(record, node.Address())
	record = appendField(record, node.Supertag)
	record = appendField(record, node.ParentAddress())
	record = appendField(record, node.Place)
	values := slices.SortedFunc(slices.Values(node.Values), func(a, b Value) int { return cmp.Compare(a.Name, b.Name) })
	record = appendField(record, strconv.Itoa(len(values)))
	for _, value := range values {
		record = appendField(record, value.Name)
		record = appendField(record, value.Value)
	}
	record = appendField(record, node.Text)
	served := node.ServedAddresses()
	record = appendField(record, strconv.Itoa(len(served)))
	for _, address := range served {
		record = appendField(record, address)
	}
	return record
}

func appendField(record []byte, field string) []byte {
	record = strconv.AppendInt(record, int64(len(field)), 10)
	record = append(record, ' ')
	return append(record, field...)
}

// Digest is "sha256:" and the 64 lower-case hex digits of the SHA-256 of record.
func Digest(record []byte) string {
	sum := sha256.Sum256(record)
	return "sha256:" + hex.EncodeToString(sum[:])
}
