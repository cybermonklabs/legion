package nativeclient

import (
	"fmt"
	"maps"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

type steadyAnswer struct {
	name             string
	inAMinute, inTen int
	gives            func(w *mailWorld, c airCall)
	feedsAll         bool
}

type heldAnswer struct {
	verb string
	late bool
	steadyAnswer
}

func (h heldAnswer) String() string {
	when := "at once"
	if h.late {
		when = "after 61 seconds"
	}
	return fmt.Sprintf("%s: %s, %s", h.verb, h.name, when)
}

func (w *mailWorld) refusesCall(verb string, c airCall, refusal native.SessionCallRefusal) {
	switch verb {
	case "read":
		w.box.paged(c.number, &native.SessionCallAnswer[native.SessionMailPage]{Refusal: &refusal}, w.now)
	case "receipt":
		w.box.receipted(c.number, &native.SessionCallAnswer[native.SessionPlaces]{Refusal: &refusal}, w.now)
	case "refusal":
		w.box.refusalAnswered(c.ofID, c.number, &native.SessionCallAnswer[native.SessionRefuseResult]{Refusal: &refusal}, w.now)
	}
}

func (w *mailWorld) answersCall(verb string, c airCall) {
	switch verb {
	case "read":
		w.mail = &c
		w.takesPage(w.page())
	case "receipt":
		w.receipt = &c
		w.answersReceipt()
	case "refusal":
		w.settlesCall(c, native.SessionRefuseStatusRefused)
	}
}

func (w *mailWorld) settlesCall(c airCall, status string) {
	w.box.refusalAnswered(c.ofID, c.number, &native.SessionCallAnswer[native.SessionRefuseResult]{Result: &native.SessionRefuseResult{Status: status}}, w.now)
}

const eachPauseSetBack = 24

func inTurn(one, other steadyAnswer) steadyAnswer {
	return steadyAnswer{
		name:      one.name + ", then " + other.name,
		inAMinute: max(eachPauseSetBack, 2*one.inAMinute, 2*other.inAMinute), inTen: max(10*eachPauseSetBack, 2*one.inTen, 2*other.inTen),
		gives: func(w *mailWorld, c airCall) {
			gives := one.gives
			if w.turns%2 == 1 {
				gives = other.gives
			}
			w.turns++
			if gives != nil {
				gives(w, c)
			}
		},
		feedsAll: one.feedsAll || other.feedsAll,
	}
}

func steadyMailAnswers(verb string) []steadyAnswer {
	const inAMinute, inTen = 4, 22
	otherOf := map[string]string{storeOne: storeTwo, storeTwo: storeOne, "": storeOne}
	refusal := func(code string, waitMs uint64) func(*mailWorld, airCall) {
		return func(w *mailWorld, c airCall) {
			w.refusesCall(verb, c, native.SessionCallRefusal{Code: code, RetryAfterMs: waitMs})
		}
	}
	answers := []steadyAnswer{
		{"none", inAMinute, inTen, nil, false},
		{"the sound one", inAMinute, inTen, func(w *mailWorld, c airCall) { w.answersCall(verb, c) }, false},
		{"its own mailbox as another one", inAMinute, inTen, func(w *mailWorld, c airCall) {
			if c.store == "" {
				w.answersCall(verb, c)
				return
			}
			w.refusesCall(verb, c, native.SessionCallRefusal{Code: native.SessionCallRefusalOtherMailbox, MailboxID: c.store})
		}, false},
		{"another mailbox than the pages", inAMinute, inTen, func(w *mailWorld, c airCall) {
			if c.store == "" {
				w.answersCall(verb, c)
				return
			}
			w.refusesCall(verb, c, native.SessionCallRefusal{Code: native.SessionCallRefusalOtherMailbox, MailboxID: otherOf[c.store]})
		}, true},
	}
	for _, code := range append(native.SessionCallRefusals(), "later") {
		switch code {
		case native.SessionCallRefusalOtherMailbox:
		case native.SessionCallRefusalUnavailable:
			answers = append(answers,
				steadyAnswer{"unavailable without a wait", 60, 600, refusal(code, 0), false},
				steadyAnswer{"unavailable for 15 seconds", 4, 40, refusal(code, 15000), false},
				steadyAnswer{"unavailable for 15 seconds, with a full record", 4, 40, func(w *mailWorld, c airCall) {
					w.refusesCall(verb, c, native.SessionCallRefusal{Code: code, RetryAfterMs: 15000, GapsFull: true})
				}, false})
		case native.SessionCallRefusalNoList:
			answers = append(answers, steadyAnswer{code, 12, 120, refusal(code, 0), false})
		default:
			answers = append(answers, steadyAnswer{code, 1, 7, refusal(code, 0), false})
		}
	}
	switch verb {
	case "read":
		page := func(change func(p *native.SessionMailPage)) func(*mailWorld, airCall) {
			return func(w *mailWorld, c airCall) {
				from := w.place
				if c.after != nil {
					from = *c.after
				}
				p := native.SessionMailPage{MailboxID: w.store, LogID: w.log, Through: map[string]native.SessionPlace{me: spotOf(from)}}
				if from == 0 {
					p.Through[me] = native.SessionPlace{LogID: w.log}
				}
				change(&p)
				through, named := p.Through[me]
				if c.after == nil && (named && through.Seq < w.place || slices.ContainsFunc(p.Copies, func(c native.SessionMailCopy) bool { return c.Seq <= w.place })) {
					w.isSetBack = true
				}
				w.box.paged(c.number, &native.SessionCallAnswer[native.SessionMailPage]{Result: &p}, w.now)
			}
		}
		isHigherElsewhere := func(change func(p *native.SessionMailPage)) func(*mailWorld, airCall) {
			return func(w *mailWorld, c airCall) {
				page(func(p *native.SessionMailPage) {
					change(p)
					p.Through["ses_b"] = spotOf(7)
				})(w, c)
			}
		}
		answers = append(answers,
			steadyAnswer{"more, and only another session's place is higher", inAMinute, inTen, isHigherElsewhere(func(p *native.SessionMailPage) { p.More = true }), false},
			steadyAnswer{"more, and only another session's place is named", inAMinute, inTen, isHigherElsewhere(func(p *native.SessionMailPage) { p.More, p.Through = true, map[string]native.SessionPlace{} }), false},
			steadyAnswer{"nothing, below the number that the read named, and another session's place is higher", inAMinute, inTen, isHigherElsewhere(func(*native.SessionMailPage) {}), false},
			steadyAnswer{"more, with nothing on the page", inAMinute, inTen, page(func(p *native.SessionMailPage) { p.More = true }), false},
			steadyAnswer{"nothing, and a wait of 15 seconds", 4, 40, page(func(p *native.SessionMailPage) { p.RetryAfterMs = 15000 }), false},
			steadyAnswer{"a full record that shows no gap", 4, 40, page(func(p *native.SessionMailPage) { p.GapsFull, p.RetryAfterMs = true, 15000 }), false},
			steadyAnswer{"nothing, below the number that the read named", inAMinute, inTen, page(func(*native.SessionMailPage) {}), false},
			steadyAnswer{"a page of another mailbox than the read named", inAMinute, inTen, func(w *mailWorld, c airCall) {
				if c.store == "" {
					w.answersCall(verb, c)
					return
				}
				w.box.paged(c.number, &native.SessionCallAnswer[native.SessionMailPage]{Result: &native.SessionMailPage{
					MailboxID: otherOf[c.store], LogID: w.log, Through: map[string]native.SessionPlace{me: {LogID: w.log}},
				}}, w.now)
			}, false},
			steadyAnswer{"another mailbox, for a read that named none", inAMinute, inTen, func(w *mailWorld, c airCall) {
				if c.store != "" {
					w.answersCall(verb, c)
					return
				}
				w.refusesCall(verb, c, native.SessionCallRefusal{Code: native.SessionCallRefusalOtherMailbox, MailboxID: otherOf[w.box.store]})
			}, false},
			steadyAnswer{"a page that does not name the mailbox", inAMinute, inTen, page(func(p *native.SessionMailPage) { p.Through = nil }), false},
			steadyAnswer{"a page that does not name the mailbox, and a wait of 15 seconds", 4, 40, page(func(p *native.SessionMailPage) { p.Through, p.RetryAfterMs = nil, 15000 }), false},
			steadyAnswer{"a lower place than the read named", inAMinute, inTen, page(func(p *native.SessionMailPage) { p.Through[me] = native.SessionPlace{LogID: p.LogID} }), false},
			steadyAnswer{"more, and a lower place than the read named", inAMinute, inTen, page(func(p *native.SessionMailPage) { p.More, p.Through[me] = true, native.SessionPlace{LogID: p.LogID} }), false},
		)
		for _, ends := range []struct {
			name      string
			inAMinute int
			inTen     int
			change    func(p *native.SessionMailPage)
		}{
			{"nothing", inAMinute, inTen, func(*native.SessionMailPage) {}},
			{"more", inAMinute, inTen, func(p *native.SessionMailPage) { p.More = true }},
			{"a wait of 15 seconds", 4, 40, func(p *native.SessionMailPage) { p.RetryAfterMs = 15000 }},
			{"a full record", 4, 40, func(p *native.SessionMailPage) { p.GapsFull, p.RetryAfterMs = true, 15000 }},
		} {
			answers = append(answers,
				steadyAnswer{"the first message again, and " + ends.name, ends.inAMinute, ends.inTen, func(w *mailWorld, c airCall) {
					page(func(p *native.SessionMailPage) {
						if at := slices.IndexFunc(w.stored, func(c storedCopy) bool { return !c.hidden }); at >= 0 {
							p.Copies = []native.SessionMailCopy{w.copyOf(w.stored[at].seq)}
						}
						ends.change(p)
					})(w, c)
				}, false},
				steadyAnswer{"a gap that is always there, and " + ends.name, ends.inAMinute, ends.inTen, page(func(p *native.SessionMailPage) {
					p.Gaps = pageGaps(caseGap(98))
					ends.change(p)
				}), false})
		}
	case "receipt":
		for _, isOther := range []bool{false, true} {
			for name, places := range map[string]func(w *mailWorld, c airCall) map[string]native.SessionPlace{
				"a lower place": func(w *mailWorld, _ airCall) map[string]native.SessionPlace {
					return map[string]native.SessionPlace{me: {LogID: w.log}}
				},
				"no place": func(*mailWorld, airCall) map[string]native.SessionPlace { return nil },
				"its own place": func(_ *mailWorld, c airCall) map[string]native.SessionPlace {
					return map[string]native.SessionPlace{me: spotOf(c.place)}
				},
				"a higher place": func(w *mailWorld, _ airCall) map[string]native.SessionPlace {
					return map[string]native.SessionPlace{me: spotOf(w.newest() + 9)}
				},
				"another session's place": func(w *mailWorld, c airCall) map[string]native.SessionPlace {
					return map[string]native.SessionPlace{"ses_b": spotOf(c.number)}
				},
			} {
				if isOther {
					name += " in another mailbox"
				}
				answers = append(answers, steadyAnswer{name, inAMinute, inTen, func(w *mailWorld, c airCall) {
					store := c.store
					if isOther {
						store = otherOf[store]
					}
					said := places(w, c)
					_, namesOther := said["ses_b"]
					w.isSetBack = w.isSetBack || namesOther && !isOther
					if !isOther {
						w.saidPlace = max(w.saidPlace, said[me].Seq)
					}
					w.box.receipted(c.number, &native.SessionCallAnswer[native.SessionPlaces]{Result: &native.SessionPlaces{MailboxID: store, LogID: w.log, Places: said}}, w.now)
				}, name == "another session's place"})
			}
		}
		slices.SortStableFunc(answers, func(a, b steadyAnswer) int { return strings.Compare(a.name, b.name) })
	case "refusal":
		for _, status := range native.SessionRefuseStatuses() {
			answers = append(answers, steadyAnswer{status, inAMinute, inTen, func(w *mailWorld, c airCall) { w.settlesCall(c, status) }, false})
		}
	case "heartbeat":
		beat := func(change func(w *mailWorld, h *boxBeat)) func(*mailWorld, airCall) {
			return func(w *mailWorld, _ airCall) {
				h := boxBeat{at: w.now, store: w.box.store, newest: w.newest(), receipts: w.box.receipts, confirms: true}
				change(w, &h)
				w.box.beats(h, w.now)
			}
		}
		answers = []steadyAnswer{
			{"none", inAMinute, inTen, func(*mailWorld, airCall) {}, false},
			{"nothing on the mailbox", inAMinute, inTen, beat(func(_ *mailWorld, h *boxBeat) { h.unknown = true }), false},
			{"a gap that is always there", inAMinute, inTen, beat(func(_ *mailWorld, h *boxBeat) { h.gaps = true }), false},
			{"a number that no page reaches", inAMinute, inTen, beat(func(w *mailWorld, h *boxBeat) { h.newest = w.newest() + 9 }), false},
			{"a number that rises each time", inAMinute, inTen, beat(func(w *mailWorld, h *boxBeat) { h.newest = uint64(w.now.Sub(boxStart)/time.Second) + 9 }), false},
			{"no number", inAMinute, inTen, beat(func(_ *mailWorld, h *boxBeat) { h.newest = 0 }), false},
			{"another mailbox than the pages", inAMinute, inTen, beat(func(_ *mailWorld, h *boxBeat) { h.store = otherOf[h.store] }), true},
			{"a gap in another mailbox than the pages", inAMinute, inTen, beat(func(_ *mailWorld, h *boxBeat) { h.store, h.gaps = otherOf[h.store], true }), true},
		}
	}
	return answers
}

var steadyMoments = [][]string{
	nil,
	{"the connection changes"},
	{"the rights shrink", "the new connection stands"},
	{"a copy is stored", "the live copy arrives", "the host call succeeds"},
	{"the host handles the oldest"},
	{"the host puts off the oldest"},
	{"the host refuses the oldest", "a message gets a second number", "the live copy arrives", "the host handles the oldest"},
}

type steadyCall struct {
	verb string
	airCall
	due time.Time
}

type steadyPause struct {
	name      string
	spread    func() func(time.Duration) time.Duration
	firstBeat time.Duration
}

var steadyPauses = []steadyPause{
	{"the longest", func() func(time.Duration) time.Duration {
		return func(d time.Duration) time.Duration { return d + d/4 }
	}, 90 * time.Second},
	{"the shortest", func() func(time.Duration) time.Duration { return func(d time.Duration) time.Duration { return d } }, 47 * time.Second},
	{"drawn", func() func(time.Duration) time.Duration {
		r := rand.New(rand.NewPCG(1, 2))
		return func(d time.Duration) time.Duration { return d + time.Duration(r.Int64N(int64(d/4)+1)) }
	}, 13 * time.Second},
}

func playSteadily(start []string, held []heldAnswer, moment []string, again time.Duration, pause steadyPause) (sent map[string][]time.Time, twice []string, isLeft string) {
	const lasts, roundTrip, mostHeld = 10 * time.Minute, 50 * time.Millisecond, 4 * time.Minute
	w, _ := replay(start, nil)
	w.box.limits.spread = pause.spread()
	sent = map[string][]time.Time{}
	var out []steadyCall
	w.isSent = func(verb string, c airCall) {
		sent[verb+c.ofID] = append(sent[verb+c.ofID], w.now)
		for _, h := range held {
			if h.verb == verb && h.gives != nil {
				c.after = nil
				if verb == "read" {
					c.after = w.box.readAfter
				}
				due := w.now.Add(roundTrip)
				if h.late {
					due = w.now.Add(61 * time.Second)
				}
				out = append(out, steadyCall{verb, c, due})
			}
		}
	}
	w.isGiven = func(key string, seq uint64) {
		if w.handled[key] && w.numbers[key] == seq && !w.isSetBack && (seq <= w.place || seq > w.saidPlace) {
			twice = append(twice, key)
		}
	}
	isHeld := func(verb string) bool {
		return slices.ContainsFunc(held, func(h heldAnswer) bool { return h.verb == verb })
	}
	sound := func() bool {
		return !isHeld("read") && w.happens("the page comes") || !isHeld("receipt") && w.happens("the receipt is answered") ||
			!isHeld("refusal") && w.happens("the refusal is answered") || w.happens("the host call succeeds") || w.happens("the new connection stands") ||
			w.happens("the list gate opens") || w.happens("the answer gap is saved") || w.happens("the closing word is saved") ||
			held == nil && w.happens("the host handles the oldest")
	}
	begun, beat, turn := w.now, w.now.Add(pause.firstBeat), w.now.Add(time.Minute)
	for range 6000 {
		if held != nil && w.now.Sub(begun) >= lasts {
			held, out, w.isSent = nil, nil, nil
		}
		if w.now.Sub(begun) >= lasts+mostHeld {
			break
		}
		if at := slices.IndexFunc(out, func(c steadyCall) bool { return !w.now.Before(c.due) }); at >= 0 {
			c := out[at]
			out = slices.Delete(out, at, at+1)
			held[slices.IndexFunc(held, func(h heldAnswer) bool { return h.verb == c.verb })].gives(w, c.airCall)
			w.changesStore()
			w.pump()
			continue
		}
		if sound() {
			w.now = w.now.Add(roundTrip)
			continue
		}
		next := beat
		for _, c := range out {
			if c.due.Before(next) {
				next = c.due
			}
		}
		if at := w.box.wake(w.now); !at.IsZero() && at.Before(next) {
			next = at
		}
		if !turn.IsZero() && !turn.After(next) {
			w.now, turn = turn, time.Time{}
			if again > 0 && held != nil {
				turn = w.now.Add(again)
				sent["connection"] = append(sent["connection"], w.now)
			}
			for _, event := range moment {
				w.happens(event)
			}
			continue
		}
		w.now = next
		if next.Equal(beat) {
			beat = beat.Add(90 * time.Second)
			w.box.freed(w.now)
			if at := slices.IndexFunc(held, func(h heldAnswer) bool { return h.verb == "heartbeat" }); at >= 0 {
				held[at].gives(w, airCall{})
				w.changesStore()
			} else {
				w.beats()
			}
		}
		w.pump()
	}
	if held == nil && !w.long && (max(w.place, w.saidPlace) < w.newest() || len(w.gaps) != 0 || len(w.box.items) != 0) {
		isLeft = fmt.Sprintf("the place is %d of %d, with %d gaps and %d messages in the row", w.place, w.newest(), len(w.gaps), len(w.box.items))
	}
	return sent, twice, isLeft
}

const (
	heartbeats        = 7
	pagesFromTheStart = 2
)

func mostWithin(times []time.Time, span time.Duration) (most int) {
	for first, last := 0, 0; last < len(times); last++ {
		for times[last].Sub(times[first]) >= span {
			first++
		}
		most = max(most, last-first+1)
	}
	return most
}

func holdsSteadily(t *testing.T, search *Search, held []heldAnswer, starts map[string][]string, moments [][]string) {
	t.Helper()
	ends := search.Part()
	perMinute, perTen, most, mostInTen, feedsAll := 0, 0, 0, 0, false
	for _, h := range held {
		short, long := h.inAMinute, h.inTen
		if h.late {
			short, long = max(short, 4), max(long, 22)
		}
		most, mostInTen, feedsAll = max(most, short), max(mostInTen, long), feedsAll || h.feedsAll
		perMinute, perTen = perMinute+short, perTen+long
	}
	perMinute, perTen = pagesFromTheStart*perMinute, pagesFromTheStart*perTen
	if !feedsAll {
		perMinute, perTen = most, mostInTen
	}
	plays, minute, ten := 0, map[string]int{}, map[string]int{}
	for _, name := range slices.Sorted(maps.Keys(starts)) {
		for at, moment := range moments {
			pause := steadyPauses[(at+plays/len(moments))%len(steadyPauses)]
			plays++
			search.Plays.Add(1)
			play := func() string {
				return fmt.Sprintf("%v held from %q, then %q, with pauses at %s", held, name, strings.Join(moment, "; "), pause.name)
			}
			sent, twice, isLeft := playSteadily(starts[name], held, moment, 0, pause)
			if len(twice) > 0 {
				search.Complains(t, 1, fmt.Sprintf("the host is given %q again, which it has handled", twice), play())
			}
			if isLeft != "" {
				search.Complains(t, 1, "four minutes after all is sound again "+isLeft, play())
			}
			for call, times := range sent {
				short, long := mostWithin(times, time.Minute), len(times)
				if short > 2*perMinute+4 || long > perTen+2*perMinute+heartbeats {
					search.Stops(t, fmt.Sprintf("%s goes %d times in a minute and %d times in ten", call, short, long), play())
				}
				verb := call[:4]
				minute[verb], ten[verb] = max(minute[verb], short), max(ten[verb], long)
			}
		}
	}
	t.Logf("%d plays; most in a minute %v, in ten %v", plays, minute, ten)
	ends()
}

var steadyVerbs = []string{"read", "receipt", "refusal", "heartbeat"}

func fewStarts() map[string][]string {
	names := []string{"a page half given", "all mail has been handled", "a refusal is open while the mail is read again"}
	starts := mailStarts()
	maps.DeleteFunc(starts, func(name string, _ []string) bool { return !slices.Contains(names, name) })
	return starts
}

func TestInbox_NoCallGoesRoundForOneWrongAnswer(t *testing.T) {
	t.Parallel()
	starts := fewStarts()
	search := NewSearch(t, "one wrong answer held for each kind of call, from %d starts", len(starts))
	for _, verb := range steadyVerbs {
		answers := steadyMailAnswers(verb)
		if sound := slices.IndexFunc(answers, func(a steadyAnswer) bool { return a.name == "the sound one" }); sound >= 0 {
			for at, answer := range answers {
				if at != sound {
					answers = append(answers, inTurn(answers[sound], answer))
				}
			}
		}
		for _, answer := range answers {
			t.Run(verb+"/"+answer.name, func(t *testing.T) {
				t.Parallel()
				holdsSteadily(t, search, []heldAnswer{{verb, false, answer}}, starts, steadyMoments[len(steadyMoments)-1:])
			})
		}
	}
}

func TestInbox_NoCallGoesRoundWhileAnAnswerStaysWrong(t *testing.T) {
	t.Parallel()
	var alone [][]heldAnswer
	var pairs, turns [][]heldAnswer
	for _, verb := range steadyVerbs {
		answers := steadyMailAnswers(verb)
		for at, answer := range answers {
			for _, other := range answers[at+1:] {
				turns = append(turns, []heldAnswer{{verb, false, inTurn(answer, other)}})
			}
			for _, late := range []bool{false, true} {
				alone = append(alone, []heldAnswer{{verb, late, answer}})
			}
		}
	}
	for at, first := range alone {
		for _, second := range alone[at+1:] {
			if first[0].verb != second[0].verb && !first[0].late && !second[0].late {
				pairs = append(pairs, []heldAnswer{first[0], second[0]})
			}
		}
	}
	starts := mailStarts()
	starts["a number of the mailbox before was only heard of"] = []string{
		"the page comes", "a copy is stored", "the live copy is lost", "a copy is stored", "the live copy arrives", "the mailbox store is restored",
	}
	last, startsOfPairs := steadyMoments[len(steadyMoments)-1:], fewStarts()
	if *EverySearch {
		startsOfPairs = starts
	}
	search := NewSearch(t, "wrong answers held, alone and in turn from each of %d starts, and two kinds at once from %d", len(starts), len(startsOfPairs))
	for _, run := range []struct {
		name    string
		held    [][]heldAnswer
		starts  map[string][]string
		moments [][]string
	}{{"one kind of call", alone, starts, steadyMoments}, {"two kinds of call", pairs, startsOfPairs, last}, {"two answers in turn", turns, starts, last}} {
		for _, held := range run.held {
			t.Run(run.name+"/"+fmt.Sprint(held), func(t *testing.T) {
				t.Parallel()
				holdsSteadily(t, search, held, run.starts, run.moments)
			})
		}
	}
}

func TestInbox_AConnectionThatBreaksAgainAndAgainBringsOneReadEach(t *testing.T) {
	t.Parallel()
	const firstPause = 5 * time.Second
	unanswered := []heldAnswer{{verb: "read", steadyAnswer: steadyAnswer{name: "none"}}}
	for _, run := range []struct {
		every time.Duration
		most  int
	}{{2 * time.Second, 1}, {7 * time.Second, 2}, {12 * time.Second, 2}} {
		for name, start := range mailStarts() {
			t.Run(fmt.Sprintf("every %s, from %s", run.every, name), func(t *testing.T) {
				t.Parallel()
				sent, _, _ := playSteadily(start, unanswered, []string{"the connection changes"}, run.every, steadyPauses[1])
				within := func(from time.Time, span time.Duration) (n int) {
					for _, at := range sent["read"] {
						if !at.Before(from) && at.Before(from.Add(span)) {
							n++
						}
					}
					return n
				}
				if len(sent["connection"]) < 40 {
					t.Fatalf("%d connections were made in ten minutes, want one every %s", len(sent["connection"]), run.every)
				}
				for _, begins := range sent["connection"] {
					first, all := within(begins, min(firstPause, run.every)), within(begins, run.every)
					if first != 1 || all > run.most {
						t.Fatalf("a connection brings %d reads before the first pause is over and %d in all, want 1 and at most %d", first, all, run.most)
					}
				}
			})
		}
	}
}
