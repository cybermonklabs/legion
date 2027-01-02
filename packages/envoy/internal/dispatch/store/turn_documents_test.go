package store

import (
	"math/rand/v2"
	"slices"
	"testing"
)

type documentPlay struct {
	queue *turnQueue
	rng   *rand.Rand
	issue turnLock
	turns []*documentTurn
	now   int
	long  *documentTurn

	passed, longWaited, commentWaited, unwoken int
}

type documentTurn struct {
	*turn
	documents []turnLock
	came      int
	works     int
	checks    int
	round     int
	numbered  int
	asleep    bool
}

func documentLock(issue turnLock, name string) turnLock {
	return turnLock{owner: issue.owner, load: name}
}

func (p *documentPlay) come(step bool, documents ...turnLock) *documentTurn {
	turn := &documentTurn{turn: p.queue.join(nil, 0, nil), documents: documents, came: p.now, works: 1, round: p.now}
	turn.step = step
	if len(documents) == 1 {
		turn.checks = 3 + p.rng.IntN(playLongCheck-2)
	}
	p.turns = append(p.turns, turn)
	return turn
}

func (p *documentPlay) try(turn *documentTurn) bool {
	if len(turn.order) > 0 && !p.queue.claimKnown(turn.turn, false) ||
		turn.claims[p.issue] == 0 && !p.queue.claim(turn.turn, []turnLock{p.issue}, turnExclusive, true, 0) ||
		len(turn.documents) > 0 && turn.claims[turn.documents[0]] == 0 && !p.queue.claim(turn.turn, turn.documents, turnExclusive, false, 0) {
		p.queue.giveBack(turn.turn)
		return false
	}
	p.queue.grant(turn.turn)
	return true
}

func (p *documentPlay) wake(turn *documentTurn) {
	select {
	case <-turn.wake:
	default:
		if turn.asleep && p.queue.order().mayGo(turn.turn) {
			p.unwoken++
		}
	}
}

func (p *documentPlay) goOn(turn *documentTurn) (moved bool) {
	switch {
	case turn.state == turnWaiting || turn.state == turnTrying:
		p.wake(turn)
		if !p.try(turn) {
			turn.asleep = !p.queue.order().mayGo(turn.turn)
			return false
		}
		switch {
		case len(turn.documents) == 0:
			p.commentWaited = max(p.commentWaited, p.now-turn.came)
		case turn == p.long:
			p.longWaited = p.now - turn.came
		case p.long != nil && p.long.state == turnWaiting && turn.came > max(p.long.came, p.long.numbered):
			p.passed++
		}
		turn.works += p.now
	case p.now < turn.works:
		return false
	case turn.checks > 0:
		p.queue.hold(turn.turn)
		p.queue.end(turn.turn)
		p.queue.leaveOwners(turn.turn)
		turn.works, turn.checks = p.now+turn.checks, 0
	default:
		if p.queue.end(turn.turn); turn.holds > 0 {
			p.queue.release(turn.turn)
		}
		p.turns = slices.DeleteFunc(p.turns, func(other *documentTurn) bool { return other == turn })
	}
	return true
}

func (p *documentPlay) keepRounds(step *documentTurn) {
	switch {
	case step.state != turnWaiting:
	case p.now == step.numbered:
		step.asleep = false
		p.queue.takeNumber(step.turn)
	case p.now-step.round >= playStepRound && p.now > step.numbered:
		step.round, step.asleep = p.now, false
		p.queue.endRound(step.turn)
	}
}

const (
	playGivesWay  = 20
	playStepRound = 40
	playLongCheck = 12
)

func playTwoDocuments(seed uint64, long string) *documentPlay {
	const ticks = 700
	p := &documentPlay{queue: newTurnQueue(TurnLimits{Places: 8}), rng: rand.New(rand.NewPCG(seed, 7)), issue: playLock('i')}
	documents := []turnLock{documentLock(p.issue, "a"), documentLock(p.issue, "b")}
	for ; p.now < ticks && (p.long == nil || p.now < 120 || slices.Contains(p.turns, p.long)); p.now++ {
		for index, document := range documents {
			if p.now >= 2*index && !slices.ContainsFunc(p.turns, func(turn *documentTurn) bool {
				return len(turn.documents) == 1 && turn.documents[0] == document && turn.state != turnWorking
			}) {
				p.come(false, document)
			}
		}
		if p.now%5 == 0 {
			p.come(false)
		}
		if p.now == 12 && long != "" {
			if p.long = p.come(long == "step", documents...); p.long.step {
				p.long.numbered = p.now + playGivesWay
				p.queue.withoutNumber(p.long.turn)
			}
		}
		if p.long != nil && p.long.step {
			p.keepRounds(p.long)
		}
		for moved := true; moved; {
			moved = false
			for _, turn := range slices.Clone(p.turns) {
				moved = p.goOn(turn) || moved
			}
		}
	}
	return p
}

func TestLaterEditsDoNotKeepPassingAWriteOfTwoDocuments(t *testing.T) {
	t.Parallel()
	const seeds = 20
	const itsOwnWork = 1
	alone := 0
	for seed := range uint64(seeds) {
		alone = max(alone, playTwoDocuments(seed, "").commentWaited)
	}
	for _, test := range []struct {
		long          string
		waits, passed int
	}{
		{long: "write", waits: 2 * (1 + playLongCheck), passed: 0},
		{long: "step", waits: playGivesWay + playStepRound, passed: 4},
	} {
		t.Run(test.long, func(t *testing.T) {
			t.Parallel()
			waited, passed, comment, unwoken := 0, 0, 0, 0
			for seed := range uint64(seeds) {
				p := playTwoDocuments(seed, test.long)
				waited, passed, comment = max(waited, p.longWaited), max(passed, p.passed), max(comment, p.commentWaited)
				unwoken += p.unwoken
			}
			if unwoken > 0 {
				t.Errorf("a turn that may go slept on %d times, want each woken", unwoken)
			}
			if waited > test.waits || passed > test.passed {
				t.Errorf("a %s of two documents that are edited all the time waited %d ticks and was passed by %d later edits, want %d and %d at most", test.long, waited, passed, test.waits, test.passed)
			}
			if comment > alone+itsOwnWork {
				t.Errorf("a comment on the issue waited %d ticks beside it, want no more than the %d without it and the %d of its own work", comment, alone, itsOwnWork)
			}
		})
	}
}

func TestManyEditsWaitBehindAWriteOfTwoDocuments(t *testing.T) {
	t.Parallel()
	queue, issue := newTurnQueue(TurnLimits{Places: 8}), playLock('i')
	free, checked := documentLock(issue, "free"), documentLock(issue, "checked")
	come := func(documents ...turnLock) (*turn, bool) {
		write := queue.join(nil, 0, nil)
		if queue.claim(write, []turnLock{issue}, turnExclusive, true, 0) && (len(documents) == 0 || queue.claim(write, documents, turnExclusive, false, 0)) {
			queue.grant(write)
			return write, true
		}
		queue.giveBack(write)
		return write, false
	}
	checks, _ := come(checked)
	queue.hold(checks)
	queue.end(checks)
	queue.leaveOwners(checks)
	both, went := come(free, checked)
	if went {
		t.Fatal("a write went though one of its documents is checked")
	}
	for index := range 40 {
		if _, went := come(free); went {
			t.Fatalf("edit %d passed a write that came before it and needs its document", index+1)
		}
	}
	comment, went := come()
	if !went {
		t.Fatal("a comment waits behind edits that all wait for a check")
	}
	queue.end(comment)
	queue.release(checks)
	order := queue.order()
	for _, waiting := range queue.turns {
		if goes := order.mayGo(waiting); goes != (waiting == both) {
			t.Errorf("once the check is over, turn %d may go = %t, want the write of both documents alone, %d", waiting.number, goes, both.number)
		}
	}
}

func TestTheQueueAnswersWhileManyEditsWaitForADocumentBesideACheck(t *testing.T) {
	t.Parallel()
	queue, issue := newTurnQueue(TurnLimits{Places: 8}), playLock('i')
	checks := queue.join(nil, 0, nil)
	if !queue.claim(checks, []turnLock{issue}, turnExclusive, true, 0) || !queue.claim(checks, []turnLock{documentLock(issue, "checked")}, turnExclusive, false, 0) {
		t.Fatal("the first write of the issue may not go")
	}
	queue.grant(checks)
	queue.hold(checks)
	queue.end(checks)
	queue.leaveOwners(checks)
	load := TurnLoad{Owner: issue.owner, Key: "edited"}
	edits := make([]*turn, 40)
	for index := range edits {
		edits[index] = queue.join(nil, 0, &load)
		if goes := queue.claimKnown(edits[index], false); goes != (index == 0) {
			t.Fatalf("edit %d may go = %t, want the first alone", index+1, goes)
		}
		if index == 0 {
			queue.grant(edits[0])
		} else {
			queue.giveBack(edits[index])
		}
	}
	queue.end(edits[0])
	order := queue.order()
	for index, edit := range edits[1:] {
		if goes := order.mayGo(edit); goes != (index == 0) {
			t.Errorf("after the first edit, edit %d may go = %t, want the second alone", index+2, goes)
		}
	}
}
