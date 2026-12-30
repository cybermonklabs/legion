package comparison

import (
	"maps"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/sidebyside"
)

// Rewrite is a row that one transaction wrote in other steps on the two sides, at a request where each row
// ends with the same values, the events are the same in the same order and the answers are the same.
// Base and Head are how often each side wrote it.
type Rewrite struct {
	Request    int
	Table      string
	Base, Head int
}

// settlementMarks holds the documents whose settlement is owed. A save marks its document and the
// settlement clears the mark, in one transaction or in two by which of them gets to the document first.
const settlementMarks = "doc_settlements_pending"

// Fold answers the rows as each transaction left them, the writes of one row in one transaction folded to
// its last state, and how many writes stand behind each row that a transaction left as it was, by table.
// The rows of settlementMarks are folded over the whole request.
func (c *Context) Fold(shapes map[string]Table, changes []Change) ([]Change, map[string][]int) {
	type rowOf struct{ xact, table, key string }
	var ended []Change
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
		xact := written.Xact
		if written.Table == settlementMarks {
			xact = ""
		}
		from := rowOf{xact, written.Table, identityOf(key, before)}
		at, again := last[from]
		if !again {
			at = len(ended)
			ended = append(ended, Change{Table: written.Table, Xact: written.Xact, Old: written.Old})
		} else if ended[at].Xact != written.Xact {
			c.note(aSettlementMark, written.Table, "table "+written.Table)
		}
		delete(last, from)
		last[rowOf{xact, written.Table, identityOf(key, image(written))}] = at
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
	return slices.DeleteFunc(ended, func(row Change) bool {
		left := len(row.steps) > 1 && Render(row.Old) == Render(row.New)
		if _, out := sidebyside.ProcessTables[row.Table]; left && !out {
			undone[row.Table] = append(undone[row.Table], len(row.steps))
		}
		return left
	}), undone
}

// SteppedOtherwise answers the rows that end alike and were written in other steps.
func (c *Context) SteppedOtherwise(pairings []*Pairing, undone [2]map[string][]int) []Rewrite {
	var found []Rewrite
	for _, p := range pairings {
		for l, r := range p.pair {
			if r < 0 {
				continue
			}
			left, right := p.left[l].steps, p.right[r].steps
			if !slices.EqualFunc(left, right, func(l, r Change) bool { return l.Op == r.Op && c.score(p.shape, l, r) == 0 }) {
				found = append(found, Rewrite{Request: c.request, Table: p.table, Base: len(left), Head: len(right)})
			}
		}
	}
	tables := maps.Clone(undone[Base])
	maps.Copy(tables, undone[Head])
	for _, table := range slices.Sorted(maps.Keys(tables)) {
		left, right := slices.Sorted(slices.Values(undone[Base][table])), slices.Sorted(slices.Values(undone[Head][table]))
		for k := range max(len(left), len(right)) {
			row := Rewrite{Request: c.request, Table: table}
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
