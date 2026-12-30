package main

import (
	"fmt"
	"math/bits"
	"os"
	"slices"
	"strings"

	model "thirdcomparison/compare/model"
)

const mostAnswers = 5

// settings say which sequences are played.
type settings struct {
	answers int
	// restores also plays those that only a service whose leases came back can give.
	restores bool
	// anyCall also plays what no library by the list sends: a claim beside a release without an answer (K5), and the
	// release of an epoch that is over (rule 8). And the service may show an own epoch as released before the library
	// knew of it.
	anyCall bool
	// allAnswers also plays unavailable and not_allowed, and this process's own lease as handed back.
	allAnswers bool
	// unsent also puts one call that could not be sent at every place, of each kind.
	unsent bool
	// atOnce sends each question that follows an answer in the same instant as that answer.
	atOnce bool
	// ownClaims takes each claim for a claim of its own, and not for a later try of the one before (frozen version only).
	ownClaims bool
	// needs says how many answers of some kinds a whole sequence has. One that cannot come to that any more is not played.
	needs [neededKinds]int
	// onlyRestores leaves out each whole sequence of the most answers that a service without a restore could give.
	onlyRestores bool
	// The search can be split over several runs: this one plays each branch at splitAt events that falls to its share.
	share, of int
}

const splitAt = 5

// Kinds of answers that needs can ask for.
const (
	needsHeld = iota
	needsDone
	needsHigher // a read that names a higher epoch than the highest one known
	neededKinds
)

var neededNames = [neededKinds]string{"held", "done", "higher"}
var neededFrom = [neededKinds]model.Operation{model.Claim, model.Release, model.Read}

// A question that has no answer yet, by its number, and when it went out.
type open struct {
	id, place int
	op        model.Operation
	epoch     int
	known     observation
}

// path is one sequence of events so far. Like system it is copied for each next event.
type path struct {
	events  [2*mostAnswers + 1]model.Event
	n       int
	records [mostAnswers]record
	arrived int
	sent    int
	open    [mostAnswers]open
	opens   int
	learned [labels]int
	alive   uint32 // own epochs that an answer named while they were not over
	brought uint32 // own epochs that the service still had after they were over
	had     [neededKinds]int
	named   uint32
	others  int
	ended   int
	lastOwn int
	restore bool
	unsent  bool
	// releasing says that a release has gone out and none has been answered since.
	releasing bool
	// A release can be one that only a library sends that counts each read, or only one that leaves the overtaken ones
	// out. The other one is not compared after it.
	notCounting, notLeaving bool
	met                     met
	differs, leftOpen       [pairs]bool
	// right has for each version the beliefs that the list calls right and that agree with what it has said so far.
	right [judged]model.Value
}

type search struct {
	settings
	// alone compares the part and nothing else. It ends with the first difference that is not in expected.
	alone    bool
	expected map[string]bool
	found    *difference
	// changed has each field of the part's value that a wrong change has made different from the right one.
	beside  bool
	changed map[string]bool
	// apart is the first order after which the two know of different holders, and the list calls both right.
	apart string
	tally
	branch  int
	lacking string // which shares of a merged search are not there
	history history
	whole   func(*path)
	paths   [2*mostAnswers + 2]path
	systems [2*mostAnswers + 2]system
}

func (s *search) run() {
	p, sys := &s.paths[0], &s.systems[0]
	*p, *sys = path{}, newSystem()
	if sys.alone = s.alone; s.beside {
		beside := sys.part.Clone()
		sys.beside = &beside
	}
	for pair := range p.right {
		p.right[pair] = model.Value{Forks: true, LeavesOut: pair == leavingPair}
	}
	for i := range p.learned {
		p.learned[i] = -1
	}
	s.goesOn(p, sys)
}

func (s *search) goesOn(p *path, sys *system) {
	if s.found != nil {
		return
	}
	if s.beside {
		sys.part.Differs(sys.beside, s.changed)
	}
	if !s.repeats(p.n) {
		s.prefixes++
	}
	if s.prefixes%1_000_000 == 0 && s.prefixes > 0 {
		fmt.Fprintf(os.Stderr, "%d million prefixes\n", s.prefixes/1_000_000)
	}
	if p.opens == 0 && p.arrived > 0 && s.missing(p) == 0 && !s.repeats(p.n) {
		s.counts(p)
		if s.whole != nil {
			s.whole(p)
		}
	}
	if p.sent < s.answers {
		s.sends(p, sys)
		s.brings(p, sys)
	}
	if s.unsent && !p.unsent {
		s.fails(p, sys)
	}
	for i := range p.opens {
		s.answersTo(p, sys, i)
	}
}

// repeats says that every share plays the sequence of n events, so that only the first one counts it.
func (s *settings) repeats(n int) bool { return s.share != 0 && n < splitAt }

// plays goes on with a sequence after its last event, if it is of this share and can still have what needs asks for.
func (s *search) plays(q *path, before, after *system, o *open) {
	if s.missing(q) > s.answers-q.arrived {
		return
	}
	if s.of > 1 && q.n == splitAt {
		if s.branch++; s.branch%s.of != s.share {
			return
		}
	}
	s.compares(q, before, after, o)
	s.goesOn(q, after)
}

// missing says how many answers a sequence still lacks of the kinds that needs asks for. It is more than any sequence can
// have if the questions for them cannot go out any more.
func (s *search) missing(p *path) (all int) {
	if s.needs == [neededKinds]int{} {
		return 0
	}
	unasked := 0
	for kind, n := range s.needs {
		lacks := max(0, n-p.had[kind])
		all += lacks
		for _, o := range p.open[:p.opens] {
			if o.op == neededFrom[kind] {
				lacks--
			}
		}
		unasked += max(0, lacks)
	}
	if unasked > s.answers-p.sent {
		return mostAnswers + 1
	}
	return all
}

func (p *path) time(s settings, kind model.Kind) int64 {
	if p.n == 0 {
		return 6000
	}
	last := p.events[p.n-1]
	if s.atOnce && kind == model.CallOut && last.Kind != model.CallOut {
		return last.Time
	}
	return last.Time + 6000
}

// step plays one event and gives the state after it. That state stands until the next event at the same place.
func (s *search) step(p *path, sys *system, e model.Event) (*path, *system) {
	q, next := &s.paths[p.n+1], &s.systems[p.n+1]
	*q, *next = *p, sys.copied()
	e.Time = p.time(s.settings, e.Kind)
	q.events[q.n] = e
	q.n++
	next.take(e)
	return q, next
}

func (s *search) sends(p *path, sys *system) {
	asks := func(op model.Operation, epoch int) {
		e := model.Event{Kind: model.CallOut, ID: p.sent + 1, Number: 1, Claim: 1, Try: sys.claims + 1, Op: op, Epoch: epoch}
		if s.ownClaims {
			e.Claim, e.Try = sys.claims+1, 1
		}
		q, next := s.step(p, sys, e)
		q.open[q.opens] = open{e.ID, 2 * p.n, op, epoch, ofThird(sys.third)}
		q.opens++
		q.sent++
		q.releasing = q.releasing || op == model.Release
		s.plays(q, sys, next, nil)
	}
	if !p.releasing || s.anyCall {
		asks(model.Claim, 0)
	}
	asks(model.Read, 0)
	for epoch := range labels {
		if (p.alive|p.brought)>>epoch&1 == 0 {
			continue
		}
		// An epoch that came back is released only where the library holds no newer one (rule 8).
		sends := func(known observation) bool {
			return s.anyCall || known.Lives && int(known.Top) == epoch || p.brought>>epoch&1 != 0 && !known.Lives
		}
		notCounting, notLeaving := p.notCounting, p.notLeaving
		p.notCounting = notCounting || !sends(ofThird(sys.third))
		p.notLeaving = notLeaving || !sends(ofThird(sys.omitting))
		if !p.notCounting || !p.notLeaving {
			asks(model.Release, epoch)
		}
		p.notCounting, p.notLeaving = notCounting, notLeaving
	}
}

// holds says whether a library holds the role, one that counts each read or one that leaves the overtaken ones out.
func (s *system) holds() bool { return ofThird(s.third).Lives || ofThird(s.omitting).Lives }

// fails plays a call that could not be sent, of each kind that the library may want to send.
func (s *search) fails(p *path, sys *system) {
	tries := func(op model.Operation, epoch int) {
		q, next := s.step(p, sys, model.Event{Kind: model.Unsent, Op: op, Epoch: epoch})
		q.unsent = true
		s.plays(q, sys, next, nil)
	}
	if !p.releasing {
		tries(model.Claim, 0)
	}
	tries(model.Read, 0)
	if known := ofThird(sys.third); known.Lives {
		tries(model.Release, int(known.Top))
	}
}

// brings plays an answer to a call for mail or a receipt under an own epoch. Its question went out while the library
// held that epoch. Its place decides nothing but that, so it has none of its own.
func (s *search) brings(p *path, sys *system) {
	for epoch := range labels {
		if p.alive>>epoch&1 == 0 {
			continue
		}
		for _, result := range []model.Result{model.Superseded, model.ClaimAgain} {
			e := model.Event{Kind: model.MailEnd, ID: p.sent + 1, Op: model.Read, Epoch: epoch, Result: result}
			s.arrives(p, sys, e, open{place: p.learned[epoch] + 1, epoch: epoch, known: ofThird(sys.third)})
		}
	}
}

func (s *search) answersTo(p *path, sys *system, i int) {
	o := p.open[i]
	gives := func(result model.Result, epoch int, holder model.Holder) {
		s.arrives(p, sys, model.Event{Kind: model.Answer, ID: o.id, Op: o.op, Epoch: epoch, Result: result, Holder: holder}, o)
	}
	self, sibling := model.Holder{Kind: model.Self}, model.Holder{Kind: model.SameSession}
	others := []model.Holder{self, sibling}
	for n := range p.others + 1 {
		others = append(others, model.Holder{Kind: model.OtherSession, Name: string(rune('B' + n))})
	}
	switch o.op {
	case model.Claim:
		p.epochs(func(epoch int) { gives(model.Held, epoch, model.Holder{}) })
		for _, h := range append(others, model.Holder{Kind: model.HiddenSession}) {
			gives(model.Refused, 0, h)
		}
		if s.allAnswers {
			gives(model.Unavailable, 0, model.Holder{})
			gives(model.NotAllowed, 0, model.Holder{})
		}
	case model.Read:
		p.epochs(func(epoch int) {
			for _, h := range others {
				gives(model.Lease, epoch, h)
			}
			gives(model.Released, epoch, model.Holder{})
			if s.allAnswers {
				gives(model.Released, epoch, self)
			}
		})
		gives(model.NoLease, 0, model.Holder{})
		if s.allAnswers {
			gives(model.Unavailable, 0, model.Holder{})
			gives(model.NotAllowed, 0, model.Holder{})
		}
	case model.Release:
		for _, result := range []model.Result{model.Done, model.Superseded, model.ClaimAgain} {
			gives(result, o.epoch, model.Holder{})
		}
		if s.allAnswers {
			gives(model.Unavailable, 0, model.Holder{})
		}
	}
}

// epochs gives each epoch that has been named, and one new one below, between and above them. A new one takes the
// middle of its gap, so two sequences with the same order of epochs are one sequence.
func (p *path) epochs(each func(int)) {
	low := 0
	for rest := p.named; ; rest &= rest - 1 {
		high := labels
		if rest != 0 {
			high = bits.TrailingZeros32(rest)
		}
		if high-low < 2 {
			panic("no place for a new epoch")
		}
		each((low + high) / 2)
		if rest == 0 {
			return
		}
		each(high)
		low = high
	}
}

func (s *search) arrives(p *path, sys *system, e model.Event, o open) {
	r := record{e, o.place, 2 * p.n}
	if !s.repeats(p.n) {
		s.tries++
	}
	s.history.records = append(append(s.history.records[:0], p.records[:p.arrived]...), r)
	s.history.learned, s.history.anyRelease = &p.learned, s.anyCall
	isRestored := p.restore
	if isRestored || !s.history.isPossible(false) {
		if !s.restores || !s.history.isPossible(true) {
			return
		}
		isRestored = true
	}
	if s.onlyRestores && !isRestored && p.arrived+1 == s.answers {
		return
	}
	q, next := s.step(p, sys, e)
	q.restore = isRestored
	q.releasing = q.releasing && !(e.Kind == model.Answer && e.Op == model.Release)
	q.records[q.arrived] = r
	q.arrived++
	if e.Kind == model.MailEnd {
		q.sent++
	} else {
		at := slices.IndexFunc(q.open[:q.opens], func(x open) bool { return x.id == o.id })
		copy(q.open[at:], q.open[at+1:q.opens])
		q.opens--
	}
	switch isRead := e.Kind == model.Answer && e.Op == model.Read; {
	case e.Kind == model.Answer && e.Op == model.Claim && e.Result == model.Held:
		q.had[needsHeld]++
	case e.Result == model.Done:
		q.had[needsDone]++
	case isRead && e.Epoch != 0 && relationOf(e, ofThird(sys.third)) == isHigher:
		q.had[needsHigher]++
	}
	if e.Epoch != 0 {
		q.named |= 1 << e.Epoch
	}
	if e.Holder.Kind == model.OtherSession {
		q.others = max(q.others, int(e.Holder.Name[0]-'A'))
	}
	namesSelf := e.Kind == model.Answer && (e.Result == model.Held || e.Result == model.Lease && e.Holder.Kind == model.Self)
	if after := ofThird(next.third); namesSelf && after.Lives && int(after.Top) == e.Epoch && q.learned[e.Epoch] < 0 {
		q.learned[e.Epoch] = 2 * p.n
		q.alive |= 1 << e.Epoch
	}
	if isBack := uint64(e.Epoch) < o.known.Top || uint64(e.Epoch) == o.known.Top && !o.known.Lives; namesSelf && isBack && !next.holds() {
		q.brought |= 1 << e.Epoch
	}
	s.meets(p, q, sys, next, e, o)
	s.plays(q, sys, next, &o)
}

const (
	libraryPair = iota
	testerPair
	leavingPair
	partPair
	frozenPair
	judgesPair
	pairs
	judged = frozenPair // the pairs before it are held against each form that the list calls right
)

var pairNames = [pairs]string{"library's judge", "tester's judge", "library's judge that leaves overtaken reads out", "lease part", "frozen third", "library's judge against tester's"}

type difference struct {
	Pair, Kind    string
	Open          bool
	Restored      bool
	First         uint64
	Branch        int // the branch at splitAt events that Events came from, so that shares and a whole run show the same order
	Events        []model.Event
	Third, Judge  observation
	Before, Asked observation
}

func (s *search) compares(q *path, before, after *system, o *open) {
	third, was := ofThird(after.third), ofThird(before.third)
	library, tester := after.ofLibrary(&after.library), after.ofTester()
	says := [pairs][2]observation{
		libraryPair: {third, library}, testerPair: {third, tester}, leavingPair: {ofThird(after.omitting), after.ofLibrary(&after.leaving)},
		partPair: {third, after.ofPart()}, frozenPair: {third, ofFrozen(after.frozen)}, judgesPair: {library, tester},
	}
	var done [judged]permitted
	for pair, said := range says {
		if s.alone && pair != partPair {
			continue
		}
		differs := said[0] != said[1]
		isOpen := false
		if pair < judged {
			isOpen = q.permits(pair, q.events[q.n-1], said[1], after, &done) || pair == testerPair && after.tester.either
		}
		if s.beside && isOpen && s.apart == "" && after.ofPart() != after.ofBeside() {
			s.apart = orderText(q.events[:q.n]) + ". Without the change: " + after.ofBeside().text(ranksOf(q.events[:q.n])) + "; with it: " + said[1].text(ranksOf(q.events[:q.n]))
		}
		if pair == leavingPair && q.notLeaving || pair != leavingPair && q.notCounting || !differs {
			continue
		}
		seen := &q.differs[pair]
		if isOpen {
			seen = &q.leftOpen[pair]
		}
		if !*seen && !s.repeats(q.n) {
			s.differ(q, pair, isOpen, said, was, o)
		}
		*seen = true
	}
}

// permits says whether what one of the versions knows is a form that the list calls right as well. It follows that
// version: of the beliefs that are right, only those stay that agree with what it has said after each event.
func (q *path) permits(pair int, e model.Event, said observation, after *system, done *[judged]permitted) bool {
	isLoose := pair == testerPair && after.tester.either
	var from *model.Belief
	if of := q.right[pair].Beliefs; len(of) > 0 {
		from = &of[0]
	}
	if pair != leavingPair && !isLoose {
		// Versions that have said the same so far share their beliefs, so what one of them has worked out serves the next.
		for _, d := range done[:pair] {
			if d.isSet && d.from == from && d.said == said {
				done[pair], q.right[pair] = d, d.right
				return d.isRight
			}
		}
	}
	all := model.Next(q.right[pair], e)
	agree := make([]model.Belief, 0, len(all.Beliefs))
	for _, b := range all.Beliefs {
		if ofBelief(b) == said {
			agree = append(agree, b)
		}
	}
	isRight := len(agree) > 0
	first := after.third
	if pair == leavingPair {
		first = after.omitting
	}
	if ofThird(first) == said && !slices.Contains(agree, first.Beliefs[0]) {
		agree = append(agree, first.Beliefs[0])
	}
	// The tester names one holder where it leaves two open, and after a difference the next one counts by itself.
	if len(agree) > 0 && !isLoose {
		all.Beliefs = agree
	}
	q.right[pair] = all
	done[pair] = permitted{from, said, all, isRight, pair != leavingPair && !isLoose}
	return isRight
}

// permitted is what permits has worked out for one version.
type permitted struct {
	from    *model.Belief
	said    observation
	right   model.Value
	isRight bool
	isSet   bool
}

func (s *search) differ(q *path, pair int, isOpen bool, said [2]observation, was observation, o *open) {
	events := q.events[:q.n]
	e := events[q.n-1]
	kind := "a question goes out"
	var asked observation
	if o != nil {
		asked = o.known
		kind = q.kindOf(e, was) + "; " + differenceOf(said[0], said[1])
	}
	key := fmt.Sprint(pair, isOpen, q.restore, kind)
	if s.alone && s.expected != nil && !isOpen && !s.expected[key] && s.found == nil {
		s.found = &difference{Pair: pairNames[pair], Kind: kind, Restored: q.restore, Events: slices.Clone(events), Third: said[0], Judge: said[1]}
	}
	d := s.differences[key]
	if d == nil {
		d = &difference{Pair: pairNames[pair], Kind: kind, Open: isOpen, Restored: q.restore}
		s.differences[key] = d
	}
	d.First++
	if d.Events == nil || len(events) < len(d.Events) {
		d.Events, d.Third, d.Judge, d.Before, d.Asked, d.Branch = slices.Clone(events), said[0], said[1], was, asked, s.branch
	}
}

func differenceOf(third, judge observation) string {
	var parts []string
	if third.Top != judge.Top {
		parts = append(parts, "another highest epoch")
	}
	if third.Over != judge.Over || third.Lives != judge.Lives {
		parts = append(parts, fmt.Sprintf("own epoch lives %t against %t", third.Lives, judge.Lives))
	}
	if third.Who != judge.Who {
		parts = append(parts, third.Who+" against "+judge.Who)
	}
	return strings.Join(parts, ", ")
}

func (p *path) kindOf(e model.Event, was observation) string {
	text := answerText(e.Result)
	if e.Kind == model.MailEnd {
		text += " to a call for mail"
	} else {
		text += " to a " + verbText(e.Op)
	}
	if e.Epoch != 0 {
		text += ", " + relationNames[relationOf(e, was)] + " epoch"
	}
	if e.Holder.Kind != model.Unknown {
		text += ", names " + holderText(e.Holder)
	}
	return text + "; known before: " + was.Who
}

// met is a set of the pairs of kinds that one sequence has brought together.
type met [14]uint64

func (m *met) add(i int) { m[i/64] |= 1 << (i % 64) }

func (m *met) each(do func(int)) {
	for w, word := range m {
		for ; word != 0; word &= word - 1 {
			do(w*64 + bits.TrailingZeros64(word))
		}
	}
}
