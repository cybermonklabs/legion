package sidebyside

import (
	"maps"
	"slices"
)

// ComparisonRewrite is a row that one transaction wrote in other steps on the two sides, at a request where each
// row ends with the same values, the events are the same in the same order and the answers are the same.
// Base and Head are how often each side wrote it.
type ComparisonRewrite struct {
	Request    int
	Table      string
	Base, Head int
}

// ends answers the changes with those that one transaction made to one row as one change, from the row as
// it was to the row as the transaction left it. Of each row that a transaction left as it was, it answers
// by table how often it was written instead.
func ends(shapes map[string]ComparisonTable, changes []ComparisonChange) ([]ComparisonChange, map[string][]int) {
	type rowOf struct{ xact, table, key string }
	var ended []ComparisonChange
	last := map[rowOf]int{}
	for _, written := range changes {
		key := shapes[written.Table].Key
		if written.Op == "TRUNCATE" {
			clear(last)
		}
		if written.Op == "TRUNCATE" || written.Xact == "" || len(key) == 0 {
			ended = append(ended, written)
			continue
		}
		before := written.Old
		if written.Op == "INSERT" {
			before = written.New
		}
		from := rowOf{written.Xact, written.Table, identityOf(key, before)}
		at, again := last[from]
		if !again {
			at = len(ended)
			ended = append(ended, ComparisonChange{Table: written.Table, Xact: written.Xact, Old: written.Old})
		}
		delete(last, from)
		last[rowOf{written.Xact, written.Table, identityOf(key, image(written))}] = at
		row := &ended[at]
		row.steps, row.New = append(row.steps, written), written.New
		switch {
		case row.New == nil:
			row.Op = "DELETE"
		case row.Old == nil:
			row.Op = "INSERT"
		default:
			row.Op = "UPDATE"
		}
	}
	undone := map[string][]int{}
	return slices.DeleteFunc(ended, func(row ComparisonChange) bool {
		left := len(row.steps) > 1 && render(row.Old) == render(row.New)
		if _, out := ProcessTables[row.Table]; left && !out {
			undone[row.Table] = append(undone[row.Table], len(row.steps))
		}
		return left
	}), undone
}

// steppedOtherwise answers each row that the two sides' transactions wrote in other steps, of rows that pair
// by how they end.
func (c *ComparisonContext) steppedOtherwise(at int, pairings []*ComparisonPairing, undone [2]map[string][]int) []ComparisonRewrite {
	var found []ComparisonRewrite
	for _, p := range pairings {
		for l, r := range p.pair {
			if r < 0 {
				continue
			}
			left, right := p.left[l].steps, p.right[r].steps
			if !slices.EqualFunc(left, right, func(l, r ComparisonChange) bool { return l.Op == r.Op && c.score(p.shape, l, r) == 0 }) {
				found = append(found, ComparisonRewrite{Request: at, Table: p.table, Base: len(left), Head: len(right)})
			}
		}
	}
	tables := maps.Clone(undone[base])
	maps.Copy(tables, undone[head])
	for _, table := range slices.Sorted(maps.Keys(tables)) {
		left, right := slices.Sorted(slices.Values(undone[base][table])), slices.Sorted(slices.Values(undone[head][table]))
		for k := range max(len(left), len(right)) {
			row := ComparisonRewrite{Request: at, Table: table}
			if k < len(left) {
				row.Base = left[k]
			}
			if k < len(right) {
				row.Head = right[k]
			}
			if row.Base != row.Head {
				found = append(found, row)
			}
		}
	}
	return found
}
