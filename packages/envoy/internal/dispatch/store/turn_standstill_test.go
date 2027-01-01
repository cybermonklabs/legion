package store

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
)

type lineTurn struct {
	number, gaveBack        uint64
	kept, step, waitedRound bool
	wants                   []turnWant
	found                   []turnLock
}

func (l lineTurn) String() string {
	var line strings.Builder
	fmt.Fprintf(&line, "number %d, gave back %d, kept %t, step %t, waited a round %t, wants", l.number, l.gaveBack, l.kept, l.step, l.waitedRound)
	for _, want := range l.wants {
		fmt.Fprintf(&line, " %s in mode %d", want.lock.name(), want.mode)
	}
	for _, lock := range l.found {
		fmt.Fprintf(&line, ", found %s busy", lock.name())
	}
	return line.String()
}

func requireSomeoneMayGo(t *testing.T, line []lineTurn) {
	t.Helper()
	q := newTurnQueue(defaultTurnLimits)
	for _, l := range line {
		waiting := q.join(nil, l.number, nil)
		waiting.kept, waiting.step, waiting.gaveBack, waiting.waitedRound = l.kept, l.step, l.gaveBack, l.waitedRound
		for _, want := range l.wants {
			q.learn(waiting, want.lock, want.mode, want.turnAsk)
		}
		q.noteFound(waiting, l.found...)
		waiting.state = turnWaiting
	}
	order := q.order()
	if slices.ContainsFunc(q.turns, func(waiting *turn) bool { return !waiting.kept && order.mayGo(waiting) }) {
		return
	}
	lines := make([]string, len(line))
	for index, l := range line {
		lines[index] = l.String()
	}
	t.Fatalf("each of these writers waits for another one:\n%s", strings.Join(lines, "\n"))
}

func TestARepeatAndTheWritersBesideItsPlaceNeverAllWaitForEachOther(t *testing.T) {
	t.Parallel()
	issue, document := turnLock{owner: turnIssues(1)[0]}, turnLock{owner: Owner{Kind: OwnerArtifact, Key: "document"}}
	alone := func(lock turnLock) turnWant { return turnWant{lock: lock, mode: turnExclusive} }
	shared := func(lock turnLock) turnWant { return turnWant{lock: lock, mode: turnShared} }
	for _, test := range []struct {
		name string
		line []lineTurn
	}{
		{name: "an older step gave way, and the repeat needs one lock more than the overtaken attempt", line: []lineTurn{
			{number: 2, gaveBack: 9, step: true, wants: []turnWant{alone(issue), alone(document)}, found: []turnLock{issue}},
			{number: 5, kept: true, wants: []turnWant{shared(document)}},
			{number: 5, wants: []turnWant{shared(document), alone(issue)}},
		}},
		{name: "an older step gave way, and the repeat found their shared lock busy", line: []lineTurn{
			{number: 2, gaveBack: 9, step: true, wants: []turnWant{alone(document)}, found: []turnLock{document}},
			{number: 5, kept: true, wants: []turnWant{shared(document)}},
			{number: 5, wants: []turnWant{shared(document)}, found: []turnLock{document}},
		}},
		{name: "an older step gave way at a busy row, and the repeat did so after it", line: []lineTurn{
			{number: 2, gaveBack: 8, step: true, wants: []turnWant{alone(issue)}, found: []turnLock{{rows: true}}},
			{number: 5, kept: true, wants: []turnWant{alone(issue)}},
			{number: 5, gaveBack: 9, wants: []turnWant{alone(issue)}, found: []turnLock{{rows: true}}},
		}},
		{name: "two repeats found their shared lock busy", line: []lineTurn{
			{number: 5, kept: true, wants: []turnWant{shared(document)}},
			{number: 5, gaveBack: 9, wants: []turnWant{shared(document)}, found: []turnLock{document}},
			{number: 6, kept: true, wants: []turnWant{shared(document)}},
			{number: 6, wants: []turnWant{shared(document)}, found: []turnLock{document}},
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			requireSomeoneMayGo(t, test.line)
		})
	}
}

// TestALineOfWaitingWritersNeverStandsStill draws lines in which every writer waits in memory and
// each kept place has its repeat. One of the writers must be free to go in each of them, because
// nobody else would wake the others.
func TestALineOfWaitingWritersNeverStandsStill(t *testing.T) {
	t.Parallel()
	var locks []turnLock
	for _, issue := range turnIssues(3) {
		locks = append(locks, turnLock{owner: issue})
	}
	for seed := range uint64(40_000) {
		draw := rand.New(rand.NewPCG(seed, 1))
		some := func(busy bool) (wants []turnWant, found []turnLock) {
			for _, at := range draw.Perm(len(locks))[:1+draw.IntN(len(locks))] {
				wants = append(wants, turnWant{lock: locks[at], mode: turnMode(1 + draw.IntN(2))})
				if busy && draw.IntN(3) == 0 {
					found = append(found, locks[at])
				}
			}
			if busy && draw.IntN(4) == 0 {
				found = append(found, turnLock{rows: true})
			}
			return wants, found
		}
		var line []lineTurn
		for _, number := range draw.Perm(7)[:2+draw.IntN(5)] {
			waiting := lineTurn{number: uint64(1 + number), step: draw.IntN(3) == 0}
			if draw.IntN(2) == 0 {
				waiting.gaveBack = draw.Uint64N(20)
			}
			waiting.wants, waiting.found = some(true)
			if waiting.step {
				waiting.waitedRound = draw.IntN(2) == 0
				if draw.IntN(4) == 0 {
					waiting.number = stepWithoutNumber
				}
			} else if draw.IntN(2) == 0 {
				place := lineTurn{number: waiting.number, kept: true}
				place.wants, _ = some(false)
				line = append(line, place)
			}
			line = append(line, waiting)
		}
		requireSomeoneMayGo(t, line)
	}
}
