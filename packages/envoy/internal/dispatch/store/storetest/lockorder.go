package storetest

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
)

// A test binary that imports this fixture records each advisory-lock take that its traced
// connections are granted when DISPATCH_LOCK_ORDER_RECORD names a directory, as CI's
// dispatch-lock-order job sets it (.github/scripts/dispatch-lock-order.sh). The variable is the
// fixture's, as DISPATCH_TEST_DATABASE_URL is: the server reads its environment only through its
// settings table, so the registry is handed the directory rather than reading it.
func init() {
	advisorystore.RecordTo(os.Getenv(advisorystore.RecordEnv))
}

// RankTrySQL is the registered equal-path statement: the issue-rank row's tried take.
func RankTrySQL() string {
	for _, statement := range advisorystore.IssueRank.Statements {
		if statement.Mode == advisorystore.Tried {
			return statement.SQL()
		}
	}
	return ""
}

// sqlCall matches each function call of a statement and captures the function's name.
var sqlCall = regexp.MustCompile(`\b([a-z_][a-z0-9_]*)\s*\(`)

// rankTryFunction is the one advisory builtin the registered equal-path statement calls, as the
// registry's own classifier names it (advisorystore.HasAdvisoryBuiltin), so the plan check reads
// the try call by the name the registry wrote rather than by a name spelled here.
func rankTryFunction(t testing.TB) string {
	t.Helper()
	var names []string
	for _, call := range sqlCall.FindAllStringSubmatch(RankTrySQL(), -1) {
		if advisorystore.HasAdvisoryBuiltin(call[1]) && !slices.Contains(names, call[1]) {
			names = append(names, call[1])
		}
	}
	if len(names) != 1 {
		t.Fatalf("the registered equal-path statement calls the advisory builtins %q, want exactly one: %s", names, RankTrySQL())
	}
	return names[0]
}

// RequireRankTryKeyOrder inspects PostgreSQL's plan of the registered equal-path statement: the
// volatile try call must take the distinct numeric keys in ascending key order and stop at the
// first one it does not get (CheckRankTryKeyOrder).
func RequireRankTryKeyOrder(t testing.TB, ctx context.Context, q advisorystore.RowQuerier, projects []string) {
	t.Helper()
	if !CheckRankTryKeyOrder(t, ctx, q, RankTrySQL(), projects) {
		t.FailNow()
	}
}

// CheckRankTryKeyOrder is RequireRankTryKeyOrder's check of sql, a statement of the registered
// one's shape, over projects. It answers whether the plan calls the volatile try only in the two
// terms of one recursive union: the first on the key numbered 1, the second on the key numbered
// one after a key the last step was granted, where the keys are numbered in ascending order of
// the numeric key they are grouped by. So the call takes each distinct key once, in ascending
// numeric order, and none after the first it does not get. It reports a plan that does not
// through Errorf, which is what a control reads (explaintest.RequireControlFails).
func CheckRankTryKeyOrder(t testing.TB, ctx context.Context, q advisorystore.RowQuerier, sql string, projects []string) bool {
	t.Helper()
	try := rankTryFunction(t)
	var raw json.RawMessage
	if err := q.QueryRow(ctx, "explain (verbose, format json) "+sql, projects).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	var plans []struct{ Plan json.RawMessage }
	if err := json.Unmarshal(raw, &plans); err != nil || len(plans) != 1 {
		t.Fatalf("explain answered no one plan (%v): %s", err, raw)
	}
	nodes, err := rankPlanNodes(plans[0].Plan, -1, nil)
	if err != nil {
		t.Fatal(err)
	}
	if problem := rankTryPlanProblem(nodes, try); problem != "" {
		t.Errorf("the equal-path try-lock plan does not take each distinct numeric key in ascending order up to the first refused one: %s: %s", problem, raw)
		return false
	}
	t.Logf("PostgreSQL equal-path try-lock plan: %s", raw)
	return true
}

// rankPlanNode is one node of an `EXPLAIN (VERBOSE, FORMAT JSON)` plan, as rankTryPlanProblem
// reads it: the fields it checks, the position of the node it is directly under (-1 for the root)
// and every field of its own, its children left out (text), where the check looks for the try.
type rankPlanNode struct {
	Type       string            `json:"Node Type"`
	Relation   string            `json:"Parent Relationship"`
	Subplan    string            `json:"Subplan Name"`
	CTE        string            `json:"CTE Name"`
	Alias      string            `json:"Alias"`
	Output     []string          `json:"Output"`
	Filter     string            `json:"Filter"`
	HashCond   string            `json:"Hash Cond"`
	MergeCond  string            `json:"Merge Cond"`
	JoinFilter string            `json:"Join Filter"`
	SortKey    []string          `json:"Sort Key"`
	GroupKey   []string          `json:"Group Key"`
	Window     string            `json:"Window"`
	Plans      []json.RawMessage `json:"Plans"`
	parent     int
	text       string
}

// rankPlanNodes appends the node raw, under the node at parent, and the tree below it to nodes,
// each node before its children, so a node's subtree is the run of nodes after it whose parents
// are no earlier than it.
func rankPlanNodes(raw json.RawMessage, parent int, nodes []rankPlanNode) ([]rankPlanNode, error) {
	var node rankPlanNode
	if err := json.Unmarshal(raw, &node); err != nil {
		return nil, err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return nil, err
	}
	delete(fields, "Plans")
	own, err := json.Marshal(fields)
	if err != nil {
		return nil, err
	}
	node.parent, node.text = parent, string(own)
	at := len(nodes)
	nodes = append(nodes, node)
	for _, child := range node.Plans {
		if nodes, err = rankPlanNodes(child, at, nodes); err != nil {
			return nil, err
		}
	}
	return nodes, nil
}

// rankTryPlanProblem says why nodes, the plan of a statement of the registered equal-path
// statement's shape, can call try on a key twice, out of ascending numeric key order, or after a
// key it did not get, and is empty where it cannot. A plan names a CTE's columns but lists them
// nowhere, so the check reads the names of the keys CTE's columns, in their order, from the
// non-recursive term, which selects keys.* and then the try: the column whose expression is the
// numeric key is the one the try is called on, and the column numbered by the window is the one
// each step matches. PostgreSQL 18 prints a window's definition (Window); the check needs it.
func rankTryPlanProblem(nodes []rankPlanNode, try string) string {
	children := func(at int) []int {
		var found []int
		for i := at + 1; i < len(nodes); i++ {
			if nodes[i].parent == at {
				found = append(found, i)
			}
		}
		return found
	}
	union, first, next := -1, -1, -1
	for i, node := range nodes {
		if node.Type == "Recursive Union" {
			if union >= 0 {
				return "the plan has more than one recursive union"
			}
			union = i
		}
	}
	if union < 0 {
		return "the plan has no recursive union, so nothing makes a try wait for the one before it"
	}
	for _, child := range children(union) {
		switch nodes[child].Relation {
		case "Outer":
			first = child
		case "Inner":
			next = child
		}
	}
	if first < 0 || next < 0 {
		return "the recursive union has no non-recursive and recursive term"
	}
	for i, node := range nodes {
		if calls := strings.Count(node.text, try+"("); calls > 1 || (calls == 1) != (i == first || i == next) {
			return fmt.Sprintf("the try is called %d times in the %s node, and only the output of each of the recursive union's two terms may call it once", calls, node.Type)
		}
	}
	start, step := nodes[first], nodes[next]
	if start.Type != "CTE Scan" {
		return "the non-recursive term scans no CTE of numbered keys"
	}
	window := -1
	for i, node := range nodes {
		if node.Relation == "InitPlan" && node.Subplan == "CTE "+start.CTE {
			window = i
		}
	}
	if window < 0 || nodes[window].Type != "WindowAgg" {
		return "the keys the non-recursive term scans are not numbered by a window"
	}
	keys := nodes[window]
	name, order, ok := rankWindowOrder(keys.Window)
	if !ok {
		return fmt.Sprintf("the keys' window %q orders by no one term", keys.Window)
	}
	grouped := children(window)
	for len(grouped) == 1 && nodes[grouped[0]].Type == "Sort" {
		if sort := nodes[grouped[0]]; len(sort.SortKey) != 1 || rankUnparen(sort.SortKey[0]) != rankUnparen(order) {
			return fmt.Sprintf("the keys are sorted by %q and numbered in the order of %s, not of the numeric key alone", sort.SortKey, order)
		}
		grouped = children(grouped[0])
	}
	if len(grouped) != 1 || nodes[grouped[0]].Type != "Aggregate" || len(nodes[grouped[0]].GroupKey) != 1 {
		return "the numbered keys are not grouped, so one key can be numbered, and tried, twice"
	}
	if group := nodes[grouped[0]].GroupKey[0]; !rankNumericKey(group) || rankUnparen(order) != rankUnparen(group) {
		return fmt.Sprintf("the keys are numbered in the order of %s, not of the numeric key %s they are grouped by", order, group)
	}
	key, number := -1, -1
	for i, column := range keys.Output {
		switch {
		case rankUnparen(column) == rankUnparen(order) && key < 0:
			key = i
		case column == "row_number() OVER "+name && number < 0:
			number = i
		case rankUnparen(column) == rankUnparen(order) || column == "row_number() OVER "+name:
			return "the numbered keys carry the numeric key or the number twice"
		}
	}
	if key < 0 || number < 0 {
		return "the numbered keys do not carry both the numeric key and its number"
	}
	columns := make([]string, len(keys.Output))
	if len(start.Output) != len(columns)+1 {
		return "the non-recursive term does not select the keys' columns and the try"
	}
	for i := range columns {
		column, ok := strings.CutPrefix(start.Output[i], start.Alias+".")
		if !ok || column == "" || strings.ContainsAny(column, ".() ") || slices.Contains(columns, column) {
			return fmt.Sprintf("the non-recursive term selects %q where the keys' column %d belongs", start.Output[i], i+1)
		}
		columns[i] = column
	}
	if start.Output[len(columns)] != try+"("+start.Alias+"."+columns[key]+")" {
		return "the non-recursive term does not try the numeric key"
	}
	if start.Filter != "("+start.Alias+"."+columns[number]+" = 1)" {
		return "the non-recursive term does not take the key numbered 1 alone"
	}
	switch step.Type {
	case "Hash Join", "Merge Join", "Nested Loop":
	default:
		return "the recursive term joins no last step to the keys"
	}
	work, scan := -1, -1
	for i := next + 1; i < len(nodes) && nodes[i].parent >= next; i++ {
		switch node := nodes[i]; {
		case node.Type == "WorkTable Scan" && work < 0:
			work = i
		case node.Type == "CTE Scan" && node.CTE == start.CTE && scan < 0:
			scan = i
		case node.Type == "Hash" || node.Type == "Materialize" || node.Type == "Sort" || node.Type == "Memoize":
		default:
			return fmt.Sprintf("the recursive term reads a %s besides the last step and the keys", node.Type)
		}
	}
	if work < 0 || scan < 0 || nodes[union].Subplan != "CTE "+nodes[work].CTE {
		return "the recursive term does not join the last step to the keys"
	}
	last, keyed := nodes[work].Alias, nodes[scan].Alias
	if len(step.Output) != len(start.Output) {
		return "the recursive term does not select the keys' columns and the try"
	}
	for i, column := range columns {
		if step.Output[i] != keyed+"."+column {
			return fmt.Sprintf("the recursive term selects %q where the keys' %s belongs", step.Output[i], column)
		}
	}
	if step.Output[len(columns)] != try+"("+keyed+"."+columns[key]+")" {
		return "the recursive term does not try the numeric key"
	}
	// The last step's one column that is not a key's column is its grant.
	granted, ok := strings.CutPrefix(nodes[work].Filter, last+".")
	if !ok || granted == "" || strings.ContainsAny(granted, ".() ") || slices.Contains(columns, granted) {
		return fmt.Sprintf("the recursive term continues from a last step filtered by %q, not by its grant alone", nodes[work].Filter)
	}
	var conditions []string
	for _, condition := range []string{step.HashCond, step.MergeCond, step.JoinFilter, nodes[scan].Filter} {
		if condition != "" {
			conditions = append(conditions, condition)
		}
	}
	if len(conditions) != 1 || !rankStepCondition(conditions[0], keyed+"."+columns[number], last+"."+columns[number]) {
		return fmt.Sprintf("the recursive term joins the keys by %q, not to the key numbered one after the last step's", conditions)
	}
	return ""
}

// rankWindowOrder reads a window's name and its one ORDER BY term from a WindowAgg's Window,
// such as `w1 AS (ORDER BY k ROWS UNBOUNDED PRECEDING)`. A window that partitions or orders by
// another clause answers no term; a descending order keeps its DESC in the term.
func rankWindowOrder(window string) (name, order string, ok bool) {
	name, order, ok = strings.Cut(window, " AS (ORDER BY ")
	if !ok || name == "" || strings.ContainsAny(name, " (") || !strings.HasSuffix(order, ")") {
		return "", "", false
	}
	order = strings.TrimSuffix(order, ")")
	for _, frame := range []string{" ROWS ", " RANGE ", " GROUPS "} {
		if at := strings.Index(order, frame); at >= 0 {
			order = order[:at]
		}
	}
	return name, order, order != ""
}

// rankNumericKey reports whether term is the issue-rank row's numeric key: the 32-bit hash of the
// key's text, cast to bigint.
func rankNumericKey(term string) bool {
	return strings.Contains(term, "hashtext(") && strings.Contains(term, advisorystore.IssueRank.Key.First.Text) &&
		strings.Contains(term, "::bigint")
}

// rankStepCondition reports whether condition matches next, a key's number, to last, the last
// step's number, plus one, in either order.
func rankStepCondition(condition, next, last string) bool {
	left, right, ok := strings.Cut(rankUnparen(condition), " = ")
	left, right = rankUnparen(left), rankUnparen(right)
	return ok && (left == next && right == last+" + 1" || left == last+" + 1" && right == next)
}

// rankUnparen strips the parentheses around the whole of term, which PostgreSQL prints around an
// expression as it pleases.
func rankUnparen(term string) string {
	for len(term) >= 2 && term[0] == '(' && term[len(term)-1] == ')' {
		depth := 0
		for i := range len(term) - 1 {
			switch term[i] {
			case '(':
				depth++
			case ')':
				depth--
			}
			if depth == 0 {
				return term
			}
		}
		term = term[1 : len(term)-1]
	}
	return term
}
