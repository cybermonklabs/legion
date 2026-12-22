package versions

import (
	"cmp"
	"slices"
)

// maxSteps is the most steps a read of a version walks to a whole row (artifact_version_text).
const maxSteps = 15

// rowForm is how a version row stores its text, as plan reads it.
type rowForm uint8

const (
	formWhole rowForm = iota
	formDelta
	formFile
)

// planRow is one version row of a document as plan reads it: its number, its form, the
// delta_base of a delta row, and whether its text equals the text of version number+1, which only
// holds where that version is a document version.
type planRow struct {
	number     int
	form       rowForm
	base       int
	equalsNext bool
}

// changeKind is what a change writes.
type changeKind uint8

const (
	// repoint moves the delta_base of every delta member of a run, from number, the run's lowest
	// version, to base−1, whose delta_base is below base, onto base, the run's top
	// (RepointStatement). It writes form rows alone.
	repoint changeKind = iota
	// demote turns the whole row number into a delta on base (DemoteStatement).
	demote
)

// change is one write of the pass. moves is the count of delta members a repoint moves, as plan
// reads them.
type change struct {
	kind   changeKind
	number int
	base   int
	moves  int
}

// run is a longest range first..top of consecutive document versions with equal text, as indexes
// into plan's rows.
type run struct {
	first, top int
}

// target is the form the storage rule gives a document version: whole, or a delta on base.
type target struct {
	whole bool
	base  int
}

// plan answers the changes that bring rows, the version rows of one document in number order, to
// the storage rule: the newest version whole; each member of a run of equal versions a delta that
// names its run's top; each top a delta on the version after it unless a read would walk more
// than maxSteps, counting a member's step to its top and a top's step to the version after it as
// one step each. A top whose next version is a file, or is no version, stays whole.
//
// A top below the newest run waits, whole, while that run is the newest version alone and the
// top's block has room for one more step but not two: the next save then decides it. So every
// decision holds whatever the newest run becomes, and no change is ever undone: a delta never
// becomes whole, a top's delta_base never moves, and a member's delta_base only moves up, to its
// run's top.
//
// The changes come in the order that keeps every read within maxSteps after any prefix of them:
// first one repoint for each run with a member whose delta_base is below its top, the highest run
// first, then each demotion, highest number first. A row whose stored form the rule would undo is
// left as it is.
func plan(rows []planRow) []change {
	if len(rows) == 0 {
		return nil
	}
	runs := runsOf(rows)
	targets := targetsOf(rows, runs)

	var repoints, demotions []change
	for _, r := range runs {
		moves := 0
		for i := r.first; i <= r.top; i++ {
			want, row := targets[i], rows[i]
			switch {
			case want.whole:
			case row.form == formWhole:
				demotions = append(demotions, change{kind: demote, number: row.number, base: want.base})
			case row.form == formDelta && row.base < want.base && i < r.top:
				moves++
			}
		}
		if moves > 0 {
			repoints = append(repoints, change{kind: repoint, number: rows[r.first].number, base: rows[r.top].number, moves: moves})
		}
	}
	slices.SortFunc(repoints, func(a, b change) int { return cmp.Compare(b.base, a.base) })
	slices.SortFunc(demotions, func(a, b change) int { return cmp.Compare(b.number, a.number) })
	return append(repoints, demotions...)
}

// runsOf is the runs of rows' document versions, in number order.
func runsOf(rows []planRow) []run {
	runs := make([]run, 0, len(rows))
	for i, row := range rows {
		if row.form == formFile {
			continue
		}
		if n := len(runs); n > 0 && runs[n-1].top == i-1 && continuesRun(rows[i-1], row) {
			runs[n-1].top = i
			continue
		}
		runs = append(runs, run{first: i, top: i})
	}
	return runs
}

// continuesRun reports whether next, the row after row, holds the same text as row.
func continuesRun(row, next planRow) bool {
	return row.form != formFile && next.form != formFile && next.number == row.number+1 && row.equalsNext
}

// targetsOf is the form the storage rule gives each row of rows, by index.
func targetsOf(rows []planRow, runs []run) []target {
	newest := rows[len(rows)-1].number
	targets := make([]target, len(rows))
	worst, inBlock := 0, false
	for k, r := range runs {
		top := rows[r.top].number
		for i := r.first; i < r.top; i++ {
			targets[i] = target{base: top}
		}
		members := 0
		if r.top > r.first {
			members = 1
		}
		if inBlock {
			worst += 1 + members
		} else {
			worst, inBlock = members, true
		}
		if top == newest || k+1 == len(runs) || rows[runs[k+1].first].number != top+1 {
			targets[r.top] = target{whole: true}
			inBlock = false
			continue
		}
		next := runs[k+1]
		// The cost of entering the next run, which may still grow while it is the newest version
		// alone.
		enterMost := 1
		if next.top > next.first || rows[next.top].number == newest {
			enterMost = 2
		}
		if worst+enterMost <= maxSteps {
			targets[r.top] = target{base: top + 1}
			continue
		}
		targets[r.top] = target{whole: true}
		inBlock = false
	}
	return targets
}
