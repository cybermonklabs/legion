//go:build testhooks

package store

import (
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"runtime/pprof"
	"slices"
	"strings"
	"testing"
	"time"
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
		fmt.Fprintf(&line, " %s in mode %d", lineLockName(want.lock), want.mode)
	}
	for _, lock := range l.found {
		fmt.Fprintf(&line, ", found %s busy", lineLockName(lock))
	}
	return line.String()
}

func lineLockName(lock turnLock) string {
	if lock.load != "" {
		return lock.owner.LockKey() + "/" + lock.load
	}
	return lock.name()
}

func standInLine(line []lineTurn) (*turnQueue, []*turn) {
	q := newTurnQueue(defaultTurnLimits)
	turns := make([]*turn, len(line))
	for index, l := range line {
		waiting := q.join(nil, l.number, nil)
		waiting.kept, waiting.step, waiting.gaveBack, waiting.waitedRound = l.kept, l.step, l.gaveBack, l.waitedRound
		for _, want := range l.wants {
			q.learn(waiting, want.lock, want.mode, want.turnAsk)
		}
		q.noteFound(waiting, l.found...)
		waiting.state = turnWaiting
		turns[index] = waiting
	}
	return q, turns
}

func textOfLine(line []lineTurn) string {
	lines := make([]string, len(line))
	for index, l := range line {
		lines[index] = l.String()
	}
	return strings.Join(lines, "\n")
}

func requireSomeoneMayGo(t *testing.T, line []lineTurn) {
	t.Helper()
	q, _ := standInLine(line)
	order := q.order()
	if slices.ContainsFunc(q.turns, func(waiting *turn) bool { return !waiting.kept && order.mayGo(waiting) }) {
		return
	}
	t.Fatalf("each of these writers waits for another one:\n%s", textOfLine(line))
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

func TestAWriteThatGaveItsLocksBackStillWaitsForTheStepBeforeIt(t *testing.T) {
	t.Parallel()
	issues := turnIssues(2)
	found, other, document := turnLock{owner: issues[0]}, turnLock{owner: issues[1]}, turnLock{owner: issues[0], load: "document"}
	alone := func(lock turnLock) turnWant { return turnWant{lock: lock, mode: turnExclusive} }
	shared := func(lock turnLock) turnWant { return turnWant{lock: lock, mode: turnShared} }
	for _, test := range []struct {
		name        string
		step, write []turnWant
	}{
		{name: "it gave back a lock that the step waits for", step: []turnWant{shared(found), alone(document), alone(other)}, write: []turnWant{alone(other), shared(found), alone(document)}},
		{name: "the step stands at a lock that they share, and stops it at another one", step: []turnWant{alone(other), shared(found)}, write: []turnWant{shared(found), shared(other)}},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			q, turns := standInLine([]lineTurn{{number: 1, gaveBack: 9, step: true, wants: test.step, found: []turnLock{found}}, {number: 2, wants: test.write}})
			step, write := turns[0], turns[1]
			q.age(write)
			if q.order().mayGo(write) {
				t.Fatal("the write may go, though the step stops it at the locks that it takes next, and so it tries without end")
			}
			q.end(step)
			if !q.order().mayGo(write) {
				t.Fatal("the write still waits after the step has ended")
			}
		})
	}
}

func TestALateWriteThatNeedsALockAloneHoldsUpNobodyWhoSharesIt(t *testing.T) {
	t.Parallel()
	board := turnLock{advisory: AdvisoryLock{Key: "the board"}}
	q, turns := standInLine([]lineTurn{
		{number: 1, wants: []turnWant{{lock: board, mode: turnExclusive}}, found: []turnLock{board}},
		{number: 2, wants: []turnWant{{lock: board, mode: turnShared}}, found: []turnLock{board}},
		{number: 3, wants: []turnWant{{lock: board, mode: turnExclusive}}},
	})
	late, sharing, later := turns[0], turns[1], turns[2]
	if q.order().mayGo(sharing) {
		t.Fatal("the write that shares the lock may go before the earlier one has waited its time")
	}
	q.age(late)
	q.age(later)
	if order := q.order(); !order.mayGo(late) || !order.mayGo(sharing) || order.mayGo(later) {
		t.Fatalf("the late write may go: %t, the one that shares the lock: %t, the later one that needs it alone: %t; want all but the last", order.mayGo(late), order.mayGo(sharing), order.mayGo(later))
	}
}

// drawLine draws a line in which every writer waits in memory and each kept place has its repeat.
func drawLine(draw *rand.Rand) []lineTurn {
	issues, board := turnIssues(3), turnLock{advisory: AdvisoryLock{Key: "the board"}}
	some := func(busy bool) (wants []turnWant, found []turnLock) {
		want := func(lock turnLock, mode turnMode) {
			wants = append(wants, turnWant{lock: lock, mode: mode})
			if busy && draw.IntN(3) == 0 {
				found = append(found, lock)
			}
		}
		for _, at := range draw.Perm(len(issues))[:1+draw.IntN(len(issues))] {
			want(turnLock{owner: issues[at]}, turnMode(1+draw.IntN(2)))
			for _, document := range draw.Perm(2)[:max(0, draw.IntN(5)-2)] {
				wants = append(wants, turnWant{lock: turnLock{owner: issues[at], load: fmt.Sprint(document)}, mode: turnExclusive})
			}
		}
		if draw.IntN(2) == 0 {
			want(board, turnMode(1+draw.IntN(2)))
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
			place := lineTurn{number: waiting.number, kept: true, wants: waiting.wants}
			if draw.IntN(2) == 0 {
				place.wants, _ = some(false)
			}
			line = append(line, place)
		}
		line = append(line, waiting)
	}
	return line
}

// TestALineOfWaitingWritersNeverStandsStill requires that one writer of each drawn line is free to
// go, because nobody else would wake the others.
func TestALineOfWaitingWritersNeverStandsStill(t *testing.T) {
	t.Parallel()
	for seed := range uint64(20_000) {
		requireSomeoneMayGo(t, drawLine(rand.New(rand.NewPCG(seed, 1))))
	}
}

type linePlay struct {
	t       *testing.T
	draw    *rand.Rand
	line    []lineTurn
	queue   *turnQueue
	waiting []*lineWriter
	running []func()
	log     []string
}

type lineWriter struct {
	*turn
	place *turn
	wants []turnWant
	loads turnLock
	reads bool
	tries int
	ages  bool
}

func newLinePlay(t *testing.T, seed uint64) *linePlay {
	draw := rand.New(rand.NewPCG(seed, 2))
	p := &linePlay{t: t, draw: draw, line: drawLine(draw)}
	var turns []*turn
	p.queue, turns = standInLine(p.line)
	for index, turn := range turns {
		if turn.kept {
			continue
		}
		writer := &lineWriter{turn: turn, wants: p.line[index].wants, tries: draw.IntN(3), ages: !turn.step && draw.IntN(2) == 0}
		if index > 0 && turns[index-1].kept {
			writer.place = turns[index-1]
		}
		if at := slices.IndexFunc(turn.order, func(lock turnLock) bool { return lock.load != "" }); at >= 0 {
			writer.reads = draw.IntN(2) == 0
			if !turn.step && draw.IntN(2) == 0 {
				writer.loads = turn.order[at]
			}
		}
		p.waiting = append(p.waiting, writer)
	}
	return p
}

func (p *linePlay) fail(format string, args ...any) {
	p.t.Helper()
	p.t.Fatalf("%s:\n%s\n%s", fmt.Sprintf(format, args...), textOfLine(p.line), strings.Join(p.log, "\n"))
}

func (p *linePlay) run() {
	p.t.Helper()
	for len(p.waiting)+len(p.running) > 0 {
		if len(p.log) > 3000 {
			p.log = p.log[len(p.log)-30:]
			p.fail("the line does not come to its end, and its last moves are these")
		}
		for _, w := range p.waiting {
			if w.ages && w.loads == (turnLock{}) && w.state == turnWaiting && p.draw.IntN(3) == 0 {
				p.ages(w)
			}
		}
		order := p.queue.order()
		p.requirePlacesKept(order)
		free := slices.DeleteFunc(slices.Clone(p.waiting), func(w *lineWriter) bool { return w.state != turnWaiting || !order.mayGo(w.turn) })
		if len(free)+len(p.running) == 0 {
			p.fail("each writer that is left waits for another one")
		}
		if next := p.draw.IntN(len(free) + len(p.running)); next < len(free) {
			p.goes(free[next])
		} else {
			next -= len(free)
			ends := p.running[next]
			p.running = slices.Delete(p.running, next, next+1)
			ends()
		}
	}
	if len(p.queue.turns)+len(p.queue.byLock)+len(p.queue.loads) > 0 {
		p.fail("a writer that has ended still stands in line")
	}
}

func (p *linePlay) ages(w *lineWriter) {
	p.log = append(p.log, fmt.Sprintf("the writer of number %d has waited its time", w.number))
	w.ages = false
	p.queue.age(w.turn)
	if w.place != nil {
		p.queue.end(w.place)
		w.place = nil
	}
}

func (p *linePlay) goes(w *lineWriter) {
	p.t.Helper()
	note := func(what string) { p.log = append(p.log, fmt.Sprintf("the writer of number %d %s", w.number, what)) }
	if !p.queue.claimKnown(w.turn, false) {
		p.fail("the writer of number %d may go and does not get its locks", w.number)
	}
	switch {
	case w.loads != (turnLock{}):
		note("loads " + lineLockName(w.loads))
		w.load, w.loads = w.loads, turnLock{}
		p.queue.startLoad(w.turn)
		p.running = append(p.running, func() {
			note("has loaded")
			p.queue.giveBack(w.turn)
		})
		return
	case slices.ContainsFunc(w.wants, func(want turnWant) bool {
		return !p.queue.claim(w.turn, []turnLock{want.lock}, want.mode, false, 0)
	}):
		note("finds one of its locks taken")
		p.queue.giveBack(w.turn)
		return
	case w.tries > 0:
		w.tries--
		busy := append(slices.DeleteFunc(slices.Clone(w.order), func(lock turnLock) bool { return lock.load != "" }), turnLock{rows: true})[p.draw.IntN(2)]
		note("finds " + lineLockName(busy) + " busy")
		p.queue.noteFound(w.turn, busy)
		p.queue.giveBack(w.turn)
		return
	}
	note("has its turn")
	p.queue.grant(w.turn)
	if w.place != nil {
		p.queue.end(w.place)
	}
	p.waiting = slices.DeleteFunc(p.waiting, func(other *lineWriter) bool { return other == w })
	if w.reads {
		p.queue.hold(w.turn)
		p.queue.end(w.turn)
		p.queue.leaveOwners(w.turn)
	}
	p.running = append(p.running, func() {
		note("ends")
		if w.reads {
			p.queue.release(w.turn)
		} else {
			p.queue.end(w.turn)
		}
	})
}

func (p *linePlay) requirePlacesKept(order *turnOrder) {
	p.t.Helper()
	for _, place := range p.queue.turns {
		if !place.kept {
			continue
		}
		for _, other := range p.queue.turns {
			if other.number <= place.number || other.state != turnWaiting || !order.mayGo(other) {
				continue
			}
			for lock, mode := range place.known {
				if mode.conflicts(other.known[lock]) && (lock.load != "" || len(p.queue.loads) == 0) {
					p.fail("the writer of number %d may go before the repeat of number %d, though both need %s", other.number, place.number, lineLockName(lock))
				}
			}
		}
	}
}

// TestEachWriterOfALineGoesThoughDocumentsLoad plays drawn lines to their end. The writers load
// documents first, find locks busy, and read their documents again once they left their owners. In
// each state one of them goes or ends, also once some have waited for TurnLimits.Release, and no writer
// goes before the repeat of an earlier place that needs one of its documents, or one of its owners
// while nothing loads.
func TestEachWriterOfALineGoesThoughDocumentsLoad(t *testing.T) {
	t.Parallel()
	directory := os.Getenv("TEST_UNDECLARED_OUTPUTS_DIR")
	if directory == "" {
		t.Fatal("the writer line profile requires the test output directory")
	}
	profile, err := os.Create(filepath.Join(directory, "writer-line.cpu.pprof"))
	if err != nil {
		t.Fatal(err)
	}
	defer profile.Close()
	if err := pprof.StartCPUProfile(profile); err != nil {
		t.Fatal(err)
	}
	defer pprof.StopCPUProfile()
	var setup, play time.Duration
	for seed := range uint64(3_000) {
		began := time.Now()
		line := newLinePlay(t, seed)
		drawn := time.Now()
		line.run()
		setup += drawn.Sub(began)
		play += time.Since(drawn)
	}
	t.Logf("writer line phases: seeds=3000 setup=%s play=%s", setup, play)
}
