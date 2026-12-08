package explaintest

import (
	"encoding/json"
	"testing"
)

// planNode is what this package's checks read of one "Plan" node of `EXPLAIN (FORMAT JSON)`: its
// type, the relation and index it names, the index condition it carries - nil when it carries
// none, which is not the same as an empty one - the condition it tests every row it reads by
// (Filter) and the one a bitmap heap scan rechecks a row by, a join's type, the condition a hash
// or a merge join matches its two sides by (Hash Cond, Merge Cond) and the one a join tests each
// pair it joins by (Join Filter), the name of the subplan it begins and its place under its own
// parent, what an analyzed plan measured of it (its loops and the rows each answered, the rows an
// index-only scan fetched from the heap, and the rows its Filter, a join's Join Filter and a
// bitmap heap scan's index recheck removed each time it ran, all 0 in a plan explained without
// ANALYZE), the shared buffers it and the nodes under it hit and read (0 in a plan explained
// without BUFFERS), the CTE it scans, the function a function scan reads, the alias the statement
// gives what it reads, the set operation a SetOp node makes, the order an index scan reads its
// index in, the output list a plan explained with VERBOSE prints of it (nil without VERBOSE), its
// sort and group keys (Sort Key, Group Key), a WindowAgg's window definition (Window), and its
// children.
type planNode struct {
	NodeType                  string            `json:"Node Type"`
	RelationName              string            `json:"Relation Name"`
	IndexName                 string            `json:"Index Name"`
	IndexCond                 *string           `json:"Index Cond"`
	Filter                    string            `json:"Filter"`
	RecheckCond               string            `json:"Recheck Cond"`
	JoinType                  string            `json:"Join Type"`
	HashCond                  string            `json:"Hash Cond"`
	MergeCond                 string            `json:"Merge Cond"`
	JoinFilter                string            `json:"Join Filter"`
	SubplanName               string            `json:"Subplan Name"`
	ParentRelationship        string            `json:"Parent Relationship"`
	ActualLoops               float64           `json:"Actual Loops"`
	ActualRows                float64           `json:"Actual Rows"`
	HeapFetches               float64           `json:"Heap Fetches"`
	RowsRemovedByFilter       float64           `json:"Rows Removed by Filter"`
	RowsRemovedByJoinFilter   float64           `json:"Rows Removed by Join Filter"`
	RowsRemovedByIndexRecheck float64           `json:"Rows Removed by Index Recheck"`
	SharedHitBlocks           float64           `json:"Shared Hit Blocks"`
	SharedReadBlocks          float64           `json:"Shared Read Blocks"`
	CTEName                   string            `json:"CTE Name"`
	FunctionName              string            `json:"Function Name"`
	Alias                     string            `json:"Alias"`
	Command                   string            `json:"Command"`
	OrderBy                   string            `json:"Order By"`
	Output                    []string          `json:"Output"`
	SortKey                   []string          `json:"Sort Key"`
	GroupKey                  []string          `json:"Group Key"`
	Window                    string            `json:"Window"`
	Plans                     []json.RawMessage `json:"Plans"`

	// subplan is the subplan this node runs under, which the walk carries down from the node
	// that began it (nodesUnder), and so is no field of the plan's own JSON.
	subplan string
	// parent is the position in the walk of the node this one is directly under, -1 for the
	// root, which the walk records as it descends (nodesUnder).
	parent int
}

// asNode is n as the exported checks answer it, its index condition empty where it carries none.
func (n planNode) asNode() Node {
	found := Node{
		Type: n.NodeType, Relation: n.RelationName, Index: n.IndexName,
		CTE: n.CTEName, Alias: n.Alias, OrderBy: n.OrderBy, Subplan: n.subplan,
		Parent: n.parent, ParentRelationship: n.ParentRelationship, SubplanName: n.SubplanName,
		Output: n.Output, SortKey: n.SortKey, GroupKey: n.GroupKey, Window: n.Window,
		Loops: n.ActualLoops, Rows: n.ActualRows,
		Filter: n.Filter, RecheckCond: n.RecheckCond,
		JoinType: n.JoinType, HashCond: n.HashCond, MergeCond: n.MergeCond, JoinFilter: n.JoinFilter,
		HeapFetches:         n.HeapFetches,
		RowsRemovedByFilter: n.RowsRemovedByFilter, RowsRemovedByJoinFilter: n.RowsRemovedByJoinFilter,
		RowsRemovedByIndexRecheck: n.RowsRemovedByIndexRecheck,
		SharedHitBlocks:           n.SharedHitBlocks, SharedReadBlocks: n.SharedReadBlocks,
	}
	if n.IndexCond != nil {
		found.IndexCond = *n.IndexCond
	}
	return found
}

// planNodes flattens planJSON - one "Plan" node of `EXPLAIN (FORMAT JSON)`'s top-level array -
// into every node of the tree under it, each node before its children and each carrying the
// subplan it runs under and the position of its parent. Every check this package exports is a
// filter over this one walk, so the tree is descended in one place rather than once per check.
func planNodes(t testing.TB, planJSON json.RawMessage) []planNode {
	t.Helper()
	return nodesUnder(t, planJSON, "", -1, nil)
}

// nodesUnder is that walk of one node and the tree below it, appended to nodes, the walk so far,
// whose node at position parent the node is directly under (-1 for the root): a node whose
// parent relationship is SubPlan begins a subplan, and every node under it belongs to that one,
// since a plan under a subplan runs as often as the subplan does.
func nodesUnder(t testing.TB, planJSON json.RawMessage, subplan string, parent int, nodes []planNode) []planNode {
	t.Helper()
	var node planNode
	if err := json.Unmarshal(planJSON, &node); err != nil {
		t.Fatalf("decode plan node: %v", err)
	}
	if node.ParentRelationship == "SubPlan" {
		subplan = node.SubplanName
		if subplan == "" {
			subplan = node.NodeType
		}
	}
	node.subplan = subplan
	node.parent = parent
	position := len(nodes)
	nodes = append(nodes, node)
	for _, child := range node.Plans {
		nodes = nodesUnder(t, child, subplan, position, nodes)
	}
	return nodes
}

// Node is one node of a plan, whatever that node reads: its type, the relation, index and CTE
// it names (each empty when the node names none), the subplan it runs under (empty: none, so
// it runs with the plan rather than once per row of what drives it), where it sits in the tree,
// the conditions it tests, what `EXPLAIN (ANALYZE)` measured of it, 0 in a plan explained
// without ANALYZE, and what a VERBOSE plan says it outputs.
//
// Parent is the position in Nodes' answer of the node this one is directly under, -1 for the
// root, so a caller can climb from any node to the root or gather every node under one
// (Children, Subtree).
// SubplanName is the node's own "Subplan Name", the name of the subplan it begins: `CTE <name>`
// for the plan of a CTE, `InitPlan <n>` or `SubPlan <n>` for an init plan or a subplan, and
// empty for a node that begins none. It is not Subplan, which every node under a SubPlan
// carries down from the node that began it: SubplanName is the beginning node's alone, under
// whatever parent relationship it has, and a CTE's plan, which begins under the relationship
// InitPlan, has a SubplanName and leaves Subplan empty. Output is the node's output list as a
// plan explained with VERBOSE prints it, one expression per column in the plan's own text (a
// text literal reads `'document'::text`), and nil in a plan explained without VERBOSE.
// ParentRelationship is the node's own "Parent Relationship" (Outer, Inner, InitPlan, SubPlan
// and so on), not Relation, which names the relation it reads. SortKey and GroupKey are its
// "Sort Key" and "Group Key" expressions, and Window is a WindowAgg's window definition.
//
// Filter is the condition the node tests every row it reads by, IndexCond the one an index scan
// reads its index by, and RecheckCond the one a bitmap heap scan tests a row by where its bitmap
// cannot vouch for the row (a page the bitmap holds lossily, or an index that answers lossily).
// JoinType is a join's type (Inner, Left, Semi, Anti and so on), HashCond and MergeCond the
// condition a hash join and a merge join match their two sides by, and JoinFilter the one a join
// tests each pair it joins by. Each is the plan's own text, empty when the node carries none.
// Loops is how many times the node ran and Rows how many rows it answered each time; HeapFetches
// is how many rows an index-only scan fetched from the heap, since the visibility map did not mark
// their pages all-visible. RowsRemovedByFilter is how many rows the node's Filter removed each
// time it ran, RowsRemovedByJoinFilter how many rows a join's Join Filter removed each time it
// ran, and RowsRemovedByIndexRecheck how many rows a bitmap heap scan's Recheck Cond removed each
// time it ran, from the pages its bitmap held lossily (testdata/bitmap_recheck.json): each is the
// per-loop figure `EXPLAIN (ANALYZE)` prints ("Rows Removed by Filter", "Rows Removed by Join
// Filter", "Rows Removed by Index Recheck"), the rows removed over every loop divided by Loops and
// rounded to a whole number, and 0 where the node prints none, as a node carrying no such filter
// or recheck does. Alias is the name the statement gives the relation it reads, which a condition
// of another node spells that relation's columns with. OrderBy is the "Order By" an index scan
// prints for an ordered read of its index, as an HNSW index scan carries its distance there and no
// index condition, and empty where the node prints none.
//
// SharedHitBlocks and SharedReadBlocks are the shared buffers the node and every node under it
// hit in the cache and read into it, which a plan explained with the BUFFERS option carries, and
// 0 in a plan explained without it. A node's buffers therefore include its whole subtree's, and
// what a node read itself is its buffers less its children's. A CTE's plan is the exception to
// adding up: it runs as a CTE Scan of it pulls rows, so that scan's buffers include the CTE
// plan's as well, and the same blocks show under the CTE's plan and under the scan, though the
// statement read them once (testdata/verbose_buffers.json).
type Node struct {
	Type, Relation, Index, CTE, Alias, OrderBy, Subplan string
	Parent                                              int
	SubplanName                                         string
	ParentRelationship                                  string
	Output                                              []string
	SortKey, GroupKey                                   []string
	Window                                              string
	Loops, Rows                                         float64
	Filter, IndexCond, RecheckCond                      string
	JoinType, HashCond, MergeCond, JoinFilter           string
	HeapFetches                                         float64
	RowsRemovedByFilter, RowsRemovedByJoinFilter        float64
	RowsRemovedByIndexRecheck                           float64
	SharedHitBlocks, SharedReadBlocks                   float64
}

// String names the node as a failure message cites it: its type, and whichever of the relation,
// the index and the CTE it names.
func (n Node) String() string {
	description := describeScan(n.Type, n.Relation, n.Index)
	if n.CTE != "" {
		description += " on " + n.CTE
	}
	return description
}

// Nodes is every node of planJSON — one "Plan" node of `EXPLAIN (FORMAT JSON)`'s top-level
// array — at any depth, in the order the walk meets them. Scans is this walk narrowed to the
// nodes that name a relation; a caller reads the whole of it when the node it must judge reads
// no relation at all, as a "CTE Scan" does: a CTE scanned more than once is a side the
// statement pays for per row of whatever drives it, and its loops are the only place the plan
// says so (store.TestTheEmbeddingProjectKeyBatchReadsOneBoundedIndexScan).
func Nodes(t testing.TB, planJSON json.RawMessage) []Node {
	t.Helper()
	var nodes []Node
	for _, node := range planNodes(t, planJSON) {
		nodes = append(nodes, node.asNode())
	}
	return nodes
}

// Children is each node's children in nodes, Nodes' answer, by position: children[at] lists the
// nodes directly under the node at position at (their Parent), in the order the plan lists them.
func Children(nodes []Node) [][]int {
	children := make([][]int, len(nodes))
	for at, node := range nodes {
		if node.Parent >= 0 {
			children[node.Parent] = append(children[node.Parent], at)
		}
	}
	return children
}

// Subtree is root and every node below it in nodes, Nodes' answer, in walk order. The walk lists
// each node right before the nodes below it, so they are the run of nodes after root whose parent
// is root or comes after it; the first node after that run is a child of one of root's ancestors,
// which all come before root.
func Subtree(nodes []Node, root int) []int {
	subtree := []int{root}
	for at := root + 1; at < len(nodes) && nodes[at].Parent >= root; at++ {
		subtree = append(subtree, at)
	}
	return subtree
}
