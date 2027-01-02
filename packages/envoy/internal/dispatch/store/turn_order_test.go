package store

import (
	"fmt"
	"maps"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
)

type queuePlay struct {
	t        testing.TB
	rng      *rand.Rand
	queue    *turnQueue
	turns    []*playTurn
	kept     map[turnLock]turnMode
	now      int
	pauses   bool
	log      []string
	coverage *turnOrderCoverage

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
	if expected := p.originalWritesBehind(turn); !slices.Equal(behind, expected) {
		p.fail("writes behind %s differ from the original scan: got %v, want %v", turn.name, behind, expected)
	}
	if coverage := p.coverage; coverage != nil {
		if turn.step {
			coverage.steps++
		} else {
			coverage.writers++
		}
	}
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
		turn.works = 1 + p.rng.IntN(2)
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
	if expected := p.originalHeldUpElsewhere(); !maps.Equal(held, expected) {
		p.fail("turns blocked elsewhere differ from the original scan: got %v, want %v", held, expected)
	}
	if coverage := p.coverage; coverage != nil {
		coverage.ticks++
	}
	for _, turn := range p.turns {
		if turn.waited++; turn.state != turnWaiting || held[turn] {
			turn.waited = 0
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
	held := make(map[*playTurn]bool, len(p.turns))
	for _, turn := range p.turns {
		var busy bool
		for lock := range p.kept {
			if turn.needs(lock) {
				busy = true
				break
			}
		}
		held[turn] = busy || slices.ContainsFunc(p.turns, func(other *playTurn) bool {
			if other == turn {
				return false
			}
			holds := other.state == turnWorking && other.works > 2 ||
				other.state == turnInLine && (!other.step || len(other.known) == 1) ||
				other.waiting() && !other.step && other.number < turn.number && held[other]
			return holds && slices.ContainsFunc(other.order, turn.needs)
		})
	}
	return held
}

func (p *queuePlay) writesBehind(step *playTurn) []*playTurn {
	if !step.step {
		return nil
	}
	var behind []*playTurn
	var held map[*playTurn]bool
	for _, write := range p.turns {
		if write.step || write.state != turnWaiting || !slices.ContainsFunc(write.order, func(lock turnLock) bool {
			return write.known[lock].conflicts(step.known[lock])
		}) {
			continue
		}
		if held == nil {
			held = p.heldUpElsewhere()
		}
		if held[write] || slices.ContainsFunc(p.turns, func(other *playTurn) bool {
			return other != write && other != step && (other.state != turnWaiting || !other.step && other.number < write.number) && write.meets(other)
		}) {
			continue
		}
		behind = append(behind, write)
	}
	return behind
}

func (p *queuePlay) runClocks() {
	const waking = 1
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
	coverage := turnOrderCoverage{}
	for seed := range uint64(150) {
		p := newQueuePlay(t, seed)
		p.coverage = &coverage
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
		if p.mostWaited > 30 || p.stepWaited > 30 {
			p.fail("seed %d: with its locks free, a write waited %d ticks and a step %d, want 30 at most for each", seed, p.mostWaited, p.stepWaited)
		}
		clear(p.kept)
		for range 200 {
			p.tick()
		}
		if left := len(p.queue.turns) + len(p.queue.byLock) + p.queue.places; left > 0 {
			p.fail("seed %d: %d turns are left once every lock is free", seed, len(p.turns))
		}
	}
	if coverage.ticks != 66000 || coverage.steps == 0 || coverage.writers == 0 {
		t.Fatalf("incomplete turn-order equivalence coverage: %+v", coverage)
	}
	t.Logf("TURN_ORDER_EQUIVALENCE ticks=%d writer_scans=%d step_scans=%d", coverage.ticks, coverage.writers, coverage.steps)
}

func TestAWriteThatWaitsForTheLoadOfItsDocumentHoldsUpNoWriteOfTheItem(t *testing.T) {
	t.Parallel()
	queue, item, busy := newTurnQueue(TurnLimits{Places: 8}), playLock('x'), playLock('p')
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
	step := queue.join(nil, 0, nil)
	step.step = true
	try := func() {
		for _, lock := range []turnLock{item, busy} {
			if step.claims[lock] == 0 && !queue.claim(step, []turnLock{lock}, turnExclusive, true, 0) {
				t.Fatalf("the step may not lock %s, though the writes that load and wait for a load stand aside", lock.name())
			}
		}
		queue.noteFound(step, busy)
		queue.giveBack(step)
	}
	try()
	write := queue.join(nil, 0, nil)
	if !queue.claim(write, []turnLock{item}, turnExclusive, true, 0) {
		queue.giveBack(write)
		if !queue.claimKnown(step, false) {
			t.Fatal("neither the step nor the write behind it may go")
		}
		try()
		if !queue.claimKnown(write, false) {
			t.Fatal("the write of the item waits, though the step gave the item back and the other writes wait for a load")
		}
	}
	queue.grant(write)
	queue.end(write)
	queue.giveBack(loads)
	if queue.order().mayGo(waits) || !queue.order().mayGo(loads) {
		t.Error("the write that loaded does not go before the one that waits for its document")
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

type turnOrderCoverage struct{ ticks, writers, steps int }

func (p *queuePlay) originalHeldUpElsewhere() map[*playTurn]bool {
	held := map[*playTurn]bool{}
	for _, turn := range p.turns {
		for lock := range p.kept {
			held[turn] = held[turn] || turn.needs(lock)
		}
		for _, other := range p.turns {
			held[turn] = held[turn] || other != turn && slices.ContainsFunc(other.order, turn.needs) &&
				(other.state == turnWorking && other.works > 2 || other.state == turnInLine && (!other.step || len(other.known) == 1) ||
					other.waiting() && !other.step && other.number < turn.number && held[other])
		}
	}
	return held
}

func (p *queuePlay) originalWritesBehind(step *playTurn) []*playTurn {
	held := p.originalHeldUpElsewhere()
	return slices.DeleteFunc(slices.Clone(p.turns), func(write *playTurn) bool {
		return !step.step || write.step || write.state != turnWaiting || held[write] ||
			!slices.ContainsFunc(write.order, func(lock turnLock) bool { return write.known[lock].conflicts(step.known[lock]) }) ||
			slices.ContainsFunc(p.turns, func(other *playTurn) bool {
				return other != write && other != step && (other.state != turnWaiting || !other.step && other.number < write.number) && write.meets(other)
			})
	})
}
