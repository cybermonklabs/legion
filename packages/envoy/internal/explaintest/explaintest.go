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

var indexScanTypes = []string{"Index Scan", "Index Only Scan", "Bitmap Index Scan"}

type planNode struct {
	NodeType                  string     `json:"Node Type"`
	RelationName              string     `json:"Relation Name"`
	IndexName                 string     `json:"Index Name"`
	IndexCond                 *string    `json:"Index Cond"`
	Filter                    string     `json:"Filter"`
	RecheckCond               string     `json:"Recheck Cond"`
	JoinType                  string     `json:"Join Type"`
	HashCond                  string     `json:"Hash Cond"`
	MergeCond                 string     `json:"Merge Cond"`
	JoinFilter                string     `json:"Join Filter"`
	SubplanName               string     `json:"Subplan Name"`
	ParentRelationship        string     `json:"Parent Relationship"`
	ActualLoops               float64    `json:"Actual Loops"`
	ActualRows                float64    `json:"Actual Rows"`
	HeapFetches               float64    `json:"Heap Fetches"`
	RowsRemovedByFilter       float64    `json:"Rows Removed by Filter"`
	RowsRemovedByJoinFilter   float64    `json:"Rows Removed by Join Filter"`
	RowsRemovedByIndexRecheck float64    `json:"Rows Removed by Index Recheck"`
	SharedHitBlocks           float64    `json:"Shared Hit Blocks"`
	SharedReadBlocks          float64    `json:"Shared Read Blocks"`
	TempWrittenBlocks         float64    `json:"Temp Written Blocks"`
	CTEName                   string     `json:"CTE Name"`
	FunctionName              string     `json:"Function Name"`
	FunctionCall              string     `json:"Function Call"`
	Alias                     string     `json:"Alias"`
	Command                   string     `json:"Command"`
	OrderBy                   string     `json:"Order By"`
	Output                    []string   `json:"Output"`
	Plans                     []planNode `json:"Plans"`

	subplan string
	parent  int
}

func (n planNode) asNode() Node {
	found := Node{
		Type: n.NodeType, Relation: n.RelationName, Index: n.IndexName,
		CTE: n.CTEName, Alias: n.Alias, OrderBy: n.OrderBy, Subplan: n.subplan, FunctionName: n.FunctionName, FunctionCall: n.FunctionCall,
		Parent: n.parent, SubplanName: n.SubplanName, Output: n.Output,
		Loops: n.ActualLoops, Rows: n.ActualRows,
		Filter: n.Filter, RecheckCond: n.RecheckCond,
		JoinType: n.JoinType, HashCond: n.HashCond, MergeCond: n.MergeCond, JoinFilter: n.JoinFilter,
		HeapFetches:         n.HeapFetches,
		RowsRemovedByFilter: n.RowsRemovedByFilter, RowsRemovedByJoinFilter: n.RowsRemovedByJoinFilter,
		RowsRemovedByIndexRecheck: n.RowsRemovedByIndexRecheck,
		SharedHitBlocks:           n.SharedHitBlocks, SharedReadBlocks: n.SharedReadBlocks,
		TempWrittenBlocks: n.TempWrittenBlocks,
	}
	if n.IndexCond != nil {
		found.IndexCond = *n.IndexCond
	}
	return found
}

func OnePlan(t testing.TB, raw []byte) json.RawMessage {
	t.Helper()
	return decodeExplainPlan[json.RawMessage](t, raw)
}

// ExplainedNodes reads the single plan in an EXPLAIN JSON answer directly into nodes.
func ExplainedNodes(t testing.TB, raw []byte) []Node {
	t.Helper()
	root := decodeExplainPlan[*planNode](t, raw)
	if root == nil {
		t.Fatal("explain answer has no Plan object")
	}
	return publicPlanNodes(nodesUnder(*root, "", -1, nil))
}

func decodeExplainPlan[Plan any](t testing.TB, raw []byte) Plan {
	t.Helper()
	var plans []struct {
		Plan Plan `json:"Plan"`
	}
	if err := json.Unmarshal(raw, &plans); err != nil {
		t.Fatalf("decode the explain answer: %v", err)
	}
	if len(plans) != 1 {
		t.Fatalf("explain answered %d plans; want one:\n%s", len(plans), raw)
	}
	return plans[0].Plan
}

func planNodes(t testing.TB, planJSON json.RawMessage) []planNode {
	t.Helper()
	var root planNode
	if err := json.Unmarshal(planJSON, &root); err != nil {
		t.Fatalf("decode plan node: %v", err)
	}
	return nodesUnder(root, "", -1, nil)
}

func nodesUnder(node planNode, subplan string, parent int, nodes []planNode) []planNode {
	if node.ParentRelationship == "SubPlan" {
		subplan = node.SubplanName
		if subplan == "" {
			subplan = node.NodeType
		}
	}
	node.subplan = subplan
	node.parent = parent
	position := len(nodes)
	children := node.Plans
	node.Plans = nil
	nodes = append(nodes, node)
	for _, child := range children {
		nodes = nodesUnder(child, subplan, position, nodes)
	}
	return nodes
}

func SeqScansRelation(t testing.TB, planJSON json.RawMessage, relation string) bool {
	t.Helper()
	for _, node := range planNodes(t, planJSON) {
		if node.NodeType == "Seq Scan" && node.RelationName == relation {
			return true
		}
	}
	return false
}

type IndexScan struct {
	NodeType string
	Relation string
	Index    string
	Cond     string
}

func (s IndexScan) String() string {
	return describeScan(s.NodeType, s.Relation, s.Index)
}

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

func unkeyedScan(node planNode) bool {
	return node.NodeType == "Seq Scan" || (slices.Contains(indexScanTypes, node.NodeType) && node.IndexCond == nil)
}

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

type Scan struct {
	Relation, Index, Subplan string
	Loops, Rows              float64
}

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

type ScanRead struct {
	Node     Node
	Relation string
	RowsRead float64
}

func (r ScanRead) String() string {
	return fmt.Sprintf("%s read %.0f rows of %s", r.Node, r.RowsRead, r.Relation)
}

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

type Node struct {
	Type, Relation, Index, CTE, Alias, OrderBy, Subplan string
	FunctionName, FunctionCall                          string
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
	TempWrittenBlocks                                   float64
}

func (n Node) String() string {
	description := describeScan(n.Type, n.Relation, n.Index)
	if n.CTE != "" {
		description += " on " + n.CTE
	}
	if n.FunctionName != "" {
		description += " on " + n.FunctionName
	}
	return description
}

func Nodes(t testing.TB, planJSON json.RawMessage) []Node {
	t.Helper()
	return publicPlanNodes(planNodes(t, planJSON))
}

func publicPlanNodes(plan []planNode) []Node {
	nodes := make([]Node, len(plan))
	for i, node := range plan {
		nodes[i] = node.asNode()
	}
	return nodes
}

func RowsHandled(nodes []Node) float64 {
	var rows float64
	for _, node := range nodes {
		rows += (node.Rows + node.RowsRemovedByFilter + node.RowsRemovedByJoinFilter + node.RowsRemovedByIndexRecheck) * node.Loops
	}
	return rows
}

func Children(nodes []Node) [][]int {
	children := make([][]int, len(nodes))
	for at, node := range nodes {
		if node.Parent >= 0 {
			children[node.Parent] = append(children[node.Parent], at)
		}
	}
	return children
}

func Subtree(nodes []Node, root int) []int {
	subtree := []int{root}
	for at := root + 1; at < len(nodes) && nodes[at].Parent >= root; at++ {
		subtree = append(subtree, at)
	}
	return subtree
}

func requireListReadOnce(t testing.TB, plan json.RawMessage, subject string) {
	t.Helper()
	nodes := planNodes(t, plan)
	var lists []int
	for i, node := range nodes {
		if node.NodeType == "Function Scan" && (node.FunctionName == "" || node.FunctionName == "unnest") {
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

func childOn(nodes []planNode, i, top int) int {
	for ; i >= 0; i = nodes[i].parent {
		if nodes[i].parent == top {
			return i
		}
	}
	return -1
}

func RequireStatementReadsListOnce(t testing.TB, ctx context.Context, tx pgx.Tx, name, statement string, arguments []any,
	parameters, literals []string) {
	t.Helper()
	var raw []byte
	if err := tx.QueryRow(ctx, "explain (format json) "+statement, arguments...).Scan(&raw); err != nil {
		t.Fatalf("explain %s: %v", name, err)
	}
	valued := OnePlan(t, raw)
	generic := GenericPlan(t, ctx, tx, pgx.Identifier{name}.Sanitize(), statement, parameters, literals)
	requireListReadOnce(t, valued, name+" with the values")
	requireListReadOnce(t, generic, name+" under the generic plan")
	t.Logf("%s, with the values:\n%s\nunder the generic plan:\n%s", name, Outline(t, valued), Outline(t, generic))
}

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

type BitmapHeapScan struct {
	Scan, Bitmap     Node
	BitmapIndexScans []Node
}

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

func BitmapHeapScans(t testing.TB, planJSON json.RawMessage, relation string) []BitmapHeapScan {
	t.Helper()
	nodes := planNodes(t, planJSON)
	var scans []BitmapHeapScan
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

type Queryer interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}

type IndexKeys struct {
	queryer Queryer
	keys    map[string]string
}

func NewIndexKeys(queryer Queryer) *IndexKeys {
	return &IndexKeys{queryer: queryer, keys: map[string]string{}}
}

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

var indexKeyNoise = regexp.MustCompile(`'[^']*'|::"?[a-z_][a-z0-9_]*"?`)

var indexKeyWord = regexp.MustCompile(`[a-z_][a-z0-9_]*`)

func CondNamesFirstKey(cond, firstKey string) bool {
	words := indexKeyWord.FindAllString(cond, -1)
	for _, identifier := range indexKeyWord.FindAllString(indexKeyNoise.ReplaceAllString(firstKey, " "), -1) {
		if slices.Contains(words, identifier) {
			return true
		}
	}
	return false
}

const AnyIndex = ""

type CondRule int

const (
	CondRequired CondRule = iota
	CondOptional
)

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

type Session interface {
	Begin(ctx context.Context) (pgx.Tx, error)
	Exec(ctx context.Context, sql string, arguments ...any) (pgconn.CommandTag, error)
}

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

func AnalyzedPlanUnder(t testing.TB, ctx context.Context, db Beginner, statement string, settings []string, arguments ...any) json.RawMessage {
	t.Helper()
	return OnePlan(t, analyzedPlan(t, ctx, db, statement, settings, arguments))
}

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

type controlFailures struct {
	testing.TB
	failures []string
}

func (f *controlFailures) Errorf(format string, args ...any) {
	f.failures = append(f.failures, fmt.Sprintf(format, args...))
}

func (f *controlFailures) firstLines() []string {
	lines := make([]string, 0, len(f.failures))
	for _, failure := range f.failures {
		line, _, _ := strings.Cut(failure, "\n")
		lines = append(lines, line)
	}
	return lines
}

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

func AnalyzedPlan(t testing.TB, ctx context.Context, pool Beginner, statement string, arguments ...any) (json.RawMessage, string) {
	t.Helper()
	raw := analyzedPlan(t, ctx, pool, statement, []string{"set local enable_seqscan = off"}, arguments)
	return OnePlan(t, raw), string(raw)
}
