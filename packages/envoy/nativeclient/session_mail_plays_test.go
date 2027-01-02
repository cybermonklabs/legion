package nativeclient_test

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/nativeclient"
)

func (r *mailRig) judge(topics []string, texts ...string) {
	r.t.Helper()
	r.host.got(texts...)
	is := r.svc.state()
	r.svc.placeIs(is.seq)
	r.svc.follows(topics...)
	disk, _ := r.host.stored()
	if len(disk.Changes) != 0 || disk.List == nil || !slices.Equal(disk.List.Topics, topics) || disk.List.At.ListSeq != is.lists {
		r.t.Errorf("the host keeps the list %+v and the changes %+v, want the list %d with %q", disk.List, disk.Changes, is.lists, topics)
	}
	for _, verb := range []string{native.HeartbeatVerb, native.SessionCallVerbList, native.SessionCallVerbMail, native.SessionCallVerbReceipt, native.SessionCallVerbRefuse} {
		all := r.svc.sent(verb)
		for i := 5; i < len(all); i++ {
			if d := all[i].At.Sub(all[i-5].At); d < time.Second {
				r.t.Errorf("six calls of %s went within %s, from %s on", verb, d, all[i-5].At)
				break
			}
		}
	}
	if r.t.Failed() {
		for _, q := range is.requests {
			r.t.Logf("%s %d %s", q.At.Format("04:05.000"), q.Conn, q.Verb)
		}
	}
}

func (r *mailRig) works() {
	r.host.answersWith(func(g *mailItem) *nativeclient.Answer {
		if g.Text == "two" {
			return &nativeclient.Never
		}
		return &nativeclient.Handled
	})
	r.hasList(topicOne)
	r.svc.stores("one")
	r.start()
	r.passes(time.Second)
	r.svc.stores("two")
	r.passes(time.Second)
	r.wishes(topicTwo, false)
	r.passes(time.Second)
	r.svc.with(func() { r.svc.liveDead = true })
	r.svc.stores("three")
	r.passes(5 * time.Minute)
	r.wishes(topicOne, true)
	r.svc.stores("four")
	r.passes(5 * time.Minute)
}

func TestSessionMail_EveryFaultAtEveryCall(t *testing.T) {
	t.Parallel()
	faults := map[string]*mailTreatment{
		"the request is lost":         {loseRequest: true},
		"the answer is lost":          {loseAnswer: true},
		"the answer comes twice":      {twice: true},
		"the answer comes late":       {delay: 7 * time.Second},
		"the answer comes very late":  {delay: 50 * time.Second},
		"the answer can't be read":    {answer: unreadable},
		"the answer is of another":    {answer: func(q mailRequest) []byte { q.id = strings.Repeat("0", 32); return malformed(q) }},
		"the answer is try again":     {answer: tryAgain(3 * time.Second)},
		"the service calls it wrong":  {answer: malformed},
		"the connection breaks":       nil,
		"the answer is lost, a break": {loseAnswer: true},
		"the rights change":           nil,
		"the program crashes":         nil,
		"the answer is lost, a crash": {loseAnswer: true},
	}
	for verb, most := range map[string]int{
		native.HeartbeatVerb: 3, native.SessionCallVerbList: 3, native.SessionCallVerbMail: 3, native.SessionCallVerbReceipt: 3, native.SessionCallVerbRefuse: 1,
	} {
		for fault, how := range faults {
			for nth := 1; nth <= most; nth++ {
				playsMail(t, fmt.Sprint(verb, " ", nth, ": ", fault), func(t *testing.T, r *mailRig) {
					hit := false
					r.svc.treats(func(q mailRequest, n int) *mailTreatment {
						if q.Verb != verb || n != nth {
							return nil
						}
						hit = true
						switch fault {
						case "the connection breaks", "the answer is lost, a break":
							time.AfterFunc(lag, r.breaks)
						case "the rights change":
							time.AfterFunc(lag, func() { r.SetRights(rights("other")) })
						case "the program crashes", "the answer is lost, a crash":
							time.AfterFunc(lag, func() { r.crash <- struct{}{} })
						}
						return how
					})
					r.works()
					if !hit {
						t.Error("the fault did not happen")
					}
					if heard := r.host.hears(nativeclient.WordCallRefused, nativeclient.WordHeartbeatRefused); (len(heard) == 1) != (fault == "the service calls it wrong") {
						t.Errorf("the host hears %+v of calls that are wrong", heard)
					}
					r.judge([]string{topicTwo}, "one", "two", "three", "four")
				})
			}
		}
	}
}

func TestSessionMail_NothingAnswersForHalfAnHour(t *testing.T) {
	t.Parallel()
	for _, verb := range []string{native.SessionCallVerbList, native.SessionCallVerbMail, native.SessionCallVerbReceipt} {
		playsMail(t, verb, func(t *testing.T, r *mailRig) {
			r.signedIn(topicOne)
			r.svc.treats(func(q mailRequest, _ int) *mailTreatment { return &mailTreatment{loseAnswer: q.Verb == verb} })
			began := time.Now()
			r.svc.with(func() { r.svc.liveDead = verb == native.SessionCallVerbMail })
			r.svc.stores("one")
			r.wishes(topicTwo, false)
			after(30 * time.Minute)
			var tries []time.Time
			for _, q := range r.svc.sent(verb) {
				if q.At.After(began) || q.At.Equal(began) {
					tries = append(tries, q.At)
				}
			}
			waits := []time.Duration{5 * time.Second, 10 * time.Second, 20 * time.Second, 30 * time.Second}
			if verb == native.SessionCallVerbList {
				waits = waits[1:]
			}
			for i := range tries[1:] {
				least := waits[min(i, len(waits)-1)]
				if d := tries[i+1].Sub(tries[i]); d < least || d > least+least/4 {
					t.Fatalf("try %d of %s goes %s after the one before, want %s and up to a quarter more", i+2, verb, d, least)
				}
			}
			r.svc.treats(nil)
			after(2 * time.Minute)
			r.judge([]string{topicOne, topicTwo}, "one")
		})
	}
}

func TestSessionMail_AListThatTheServiceStillWorksOnGoesOnce(t *testing.T) {
	t.Parallel()
	playsMail(t, "the answer takes eight seconds", func(t *testing.T, r *mailRig) {
		r.signedIn(topicOne)
		r.svc.treats(func(q mailRequest, _ int) *mailTreatment {
			if q.Verb != native.SessionCallVerbList {
				return nil
			}
			return &mailTreatment{answerDelay: 8 * time.Second}
		})
		lists := len(r.svc.sent(native.SessionCallVerbList))
		r.wishes(topicTwo, false)
		after(time.Minute)
		if n := len(r.svc.sent(native.SessionCallVerbList)) - lists; n != 1 {
			t.Errorf("the service gets the change of a topic %d times, want once", n)
		}
		r.judge([]string{topicOne, topicTwo})
	})
}

func TestSessionMail_AMalformedCallIsToldOnce(t *testing.T) {
	t.Parallel()
	for _, verb := range []string{native.SessionCallVerbList, native.SessionCallVerbMail, native.SessionCallVerbReceipt, native.SessionCallVerbRefuse} {
		playsMail(t, verb, func(t *testing.T, r *mailRig) {
			bad := true
			r.svc.treats(func(q mailRequest, _ int) *mailTreatment {
				if q.Verb == verb && bad {
					return &mailTreatment{answer: malformed}
				}
				return nil
			})
			r.works()
			told := func(want int) {
				t.Helper()
				heard := r.host.hears(nativeclient.WordCallRefused)
				if len(heard) != want || heard[len(heard)-1].Reason != verb {
					t.Errorf("the host hears %+v, want %d times that %s is malformed", heard, want, verb)
				}
			}
			told(1)
			r.svc.with(func() { bad = false })
			after(5 * time.Minute)
			r.judge([]string{topicTwo}, "one", "two", "three", "four")
			told(1)
		})
	}
}

func TestSessionMail_TwoHeartbeatsOfSilence(t *testing.T) {
	t.Parallel()
	playsMail(t, "on the live subject", func(t *testing.T, r *mailRig) {
		r.signedIn(topicOne)
		r.svc.with(func() { r.svc.liveDead = true })
		var stored []time.Time
		for i := range 4 {
			stored = append(stored, time.Now())
			r.svc.stores(fmt.Sprint("m", i))
			after(45 * time.Second)
		}
		after(90 * time.Second)
		r.svc.with(func() { r.svc.liveDead = false })
		r.svc.stores("m4")
		after(time.Second)
		r.judge([]string{topicOne}, "m0", "m1", "m2", "m3", "m4")
		for i, at := range stored {
			if d := r.host.nth(i + 1).At.Sub(at); d > 91*time.Second {
				t.Errorf("message %d comes %s after it was stored, want it with the next heartbeat", i, d)
			}
		}
	})
}

func TestSessionMail_TheHost(t *testing.T) {
	t.Parallel()
	playsMail(t, "is slow with everything", func(t *testing.T, r *mailRig) {
		r.host.answersWith(func(g *mailItem) *nativeclient.Answer {
			time.AfterFunc(3*time.Minute, func() { g.answer(nativeclient.Handled) })
			return nil
		})
		r.host.saves = func(int) (time.Duration, error) { return time.Minute, nil }
		r.hasList(topicOne)
		var want []string
		for i := range 40 {
			want = append(want, fmt.Sprint("m", i))
			r.svc.stores(want[i])
		}
		r.start()
		after(time.Second)
		r.host.got(want[:16]...)
		r.wishes(topicTwo, false)
		after(time.Hour)
		r.judge([]string{topicOne, topicTwo}, want...)
	})
	playsMail(t, "answers twice, and then otherwise", func(t *testing.T, r *mailRig) {
		numbers := map[uint64]bool{}
		r.host.answersWith(func(g *mailItem) *nativeclient.Answer {
			numbers[g.answer(nativeclient.Handled)] = true
			numbers[g.answer(nativeclient.NotNow)] = true
			return &nativeclient.Never
		})
		r.signedIn(topicOne)
		r.svc.stores("one")
		after(time.Minute)
		r.judge([]string{topicOne}, "one")
		if len(numbers) != 1 || !numbers[0] || len(r.svc.sent(native.SessionCallVerbRefuse)) != 0 {
			t.Errorf("the numbers given back are %v, want 0 alone, and no refusal", numbers)
		}
	})
	playsMail(t, "can't store the news twice", func(t *testing.T, r *mailRig) {
		var at []time.Time
		r.host.saves = func(n int) (time.Duration, error) {
			at = append(at, time.Now())
			if n <= 2 {
				return 0, errors.New("the disk is full")
			}
			return 0, nil
		}
		r.hasList(topicOne)
		r.start()
		after(time.Second)
		r.svc.stores("one")
		after(time.Minute)
		if len(at) != 3 || at[1].Sub(at[0]) != 5*time.Second || at[2].Sub(at[1]) != 5*time.Second {
			t.Fatalf("the host is asked to store at %s, want it again after 5 seconds, twice", at)
		}
		_, news := r.host.stored()
		if a, b := fmt.Sprintf("%+v", news[0].List), fmt.Sprintf("%+v", news[2].List); a != b {
			t.Errorf("the news come again as %s, want %s", b, a)
		}
		if first := r.host.nth(1); first.At.After(at[1]) {
			t.Errorf("the message comes at %s, and waits for the write", first.At)
		}
		r.judge([]string{topicOne}, "one")
	})
	playsMail(t, "can't name its topics at first", func(t *testing.T, r *mailRig) {
		r.host.follows = []string{topicOne}
		r.host.names = func(n int) error {
			if n <= 2 {
				return errors.New("the disk does not answer")
			}
			return nil
		}
		began := time.Now()
		r.start()
		after(time.Minute)
		if d := r.svc.last(native.SessionCallVerbList).At.Sub(began); r.host.asked != 3 || d < 10*time.Second || d > 11*time.Second {
			t.Errorf("the host is asked %d times and the list goes after %s, want three times, each 5 seconds after the one before", r.host.asked, d)
		}
		r.judge([]string{topicOne})
	})
	playsMail(t, "knows no topics", func(t *testing.T, r *mailRig) {
		r.host.lost = true
		r.start()
		after(time.Minute)
		_, news := r.host.stored()
		gone := slices.IndexFunc(news, func(n nativeclient.SessionNews) bool { return n.FollowsGone })
		if gone < 0 {
			t.Fatalf("the host is to store %+v, want the word that its follows are gone", news)
		}
		if q := r.svc.last(native.SessionCallVerbList); !q.list.Whole || len(q.list.Add) != 0 {
			t.Errorf("the last list is %+v, want an empty whole one", q.list)
		}
		r.svc.stores("one")
		after(time.Second)
		r.host.got("one")
	})
	playsMail(t, "puts one off", func(t *testing.T, r *mailRig) {
		var numbers []uint64
		puts := 2
		r.host.answersWith(func(g *mailItem) *nativeclient.Answer {
			numbers = append(numbers, g.Item.PutOffs)
			if g.Text == "two" && puts > 0 {
				puts--
				if n := g.answer(nativeclient.NotNow); n != uint64(2-puts) {
					t.Errorf("the host is given the number %d, want %d", n, 2-puts)
				}
				return nil
			}
			return &nativeclient.Handled
		})
		r.signedIn(topicOne)
		for _, text := range []string{"one", "two", "three"} {
			r.svc.stores(text)
		}
		after(time.Minute)
		r.judge([]string{topicOne}, "one", "two", "two", "two", "three")
		if !slices.Equal(numbers, []uint64{0, 0, 1, 2, 2}) {
			t.Errorf("the items carry the numbers %d, want 0 0 1 2 2", numbers)
		}
		for i := 2; i < 4; i++ {
			if d := r.host.nth(i + 1).At.Sub(r.host.nth(i).At); d != 5*time.Second {
				t.Errorf("the message comes again after %s, want 5 seconds", d)
			}
		}
	})
	playsMail(t, "never returns", func(t *testing.T, r *mailRig) {
		release := make(chan struct{})
		r.host.answersWith(func(g *mailItem) *nativeclient.Answer {
			if g.Text == "one" {
				<-release
			}
			return &nativeclient.Handled
		})
		r.signedIn(topicOne)
		r.svc.stores("one")
		r.svc.stores("two")
		since := time.Now().Add(lag)
		after(10 * time.Minute)
		r.svc.roles.store(reviewer, "for the role")
		after(time.Second)
		r.host.got("one")
		if got := r.host.host.texts(reviewer); !slices.Equal(got, []string{"for the role"}) {
			t.Errorf("the role got %q beside it", got)
		}
		lines := slices.DeleteFunc(r.logs.lines("INFO"), func(line string) bool { return !strings.Contains(line, "the host has had an item") })
		if len(lines) != 1 || !strings.Contains(lines[0], since.Format("15:04:05.0")) {
			t.Errorf("the log says %q, want one line since %s", lines, since)
		}
		if beats := r.svc.sent(native.HeartbeatVerb); time.Since(beats[len(beats)-1].At) > 90*time.Second {
			t.Errorf("the last heartbeat went at %s", beats[len(beats)-1].At)
		}
		close(release)
		after(time.Minute)
		r.judge([]string{topicOne}, "one", "two")
	}, reviewer)
}

func TestSessionMail_NewRights(t *testing.T) {
	t.Parallel()
	playsMail(t, "nothing of the old ones reaches the host", func(t *testing.T, r *mailRig) {
		r.host.answersWith(nil)
		r.hasList(topicOne)
		for i := range 20 {
			r.svc.stores(fmt.Sprint("m", i+1))
		}
		r.start()
		after(time.Second)
		old := r.svc.state().conn
		r.svc.with(func() {
			r.svc.parcels[17].hidden, r.svc.parcels[18].hidden = true, true
		})
		r.svc.roles.with(func() { r.svc.roles.refuse = errClosed })
		r.SetRights(rights("other"))
		header, raw := r.svc.liveText(r.svc.state().parcels[17].copy, old.rights)
		old.events.Live(header, raw)
		for n := range 16 {
			r.host.nth(n + 1).answer(nativeclient.Handled)
		}
		after(time.Second)
		if n := len(r.host.texts()); n != 16 {
			t.Errorf("the host has %d messages, want the 16 of before while no connection stands under the new rights", n)
		}
		r.svc.roles.with(func() { r.svc.roles.refuse = nil })
		r.host.answersWith(handlesMail)
		after(time.Minute)
		texts := r.host.texts()
		if want := []string{"m17", "m20"}; !slices.Equal(texts[16:], want) {
			t.Errorf("under the new rights the host gets %q, want %q", texts[16:], want)
		}
		r.svc.placeIs(20)
		lists := r.svc.sent(native.SessionCallVerbList)
		if q := lists[len(lists)-1]; q.Authority != "other" || q.list.Start || len(q.list.Add) != 0 {
			t.Errorf("under the new rights %+v goes, want the list alone", q)
		}
		for _, q := range r.svc.sent(native.SessionCallVerbReceipt) {
			if reads := r.svc.sent(native.SessionCallVerbMail); q.Conn > 1 && q.At.Before(reads[len(reads)-1].At) {
				t.Errorf("a receipt goes at %s on connection %d, before its first page", q.At, q.Conn)
			}
		}
		r.svc.with(func() { r.svc.liveDead = true })
		r.svc.stores("for the old rights alone")
		r.svc.with(func() { r.svc.parcels[20].hidden = true })
		header, raw = r.svc.liveText(r.svc.state().parcels[20].copy, old.rights)
		old.events.Live(header, raw)
		after(time.Second)
		if n := len(r.host.texts()); n != 18 {
			t.Errorf("the host has %d messages, want no one more by the old connection", n)
		}
	})
	for name, run := range map[string]struct {
		back  func(r *mailRig, back func())
		lists []string
	}{
		"the same rights": {nil, []string{"full []", "full [" + topicTwo + "]"}},
		"other rights":    {func(*mailRig, func()) {}, []string{"other []", "other [" + topicTwo + "]"}},
		"other rights and back before a connection stands": {func(_ *mailRig, back func()) { back() }, []string{"full []", "full [" + topicTwo + "]"}},
		"other rights and back while they are stated": {func(_ *mailRig, back func()) {
			time.AfterFunc(lag/2, back)
		}, []string{"other []", "full []", "full []", "full [" + topicTwo + "]"}},
		"other rights and back while the wish is out": {func(_ *mailRig, back func()) {
			time.AfterFunc(3*lag, back)
		}, []string{"other []", "other [" + topicTwo + "]", "full []", "full []", "full [" + topicTwo + "]"}},
	} {
		playsMail(t, "another program's list, then "+name, func(t *testing.T, r *mailRig) {
			r.host.renews = nil
			r.signedIn(topicOne)
			r.svc.with(func() {
				r.svc.lists++
				l := *r.svc.list
				l.SessionListBase = native.SessionListBase{LogID: "l1", ListSeq: r.svc.lists, Write: fmt.Sprintf("%032x", r.svc.lists)}
				r.svc.list, r.svc.lastWrite, r.svc.under = &l, l.Write, rights("third").Context
			})
			r.wishes(topicTwo, false)
			after(time.Minute)
			r.breaks()
			after(time.Minute)
			if heard := r.host.hears(nativeclient.WordRightsWanted); len(heard) != 1 {
				t.Fatalf("the host hears %+v, want once that new rights are wanted", heard)
			}
			r.svc.follows(topicOne)
			r.svc.stores("one")
			after(time.Second)
			r.host.got("one")
			before := len(r.svc.sent(native.SessionCallVerbList))
			r.host.renews = r.signsInAnew
			states := func(name string) {
				given := rights(name)
				given.Projects, given.NamesProjects = []string{"ACME"}, true
				r.SetRights(given)
			}
			r.svc.roles.with(func() {
				if run.back == nil {
					states("full")
					return
				}
				states("other")
				run.back(r, func() { states("full") })
			})
			after(time.Minute)
			var lists []string
			for _, q := range r.svc.sent(native.SessionCallVerbList)[before:] {
				lists = append(lists, fmt.Sprint(q.Authority, " ", q.list.Add))
				if q.list.Start {
					t.Errorf("with the new rights %+v goes, want them stated and no sign-in", q)
				}
			}
			if !slices.Equal(lists, run.lists) {
				t.Errorf("the lists are %q, want %q: the rights alone and then the wish", lists, run.lists)
			}
			r.judge([]string{topicOne, topicTwo}, "one")
		})
	}
	playsMail(t, "none at first", func(t *testing.T, r *mailRig) {
		full := r.config.Rights
		r.config.Rights = nativeclient.Rights{}
		r.hasList(topicOne)
		r.svc.stores("one")
		r.start()
		after(10 * time.Minute)
		if n, still := len(r.svc.state().requests), r.host.hears(nativeclient.WordMailStill); n != 0 || len(still) != 0 || len(r.host.hears(nativeclient.WordNoRights)) != 1 {
			t.Errorf("%d calls go without rights, and the host hears %+v", n, still)
		}
		r.SetRights(full)
		after(time.Minute)
		r.judge([]string{topicOne}, "one")
	})
}

func TestSessionMail_FO17_ATopicThatWaitsIsTold(t *testing.T) {
	t.Parallel()
	playsMail(t, "for ten minutes", func(t *testing.T, r *mailRig) {
		r.signedIn(topicOne)
		r.svc.with(func() { r.svc.later[topicTwo] = 30 * time.Second })
		since := time.Now()
		r.wishes(topicTwo, false)
		r.wishes(topicThree, false)
		after(time.Second)
		r.svc.follows(topicOne, topicThree)
		after(10 * time.Minute)
		r.svc.stores("one")
		after(time.Second)
		r.host.got("one")
		waits := r.host.hears(nativeclient.WordTopicsWait, nativeclient.WordTopicsAnswered)
		if len(waits) != 1 || !slices.Equal(waits[0].Topics, []string{topicTwo}) || !waits[0].Since.Equal(since) || waits[0].At.Sub(since) != 2*time.Minute {
			t.Errorf("the host hears %+v, want once after two minutes that the topic waits since %s", waits, since)
		}
		if heard := r.host.hears(nativeclient.WordMailStill); len(heard) != 0 {
			t.Errorf("the host hears %+v, and its mail moves", heard)
		}
		r.svc.with(func() { delete(r.svc.later, topicTwo) })
		after(time.Minute)
		waits = r.host.hears(nativeclient.WordTopicsWait, nativeclient.WordTopicsAnswered)
		if len(waits) != 2 || waits[1].Kind != nativeclient.WordTopicsAnswered || !slices.Equal(waits[1].Topics, []string{topicTwo}) {
			t.Errorf("the host hears %+v, want that the topic has its answer", waits)
		}
		r.judge([]string{topicOne, topicThree, topicTwo}, "one")
	})
}

func TestSessionMail_ARefusedTopicReachesTheHost(t *testing.T) {
	t.Parallel()
	playsMail(t, "and does not go again", func(t *testing.T, r *mailRig) {
		r.signedIn(topicOne)
		r.svc.with(func() { r.svc.refused[topicThree] = "no_such_thing" })
		id := r.wishes(topicThree, false)
		after(time.Second)
		_, news := r.host.stored()
		last := news[len(news)-1]
		if !slices.Equal(last.Answered, []string{id}) || !slices.Equal(last.Refused, []nativeclient.TopicRefusal{{Topic: topicThree, Reason: "no_such_thing", Instead: topicTwo}}) {
			t.Errorf("the host is to store %+v, want the refusal of %s", last, id)
		}
		r.Session.Close()
		lists := len(r.svc.sent(native.SessionCallVerbList))
		r.start()
		after(time.Minute)
		for _, q := range r.svc.sent(native.SessionCallVerbList)[lists:] {
			if len(q.list.Add) != 0 {
				t.Errorf("after the start %+v goes, want no change", q.list)
			}
		}
	})
}

func TestSessionMail_AChangeOutlivesACrash(t *testing.T) {
	t.Parallel()
	playsMail(t, "before its answer", func(t *testing.T, r *mailRig) {
		r.signedIn(topicOne)
		r.svc.treats(func(q mailRequest, _ int) *mailTreatment {
			return &mailTreatment{loseRequest: q.Verb == native.SessionCallVerbList}
		})
		r.wishes(topicTwo, false)
		r.wishes(topicOne, true)
		after(time.Second)
		r.Session.Close()
		r.svc.treats(nil)
		lists := len(r.svc.sent(native.SessionCallVerbList))
		r.start()
		after(time.Minute)
		sent := r.svc.sent(native.SessionCallVerbList)[lists:]
		if len(sent) != 2 || len(sent[0].list.Add)+len(sent[0].list.Remove) != 0 || !slices.Equal(sent[1].list.Add, []string{topicTwo}) || !slices.Equal(sent[1].list.Remove, []string{topicOne}) {
			t.Errorf("after the start %+v goes, want the sign-in alone and then both changes", sent)
		}
		r.judge([]string{topicTwo})
	})
	playsMail(t, "handed on twice", func(t *testing.T, r *mailRig) {
		r.signedIn(topicOne)
		r.wishes(topicTwo, false)
		disk, _ := r.host.stored()
		r.Change(disk.Changes...)
		after(time.Minute)
		_, news := r.host.stored()
		if last := news[len(news)-1]; len(last.Answered) != 1 || last.Answered[0] != disk.Changes[0].ID {
			t.Errorf("the host is to strike %q, want its one change %+v", last.Answered, disk.Changes)
		}
		if n := len(r.svc.sent(native.SessionCallVerbList)); n != 2 {
			t.Errorf("%d lists went out, want the start and one change", n)
		}
		r.judge([]string{topicOne, topicTwo})
	})
}

func TestSessionMail_ACopyThatCannotBeRead(t *testing.T) {
	t.Parallel()
	for _, isLive := range []bool{true, false} {
		playsMail(t, fmt.Sprint("live ", isLive), func(t *testing.T, r *mailRig) {
			r.signedIn(topicOne)
			r.svc.with(func() { r.svc.liveDead = !isLive })
			newer := strings.Replace(body("newer"), `{`, `{"format":3,`, 1)
			r.svc.stores("newer", func(c *native.SessionMailCopy) { c.Body = newer })
			r.svc.stores("broken", func(c *native.SessionMailCopy) { c.Body = "{" })
			r.svc.stores("for another agent", func(c *native.SessionMailCopy) {
				c.OriginSubject = "notifications.legion.agent." + otherSession
			})
			r.svc.stores("aside", func(c *native.SessionMailCopy) {
				c.OriginSubject = "notifications.agent." + mySession
				c.Body = strings.Replace(body("aside"), `{`, `{"payload":"{\"delivery\":{\"mode\":\"btw\"}}",`, 1)
			})
			r.svc.stores("good")
			after(2 * time.Minute)
			got, refused, lines := []string{"for another agent", "good"}, map[uint64]string{1: native.RefuseKindNewerFormat, 2: native.RefuseKindUnreadable, 4: native.RefuseKindHostRefused}, 1
			if !isLive {
				got, lines = []string{"for another agent", "aside", "good"}, 0
				delete(refused, 4)
			}
			r.host.got(append([]string{"unreadable " + messageID(1), "unreadable " + messageID(2)}, got...)...)
			if u := r.host.nth(1).Item.Mail.Unreadable; !u.NewerFormat || u.Format != 3 {
				t.Errorf("the host hears %+v of the first, want a newer format, 3", u)
			}
			if u := r.host.nth(2).Item.Mail.Unreadable; u.NewerFormat {
				t.Errorf("the host hears %+v of the second, want that it is unreadable", u)
			}
			for i := range 2 {
				if u := r.host.nth(i + 1).Item.Mail.Unreadable; u.Mail.MessageID != u.MessageID || u.Mail.OriginSubject != topicOne || u.Mail.FirstAt == 0 {
					t.Errorf("the host hears %+v, want the topic and the time of the copy too", u)
				}
			}
			reasons := map[uint64]string{}
			for _, q := range r.svc.sent(native.SessionCallVerbRefuse) {
				reasons[q.refuse.Seq] = q.refuse.Reason.Kind
			}
			if !maps.Equal(reasons, refused) {
				t.Errorf("the refusals are %v, want %v", reasons, refused)
			}
			if has := slices.DeleteFunc(r.logs.lines("WARN"), func(line string) bool { return !strings.Contains(line, messageID(4)) }); len(has) != lines {
				t.Errorf("the log has %q of the message in a mode that the host does not take, want %d lines", has, lines)
			}
			r.svc.placeIs(5)
		})
	}
}

func TestSessionMail_R15_TheWordsOfARefusal(t *testing.T) {
	t.Parallel()
	for name, run := range map[string]struct {
		answer nativeclient.Answer
		want   native.DeadLetterReason
	}{
		"a message": {nativeclient.Never, native.DeadLetterReason{Kind: native.RefuseKindHostRefused}},
		"an instruction that the host may not run": {
			nativeclient.NeverRun(native.AgentInputRefusal{Case: native.AgentInputRefusalOtherSession}),
			native.DeadLetterReason{Kind: native.AgentInputRefused, Case: native.AgentInputRefusalOtherSession},
		},
	} {
		playsMail(t, name, func(t *testing.T, r *mailRig) {
			r.host.answersWith(func(*mailItem) *nativeclient.Answer { return &run.answer })
			r.signedIn(topicOne)
			r.svc.stores("one")
			after(time.Second)
			refusals := r.svc.sent(native.SessionCallVerbRefuse)
			if len(refusals) != 1 || refusals[0].refuse.Reason != (native.SessionRefuseReason{DeadLetterReason: run.want}) {
				t.Errorf("the refusals are %+v, want one for %+v", refusals, run.want)
			}
			r.svc.placeIs(1)
		})
	}
}

func inMode(mode string) func(*native.SessionMailCopy) {
	return func(c *native.SessionMailCopy) {
		c.OriginSubject = "notifications.agent." + mySession
		c.Body = strings.Replace(c.Body, "{", `{"payload":"{\"delivery\":{\"mode\":\"`+mode+`\"}}",`, 1)
	}
}

func TestSessionMail_NF6_TheHostTakesNoMoreOfAModeWhileAMessageWaits(t *testing.T) {
	t.Parallel()
	for name, run := range map[string]struct {
		others          int
		othersSay       *nativeclient.Answer
		before, onceOff int
	}{
		"it was put off":                        {before: 1},
		"one is put off, so a page brings it":   {others: 1, othersSay: &nativeclient.NotNow, onceOff: 1},
		"sixteen are open, so a page brings it": {others: 16, onceOff: 1},
	} {
		playsMail(t, name, func(t *testing.T, r *mailRig) {
			var isOff atomic.Bool
			present := r.config.Presence
			r.config.Presence = func() native.Presence {
				p := present()
				if isOff.Load() {
					p.Capabilities = nil
				}
				return p
			}
			gets := func(from int) (times, onlyTheRecord int) {
				r.host.mu.Lock()
				defer r.host.mu.Unlock()
				for _, g := range r.host.items[from:] {
					if g.Text != "now" {
						continue
					}
					times++
					if g.Item.RecordOnly {
						onlyTheRecord++
					}
				}
				return times, onlyTheRecord
			}
			never := nativeclient.Never
			r.host.answersWith(func(g *mailItem) *nativeclient.Answer {
				if g.Text != "now" {
					return run.othersSay
				}
				if g.Item.RecordOnly {
					return &never
				}
				return &nativeclient.NotNow
			})
			r.signedIn(topicOne)
			for i := range run.others {
				r.svc.stores(fmt.Sprint("other ", i))
			}
			seq := r.svc.stores("now", inMode("steer"))
			after(3 * time.Second)
			if times, _ := gets(0); times != run.before {
				t.Fatalf("the host gets the message %d times at first, want %d", times, run.before)
			}
			isOff.Store(true)
			after(2 * time.Minute)
			open := len(r.host.texts())
			r.host.answersWith(func(g *mailItem) *nativeclient.Answer {
				if g.Text != "now" {
					return &nativeclient.Handled
				}
				return &never
			})
			for i := range open {
				r.host.nth(i + 1).answer(nativeclient.Handled)
			}
			after(time.Minute)
			times, _ := gets(open)
			if _, onlyTheRecord := gets(0); times != run.onceOff || onlyTheRecord != run.onceOff {
				t.Errorf("the host gets the message %d times once it takes the mode no more, %d times for its record alone, want %d of both", times, onlyTheRecord, run.onceOff)
			}
			refusals := r.svc.sent(native.SessionCallVerbRefuse)
			if len(refusals) != 1 || refusals[0].refuse.Seq != seq || refusals[0].refuse.Reason.Kind != native.RefuseKindHostRefused {
				t.Errorf("the refusals are %+v, want one of message %d, whose mode the host takes no more", refusals, seq)
			}
			r.svc.placeIs(seq)
		})
	}
}

func TestSessionMail_NF6_AModeThatTheHostDoesNotTakeOnAPage(t *testing.T) {
	t.Parallel()
	for name, says := range map[string]nativeclient.Answer{"the host has it in its record": nativeclient.Handled, "the host does not know it": nativeclient.Never} {
		playsMail(t, name, func(t *testing.T, r *mailRig) {
			asked, recordOnly := 0, map[string]bool{}
			r.host.answersWith(func(g *mailItem) *nativeclient.Answer {
				recordOnly[g.Text] = g.Item.RecordOnly
				if g.Text == "now" {
					return &nativeclient.Handled
				}
				asked++
				return &says
			})
			r.hasList(topicOne)
			r.svc.stores("aside", inMode("btw"))
			r.svc.stores("now", inMode("steer"))
			r.start()
			after(time.Minute)
			if asked != 1 {
				t.Errorf("the host is asked %d times, want once: a program before this one can have handled the message", asked)
			}
			if want := map[string]bool{"aside": true, "now": false}; !maps.Equal(recordOnly, want) {
				t.Errorf("the record alone answers %v, want %v", recordOnly, want)
			}
			refusals := r.svc.sent(native.SessionCallVerbRefuse)
			if isHandled := says == nativeclient.Handled; isHandled != (len(refusals) == 0) || !isHandled && refusals[0].refuse.Reason.Kind != native.RefuseKindHostRefused {
				t.Errorf("the refusals are %+v, and the host says %+v", refusals, says)
			}
			r.svc.placeIs(2)
		})
	}
}

func TestSessionMail_NF6_AModeThatTheHostDoesNotTake(t *testing.T) {
	t.Parallel()
	playsMail(t, "beside one that it takes", func(t *testing.T, r *mailRig) {
		r.signedIn(topicOne)
		r.svc.stores("aside", inMode("btw"))
		r.svc.stores("now", inMode("steer"))
		after(time.Second)
		r.host.got("now")
		if refusals := r.svc.sent(native.SessionCallVerbRefuse); len(refusals) != 1 || refusals[0].refuse.Seq != 1 || refusals[0].refuse.Reason.Kind != native.RefuseKindHostRefused {
			t.Errorf("the refusals are %+v, want one of the first message, whose mode the host does not take", refusals)
		}
		r.svc.placeIs(2)
	})
}

func TestSessionMail_ALateSecondAnswerToASave(t *testing.T) {
	t.Parallel()
	playsMail(t, "is none to the next one", func(t *testing.T, r *mailRig) {
		var answers []func(error)
		r.host.keeps = func(n int, stored func(error)) bool {
			answers = append(answers, stored)
			return n <= 2
		}
		r.hasList(topicOne)
		r.start()
		after(time.Second)
		if len(answers) == 0 {
			t.Fatal("the host was asked to store nothing")
		}
		answers[0](errors.New("the disk is full"))
		after(6 * time.Second)
		answers[0](nil)
		after(time.Second)
		if len(answers) != 2 {
			t.Fatalf("the host was asked to store %d times, want twice", len(answers))
		}
		answers[1](errors.New("the disk is full"))
		after(6 * time.Second)
		if len(answers) != 3 {
			t.Errorf("the host was asked to store %d times, want again after the second failure", len(answers))
		}
	})
}
