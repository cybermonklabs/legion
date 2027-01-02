package store

import (
	"cmp"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
)

type queuePlay struct {
	t      testing.TB
	rng    *rand.Rand
	queue  *turnQueue
	turns  []*playTurn
	kept   map[turnLock]turnMode
	now    int
	pauses bool
	log    []string

	mostWaited, stepWaited, mostTries, longestStep int
	oneTryOfEachTurn                               int
}

type playTurn struct {
	*turn
	name      string
	calls     []playCall
	works     int
	at        int
	elsewhere turnLock
	ticks     int
	came      int
	tries     int
	waited    int
	limit     int
	asleep    bool
	triedFor  map[*playTurn]int
	clock     int
}

type playCall struct {
	locks []turnLock
	mode  turnMode
	row   turnLock
}

const (
	playPartial = 5
	playRound   = 10
	waking      = 1
	shortWork   = 2
)

func newQueuePlay(t testing.TB, seed uint64) *queuePlay {
	return &queuePlay{
		t: t, rng: rand.New(rand.NewPCG(seed, 1)), queue: newTurnQueue(TurnLimits{Places: 100}), kept: map[turnLock]turnMode{}, pauses: seed%2 == 1,
	}
}

func playLock(name rune) turnLock { return turnLock{owner: IssueOwner(string(name))} }

func (p *queuePlay) note(format string, args ...any) {
	p.log = append(p.log, fmt.Sprintf("tick %d: ", p.now)+fmt.Sprintf(format, args...))
}

func (p *queuePlay) fail(format string, args ...any) {
	p.t.Helper()
	p.t.Fatalf("%s\n%s", fmt.Sprintf(format, args...), strings.Join(p.log, "\n"))
}

func (p *queuePlay) come(step bool, calls string, works int) {
	turn := &playTurn{turn: p.queue.join(nil, 0, nil), name: "write", came: p.now, tries: p.now, works: works, triedFor: map[*playTurn]int{}}
	if turn.step = step; step {
		turn.name = "step"
	}
	turn.name = fmt.Sprintf("%s %d{%s}", turn.name, turn.number, calls)
	for _, names := range strings.Split(calls, ",") {
		call := playCall{mode: turnExclusive}
		for _, name := range names {
			switch {
			case name == '\'':
				call.mode = turnShared
			case name < 'a':
				call.row = playLock(name)
			default:
				call.locks = append(call.locks, playLock(name))
			}
		}
		turn.calls = append(turn.calls, call)
	}
	p.oneTryOfEachTurn += turn.oneTry()
	for _, other := range p.turns {
		other.limit += turn.onceBeforeAnother()
	}
	p.startWait(turn)
	p.turns = append(p.turns, turn)
	p.note("%s comes", turn.name)
	p.open(turn)
}

func (p *queuePlay) keptOf(turn *playTurn, locks []turnLock) []turnLock {
	return slices.DeleteFunc(slices.Clone(locks), func(lock turnLock) bool { return !p.kept[lock].conflicts(turn.known[lock]) })
}

func (p *queuePlay) attempt(turn *playTurn, roundEnded bool) {
	if turn.state != turnWaiting {
		return
	}
	if turn.asleep && !roundEnded {
		if len(turn.wake) == 0 {
			if p.queue.order().mayGo(turn.turn) && !slices.ContainsFunc(p.turns, func(other *playTurn) bool { return other.state == turnTrying }) {
				p.fail("%s may go and nobody woke it", turn.name)
			}
			return
		}
		<-turn.wake
	}
	inLine := turn.elsewhere != (turnLock{}) && !turn.elsewhere.rows
	behind := p.writesBehind(turn)
	mayGo := p.queue.claimKnown(turn.turn, inLine)
	if inLine && !mayGo && p.queue.order().mayGo(turn.turn) {
		turn.elsewhere, turn.asleep = turnLock{}, false
		return
	}
	if turn.asleep = !mayGo; !mayGo {
		if roundEnded {
			p.queue.giveBack(turn.turn)
		}
		return
	}
	for _, write := range behind {
		turn.triedFor[write]++
		p.mostTries = max(p.mostTries, turn.triedFor[write])
		p.note("%s tries for the %d. time while %s waits", turn.name, turn.triedFor[write], write.name)
	}
	if turn.ticks = 0; inLine {
		p.stand(turn)
	} else if busy := p.keptOf(turn, turn.order); len(busy) > 0 {
		p.giveBack(turn, busy...)
	} else {
		p.queue.noteGotAllLocks(turn.turn)
		p.open(turn)
	}
}

func (p *queuePlay) open(turn *playTurn) {
	for ; turn.at < len(turn.calls); turn.at++ {
		if p.pauses && p.rng.IntN(3) == 0 {
			for _, other := range p.turns {
				other.limit++
			}
			return
		}
		call := turn.calls[turn.at]
		switch {
		case p.kept[call.row] != 0:
			p.giveBack(turn, turnLock{rows: true})
			return
		case len(call.locks) == 0 || turn.claims[call.locks[0]] != 0:
			continue
		case !p.queue.claim(turn.turn, call.locks, call.mode, true, 0):
			p.giveBack(turn)
			return
		}
		if busy := p.keptOf(turn, call.locks); len(busy) > 0 {
			p.giveBack(turn, busy...)
			return
		}
	}
	p.note("%s has its turn", turn.name)
	p.queue.grant(turn.turn)
	if turn.works == 0 {
		turn.works = 1 + p.rng.IntN(shortWork)
	}
	turn.ticks = turn.works
}

func (p *queuePlay) stand(turn *playTurn) {
	busy := p.keptOf(turn, turn.order)
	switch {
	case len(busy) == 0:
		p.queue.noteGotAllLocks(turn.turn)
		p.open(turn)
	case turn.step && len(turn.known) > 1 && turn.ticks >= playPartial:
		p.giveBack(turn, busy[0])
	default:
		p.queue.noteStandsAt(turn.turn, []turnWant{{lock: busy[0]}})
		turn.ticks++
	}
}

func (p *queuePlay) giveBack(turn *playTurn, busy ...turnLock) {
	turn.elsewhere, turn.at = turnLock{}, 0
	if len(busy) > 0 {
		turn.elsewhere = busy[0]
		p.queue.noteFound(turn.turn, busy...)
	}
	if p.queue.giveBack(turn.turn) {
		turn.tries = p.now
	}
	p.note("%s gives its locks back and found %d busy", turn.name, len(busy))
}

func (p *queuePlay) inAnyOrder(do func(*playTurn)) {
	turns := slices.Clone(p.turns)
	p.rng.Shuffle(len(turns), func(a, b int) { turns[a], turns[b] = turns[b], turns[a] })
	for _, turn := range turns {
		do(turn)
	}
}

func (p *queuePlay) tick() {
	p.inAnyOrder(func(turn *playTurn) {
		switch turn.state {
		case turnWorking:
			if turn.ticks--; turn.ticks < 0 {
				p.note("%s ends", turn.name)
				p.queue.end(turn.turn)
				p.turns = slices.DeleteFunc(p.turns, func(other *playTurn) bool { return other == turn })
			}
		case turnInLine:
			p.stand(turn)
		case turnTrying:
			p.open(turn)
		}
		p.attempt(turn, false)
	})
	p.inAnyOrder(func(turn *playTurn) {
		roundEnded := turn.step && turn.state == turnWaiting && len(turn.known) > 1 && p.now-turn.tries >= playRound
		if roundEnded {
			turn.tries, turn.elsewhere = p.now, turnLock{}
			p.queue.endRound(turn.turn)
		}
		p.attempt(turn, roundEnded)
	})
	if len(p.turns) > 0 && !slices.ContainsFunc(p.turns, func(turn *playTurn) bool {
		return turn.state != turnWaiting || p.queue.order().mayGo(turn.turn)
	}) {
		p.fail("nobody may go")
	}
	held := p.heldUpElsewhere()
	for _, turn := range p.turns {
		if turn.waited++; turn.state != turnWaiting || held[turn] {
			p.startWait(turn)
		}
		if turn.waited > turn.limit {
			p.fail("%s waited %d ticks with its locks free, want %d at most: each other turn once before it", turn.name, turn.waited, turn.limit)
		}
		if turn.step {
			p.stepWaited = max(p.stepWaited, turn.waited)
		} else {
			p.mostWaited = max(p.mostWaited, turn.waited)
		}
		if turn.step && turn.state != turnWorking {
			p.longestStep = max(p.longestStep, p.now-turn.came)
		}
	}
	p.now++
}

func (turn *playTurn) needs(lock turnLock) bool {
	return slices.ContainsFunc(turn.calls, func(call playCall) bool { return call.row == lock || slices.Contains(call.locks, lock) })
}

func (turn *playTurn) meets(other *playTurn) bool {
	return slices.ContainsFunc(turn.calls, func(call playCall) bool {
		return slices.ContainsFunc(call.locks, func(lock turnLock) bool { return other.known[lock].conflicts(call.mode) })
	})
}

func (p *queuePlay) heldUpElsewhere() map[*playTurn]bool {
	held := map[*playTurn]bool{}
	for _, turn := range slices.SortedFunc(slices.Values(p.turns), func(a, b *playTurn) int { return cmp.Compare(a.number, b.number) }) {
		for lock := range p.kept {
			held[turn] = held[turn] || turn.needs(lock)
		}
		for _, other := range p.turns {
			held[turn] = held[turn] || other != turn && slices.ContainsFunc(other.order, turn.needs) &&
				(other.state == turnWorking && other.works > shortWork || other.state == turnInLine && (!other.step || len(other.known) == 1) ||
					other.waiting() && (turn.step || !other.step) && other.number < turn.number && held[other])
		}
	}
	return held
}

func (p *queuePlay) writesBehind(step *playTurn) []*playTurn {
	held := p.heldUpElsewhere()
	return slices.DeleteFunc(slices.Clone(p.turns), func(write *playTurn) bool {
		return !step.step || write.step || write.state != turnWaiting || held[write] ||
			!slices.ContainsFunc(write.order, func(lock turnLock) bool { return write.known[lock].conflicts(step.known[lock]) }) ||
			slices.ContainsFunc(p.turns, func(other *playTurn) bool {
				return other != write && other != step && (other.state != turnWaiting || !other.step && other.number < write.number) && write.meets(other)
			})
	})
}

func (p *queuePlay) runClocks() {
	for _, write := range p.turns {
		if write.step || write.state != turnWaiting || p.stopsTheClock(write) {
			continue
		}
		limit := p.oneTryOfEachTurn - write.oneTry() + waking
		if write.clock++; write.clock > limit {
			p.fail("%s waited %d ticks that no write before it, no work and no busy lock explains, want one try of each other turn and one waking at most, %d", write.name, write.clock, limit)
		}
	}
}

// startWait counts from now on how long turn waits, and lets each other turn go before it once.
func (p *queuePlay) startWait(turn *playTurn) {
	turn.waited, turn.limit = 0, waking
	for _, other := range p.turns {
		if other != turn {
			turn.limit += other.onceBeforeAnother()
		}
	}
}

// onceBeforeAnother is how long a turn whose locks are free keeps one behind it waiting: it is woken, works for
// shortWork and ends in the tick after that. A step of several locks can stand at one of them first.
func (turn *playTurn) onceBeforeAnother() int {
	ticks := waking + shortWork + 1
	if turn.step {
		ticks += playPartial + 1
	}
	return ticks
}

func (turn *playTurn) oneTry() int {
	if turn.step {
		return len(turn.calls) + playPartial
	}
	return len(turn.calls)
}

func (p *queuePlay) stopsTheClock(write *playTurn) bool {
	for lock := range p.kept {
		if write.needs(lock) {
			return true
		}
	}
	return slices.ContainsFunc(p.turns, func(other *playTurn) bool {
		switch {
		case other == write:
			return false
		case !other.step && other.number < write.number:
			return write.meets(other) || other.meets(write)
		case other.state == turnWorking || other.state == turnInLine && !other.step:
			return write.meetsClaims(other)
		}
		return other.state == turnInLine && write.needs(other.elsewhere)
	})
}

func (turn *playTurn) meetsClaims(other *playTurn) bool {
	return slices.ContainsFunc(turn.calls, func(call playCall) bool {
		return slices.ContainsFunc(call.locks, func(lock turnLock) bool { return other.claims[lock].conflicts(call.mode) })
	})
}

func (p *queuePlay) keepWriting(names string) {
	for _, name := range names {
		writes := 0
		for _, turn := range p.turns {
			if !turn.step && turn.needs(playLock(name)) {
				writes++
			}
		}
		for ; writes < 2; writes++ {
			p.come(false, string(name), 1+p.rng.IntN(8))
		}
	}
}

func TestAWriteOfAFreeLockWaitsForOneTryOfAStepAtMost(t *testing.T) {
	t.Parallel()
	type comes struct {
		at    int
		step  bool
		calls string
	}
	const step, write = true, false
	stream := []comes{{0, step, "x,p"}}
	for at := 2; at < 200; at += 5 {
		stream = append(stream, comes{at, write, "x"})
	}
	const twelve = "abcdefghijkm"
	for _, test := range []struct {
		name   string
		turns  []comes
		kept   string
		freed  map[int]rune
		works  int
		steady string

		waits, tries, steps int
	}{
		{name: "a second step of the free lock came first", turns: []comes{{0, step, "x,p"}, {2, step, "x"}, {3, write, "x"}}, kept: "p", waits: 8, tries: 1},
		{name: "a second step of both locks came first", turns: []comes{{0, step, "x,p"}, {2, step, "xp"}, {3, write, "x"}}, kept: "p", waits: 5},
		{name: "a write in line stops the step before", turns: []comes{{0, write, "q"}, {2, step, "x,q"}, {4, step, "x,p"}, {45, write, "x"}}, kept: "pq", freed: map[int]rune{40: 'p'}, waits: 2},
		{name: "a step found a lock busy that is free again", turns: []comes{{0, write, "q"}, {2, step, "y,r"}, {4, step, "qy"}, {20, write, "y"}}, kept: "qr", waits: 5},
		{name: "two steps have one lock each of the write", turns: []comes{{0, step, "x,p"}, {2, step, "y,q"}, {4, write, "xy"}}, kept: "pq", waits: 7},
		{name: "a write in line with two locks stops the step before", turns: []comes{{0, write, "y,q"}, {2, step, "x,y"}, {4, step, "x,p"}, {45, write, "x"}}, kept: "pq", freed: map[int]rune{40: 'p'}, waits: 2},
		{name: "a step waits behind a step that waits", turns: []comes{{0, step, "ry"}, {2, step, "rxy"}, {4, step, "qx"}, {45, write, "x"}}, kept: "qr", freed: map[int]rune{30: 'q'}, waits: 2},
		{name: "the second lock of a step in line is free", turns: []comes{{0, step, "pq"}, {3, write, "q"}}, kept: "pq", freed: map[int]rune{1: 'q'}, waits: 4},
		{name: "the step goes once its lock is free though writes keep coming", turns: stream, kept: "p", freed: map[int]rune{40: 'p'}, waits: 12, tries: 1, steps: 50},
		{name: "the step before waits for a busy row", turns: []comes{{0, write, "x,R"}, {2, step, "xp"}, {5, write, "p"}, {8, write, "p"}}, kept: "R", waits: 2},
		{name: "a turn works under the other lock of the step", turns: []comes{{0, write, "w"}, {1, step, "xw"}, {3, write, "x"}, {5, write, "x"}}, works: 9, waits: 4},
		{name: "a turn works under the second lock that the step asks for", turns: []comes{{0, write, "w"}, {1, step, "x,w"}, {3, write, "x"}, {5, write, "x"}}, works: 9, waits: 5},
		{name: "a step waits behind a step that waits for work", turns: []comes{{0, write, "w"}, {1, step, "xw"}, {2, step, "yx"}, {4, write, "y"}}, works: 9, waits: 4},
		{name: "a step waits behind a step that waited one round for work", turns: []comes{{0, write, "w"}, {1, step, "xw"}, {14, step, "yx"}}, works: 40, waits: 6, steps: 45},
		{name: "two steps share a busy lock", turns: []comes{{0, step, "r,p'"}, {1, step, "x,p'"}, {7, step, "xr"}, {10, write, "x"}}, kept: "pr", freed: map[int]rune{4: 'r'}, waits: 12, tries: 1},
		{name: "a write that found its row busy keeps the locks of a step", turns: []comes{{0, step, "xp"}, {4, write, "y,x,R"}}, kept: "pR", freed: map[int]rune{30: 'p'}, waits: 6, tries: 1, steps: 40},
		{name: "a step of two locks under steady writes", turns: []comes{{4, step, "x,y"}}, steady: "xy", waits: 18, tries: 1, steps: 40},
		{name: "a step of twelve locks under steady writes", turns: []comes{{4, step, twelve}}, steady: twelve, waits: 20, tries: 1, steps: 30},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			for seed := range uint64(20) {
				p, turns := newQueuePlay(t, seed), test.turns
				for _, name := range test.kept {
					p.kept[playLock(name)] = turnExclusive
				}
				for range 240 {
					if test.steady != "" && len(turns) == 0 && !slices.ContainsFunc(p.turns, func(turn *playTurn) bool { return turn.step }) {
						break
					}
					if name, freed := test.freed[p.now]; freed {
						delete(p.kept, playLock(name))
					}
					for ; len(turns) > 0 && turns[0].at <= p.now; turns = turns[1:] {
						works := 0
						if p.now == 0 {
							works = test.works
						}
						p.come(turns[0].step, turns[0].calls, works)
					}
					p.keepWriting(test.steady)
					p.tick()
				}
				if waited := max(p.mostWaited, p.stepWaited); waited > test.waits || p.mostTries > test.tries {
					p.fail("seed %d: a turn whose locks are free waited %d ticks, want %d at most, and a step tried %d times before a write, want %d", seed, waited, test.waits, p.mostTries, test.tries)
				}
				if test.steps > 0 && p.longestStep > test.steps {
					p.fail("seed %d: a step waited %d ticks, want %d at most", seed, p.longestStep, test.steps)
				}
			}
		})
	}
}

func (p *queuePlay) anyCalls() string {
	names := []rune("wxypqr")
	p.rng.Shuffle(len(names), func(a, b int) { names[a], names[b] = names[b], names[a] })
	calls := ""
	for _, name := range names[:1+p.rng.IntN(3)] {
		calls += string(name) + []string{"", "", "'"}[p.rng.IntN(3)] + ","
	}
	if calls = strings.TrimSuffix(calls, ","); p.rng.IntN(2) == 0 && !strings.Contains(calls, "'") {
		calls = strings.ReplaceAll(calls, ",", "")
	}
	return calls
}

func (p *queuePlay) anyTurn() (step bool, calls string) {
	step, calls = p.rng.IntN(2) == 0, p.anyCalls()
	if step && p.rng.IntN(2) == 0 && !strings.Contains(calls, "p") {
		calls += ",p'"
	}
	if p.rng.IntN(4) == 0 {
		calls += "," + string("RS"[p.rng.IntN(2)])
	}
	return step, calls
}

func TestEachTurnGoesInAnyOrderOfWritesAndSteps(t *testing.T) {
	t.Parallel()
	const ticks = 240
	for seed := range uint64(150) {
		p := newQueuePlay(t, seed)
		p.queue.limits.Places = 2
		freed := map[turnLock]int{}
		for at, name := range "pqr"[:1+p.rng.IntN(3)] {
			lock := playLock(name)
			p.kept[lock] = turnMode(1 + p.rng.IntN(2))
			if freed[lock] = ticks; at > 0 {
				freed[lock] = 30 + 35*p.rng.IntN(3)
			}
		}
		if p.rng.IntN(2) == 0 {
			freed[playLock('p')] = 30
		}
		for _, name := range "RS" {
			p.kept[playLock(name)], freed[playLock(name)] = turnExclusive, 35*p.rng.IntN(5)
		}
		for range ticks {
			for lock, at := range freed {
				if at == p.now {
					delete(p.kept, lock)
				}
			}
			if p.now < 60 && len(p.turns) < 8 && p.rng.IntN(4) == 0 {
				step, calls := p.anyTurn()
				p.come(step, calls, p.rng.IntN(3)*p.rng.IntN(8))
			}
			p.tick()
			p.runClocks()
		}
		clear(p.kept)
		for range 200 {
			p.tick()
		}
		if left := len(p.queue.turns) + len(p.queue.byLock) + p.queue.places; left > 0 {
			p.fail("seed %d: %d turns are left once every lock is free", seed, len(p.turns))
		}
	}
}

func TestTheNextClaimOfATurnInLineWakesTheOneBehindWhoItHoldsUp(t *testing.T) {
	t.Parallel()
	queue, first, second, third := newTurnQueue(TurnLimits{Places: 8}), playLock('q'), playLock('r'), playLock('p')
	alone, shared := turnExclusive, turnShared
	come := func(step bool, lock turnLock, mode turnMode) (*turn, bool) {
		turn := queue.join(nil, 0, nil)
		turn.step = step
		return turn, queue.claim(turn, []turnLock{lock}, mode, true, 0)
	}
	inLine, _ := come(false, first, alone)
	queue.noteFound(inLine, first)
	queue.giveBack(inLine)
	if !queue.claimKnown(inLine, true) {
		t.Fatal("the write may not stand in line")
	}
	works, _ := come(false, third, alone)
	queue.grant(works)
	waits, _ := come(true, second, alone)
	if queue.claim(waits, []turnLock{third}, shared, true, 0) {
		t.Fatal("the step has the lock of the write at work")
	}
	queue.giveBack(waits)
	queue.endRound(waits)
	behind, mayGo := come(true, second, shared)
	if mayGo {
		t.Fatal("a step goes past one that waited a round for work")
	}
	queue.giveBack(behind)
	if len(behind.wake) > 0 {
		t.Fatal("the step behind is awake already")
	}
	queue.noteGotAllLocks(inLine)
	if !queue.claim(inLine, []turnLock{second}, shared, true, 0) {
		t.Fatal("the write in line does not get its next lock")
	}
	if !queue.order().mayGo(behind) || len(behind.wake) == 0 {
		t.Errorf("the step that shares the write's new lock may go: %t, woken %d times, want it to go and one wake", queue.order().mayGo(behind), len(behind.wake))
	}
}

func TestAWriteThatLoadsItsDocumentHoldsUpTheNextStepOfTheItemAndNoWrite(t *testing.T) {
	t.Parallel()
	queue, item := newTurnQueue(TurnLimits{Places: 8}), playLock('x')
	load := TurnLoad{Owner: item.owner, Key: "the document"}
	loads, waits := queue.join(nil, 0, &load), queue.join(nil, 0, &load)
	if !queue.claimKnown(loads, false) {
		t.Fatal("the first write of the item may not go")
	}
	queue.startLoad(loads)
	if queue.claimKnown(waits, false) {
		t.Fatal("two writes load one document at a time")
	}
	queue.giveBack(waits)
	first, second := queue.join(nil, 0, nil), queue.join(nil, 0, nil)
	for _, step := range []*turn{first, second} {
		step.step = true
		if queue.claim(step, []turnLock{item}, turnExclusive, true, 0) {
			t.Fatal("a step of the item goes before the writes that came first, while they load or wait for a load")
		}
		queue.giveBack(step)
	}
	write := queue.join(nil, 0, nil)
	if !queue.claim(write, []turnLock{item}, turnExclusive, true, 0) {
		t.Fatal("the write of the item waits, though all before it load or wait for a load")
	}
	queue.grant(write)
	queue.end(write)
	queue.giveBack(loads)
	for _, next := range []*turn{loads, waits, first, second} {
		order := queue.order()
		for _, turn := range []*turn{loads, waits, first, second} {
			if mayGo := order.mayGo(turn); !turn.ended && mayGo != (turn == next) {
				t.Errorf("number %d may go: %t, want that number %d alone goes", turn.number, mayGo, next.number)
			}
		}
		if !queue.claimKnown(next, false) {
			t.Fatalf("number %d does not get its turn", next.number)
		}
		queue.grant(next)
		queue.end(next)
	}
}

func TestTheLocksOfOneListStandWhereTheFirstListOfTheirKindStood(t *testing.T) {
	t.Parallel()
	queue := newTurnQueue(TurnLimits{Places: 8})
	write := queue.join(nil, 0, nil)
	const branches, heads = "hashtext('branch:' || $1)", "hashtext('head:' || $1)"
	for _, call := range []struct {
		key, arg string
		mode     turnMode
		listed   bool
	}{
		{branches, "one", turnShared, true}, {heads, "alone", turnExclusive, false}, {heads, "one", turnExclusive, true},
		{branches, "two", turnExclusive, true}, {heads, "two", turnExclusive, true}, {heads, "last", turnExclusive, false},
	} {
		if !queue.claim(write, advisoriesOf(AdvisoryLock{Key: call.key}, []string{call.arg}), call.mode, call.listed, 0) {
			t.Fatal("a write alone in the queue may not go")
		}
	}
	var statements []string
	var before turnWant
	for _, want := range queue.knownInOrder(write) {
		name := strings.TrimPrefix(want.lock.advisory.Key, "hashtext('")[:4] + " " + want.lock.advisory.Arg
		if want.inOneCallWith(before) {
			statements[len(statements)-1] += ", " + name
		} else {
			statements = append(statements, name)
		}
		before = want
	}
	if want := []string{"bran one, bran two", "head alone", "head one, head two", "head last"}; !slices.Equal(statements, want) {
		t.Errorf("the write takes its locks in the statements %q, want %q", statements, want)
	}
}
