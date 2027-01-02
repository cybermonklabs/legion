package comparison

import (
	"maps"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/sidebyside"
)

// Rewrite is a row that one transaction, or the search index's batches together, wrote in other steps on the
// two sides, at a request where each row ends with the same values, the events are the same in the same order
// and the answers are the same.
// Base and Head are how often each side wrote it.
type Rewrite struct {
	Request    int
	Table      string
	Base, Head int
}

// Fold answers the rows as each transaction left them, the writes of one row in one transaction folded to
// its last state, and how many writes stand behind each row that a transaction left as it was, by table.
// Each write of a settlement's mark stays a row of its own, of no transaction, and the writes of a row of
// batchedTables fold together whichever of the search index's batches made them.
func (c *Context) Fold(shapes map[string]Table, changes []Change) ([]Change, map[string][]int) {
	folded := folding{rows: map[rowOf]int{}}
	var marks []markRow
	batches := batchesIn(changes)
	for at, written := range changes {
		key := shapes[written.Table].Key
		switch {
		case written.Op == "TRUNCATE" || written.Xact == "" || len(key) == 0:
			folded.pass(written, at)
		case written.Table == settlementMarks:
			marks = append(marks, markRow{row: len(folded.ended), at: at})
			folded.ended = append(folded.ended, Change{Table: written.Table, Op: written.Op, Old: written.Old, New: written.New, steps: []Change{written}, last: at})
		case batches.wrote(written):
			folded.put(ofBatches, key, written, at)
		default:
			folded.put(written.Xact, key, written, at)
		}
	}
	placeMarks(folded.ended, marks, changes)
	undone := map[string][]int{}
	return slices.DeleteFunc(folded.ended, func(row Change) bool {
		if row.transactions() > 1 {
			c.note(aSplitBatch, row.Table, "table "+row.Table)
		}
		left := row.undone()
		if _, out := sidebyside.ProcessTables[row.Table]; left && !out {
			undone[row.Table] = append(undone[row.Table], len(row.steps))
		}
		return left
	}), undone
}

type rowOf struct{ by, table, key string }

const ofBatches = ""

type folding struct {
	ended []Change
	rows  map[rowOf]int
}

func (f *folding) pass(written Change, at int) {
	if written.Op == "TRUNCATE" {
		clear(f.rows)
	}
	written.last = at
	f.ended = append(f.ended, written)
}

func (f *folding) put(by string, key []string, written Change, at int) {
	before := written.Old
	if written.Op == "INSERT" {
		before = written.New
	}
	from := rowOf{by, written.Table, identityOf(key, before)}
	k, again := f.rows[from]
	if !again {
		k = len(f.ended)
		f.ended = append(f.ended, Change{Table: written.Table, Xact: written.Xact, Old: written.Old, batched: by == ofBatches})
	}
	delete(f.rows, from)
	f.rows[rowOf{by, written.Table, identityOf(key, image(written))}] = k
	row := &f.ended[k]
	row.steps, row.New, row.last = append(row.steps, written), written.New, at
	switch {
	case row.New == nil:
		row.Op = "DELETE"
	case row.Old == nil:
		row.Op = "INSERT"
	default:
		row.Op = "UPDATE"
	}
}

func (written Change) undone() bool {
	same := func(l, r map[string]any) bool { return maps.EqualFunc(l, r, sameStored) }
	for k := 1; k < len(written.steps); k++ {
		if anotherWrote := !same(written.steps[k-1].New, written.steps[k].Old); anotherWrote {
			return false
		}
	}
	return len(written.steps) > 1 && same(written.Old, written.New)
}

func (written Change) transactions() int {
	made := map[string]bool{}
	for _, step := range written.steps {
		made[step.Xact] = true
	}
	return len(made)
}

type indexBatches map[string]bool

func batchesIn(changes []Change) indexBatches {
	batches := indexBatches{}
	for _, written := range changes {
		if (written.Table == indexQueue || written.Table == countsQueue) && written.Op == "DELETE" {
			batches[written.Xact] = true
		}
	}
	return batches
}

func (b indexBatches) wrote(written Change) bool {
	return batchedTables[written.Table] && b[written.Xact]
}

func outsideBatches(changes []Change) []Change {
	return slices.DeleteFunc(slices.Clone(changes), batchesIn(changes).wrote)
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
