package versions

import (
	"cmp"
	"slices"
)

const maxSteps = 15

type rowForm uint8

const (
	formWhole rowForm = iota
	formDelta
	formFile
)

type planRow struct {
	number     int
	form       rowForm
	base       int
	equalsNext bool
}

type changeKind uint8

const (
	repoint changeKind = iota
	demote
)

type change struct {
	kind   changeKind
	number int
	base   int
	moves  int
}

type run struct {
	first, top int
}

type target struct {
	whole bool
	base  int
}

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

func continuesRun(row, next planRow) bool {
	return row.form != formFile && next.form != formFile && next.number == row.number+1 && row.equalsNext
}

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
