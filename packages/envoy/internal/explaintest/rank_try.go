package explaintest

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
)

// RankTryPlanProblem says why plan, one Plan node of EXPLAIN (VERBOSE, FORMAT JSON), can
// call try on a key twice, out of ascending numeric key order, or after a key it did not get,
// and is empty where it cannot. keyPrefix is the text hashed into each numeric key; try is
// the volatile try function's name. A plan names a CTE's columns but lists them nowhere, so
// the check reads the names of the keys CTE's columns, in their order, from the non-recursive
// term, which selects keys.* and then the try: the column whose expression is the numeric
// key is the one the try is called on, and the column numbered by the window is the one each
// step matches. PostgreSQL 18 prints a window's definition (Window); the check needs it.
// A structural problem is returned, not reported, so callers can keep either Errorf (for
// RequireControlFails) or Fatalf semantics and print their original explain answer.
func RankTryPlanProblem(t testing.TB, plan json.RawMessage, keyPrefix, try string) string {
	t.Helper()
	nodes := Nodes(t, plan)
	children := Children(nodes)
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
	for _, child := range children[union] {
		switch nodes[child].ParentRelationship {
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
		if calls := strings.Count(node.localText(t), try+"("); calls > 1 || (calls == 1) != (i == first || i == next) {
			return fmt.Sprintf("the try is called %d times in the %s node, and only the output of each of the recursive union's two terms may call it once", calls, node.Type)
		}
	}
	start, step := nodes[first], nodes[next]
	if start.Type != "CTE Scan" {
		return "the non-recursive term scans no CTE of numbered keys"
	}
	window := -1
	for i, node := range nodes {
		if node.ParentRelationship == "InitPlan" && node.SubplanName == "CTE "+start.CTE {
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
	grouped := children[window]
	for len(grouped) == 1 && nodes[grouped[0]].Type == "Sort" {
		if sort := nodes[grouped[0]]; len(sort.SortKey) != 1 || rankUnparen(sort.SortKey[0]) != rankUnparen(order) {
			return fmt.Sprintf("the keys are sorted by %q and numbered in the order of %s, not of the numeric key alone", sort.SortKey, order)
		}
		grouped = children[grouped[0]]
	}
	if len(grouped) != 1 || nodes[grouped[0]].Type != "Aggregate" || len(nodes[grouped[0]].GroupKey) != 1 {
		return "the numbered keys are not grouped, so one key can be numbered, and tried, twice"
	}
	if group := nodes[grouped[0]].GroupKey[0]; !rankNumericKey(group, keyPrefix) || rankUnparen(order) != rankUnparen(group) {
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
	for _, i := range Subtree(nodes, next)[1:] {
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
	if work < 0 || scan < 0 || nodes[union].SubplanName != "CTE "+nodes[work].CTE {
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

// localText is every field of n's own JSON except Plans, including fields the common walker
// does not name. Decode and remarshal only for a check that reads it, rather than for every
// consumer of Nodes. Keeping Plans out prevents a child's try from being counted at its parent.
func (n Node) localText(t testing.TB) string {
	t.Helper()
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(n.raw, &fields); err != nil {
		t.Fatalf("decode plan node fields: %v", err)
	}
	delete(fields, "Plans")
	own, err := json.Marshal(fields)
	if err != nil {
		t.Fatalf("encode plan node fields: %v", err)
	}
	return string(own)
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

// rankNumericKey reports whether term is the numeric key: the 32-bit hash of the key's text,
// including keyPrefix, cast to bigint.
func rankNumericKey(term, keyPrefix string) bool {
	return strings.Contains(term, "hashtext(") && strings.Contains(term, keyPrefix) &&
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
