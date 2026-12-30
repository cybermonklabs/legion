package nativeclient

import (
	"fmt"
	"maps"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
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

// A sound answer sets the pauses back, so each of the two can go once in the shortest pause of the other.
func inTurn(one, other steadyAnswer) steadyAnswer {
	return steadyAnswer{
		name:      one.name + ", then " + other.name,
		inAMinute: max(24, 2*one.inAMinute, 2*other.inAMinute), inTen: max(240, 2*one.inTen, 2*other.inTen),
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
		{"unavailable without a wait", 60, 600, refusal(native.SessionCallRefusalUnavailable, 0), false},
		{"unavailable for 15 seconds", 4, 40, refusal(native.SessionCallRefusalUnavailable, 15000), false},
		{"bad_request", 1, 7, refusal(native.SessionCallRefusalBadRequest, 0), false},
		{"no_list", 12, 120, refusal(native.SessionCallRefusalNoList, 0), false},
		{"a refusal of a later version", 1, 7, refusal("later", 0), false},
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
				w.box.paged(c.number, &native.SessionCallAnswer[native.SessionMailPage]{Result: &p}, w.now)
			}
		}
		risesElsewhere := func(change func(p *native.SessionMailPage)) func(*mailWorld, airCall) {
			return func(w *mailWorld, c airCall) {
				page(func(p *native.SessionMailPage) {
					change(p)
					p.Through["ses_b"] = spotOf(c.number)
				})(w, c)
			}
		}
		answers = append(answers,
			steadyAnswer{"more, and only another session's place rises", inAMinute, inTen, risesElsewhere(func(p *native.SessionMailPage) { p.More = true }), false},
			steadyAnswer{"more, and only another session's place is named", inAMinute, inTen, risesElsewhere(func(p *native.SessionMailPage) { p.More, p.Through = true, map[string]native.SessionPlace{} }), false},
			steadyAnswer{"nothing, below the number that the read named, and another session's place rises", inAMinute, inTen, risesElsewhere(func(*native.SessionMailPage) {}), false},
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
		)
	case "receipt":
		answers = append(answers, steadyAnswer{"a lower place", inAMinute, inTen, func(w *mailWorld, c airCall) {
			w.box.receipted(c.number, &native.SessionCallAnswer[native.SessionPlaces]{Result: &native.SessionPlaces{
				MailboxID: c.store, LogID: w.log, Places: map[string]native.SessionPlace{me: {LogID: w.log}},
			}}, w.now)
		}, false})
	case "refusal":
		answers = append(answers, steadyAnswer{"not_here", inAMinute, inTen, func(w *mailWorld, c airCall) { w.settlesCall(c, native.SessionRefuseStatusNotHere) }, false})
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

func playSteadily(start []string, held []heldAnswer, moment []string, again time.Duration, pause steadyPause) (sent map[string][]time.Time, isLeft string) {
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
			w.beats()
		}
		w.pump()
	}
	if held == nil && !w.long && (w.place != w.newest() || len(w.gaps) != 0 || len(w.box.items) != 0) {
		isLeft = fmt.Sprintf("the place is %d of %d, with %d gaps and %d messages in the row", w.place, w.newest(), len(w.gaps), len(w.box.items))
	}
	return sent, isLeft
}

const heartbeats = 7

func mostWithin(times []time.Time, span time.Duration) (most int) {
	for first, last := 0, 0; last < len(times); last++ {
		for times[last].Sub(times[first]) >= span {
			first++
		}
		most = max(most, last-first+1)
	}
	return most
}

func holdsSteadily(t *testing.T, held []heldAnswer, starts map[string][]string, moments [][]string) {
	t.Helper()
	perMinute, perTen, most, mostInTen, feedsAll := 0, 0, 0, 0, false
	for _, h := range held {
		short, long := h.inAMinute, h.inTen
		if h.late {
			short, long = max(short, 4), max(long, 22)
		}
		most, mostInTen, feedsAll = max(most, short), max(mostInTen, long), feedsAll || h.feedsAll
		perMinute, perTen = perMinute+short, perTen+long
	}
	// With another mailbox each round reads from the start again, and that can take two pages.
	perMinute, perTen = 2*perMinute, 2*perTen
	if !feedsAll {
		perMinute, perTen = most, mostInTen
	}
	plays, minute, ten := 0, map[string]int{}, map[string]int{}
	for _, name := range slices.Sorted(maps.Keys(starts)) {
		for at, moment := range moments {
			pause := steadyPauses[(at+plays/len(moments))%len(steadyPauses)]
			plays++
			sent, isLeft := playSteadily(starts[name], held, moment, 0, pause)
			if isLeft != "" {
				t.Errorf("from %q, then %q, with pauses at %s: four minutes after all is sound again %s", name, strings.Join(moment, "; "), pause.name, isLeft)
			}
			for call, times := range sent {
				short, long := mostWithin(times, time.Minute), len(times)
				if short > 2*perMinute+4 || long > perTen+2*perMinute+heartbeats {
					t.Fatalf("from %q, then %q, with pauses at %s: %s goes %d times in a minute and %d times in ten", name, strings.Join(moment, "; "), pause.name, call, short, long)
				}
				verb := call[:4]
				minute[verb], ten[verb] = max(minute[verb], short), max(ten[verb], long)
			}
		}
	}
	t.Logf("%d plays; most in a minute %v, in ten %v", plays, minute, ten)
}

func startsNamed(names ...string) map[string][]string {
	starts := mailStarts()
	maps.DeleteFunc(starts, func(name string, _ []string) bool { return !slices.Contains(names, name) })
	return starts
}

func TestInbox_NoCallGoesRoundForOneWrongAnswer(t *testing.T) {
	t.Parallel()
	starts := startsNamed("a page half given", "all mail has been handled", "a refusal is open while the mail is read again")
	for _, verb := range []string{"read", "receipt", "refusal"} {
		answers := steadyMailAnswers(verb)
		sound := slices.IndexFunc(answers, func(a steadyAnswer) bool { return a.name == "the sound one" })
		for at, answer := range answers {
			if at != sound {
				answers = append(answers, inTurn(answers[sound], answer))
			}
		}
		for _, answer := range answers {
			t.Run(verb+"/"+answer.name, func(t *testing.T) {
				t.Parallel()
				holdsSteadily(t, []heldAnswer{{verb, false, answer}}, starts, steadyMoments[len(steadyMoments)-1:])
			})
		}
	}
}

func TestInbox_NoCallGoesRoundWhileAnAnswerStaysWrong(t *testing.T) {
	t.Parallel()
	var alone [][]heldAnswer
	var pairs, turns [][]heldAnswer
	for _, verb := range []string{"read", "receipt", "refusal"} {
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
	for _, run := range []struct {
		name    string
		held    [][]heldAnswer
		moments [][]string
	}{{"one kind of call", alone, steadyMoments}, {"two kinds of call", pairs, steadyMoments[len(steadyMoments)-1:]}, {"two answers in turn", turns, steadyMoments[len(steadyMoments)-1:]}} {
		for _, held := range run.held {
			t.Run(run.name+"/"+fmt.Sprint(held), func(t *testing.T) {
				t.Parallel()
				holdsSteadily(t, held, starts, run.moments)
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
				sent, _ := playSteadily(start, unanswered, []string{"the connection changes"}, run.every, steadyPauses[1])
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
