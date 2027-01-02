package cievents

import (
	"fmt"
	"math"
	"math/rand/v2"
	"testing"
)

func (t repairTurns) next(has turnOffer, openOfSix int) (turn repairTurn, after repairTurns, ok bool) {
	turn, step, ok := t.choose(has, openOfSix)
	return turn, t.after(step), ok
}

type turnsControl struct {
	startsAtZero, onePair, keepsDebts, restFirst bool
}

func (c turnsControl) begins(turns *limitTurns) {
	if c.startsAtZero {
		turns.on = [2]repairTurns{}
	}
	if c.restFirst {
		turns.restWentLast = false
	}
}

func (c turnsControl) went(turns *limitTurns, read chosenRead, requests int) {
	if c.keepsDebts {
		read.step.lostUnused, read.step.openHeadsUnused = false, false
	}
	for range requests {
		turns.went(read)
		if c.onePair {
			turns.on[onREST+onGraphQL-read.limit] = turns.on[read.limit]
		}
	}
}

const questionOwed = int(forNeed) + 1

type drawnReads struct {
	random  *rand.Rand
	longest int
	owes    [4][2]float64
	next    [4][2]int
}

func drawReads(random *rand.Rand, longest int) *drawnReads {
	d := &drawnReads{random: random, longest: longest}
	for kind := range d.owes {
		for limit := range d.owes[kind] {
			if kind == questionOwed && repairLimit(limit) == onREST {
				continue
			}
			d.owes[kind][limit] = []float64{0, 0.5, 0.95, 1, 1}[random.IntN(5)]
			d.draw(kind, limit)
		}
	}
	return d
}

func (d *drawnReads) draw(kind, limit int) {
	requests := 1
	if repairLimit(limit) == onREST {
		requests += d.random.IntN(d.longest)
	}
	if d.random.Float64() >= d.owes[kind][limit] {
		requests = 0
	}
	d.next[kind][limit] = requests
}

func passesOfDrawnReads(random *rand.Rand, control turnsControl) (faults map[string]string) {
	size, longest := []int{1, 2, 5, 20, 100}[random.IntN(5)], 1
	if random.IntN(2) == 0 {
		longest = 1 + random.IntN(min(30, size))
	}
	reads, scarce := drawReads(random, longest), random.IntN(10) < 3
	most := [3]int{forOpenHead: 3, forOldest: 4, forNeed: 2}
	if longest > 1 {
		most = [3]int{7 * longest, 7 * longest, 7 * longest}
	}
	faults = map[string]string{}
	fault := func(what, format string, details ...any) {
		if faults[what] == "" {
			faults[what] = fmt.Sprintf("%d requests a pass, reads of up to %d: ", size, longest) + fmt.Sprintf(format, details...)
		}
	}
	var turns limitTurns
	var waited, unread [3][2]int
	last := repairLimit(-1)
	passes := 60
	if size == 100 {
		passes = 12
	}
	for pass := range passes {
		control.begins(&turns)
		left, under := size, [2]int{math.MaxInt, math.MaxInt}
		if scarce {
			under = [2]int{[]int{0, 1, 3, 50, 100}[random.IntN(5)], []int{0, 1, 3, 50, 100}[random.IntN(5)]}
		}
		var took needMoment
		var read, idle [3][2]bool
		for {
			room := [2]int{min(left, under[onREST]), min(left, under[onGraphQL])}
			fits := func(kind, limit int) bool {
				return reads.next[kind][limit] > 0 && reads.next[kind][limit] <= room[limit]
			}
			var sendable [3][2]bool
			for limit := range room {
				sendable[forOpenHead][limit], sendable[forOldest][limit] = fits(int(forOpenHead), limit), fits(int(forOldest), limit)
			}
			lost := sendable[forOpenHead] != [2]bool{} || sendable[forOldest] != [2]bool{}
			needFits := func(kind, limit int) bool {
				requests := reads.next[kind][limit]
				return fits(kind, limit) && (!lost || took.needs+requests <= 40) && (repairLimit(limit) == onREST || took.queries+requests <= 10) &&
					(kind != questionOwed || took.questions+requests <= 8)
			}
			for limit := range room {
				sendable[forNeed][limit] = needFits(int(forNeed), limit) || needFits(questionOwed, limit)
			}
			for kind := range idle {
				for limit := range room {
					idle[kind][limit] = idle[kind][limit] || reads.next[kind][limit] == 0
				}
			}
			next, ok := nextRead(readMoment{turns: turns, takes: [3][2]int(reads.next[:3]), question: reads.next[questionOwed][onGraphQL], room: room,
				needs: took, openOfSix: openTurnsOfSix})
			if !ok {
				if sendable != [3][2]bool{} {
					fault("idle", "pass %d ends while %v can send", pass, sendable)
				}
				break
			}
			kind, limit := next.turn, int(next.limit)
			if !sendable[kind][limit] || next.question && needFits(int(forNeed), limit) {
				fault("refused", "pass %d gives kind %d a turn on limit %d that it cannot use", pass, kind, limit)
				break
			}
			from := int(kind)
			if next.question {
				from = questionOwed
			}
			requests := reads.next[from][limit]
			var rest, graphQL bool
			for _, can := range sendable {
				rest, graphQL = rest || can[onREST], graphQL || can[onGraphQL]
			}
			if rest && graphQL && next.limit == last {
				fault("limit", "pass %d sends two reads in a row on limit %d while both can send", pass, limit)
			}
			last = next.limit
			for other := range waited {
				switch {
				case other == int(kind) || !sendable[other][limit]:
					waited[other][limit] = 0
				default:
					waited[other][limit] += requests
				}
				if waited[other][limit] > most[other] {
					fault("wait", "kind %d waits for %d requests of limit %d, at most %d are allowed", other, waited[other][limit], limit, most[other])
				}
			}
			left, under[limit], read[kind][limit] = left-requests, under[limit]-requests, true
			if took.sent += requests; kind == forNeed {
				took.needs += requests
				if next.limit == onGraphQL {
					took.queries += requests
				}
				if next.question {
					took.questions += requests
				}
			}
			control.went(&turns, next, requests)
			for kind := range reads.next {
				for limit := range reads.next[kind] {
					if kind == from && limit == int(next.limit) || reads.next[kind][limit] == 0 {
						reads.draw(kind, limit)
					}
				}
			}
		}
		if size < 100 || scarce {
			continue
		}
		for kind := range unread {
			for limit := range unread[kind] {
				if unread[kind][limit]++; read[kind][limit] || idle[kind][limit] {
					unread[kind][limit] = 0
				}
				if unread[kind][limit] == 2 {
					fault("two passes", "kind %d has a read for limit %d all the time and sends none in passes %d and %d", kind, limit, pass-1, pass)
				}
			}
		}
	}
	return faults
}

// Each kind of read gets its turn, from pass to pass and on each of GitHub's two limits. A fixed seed
// draws how many requests a pass may send (1, 2, 5, 20 or 100), what each kind owes, how many requests a
// read takes, up to a list of 30 pages, and how much the other callers leave of each limit. A wait counts
// the requests of one limit that go while a kind has a read that it can send. With reads of one request
// an open pull request waits for at most 3, the oldest for 4 and a need for 2, and with longer reads none
// waits for more than 7 times the longest. No pass gives the needs more than 40 requests while a lost
// object can be read, 10 by GraphQL and 8 of these for questions about silent commits, and a question goes
// only where no other need by GraphQL can. In passes of a hundred no kind that owes all the time goes
// without a read twice in a row. Two reads in a row draw on one limit only where the other has nothing to
// send. In one endless pass the needs' share stays within one read of 4 in ten. Controls: the row starts at
// 0 in each pass; one pair of numbers serves both limits; an unused turn leaves a debt; each pass starts
// with REST.
func TestEachKindGetsItsTurn(t *testing.T) {
	t.Parallel()
	const runs = 1500
	for _, c := range []struct {
		name    string
		control turnsControl
		breaks  string
	}{
		{name: "the rule"},
		{"control: the row starts at 0 in each pass", turnsControl{startsAtZero: true}, "wait"},
		{"control: one pair of numbers for both limits", turnsControl{onePair: true}, "wait"},
		{"control: an unused turn leaves a debt", turnsControl{keepsDebts: true}, "wait"},
		{"control: each pass starts with REST", turnsControl{restFirst: true}, "limit"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			for run := range runs {
				faults := passesOfDrawnReads(rand.New(rand.NewPCG(7179, uint64(run))), c.control)
				if c.breaks == "" {
					for what, how := range faults {
						t.Fatalf("run %d, %s: %s", run, what, how)
					}
				} else if how := faults[c.breaks]; how != "" {
					t.Logf("run %d: %s", run, how)
					return
				}
			}
			if c.breaks != "" {
				t.Errorf("the control breaks no bound in %d runs", runs)
			}
		})
	}
	for _, longest := range []int{1, 5, 30} {
		t.Run(fmt.Sprintf("an endless pass with reads of up to %d", longest), func(t *testing.T) {
			t.Parallel()
			random := rand.New(rand.NewPCG(7179, uint64(longest)))
			var turns limitTurns
			var sent, needs int
			for range 20000 {
				var takes [3][2]int
				for kind := range takes {
					takes[kind][onREST] = 1 + random.IntN(longest)
				}
				next, ok := nextRead(readMoment{turns: turns, takes: takes, room: [2]int{math.MaxInt, math.MaxInt}, openOfSix: openTurnsOfSix})
				if !ok {
					t.Fatal("no kind gets a turn while all three owe")
				}
				requests := takes[next.turn][onREST]
				if sent += requests; next.turn == forNeed {
					needs += requests
				}
				if off := math.Abs(float64(needs) - 0.4*float64(sent)); off > float64(longest) {
					t.Fatalf("the needs have %d of %d requests, %.1f away from 4 of ten, want at most %d", needs, sent, off, longest)
				}
				turnsControl{}.went(&turns, next, requests)
			}
		})
	}
}
