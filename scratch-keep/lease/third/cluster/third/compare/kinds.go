package main

import (
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"

	model "thirdcomparison/compare/model"
)

var (
	relationNames = []string{"lower", "equal", "higher", "none"}
	holderNames   = []string{"this process", "another process of the session", "another session", "a refusal without a name", "nobody", "says nothing of it"}
	endedNames    = []string{"no own epoch yet", "own epoch lives", "superseded", "claim_again", "no_lease", "a refusal in another's name", "a release was done", "a read shows it as released", "a higher epoch", "its next claim is held with a lower epoch"}
	timingNames   = []string{"before that question", "between that question and its answer", "after that answer"}
	answerNames   = []string{
		"claim: held", "claim: refused, this process", "claim: refused, another process", "claim: refused, another session", "claim: refused, no name",
		"read: this process", "read: another process", "read: another session", "read: released", "read: no_lease",
		"release: done", "release: superseded", "release: claim_again", "mail: superseded", "mail: claim_again",
	}
)

const (
	isLower, isEqual, isHigher, isNone = 0, 1, 2, 3
	noneYet, stillLives, byHigherEpoch = 0, 1, 8
)

type table struct {
	name       string
	rows, cols []string
	first      int
}

var tables = func() []table {
	var answersAndTimes []string
	for _, answer := range answerNames {
		for _, timing := range timingNames {
			answersAndTimes = append(answersAndTimes, answer+", "+timing)
		}
	}
	each := []string{"sequences"}
	all := []table{
		{name: "The epoch that an answer names, against the highest one known", rows: relationNames, cols: each},
		{name: "The holder that an answer names", rows: holderNames, cols: each},
		{name: "How the last own epoch had ended when an answer came", rows: endedNames, cols: each},
		{name: "When the question went out against another answer", rows: timingNames, cols: each},
		{name: "The epoch that an answer names, and the holder", rows: relationNames, cols: holderNames},
		{name: "The epoch that an answer names, and how the last own epoch had ended", rows: relationNames, cols: endedNames},
		{name: "The holder, and how the last own epoch had ended", rows: holderNames, cols: endedNames},
		{name: "The epoch that an answer names, and when its question went out against another answer", rows: relationNames, cols: timingNames},
		{name: "The holder, and when the question went out against another answer", rows: holderNames, cols: timingNames},
		{name: "How the last own epoch had ended, and when the question went out against another answer", rows: endedNames, cols: timingNames},
		{name: "An answer, and an earlier answer with the time of the question against it", rows: answerNames, cols: answersAndTimes},
	}
	first := 0
	for i := range all {
		all[i].first = first
		first += len(all[i].rows) * len(all[i].cols)
	}
	return all
}()

const (
	relations, holders, endings, timings = 0, 1, 2, 3 // each kind alone
	pairsFrom                            = 4
)

func (m *met) alone(t, row int) { m.add(tables[t].first + row) }

func (m *met) pair(t, row, col int) {
	t += pairsFrom
	m.add(tables[t].first + row*len(tables[t].cols) + col)
}

func relationOf(e model.Event, was observation) int {
	switch epoch := uint64(e.Epoch); {
	case epoch == 0:
		return isNone
	case epoch < was.Top:
		return isLower
	case epoch == was.Top:
		return isEqual
	}
	return isHigher
}

func holderKind(e model.Event) int {
	switch {
	case e.Result == model.Released:
		return 4
	case e.Result == model.Unavailable, e.Result == model.NotAllowed:
		return 5
	case e.Result == model.Held, e.Holder.Kind == model.Self:
		return 0
	case e.Holder.Kind == model.SameSession:
		return 1
	case e.Holder.Kind == model.OtherSession:
		return 2
	case e.Holder.Kind == model.HiddenSession:
		return 3
	case e.Result == model.NoLease, e.Result == model.Done:
		return 4
	}
	return 5
}

func answerKind(e model.Event) int {
	switch {
	case e.Kind == model.MailEnd:
		return 13 + int(e.Result-model.Superseded)
	case e.Op == model.Release:
		return 10 + int(e.Result-model.Done)
	case e.Result == model.Held:
		return 0
	case e.Result == model.Refused:
		return 1 + holderKind(e)
	case e.Result == model.Lease:
		return 5 + holderKind(e)
	case e.Result == model.Released:
		return 8
	}
	return 9
}

// meets notes which kinds this answer brings together, and how the last own epoch stands after it.
func (s *search) meets(p, q *path, sys, next *system, e model.Event, o open) {
	was, is := ofThird(sys.third), ofThird(next.third)
	relation, holder := relationOf(e, was), holderKind(e)
	q.met.alone(relations, relation)
	q.met.alone(holders, holder)
	q.met.alone(endings, p.ended)
	q.met.pair(0, relation, holder)
	q.met.pair(1, relation, p.ended)
	q.met.pair(2, holder, p.ended)
	for _, r := range p.records[:p.arrived] {
		timing := 0
		switch {
		case o.place > r.arrived:
			timing = 2
		case o.place > r.sent || r.event.Kind == model.MailEnd:
			timing = 1
		}
		if e.Kind == model.MailEnd {
			q.met.pair(6, answerKind(e), 3*answerKind(r.event)+1)
			continue
		}
		q.met.alone(timings, timing)
		q.met.pair(3, relation, timing)
		q.met.pair(4, holder, timing)
		q.met.pair(5, p.ended, timing)
		q.met.pair(6, answerKind(e), 3*answerKind(r.event)+timing)
	}
	namesSelf := e.Kind == model.Answer && (e.Result == model.Held || e.Result == model.Lease && e.Holder.Kind == model.Self)
	switch {
	case is.Lives && !(was.Lives && was.Top == is.Top):
		q.ended, q.lastOwn = stillLives, e.Epoch
	case was.Lives && !is.Lives:
		q.ended = endedBy(e, was)
	case namesSelf && e.Epoch > p.lastOwn && !is.Lives:
		q.ended, q.lastOwn = byHigherEpoch, e.Epoch
	}
}

func endedBy(e model.Event, was observation) int {
	if uint64(e.Epoch) > was.Top {
		return byHigherEpoch
	}
	switch e.Result {
	case model.Superseded:
		return 2
	case model.ClaimAgain:
		return 3
	case model.NoLease:
		return 4
	case model.Refused:
		return 5
	case model.Done:
		return 6
	case model.Released:
		return 7
	case model.Held:
		return 9
	}
	panic(fmt.Sprintf("an own epoch ended by %+v", e))
}

type tally struct {
	prefixes, tries uint64
	sequences       [mostAnswers + 1][2]uint64
	differing, open [pairs][mostAnswers + 1][2]uint64
	kinds           [mostAnswers + 1][2][]uint64
	differences     map[string]*difference
}

func newTally() tally {
	last := tables[len(tables)-1]
	t := tally{differences: map[string]*difference{}}
	for n := range t.kinds {
		for class := range t.kinds[n] {
			t.kinds[n][class] = make([]uint64, last.first+len(last.rows)*len(last.cols))
		}
	}
	return t
}

func classOf(isRestored bool) int {
	if isRestored {
		return 1
	}
	return 0
}

func (t *tally) counts(p *path) {
	class := classOf(p.restore)
	t.sequences[p.arrived][class]++
	for pair := range pairs {
		if p.differs[pair] {
			t.differing[pair][p.arrived][class]++
		} else if p.leftOpen[pair] {
			t.open[pair][p.arrived][class]++
		}
	}
	kinds := t.kinds[p.arrived][class]
	p.met.each(func(i int) { kinds[i]++ })
}

// cannotBe says why no answer brings two kinds together, or nothing if it only did not happen.
func cannotBe(row, col string, class int) string {
	isMail := strings.HasPrefix(row, "mail:")
	switch {
	case class == 0 && (row == endedNames[9] || col == endedNames[9]):
		return "a claim during a hold is answered with a lower epoch only after a restore"
	case strings.HasPrefix(col, "mail:") && !isMail && strings.HasSuffix(col, timingNames[0]), isMail && !strings.HasSuffix(col, timingNames[1]):
		return "the question of a call for mail has no place of its own, so its answers stand in the middle column alone"
	case strings.HasPrefix(row, "claim:") && strings.HasPrefix(col, "release:") && strings.HasSuffix(col, timingNames[1]),
		strings.HasPrefix(row, "release:") && strings.HasPrefix(col, "claim:") && strings.HasSuffix(col, timingNames[0]):
		return "a claim waits while a release has no answer (K5), so this needs a second release and one answer more"
	case col == holderNames[3] && row != relationNames[isNone]:
		return "a refusal carries no epoch"
	case col == holderNames[5] && (row == relationNames[isHigher] || row == relationNames[isNone]):
		return "superseded and claim_again speak of the call's own epoch, and the library knows that one"
	case row == holderNames[5] && col == endedNames[noneYet]:
		return "superseded and claim_again come only to a call under an own epoch"
	}
	return ""
}

// writeKinds writes how many whole sequences of each length bring each pair of kinds together, and which pairs none does.
func (t *tally) writeKinds(w io.Writer, answers, class int) {
	for _, table := range tables {
		fmt.Fprintf(w, "\n## %s\n\n", table.name)
		if len(table.cols) <= 10 {
			fmt.Fprint(w, "| |")
			for _, col := range table.cols {
				fmt.Fprintf(w, " %s |", col)
			}
			fmt.Fprint(w, "\n| --- |")
			for range table.cols {
				fmt.Fprint(w, " ---: |")
			}
			fmt.Fprintln(w)
			for r, row := range table.rows {
				fmt.Fprintf(w, "| %s |", row)
				for c := range table.cols {
					fmt.Fprint(w, " ")
					for n := 1; n <= answers; n++ {
						if n > 1 {
							fmt.Fprint(w, " / ")
						}
						fmt.Fprint(w, t.kinds[n][class][table.first+r*len(table.cols)+c])
					}
					fmt.Fprint(w, " |")
				}
				fmt.Fprintln(w)
			}
			fmt.Fprintln(w)
		}
		never, open := map[string]int{}, 0
		for r, row := range table.rows {
			for c, col := range table.cols {
				if t.kinds[answers][class][table.first+r*len(table.cols)+c] != 0 {
					continue
				}
				if why := cannotBe(row, col, class); why != "" {
					never[why]++
					continue
				}
				open++
				fmt.Fprintf(w, "- NEVER MET, though it could be: %s + %s\n", row, col)
			}
		}
		for _, why := range slices.Sorted(maps.Keys(never)) {
			fmt.Fprintf(w, "- Empty for a reason, %d cells: %s\n", never[why], why)
		}
		if open == 0 {
			fmt.Fprintf(w, "- Every other cell was met within %d answers.\n", answers)
		}
	}
}
