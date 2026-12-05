// Package explaintest reads an `EXPLAIN (FORMAT JSON)` plan tree for the things every
// index-pinning test in this module asks it: whether a named relation is sequentially scanned
// anywhere in the plan, whether any scan in it reads a relation without an index condition,
// which index each index scan reads through, under which condition, which relations the plan
// reads at all, how often each and under which subplan (Scans), every node with the conditions
// it tests, what an analyzed plan measured of it, the rows its Filter, a join's Join Filter and
// a bitmap heap scan's index recheck removed each time it ran among them, the shared buffers it
// and the nodes under it hit and read, the position of the node it is directly under, the name of
// the subplan it begins (a CTE's plan is `CTE <name>`) and the output list a VERBOSE plan prints
// of it (Nodes), with each node's children and subtree read from those positions (Children,
// Subtree), each bitmap heap scan with the bitmap it reads its rows through (BitmapHeapScans),
// each scan with the relation it reads, a Bitmap Index Scan's being its bitmap heap scan's,
// and the rows it read of it (ScanReads), the ways a plan reads one relation (ReadsOf), and
// the scans of one relation no index condition keys (ScansWithoutIndexCondOf). It also
// answers, from the catalog, the first key column of a named index and whether a scan's
// condition names it, which is what tells a read served by an index from one that
// reads the whole index and filters it, and it holds a whole plan to that (RequireIndexKeyed)
// and builds the generic plan a prepared statement settles on, which is the
// plan an index is lost in, explained (GenericPlan) or run and measured (AnalyzedGenericPlan),
// runs a statement with sequential scans off and measures the plan it read its rows by
// (AnalyzedPlan), measures the plan made for a statement's values under the caller's own settings
// (AnalyzedPlanUnder), writes a plan's shape for a test's log (Outline), and logs that shape with
// the shared buffers the plan's top node hit and read and each index scan's condition (LogPlan). A
// test that holds such a plan to a check it writes itself holds the same check to failing a
// control's plan (RequireControlFails). For a statement over a batch of rows (batch.go) it runs
// the statement a writer sent, after the statements it sent first, under each plan-cache mode
// (ExplainAfter), and holds the analyzed plan to reading the batch once and each named table by a
// probe of one row's key (UnprobedReads, RequireEachRowProbedOnce), with a control that must fail
// it (RequireTheCheckFails), and it runs any statement under a plan-cache mode with the planner's
// own settings and explains it with the shared buffers each node hit and read (ExplainBuffered).
// RequireListReadOnce holds a plan to reading once the list a statement is given,
// RequireStatementReadsListOnce holds a statement's plan with its values and its generic plan to
// it, RequireJoinedOn holds a plan to matching rows by a key, and RequireJoinedOnAll holds one
// subplan of a plan to matching rows by several columns at once. The plan tests of many packages
// hold their plans to these checks, so they live here once rather than as a second (or third) hand
// copy of the same recursive walk; it is an ordinary package rather than a _test.go file because Go
// cannot share test-only code across packages (see internal/stacktest's identical reasoning).
package explaintest

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// indexScanTypes is every plan node that reads a relation through an index, and so every node
// that can carry an "Index Cond".
var indexScanTypes = []string{"Index Scan", "Index Only Scan", "Bitmap Index Scan"}

// planNode is what the checks below read of one "Plan" node of `EXPLAIN (FORMAT JSON)`: its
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
// index in, the output list a plan explained with VERBOSE prints of it (nil without VERBOSE), and
// its children.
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
		Parent: n.parent, SubplanName: n.SubplanName, Output: n.Output,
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

// matchConditions is the conditions n matches rows by: a hash join's Hash Cond, a merge join's
// Merge Cond, and an index scan's Index Cond where it carries one.
func (n planNode) matchConditions() []string {
	conditions := []string{n.HashCond, n.MergeCond}
	if n.IndexCond != nil {
		conditions = append(conditions, *n.IndexCond)
	}
	return conditions
}

// OnePlan is the one "Plan" node of raw, an `EXPLAIN (FORMAT JSON)` answer, which is what every
// check below is given. A statement explains to a top-level array of one plan, so an answer
// holding any other number is the explain the caller did not ask for, and the whole answer is
// printed with the refusal.
func OnePlan(t testing.TB, raw []byte) json.RawMessage {
	t.Helper()
	var plans []struct {
		Plan json.RawMessage `json:"Plan"`
	}
	if err := json.Unmarshal(raw, &plans); err != nil {
		t.Fatalf("decode the explain answer: %v", err)
	}
	if len(plans) != 1 {
		t.Fatalf("explain answered %d plans; want one:\n%s", len(plans), raw)
	}
	return plans[0].Plan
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

// SeqScansRelation reports whether planJSON — one "Plan" node of `EXPLAIN (FORMAT JSON)`'s
// top-level array — contains a "Seq Scan" node naming relation, at any depth.
func SeqScansRelation(t testing.TB, planJSON json.RawMessage, relation string) bool {
	t.Helper()
	for _, node := range planNodes(t, planJSON) {
		if node.NodeType == "Seq Scan" && node.RelationName == relation {
			return true
		}
	}
	return false
}

// IndexScan is one index-reading node of a plan, with what a caller needs to judge the read: the
// node type, the relation (empty on a "Bitmap Index Scan", which reports only its index), the
// index the node reads through, and the index condition the plan wrote, empty when the node
// carries none.
type IndexScan struct {
	NodeType string
	Relation string
	Index    string
	Cond     string
}

// String names the scan as a failure message cites it, the way ScansWithoutIndexCond names one.
func (s IndexScan) String() string {
	return describeScan(s.NodeType, s.Relation, s.Index)
}

// IndexScans names every index scan in planJSON — one "Plan" node of `EXPLAIN (FORMAT JSON)`'s
// top-level array — at any depth, in the order the walk meets them. ScansWithoutIndexCond holds
// a scan to having some index condition; whether that condition keys the index's own first
// column, the only column an index scan actually narrows on, is a question the catalog answers,
// so a caller that asks it reads each scan's index and condition from here and judges the pair
// itself.
func IndexScans(t testing.TB, planJSON json.RawMessage) []IndexScan {
	t.Helper()
	var scans []IndexScan
	for _, node := range planNodes(t, planJSON) {
		if !slices.Contains(indexScanTypes, node.NodeType) {
			continue
		}
		scan := IndexScan{NodeType: node.NodeType, Relation: node.RelationName, Index: node.IndexName}
		if node.IndexCond != nil {
			scan.Cond = *node.IndexCond
		}
		scans = append(scans, scan)
	}
	return scans
}

// ScansWithoutIndexCond names every scan in planJSON — one "Plan" node of `EXPLAIN (FORMAT
// JSON)`'s top-level array — that reads a relation no index condition keys, at any depth: a
// "Seq Scan", and an "Index Scan", "Index Only Scan" or "Bitmap Index Scan" carrying no "Index
// Cond". A statement written to reach every table through an index is held to that by its plan,
// and such a scan is a read no index serves. Each name carries the node type, the relation and
// the index the node reports, so a failure says which read is unkeyed rather than only that one
// is.
func ScansWithoutIndexCond(t testing.TB, planJSON json.RawMessage) []string {
	t.Helper()
	var unkeyed []string
	for _, node := range planNodes(t, planJSON) {
		if unkeyedScan(node) {
			unkeyed = append(unkeyed, describeScan(node.NodeType, node.RelationName, node.IndexName))
		}
	}
	return unkeyed
}

// ScansWithoutIndexCondOf is ScansWithoutIndexCond narrowed to the scans of relation, a "Bitmap
// Index Scan" read as a scan of the relation its bitmap heap scan reads (scanRelation). A Bitmap
// Index Scan names its index and no relation, so a check that matched each node's own relation
// against relation would pass over every one of them, an unkeyed one too: a partial index whose
// predicate is the read's own condition is read whole in just such a scan, with no "Index Cond"
// (testdata/bitmap_or_scan_reads.json).
func ScansWithoutIndexCondOf(t testing.TB, planJSON json.RawMessage, relation string) []string {
	t.Helper()
	nodes := planNodes(t, planJSON)
	var unkeyed []string
	for at, node := range nodes {
		if unkeyedScan(node) && scanRelation(nodes, at) == relation {
			unkeyed = append(unkeyed, describeScan(node.NodeType, node.RelationName, node.IndexName))
		}
	}
	return unkeyed
}

// unkeyedScan reports whether node reads what it scans with no index condition keying the read:
// it is a "Seq Scan", or an index scan carrying no "Index Cond".
func unkeyedScan(node planNode) bool {
	return node.NodeType == "Seq Scan" || (slices.Contains(indexScanTypes, node.NodeType) && node.IndexCond == nil)
}

// scanRelation is the relation the node at position at of nodes, planNodes' walk, reads: the one
// it names, or, for a "Bitmap Index Scan", which names only its index, the one named by the
// "Bitmap Heap Scan" its bitmap feeds (bitmapHeapScanOf). It is empty for a node that reads no
// relation.
func scanRelation(nodes []planNode, at int) string {
	if nodes[at].NodeType != "Bitmap Index Scan" {
		return nodes[at].RelationName
	}
	heap := bitmapHeapScanOf(nodes, at)
	if heap < 0 {
		return ""
	}
	return nodes[heap].RelationName
}

// bitmapHeapScanOf is the position in nodes, planNodes' walk, of the "Bitmap Heap Scan" whose
// bitmap the "Bitmap Index Scan" at position at feeds, directly or through the "BitmapAnd" and
// "BitmapOr" nodes that combine it with other bitmaps, and -1 where it feeds none. A scan's bitmap
// is its one child of parent relationship Outer, and a BitmapAnd or BitmapOr holds the bitmaps it
// combines as its children of parent relationship Member, so the index scan climbs Member children
// to an Outer child of a Bitmap Heap Scan (BitmapHeapScans).
func bitmapHeapScanOf(nodes []planNode, at int) int {
	for at >= 0 && nodes[at].ParentRelationship == "Member" {
		at = nodes[at].parent
	}
	if at < 0 || nodes[at].ParentRelationship != "Outer" {
		return -1
	}
	heap := nodes[at].parent
	if heap < 0 || nodes[heap].NodeType != "Bitmap Heap Scan" {
		return -1
	}
	return heap
}

// Scan is one node of a plan that reads a relation: which relation, through which index (empty
// when the node names none), under which subplan (empty: none, so the node runs with the plan
// rather than once per row of what drives it), how many times it ran and how many rows it
// answered each time. Loops and Rows are what `EXPLAIN (ANALYZE)` measured and are 0 in a plan
// explained without it, so a caller that reads them explains with ANALYZE.
type Scan struct {
	Relation, Index, Subplan string
	Loops, Rows              float64
}

// Scans names every scan of a relation in planJSON — one "Plan" node of `EXPLAIN (FORMAT
// JSON)`'s top-level array — at any depth, in the order the walk meets them. A statement
// written to touch only what it must is held to that by its plan: which relations it reads at
// all, which of them it reads more than once or once per row of another, and how many rows the
// read it is driven by answered.
func Scans(t testing.TB, planJSON json.RawMessage) []Scan {
	t.Helper()
	var scans []Scan
	for _, node := range planNodes(t, planJSON) {
		if node.RelationName == "" {
			continue
		}
		scans = append(scans, Scan{
			Relation: node.RelationName, Index: node.IndexName, Subplan: node.subplan,
			Loops: node.ActualLoops, Rows: node.ActualRows,
		})
	}
	return scans
}

// ScanRead is one node of an analyzed plan that reads a relation (ScanReads): the node, the
// relation it reads, and RowsRead, the rows it read of it, Loops × (Rows + RowsRemovedByFilter +
// RowsRemovedByIndexRecheck): every row it answered and every row its Filter or a bitmap heap
// scan's recheck removed, over every time it ran. A scan that answers a handful of rows can read
// thousands and filter them away, so a read held to reading only the rows it answers for is held
// to a bound on RowsRead rather than on Rows.
type ScanRead struct {
	Node     Node
	Relation string
	RowsRead float64
}

// String names the read as a test's log cites it: the node, the rows it read and their relation.
func (r ScanRead) String() string {
	return fmt.Sprintf("%s read %.0f rows of %s", r.Node, r.RowsRead, r.Relation)
}

// ScanReads is every node of planJSON — one "Plan" node of `EXPLAIN (ANALYZE, FORMAT JSON)`'s
// top-level array — that reads a relation, at any depth, in the order the walk meets them, each
// with the rows it read (ScanRead): every node that names a relation, as Scans reads them, and
// every "Bitmap Index Scan", read as a read of the relation its bitmap heap scan reads
// (scanRelation), so a bound on a relation's reads holds the index half of a bitmap scan of it
// too.
func ScanReads(t testing.TB, planJSON json.RawMessage) []ScanRead {
	t.Helper()
	nodes := planNodes(t, planJSON)
	var reads []ScanRead
	for at, node := range nodes {
		relation := scanRelation(nodes, at)
		if relation == "" {
			continue
		}
		reads = append(reads, ScanRead{
			Node: node.asNode(), Relation: relation,
			RowsRead: node.ActualLoops * (node.ActualRows + node.RowsRemovedByFilter + node.RowsRemovedByIndexRecheck),
		})
	}
	return reads
}

// ReadsOf is how planJSON — one "Plan" node of `EXPLAIN (FORMAT JSON)`'s top-level array — reads
// relation, each way once and in byte order, from the reads ScanReads answers of it: the index
// each index scan of it reads, a Bitmap Index Scan's among them, which ScanReads reads as a scan of
// its bitmap heap scan's relation, and the node type of any other read of it, a Seq Scan among
// them. A Bitmap Heap Scan of it is left out, since the Bitmap Index Scans its bitmap is built from
// name the indexes it reads relation through. A whole read of an index is an index scan too, so a
// check that one index serves a read names that index rather than asking for any index scan.
func ReadsOf(t testing.TB, planJSON json.RawMessage, relation string) []string {
	t.Helper()
	var reads []string
	for _, read := range ScanReads(t, planJSON) {
		switch {
		case read.Relation != relation || read.Node.Type == "Bitmap Heap Scan":
		case slices.Contains(indexScanTypes, read.Node.Type):
			reads = append(reads, read.Node.Index)
		default:
			reads = append(reads, read.Node.Type)
		}
	}
	slices.Sort(reads)
	return slices.Compact(reads)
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
	Output                                              []string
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

// RequireListReadOnce holds plan, one "Plan" node of `EXPLAIN (FORMAT JSON)`'s top-level array,
// to reading the list its statement is given once, and fails t naming subject, the statement and
// the plan under test, and printing the plan's Outline where it does not. A list is an array the
// statement takes as a parameter and reads as rows: a "Function Scan" of unnest (one of
// `unnest($1)` names the function, and one of `unnest($1, $2)`, of several arrays, names none),
// or a scan of one of ctes, the CTEs a form of the statement holds the list in. The plan reads it
// once where
//   - no scan of it, nor any read of a table, runs under a SubPlan, which runs once for each row
//     that tests it, as `not in (select … from <the list>)` does;
//   - no scan of it is on the inner side of a nested loop, which runs that side again for each
//     row of its outer one;
//   - the statement filters by it as a SetOp Except over it, which reads each side once, or as a
//     hash or merge anti-join over it.
//
// A statement that tests each row against the array itself, as `<> all($1)` or `not (… =
// any($1))` do, reads no list at all, and so filters by it as neither.
func RequireListReadOnce(t testing.TB, plan json.RawMessage, subject string, ctes ...string) {
	t.Helper()
	nodes := planNodes(t, plan)
	var lists []int
	for i, node := range nodes {
		if node.NodeType == "Function Scan" && (node.FunctionName == "" || node.FunctionName == "unnest") ||
			node.NodeType == "CTE Scan" && slices.Contains(ctes, node.CTEName) {
			lists = append(lists, i)
		}
	}
	for i, node := range nodes {
		if node.subplan != "" && (slices.Contains(lists, i) || node.RelationName != "") {
			t.Errorf("%s: %s runs under %s, once for each row that tests it:\n%s", subject, outlineName(node), node.subplan, Outline(t, plan))
		}
	}
	filtered := false
	for top, node := range nodes {
		except := node.NodeType == "SetOp" && node.Command == "Except"
		anti := (node.NodeType == "Hash Join" || node.NodeType == "Merge Join") && (node.JoinType == "Anti" || node.JoinType == "Right Anti")
		for _, list := range lists {
			side := childOn(nodes, list, top)
			if side < 0 {
				continue
			}
			if node.NodeType == "Nested Loop" && nodes[side].ParentRelationship == "Inner" {
				t.Errorf("%s: %s is on the inner side of a nested loop, which runs it again for each row of the outer one:\n%s",
					subject, outlineName(nodes[list]), Outline(t, plan))
			}
			filtered = filtered || except || anti
		}
	}
	if !filtered {
		t.Errorf("%s: the statement filters by its list as neither a SetOp Except over it nor a hash or merge anti-join (it reads %d scans of a list):\n%s",
			subject, len(lists), Outline(t, plan))
	}
}

// childOn is the child of nodes[top] that nodes[i] is under, i itself where it is that child, or
// -1 where it is not under top.
func childOn(nodes []planNode, i, top int) int {
	for ; i >= 0; i = nodes[i].parent {
		if nodes[i].parent == top {
			return i
		}
	}
	return -1
}

// RequireStatementReadsListOnce explains statement in tx, which its caller set up as the write
// that runs it does, twice: with arguments, and under the generic plan a statement pgx caches can
// settle on after its fifth run (GenericPlan, prepared with parameters and explained with
// literals). It holds each plan to reading its list once (RequireListReadOnce, ctes the CTEs a
// form of the statement holds the list in), naming name, logs both plans' Outline, and answers
// both plans for any check of its caller's own.
func RequireStatementReadsListOnce(t testing.TB, ctx context.Context, tx pgx.Tx, name, statement string, arguments []any,
	parameters, literals []string, ctes ...string) (valued, generic json.RawMessage) {
	t.Helper()
	var raw []byte
	if err := tx.QueryRow(ctx, "explain (format json) "+statement, arguments...).Scan(&raw); err != nil {
		t.Fatalf("explain %s: %v", name, err)
	}
	valued = OnePlan(t, raw)
	generic = GenericPlan(t, ctx, tx, pgx.Identifier{name}.Sanitize(), statement, parameters, literals)
	RequireListReadOnce(t, valued, name+" with the values", ctes...)
	RequireListReadOnce(t, generic, name+" under the generic plan", ctes...)
	t.Logf("%s, with the values:\n%s\nunder the generic plan:\n%s", name, Outline(t, valued), Outline(t, generic))
	return valued, generic
}

// RequireJoinedOn holds plan, one "Plan" node of `EXPLAIN (FORMAT JSON)`'s top-level array, to
// matching rows by key, a column as the plan writes it (`k.day`), as a key: a hash join's Hash
// Cond or a merge join's Merge Cond names it, or an index scan's Index Cond does. A join that
// tests key in its Join Filter instead tests it on every pair of rows its other conditions match,
// each row of one side against all of the other's where it has none. It fails t naming subject,
// and printing the plan's Outline, where no node matches rows by key.
func RequireJoinedOn(t testing.TB, plan json.RawMessage, subject, key string) {
	t.Helper()
	names := regexp.MustCompile(`(^|[^\w.])` + regexp.QuoteMeta(key) + `(\W|$)`)
	for _, node := range planNodes(t, plan) {
		if slices.ContainsFunc(node.matchConditions(), names.MatchString) {
			return
		}
	}
	t.Errorf("%s: no hash or merge join, nor any index scan, matches rows by %s:\n%s", subject, key, Outline(t, plan))
}

// RequireJoinedOnAll holds the part of plan, one "Plan" node of `EXPLAIN (FORMAT JSON)`'s top-level
// array, that runs as the subplan named subplan (a CTE's is `CTE <name>`) to matching rows by every
// column of columns at one node: one hash join's Hash Cond or merge join's Merge Cond names each of
// them, or one index scan's Index Cond does. A column is a bare name (`day`), found in a condition
// outside its string literals however the plan qualifies it (`e_1.day`, `day`), since the
// deparser picks a join's aliases. A join that matches by some of the columns and tests the rest
// in its Join Filter tests those on every pair of rows the others match: a merge join on a project
// alone tests each of its rows' day against every day of that project. It fails t naming subject,
// and printing the plan's Outline, where no node of the subplan matches rows by all of columns, or
// where plan runs no subplan of that name.
func RequireJoinedOnAll(t testing.TB, plan json.RawMessage, subject, subplan string, columns ...string) {
	t.Helper()
	nodes := planNodes(t, plan)
	top := slices.IndexFunc(nodes, func(node planNode) bool { return node.SubplanName == subplan })
	if top < 0 {
		t.Errorf("%s: the plan runs no subplan %s:\n%s", subject, subplan, Outline(t, plan))
		return
	}
	names := make([]*regexp.Regexp, len(columns))
	for i, column := range columns {
		names[i] = regexp.MustCompile(`(^|\W)` + regexp.QuoteMeta(column) + `(\W|$)`)
	}
	for i, node := range nodes {
		if i != top && childOn(nodes, i, top) < 0 {
			continue
		}
		for _, condition := range node.matchConditions() {
			condition = stringLiteral.ReplaceAllString(condition, "''")
			if !slices.ContainsFunc(names, func(name *regexp.Regexp) bool { return !name.MatchString(condition) }) {
				return
			}
		}
	}
	t.Errorf("%s: no hash or merge join, nor any index scan, of %s matches rows by %s at once:\n%s",
		subject, subplan, strings.Join(columns, " and "), Outline(t, plan))
}

// Outline is plan's nodes, one a line, each indented under the node it is directly under: its
// side of that node, its type, its kind of join or set operation, what it reads under which name,
// and the subplan it runs under. It is what a test logs of a plan it judges by its shape, and
// prints where the shape fails, rather than the whole JSON, which writes out every array a plan
// with the values was given.
func Outline(t testing.TB, plan json.RawMessage) string {
	t.Helper()
	nodes := planNodes(t, plan)
	depths, lines := make([]int, len(nodes)), make([]string, len(nodes))
	for i, node := range nodes {
		side := ""
		if node.parent >= 0 {
			depths[i] = depths[node.parent] + 1
			side = node.ParentRelationship + ": "
		}
		lines[i] = strings.Repeat("  ", depths[i]) + side + outlineName(node)
	}
	return strings.Join(lines, "\n")
}

// LogPlan logs plan under label for a test that judges it: the shared buffers its top node, and so
// the whole statement, hit and read and their total, its Outline, and each index scan with its
// condition (IndexScans).
func LogPlan(t testing.TB, label string, plan json.RawMessage) {
	t.Helper()
	top := planNodes(t, plan)[0]
	var scans []string
	for _, scan := range IndexScans(t, plan) {
		scans = append(scans, fmt.Sprintf("%s: %s", scan, cmp.Or(scan.Cond, "no index condition")))
	}
	hit, read := top.SharedHitBlocks, top.SharedReadBlocks
	t.Logf("%s: top-node shared buffers hit=%.0f read=%.0f total=%.0f\n%s\n%s",
		label, hit, read, hit+read, Outline(t, plan), strings.Join(scans, "\n"))
}

// outlineName names node as Outline and RequireListReadOnce cite it: its type, its kind of join
// or set operation, the relation, function or CTE it reads and the name the statement gives that,
// and the subplan it runs under.
func outlineName(node planNode) string {
	name := node.NodeType
	if node.JoinType != "" {
		name += " (" + node.JoinType + ")"
	}
	if node.Command != "" {
		name += " " + node.Command
	}
	read := cmp.Or(node.RelationName, node.FunctionName, node.CTEName)
	if read != "" {
		name += " on " + read
	}
	if node.Alias != "" && node.Alias != read {
		name += " " + node.Alias
	}
	if node.subplan != "" {
		name += " [" + node.subplan + "]"
	}
	return name
}

// BitmapHeapScan is one "Bitmap Heap Scan" of a plan with the bitmap it reads its rows through:
// the scan itself; Bitmap, the node directly under it that builds the bitmap, a "Bitmap Index
// Scan" of one index or a "BitmapOr" or "BitmapAnd" that combines the bitmaps under it; and
// BitmapIndexScans, every "Bitmap Index Scan" that bitmap is built from, in the order the walk
// meets them.
type BitmapHeapScan struct {
	Scan, Bitmap     Node
	BitmapIndexScans []Node
}

// OrOf reports whether s reads its rows through a BitmapOr whose Bitmap Index Scans read each of
// indexes, among any others.
func (s BitmapHeapScan) OrOf(indexes ...string) bool {
	if s.Bitmap.Type != "BitmapOr" {
		return false
	}
	for _, index := range indexes {
		if !slices.ContainsFunc(s.BitmapIndexScans, func(scan Node) bool { return scan.Index == index }) {
			return false
		}
	}
	return true
}

// BitmapHeapScans is every "Bitmap Heap Scan" of relation in planJSON — one "Plan" node of
// `EXPLAIN (FORMAT JSON)`'s top-level array — at any depth, in the order the walk meets them,
// each with its bitmap. A statement written to read a relation by one bitmap over several
// indexes is held to that by these: which node builds each scan's bitmap, and which indexes it
// reads. A scan's bitmap is its one child of parent relationship Outer, any other child being a
// subplan its conditions run; a "BitmapOr" or "BitmapAnd" holds the bitmaps it combines as its
// children of parent relationship Member, so the bitmap's index scans are the Bitmap Index Scans
// reached from the scan's Outer child through Member children alone.
func BitmapHeapScans(t testing.TB, planJSON json.RawMessage, relation string) []BitmapHeapScan {
	t.Helper()
	nodes := planNodes(t, planJSON)
	var scans []BitmapHeapScan
	// scanAt is the place in scans of the Bitmap Heap Scan at each position of the walk that
	// holds one of relation. The walk meets a node before its children, so a scan is in it before
	// any node of its bitmap is read.
	scanAt := map[int]int{}
	for position, node := range nodes {
		if node.NodeType == "Bitmap Heap Scan" && node.RelationName == relation {
			scanAt[position] = len(scans)
			scans = append(scans, BitmapHeapScan{Scan: node.asNode()})
			continue
		}
		if node.ParentRelationship == "Outer" {
			if at, ok := scanAt[node.parent]; ok {
				scans[at].Bitmap = node.asNode()
			}
		}
		if node.NodeType != "Bitmap Index Scan" {
			continue
		}
		if at, ok := scanAt[bitmapHeapScanOf(nodes, position)]; ok {
			scans[at].BitmapIndexScans = append(scans[at].BitmapIndexScans, node.asNode())
		}
	}
	return scans
}

// describeScan names one scan node as a failure message cites it. A Bitmap Index Scan reports no
// relation and a Seq Scan no index, so each part is left out when the plan does not carry it.
func describeScan(nodeType, relation, index string) string {
	description := nodeType
	if relation != "" {
		description += " on " + relation
	}
	if index != "" {
		description += " using " + index
	}
	return description
}

// Queryer is the one call the catalog reads below need, shared by a pool and a transaction.
type Queryer interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}

// IndexKeys reads the first key column of each index a plan names, which is the one column an
// index scan narrows on: a scan whose condition names a column its index does not lead with
// reads the whole index and filters it, and carries an "Index Cond" all the same. Each index is
// read from the catalog once and kept, since one test reads the same indexes over and over.
type IndexKeys struct {
	queryer Queryer
	keys    map[string]string
}

// NewIndexKeys reads its indexes through queryer.
func NewIndexKeys(queryer Queryer) *IndexKeys {
	return &IndexKeys{queryer: queryer, keys: map[string]string{}}
}

// FirstKey is the first key column of the index named index, as the index itself declares it: a
// plain column reads `session_id`, and an expression index reads its expression,
// `((ask_id)::text)`.
func (k *IndexKeys) FirstKey(t testing.TB, index string) string {
	t.Helper()
	if definition, ok := k.keys[index]; ok {
		return definition
	}
	var definition string
	statement := `select pg_get_indexdef(c.oid, 1, true) from pg_class c where c.relname = $1`
	if err := k.queryer.QueryRow(context.Background(), statement, index).Scan(&definition); err != nil {
		t.Fatalf("read the first key column of %s: %v", index, err)
	}
	k.keys[index] = definition
	return definition
}

// indexKeyNoise matches what a first key column's definition writes that names no column: a
// string literal, and the type a cast names.
var indexKeyNoise = regexp.MustCompile(`'[^']*'|::"?[a-z_][a-z0-9_]*"?`)

// indexKeyWord matches one lower-case identifier of a key definition or of a plan's Index Cond.
// A keyword Postgres deparses is upper case and so matches nothing, and a word of a longer
// identifier is not one of these: `parent` does not match inside `parent_key`.
var indexKeyWord = regexp.MustCompile(`[a-z_][a-z0-9_]*`)

// CondNamesFirstKey reports whether cond, a scan's Index Cond, reads firstKey, its index's first
// key column as FirstKey reads it. The two are compared by the identifiers of the key rather
// than as strings, because the plan writes the same expression its own way: it qualifies each
// column with the query's alias and spaces and casts as it likes, so the names are all the two
// spellings share. Dropping the string literals and cast types of the key definition leaves its
// columns and its lower-case function names, and one of those appearing as a whole word of cond
// is the scan reading the key.
func CondNamesFirstKey(cond, firstKey string) bool {
	words := indexKeyWord.FindAllString(cond, -1)
	for _, identifier := range indexKeyWord.FindAllString(indexKeyNoise.ReplaceAllString(firstKey, " "), -1) {
		if slices.Contains(words, identifier) {
			return true
		}
	}
	return false
}

// AnyIndex is RequireIndexKeyed's index for a plan held to no index in particular: every index
// scan of it is held to the first key column of whatever index it reads, and a plan holding no
// index scan at all is no failure.
const AnyIndex = ""

// CondRule is what RequireIndexKeyed makes of a scan carrying no index condition at all.
type CondRule int

const (
	// CondRequired fails such a scan: it reads the whole of its index.
	CondRequired CondRule = iota
	// CondOptional leaves it to the caller: a read whose index is partial on the read's own
	// filter wants the whole of that index, and a caller that has already named every unkeyed
	// read through ScansWithoutIndexCond would otherwise name it twice.
	CondOptional
)

// RequireIndexKeyed holds every index scan of plan that reads through index to that index's own
// first key column, the one column an index scan narrows on: a scan whose condition names a
// column its index does not lead with reads the whole index and filters it, and carries an
// "Index Cond" all the same. A plan that searches index nowhere is a failure too, since a read
// pinned to an index that no longer reaches it would otherwise pass this check in silence; pass
// AnyIndex to hold each scan to its own index instead and require none. Every failure names
// subject, the read under test, and prints the plan.
func (k *IndexKeys) RequireIndexKeyed(t testing.TB, plan json.RawMessage, index, subject string, rule CondRule) {
	t.Helper()
	searched := false
	for _, scan := range IndexScans(t, plan) {
		if index != AnyIndex && scan.Index != index {
			continue
		}
		searched = true
		if scan.Cond == "" {
			if rule == CondRequired {
				t.Errorf("%s reads all of %s, under no index condition:\n%s", subject, scan.Index, plan)
			}
			continue
		}
		if firstKey := k.FirstKey(t, scan.Index); !CondNamesFirstKey(scan.Cond, firstKey) {
			t.Errorf("%s reads %s on `%s`, which names nothing of that index's first key column `%s`:\n%s",
				subject, scan, scan.Cond, firstKey, plan)
		}
	}
	if index != AnyIndex && !searched {
		t.Errorf("%s searches no %s:\n%s", subject, index, plan)
	}
}

// Session is what GenericPlan and AnalyzedGenericPlan need of their connection: a way to open a
// transaction, and to run a statement outside the one it opens. Both a *pgxpool.Conn and a pgx.Tx
// are one.
type Session interface {
	Begin(ctx context.Context) (pgx.Tx, error)
	Exec(ctx context.Context, sql string, arguments ...any) (pgconn.CommandTag, error)
}

// GenericPlan is the plan Postgres builds for statement without knowing the values it will be
// executed with, the plan a prepared statement settles on. It is the plan at risk: an index
// whose eligibility depends on the bound value is lost there, and a fixture small enough for a
// test never reaches a generic plan on its own, so the mode is forced.
//
// The statement is prepared under name with the parameter types parameters, and EXECUTE takes
// no bind parameter, so literals are written into it. settings are the `set local` statements
// the plan is read under, the caller's own: sequential scans off is every caller's, and a plan
// the planner can hash or merge a whole relation into needs those two off as well. The prepared
// statement outlives the transaction that explains it and is deallocated by name on connection,
// the one connection that holds it.
//
// connection is a pooled connection, or a transaction its caller holds open: Begin on a
// transaction is a savepoint of it, so the plan is read under the settings that transaction set
// as well as settings, and the forced mode then lasts to that transaction's end.
func GenericPlan(
	t testing.TB,
	ctx context.Context,
	connection Session,
	name, statement string,
	parameters, literals []string,
	settings ...string,
) json.RawMessage {
	t.Helper()
	return explainGenericPlan(t, ctx, connection, "format json", true, name, statement, parameters, literals, settings)
}

// AnalyzedGenericPlan is GenericPlan's plan run and measured: the prepared statement is explained
// with ANALYZE and BUFFERS, so each node carries the loops and rows it ran and the shared buffers
// it hit and read (Nodes). ANALYZE executes the statement, so the transaction it runs in is
// rolled back rather than committed, and nothing the statement wrote is left behind. A prepared
// statement belongs to the session rather than to the transaction, so the rollback keeps it, and
// it is deallocated by name on connection after it, as GenericPlan's is.
func AnalyzedGenericPlan(
	t testing.TB,
	ctx context.Context,
	connection Session,
	name, statement string,
	parameters, literals []string,
	settings ...string,
) json.RawMessage {
	t.Helper()
	return explainGenericPlan(t, ctx, connection, "analyze, buffers, format json", false, name, statement, parameters, literals, settings)
}

// AnalyzedPlanUnder is the plan Postgres makes for statement with the values arguments, run and
// measured (EXPLAIN (ANALYZE, BUFFERS)) under settings, the `set local` statements the caller
// names (none: the planner's default settings), in a transaction of db that it rolls back. An
// EXPLAIN that binds its own parameters is planned for their values, a custom plan, the plan
// AnalyzedGenericPlan's forced mode leaves out. AnalyzedPlan is this plan under the one setting
// every small fixture needs, with the plan's text beside it.
func AnalyzedPlanUnder(t testing.TB, ctx context.Context, db Beginner, statement string, settings []string, arguments ...any) json.RawMessage {
	t.Helper()
	return OnePlan(t, analyzedPlan(t, ctx, db, statement, settings, arguments))
}

// analyzedPlan is the answer of `EXPLAIN (ANALYZE, BUFFERS, FORMAT JSON)` for statement with the
// values arguments, after the statements of settings, in a transaction of db that it rolls back,
// so nothing a setting changes or the statement writes outlasts it.
func analyzedPlan(t testing.TB, ctx context.Context, db Beginner, statement string, settings []string, arguments []any) []byte {
	t.Helper()
	tx, err := db.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the plan's transaction: %v", err)
	}
	defer tx.Rollback(ctx)
	for _, setting := range settings {
		if _, err := tx.Exec(ctx, setting); err != nil {
			t.Fatalf("%s: %v", setting, err)
		}
	}
	var raw []byte
	if err := tx.QueryRow(ctx, "explain (analyze, buffers, format json) "+statement, arguments...).Scan(&raw); err != nil {
		t.Fatalf("explain the statement: %v", err)
	}
	return raw
}

// controlFailures is the testing.TB a control's plan is run through a check by
// (RequireControlFails). It keeps each failure that the check reports through Errorf rather than
// failing the test, so the test can hold the check to failing the control. Every other call goes
// to the test, a fatal failure of the test's own making among them.
type controlFailures struct {
	testing.TB
	failures []string
}

func (f *controlFailures) Errorf(format string, args ...any) {
	f.failures = append(f.failures, fmt.Sprintf(format, args...))
}

// firstLines is the first line of each failure, which names the read without the plan it prints.
func (f *controlFailures) firstLines() []string {
	lines := make([]string, 0, len(f.failures))
	for _, failure := range f.failures {
		line, _, _ := strings.Cut(failure, "\n")
		lines = append(lines, line)
	}
	return lines
}

// RequireControlFails runs check, a check of plan that reports each failure through Errorf, on a
// controlFailures, and fails t where the check reports none, since the check would then be one
// that cannot fail. subject names the plan, control names the plan's part ("the control", or "a
// control" where there are several), and cannotTell is what such a check cannot tell apart: the
// failure says all three and prints plan. Where the check fails, as the control must, it logs the
// first line of each failure.
func RequireControlFails(t testing.TB, subject, control, cannotTell string, plan json.RawMessage, check func(testing.TB)) {
	t.Helper()
	failures := &controlFailures{TB: t}
	check(failures)
	lines := failures.firstLines()
	if len(lines) == 0 {
		t.Errorf("%s, %s, passes the check, so the check cannot tell %s:\n%s", subject, control, cannotTell, plan)
		return
	}
	t.Logf("%s fails the check, as the control must:\n  %s", subject, strings.Join(lines, "\n  "))
}

// explainGenericPlan is the body GenericPlan and AnalyzedGenericPlan share: it prepares statement
// under name, explains its EXECUTE with options under settings and plan_cache_mode
// force_generic_plan, commits the transaction it does that in where commit is set and rolls it
// back where it is not, deallocates the statement, and answers the plan.
func explainGenericPlan(
	t testing.TB,
	ctx context.Context,
	connection Session,
	options string,
	commit bool,
	name, statement string,
	parameters, literals, settings []string,
) json.RawMessage {
	t.Helper()
	tx, err := connection.Begin(ctx)
	if err != nil {
		t.Fatalf("begin %s's transaction: %v", name, err)
	}
	defer tx.Rollback(ctx)
	for _, setting := range append(slices.Clone(settings), "set local plan_cache_mode = force_generic_plan") {
		if _, err := tx.Exec(ctx, setting); err != nil {
			t.Fatalf("%s: %v", setting, err)
		}
	}
	if _, err := tx.Exec(ctx, "prepare "+name+" ("+strings.Join(parameters, ", ")+") as "+statement); err != nil {
		t.Fatalf("prepare %s: %v", name, err)
	}
	var raw []byte
	if err := tx.QueryRow(ctx, "explain ("+options+") execute "+name+"("+strings.Join(literals, ", ")+")").Scan(&raw); err != nil {
		t.Fatalf("explain %s: %v", name, err)
	}
	if commit {
		if err := tx.Commit(ctx); err != nil {
			t.Fatalf("commit %s's transaction: %v", name, err)
		}
	} else if err := tx.Rollback(ctx); err != nil {
		t.Fatalf("roll back %s's transaction: %v", name, err)
	}
	if _, err := connection.Exec(ctx, "deallocate "+name); err != nil {
		t.Fatalf("deallocate %s: %v", name, err)
	}
	return OnePlan(t, raw)
}

// AnalyzedPlan runs statement under `EXPLAIN (ANALYZE, BUFFERS, FORMAT JSON)` with sequential
// scans off, in a transaction of its own that is rolled back, and answers its one plan node for
// the checks above and the plan's text, which a failure prints. A test's fixtures hold a handful
// of rows, which is read fastest whole however a statement is written, so without that setting
// the planner answers a sequential scan whatever indexes exist and the plan says nothing about the
// statement; with it, a read that no index serves still shows up, as a sequential scan or a scan
// carrying no index condition. ANALYZE runs the statement, so the plan is the one that read the
// rows, with the buffers it touched; the rollback keeps a write it makes out of the database.
func AnalyzedPlan(t testing.TB, ctx context.Context, pool Beginner, statement string, arguments ...any) (json.RawMessage, string) {
	t.Helper()
	raw := analyzedPlan(t, ctx, pool, statement, []string{"set local enable_seqscan = off"}, arguments)
	return OnePlan(t, raw), string(raw)
}
