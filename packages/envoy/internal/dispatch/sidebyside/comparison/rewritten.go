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

// settlementMarks holds the documents whose settlement is owed. A save marks its document in the
// transaction that stores the document's update, and the settlement clears the mark: in that transaction or
// in a later one, by which of them gets to the document first.
const settlementMarks = "doc_settlements_pending"

const documentUpdates = "doc_updates"

// Fold answers the rows as each transaction left them, the writes of one row in one transaction folded to
// its last state, and how many writes stand behind each row that a transaction left as it was, by table.
// Each write of a settlement's mark stays a row of its own, of no transaction.
func (c *Context) Fold(shapes map[string]Table, changes []Change) ([]Change, map[string][]int) {
	type rowOf struct{ xact, table, key string }
	var ended []Change
	var marks []markRow
	last := map[rowOf]int{}
	for at, written := range changes {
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
		if written.Table == settlementMarks {
			ended = append(ended, Change{Table: written.Table, Op: written.Op, Old: written.Old, New: written.New, steps: []Change{written}})
			marks = append(marks, markRow{row: len(ended) - 1, at: at})
			continue
		}
		from := rowOf{written.Xact, written.Table, identityOf(key, before)}
		at, again := last[from]
		if !again {
			at = len(ended)
			ended = append(ended, Change{Table: written.Table, Xact: written.Xact, Old: written.Old})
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
	placeClears(ended, marks, changes)
	undone := map[string][]int{}
	return slices.DeleteFunc(ended, func(row Change) bool {
		left := len(row.steps) > 1 && Render(row.Old) == Render(row.New)
		if _, out := sidebyside.ProcessTables[row.Table]; left && !out {
			undone[row.Table] = append(undone[row.Table], len(row.steps))
		}
		return left
	}), undone
}

type clearing int

const (
	clearedElsewhere clearing = iota
	clearedWithItsMark
	clearedBeforeItsSave
)

func (k clearing) String() string {
	return [...]string{"cleared by a later transaction", "cleared by the transaction that set it", "cleared before its save"}[k]
}

type markRow struct{ row, at int }

// placeClears finds where each cleared mark stands to its save. A transaction reads only what others have
// committed, so a mark set beside its document's update is cleared after the save by whoever clears it.
func placeClears(ended []Change, marks []markRow, changes []Change) {
	type touch struct{ document, xact string }
	saved, marked := map[touch]int{}, map[touch]bool{}
	for at, written := range changes {
		if written.New == nil {
			continue
		}
		by := touch{Plain(written.New["artifact_id"]), written.Xact}
		switch written.Table {
		case documentUpdates:
			saved[by] = at
		case settlementMarks:
			marked[by] = true
		}
	}
	setBy := map[string]string{}
	for _, mark := range marks {
		written := changes[mark.at]
		document := Plain(image(written)["artifact_id"])
		if written.Op != "DELETE" {
			setBy[document] = written.Xact
			continue
		}
		setter, here := setBy[document]
		delete(setBy, document)
		if here && setter == written.Xact {
			ended[mark.row].cleared = clearedWithItsMark
		}
		if _, together := saved[touch{document, setter}]; together || !here {
			continue
		}
		for save, at := range saved {
			if save.document == document && save.xact != written.Xact && at > mark.at && !marked[save] {
				ended[mark.row].cleared = clearedBeforeItsSave
			}
		}
	}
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
