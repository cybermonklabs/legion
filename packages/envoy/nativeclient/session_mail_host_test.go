package nativeclient_test

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
	"github.com/cybermonklabs/legion/packages/envoy/nativeclient"
)

func (r *mailRig) anotherProgramStores(topics ...string) {
	r.svc.with(func() {
		r.svc.lists++
		l := *r.svc.list
		l.SessionListBase = native.SessionListBase{LogID: r.svc.log, ListSeq: r.svc.lists, Write: fmt.Sprintf("%032x", r.svc.lists)}
		l.Topics = topics
		r.svc.list, r.svc.lastWrite = &l, l.Write
	})
}

func (r *mailRig) carry(want ...uint64) {
	r.t.Helper()
	r.host.mu.Lock()
	defer r.host.mu.Unlock()
	var numbers []uint64
	for _, g := range r.host.items {
		numbers = append(numbers, g.Item.PutOffs)
	}
	if !slices.Equal(numbers, want) {
		r.t.Errorf("the items carry the numbers %d, want %d", numbers, want)
	}
}

func (r *mailRig) putsOff(n int, want uint64) (at time.Time) {
	r.t.Helper()
	if number := r.host.nth(n).answer(nativeclient.NotNow); number != want {
		r.t.Errorf("the host is given the number %d, want %d", number, want)
	}
	return time.Now()
}

func (r *mailRig) comesAgain(n int, off time.Time) {
	r.t.Helper()
	if d := r.host.nth(n).At.Sub(off); d != 5*time.Second {
		r.t.Errorf("%q comes again %s after the host put it off, want 5 seconds", r.host.nth(n).Text, d)
	}
}

func noticesOf(news ...nativeclient.SessionNews) (all []string) {
	for _, n := range news {
		for _, off := range n.TakenOff {
			all = append(all, "off "+off.Topic+" "+off.Reason)
		}
		for _, on := range n.TakenOn {
			all = append(all, "on "+on.Topic+" "+on.Reason)
		}
	}
	return all
}

func until(at time.Time) { after(time.Until(at)) }

func TestSessionMail_FO21_AStopBeforeTheNoticeIsShown(t *testing.T) {
	t.Parallel()
	for name, isStored := range map[string]bool{"the host has not stored it": false, "the host has stored it": true} {
		playsMail(t, name, func(t *testing.T, r *mailRig) {
			r.hasList(topicOne)
			r.anotherProgramStores(topicTwo)
			r.host.keeps = func(n int, _ func(error)) bool { return n == 1 }
			r.start()
			after(time.Second)
			_, news := r.host.stored()
			if len(news) != 1 {
				t.Fatalf("the host is to store %+v, want one write that it has not answered", news)
			}
			if isStored {
				r.host.writes(news[0])
			} else {
				news[0] = nativeclient.SessionNews{}
			}
			for range 2 {
				r.Session.Close()
				r.start()
				after(time.Minute)
			}
			_, later := r.host.stored()
			news = append(news, later[1:]...)
			for _, n := range news {
				if len(n.TakenOff)+len(n.TakenOn) > 0 && (n.List == nil || !slices.Equal(n.List.Topics, []string{topicTwo})) {
					t.Errorf("the notices come with the list %+v, want them in one write with the list that they speak of", n.List)
				}
			}
			if told, want := noticesOf(news...), []string{"off " + topicOne + " changed_elsewhere", "on " + topicTwo + " changed_elsewhere"}; !slices.Equal(told, want) {
				t.Errorf("the host has stored the notices %q over two restarts, want %q once", told, want)
			}
			r.judge([]string{topicTwo})
		})
	}
}

func TestSessionMail_FO28_TheSavedStayIsComparedWithTheAnswer(t *testing.T) {
	t.Parallel()
	for _, stays := range [][2]uint64{{0, 0}, {7, 7}, {0, 7}, {5, 7}, {7, 0}} {
		saved, answered := stays[0], stays[1]
		stops := func(r *mailRig) (requests, saves int) {
			r.hasList(topicOne, topicTwo)
			r.svc.with(func() { r.svc.list.CameBy = saved })
			r.start()
			after(2 * time.Second)
			r.Session.Close()
			disk, news := r.host.stored()
			if disk.List.At.CameBy != saved {
				r.t.Errorf("the host keeps the list with the stay %d, want %d", disk.List.At.CameBy, saved)
			}
			return len(r.svc.sent(native.SessionCallVerbList)), len(news)
		}
		starts := func(r *mailRig, requests int) []mailRequest {
			disk, _ := r.host.stored()
			r.start()
			after(time.Minute)
			all := r.svc.sent(native.SessionCallVerbList)[requests:]
			if len(all) == 0 {
				r.t.Fatal("no list goes in the minute after the start")
			}
			if b, at := all[0].list.Base, disk.List.At; b == nil || b.LogID != at.LogID || b.ListSeq != at.ListSeq || b.Write != at.Write {
				r.t.Errorf("the start names the list %+v, want the saved one, %+v", b, at)
			}
			if disk, _ := r.host.stored(); disk.List.At.CameBy != answered {
				r.t.Errorf("then the host keeps the stay %d, want the answer's, %d", disk.List.At.CameBy, answered)
			}
			return all
		}
		playsMail(t, fmt.Sprintf("saved %d, and the list that stands has %d", saved, answered), func(t *testing.T, r *mailRig) {
			requests, saves := stops(r)
			r.anotherProgramStores(topicOne, topicThree)
			r.svc.with(func() { r.svc.list.CameBy = answered })
			starts(r, requests)
			var want []string
			if saved == answered {
				want = []string{"off " + topicTwo + " changed_elsewhere", "on " + topicThree + " changed_elsewhere"}
			}
			_, news := r.host.stored()
			if told := noticesOf(news[saves:]...); !slices.Equal(told, want) {
				t.Errorf("the host hears %q, want %q", told, want)
			}
			r.judge([]string{topicOne, topicThree})
		})
		playsMail(t, fmt.Sprintf("saved %d, and no list stands in %d", saved, answered), func(t *testing.T, r *mailRig) {
			requests, saves := stops(r)
			want, asked := []string{topicOne, topicTwo}, 0
			if saved != answered {
				want, asked = []string{topicOne, topicThree}, 1
				r.host.follows = slices.Clone(want)
			}
			r.svc.with(func() { r.svc.list = nil })
			r.svc.treats(func(q mailRequest, _ int) *mailTreatment {
				if q.Verb != native.SessionCallVerbList {
					return nil
				}
				return &mailTreatment{answer: func(q mailRequest) []byte {
					result := r.svc.states(q.list, r.config.Rights)
					if result.Status == native.SessionListStatusNoList {
						result.CameBy = answered
					} else {
						r.svc.list.CameBy, result.List.CameBy = answered, answered
					}
					return must(native.EncodeSessionListAnswer(native.SessionCallAnswer[native.SessionListResult]{RequestID: q.id, Result: result}))
				}}
			})
			all := starts(r, requests)
			if whole := all[1].list; !whole.Whole || whole.CameBy != answered || !slices.Equal(whole.Add, want) || r.host.asked != asked {
				t.Errorf("after no_list %+v goes and the host is asked %d times, want the whole list %q with the stay %d and %d times", whole, r.host.asked, want, answered, asked)
			}
			_, news := r.host.stored()
			if told := noticesOf(news[saves:]...); len(told) != 0 {
				t.Errorf("the host hears %q, want nothing", told)
			}
			r.judge(want)
		})
	}
}

func TestSessionMail_HB11_ALossBeginsAtTheLastConfirmedTime(t *testing.T) {
	t.Parallel()
	for name, restarts := range map[string]bool{"of a program that was idle for hours": false, "that the host has stored, after a restart": true} {
		playsMail(t, name, func(t *testing.T, r *mailRig) {
			r.signedIn(topicOne)
			after(3 * time.Minute)
			r.svc.stores("one")
			after(time.Second)
			r.host.got("one")
			saved := r.MailStatus().ListConfirmedAt
			r.host.disk.ListConfirmedAt = saved
			after(6 * time.Hour)
			want := r.MailStatus().ListConfirmedAt
			if sent := r.svc.last(native.HeartbeatVerb).At; !want.Equal(sent) || want.Sub(saved) < 5*time.Hour {
				t.Fatalf("the list was confirmed at %s and then at %s, want the time of the last heartbeat, %s", saved, want, sent)
			}
			r.svc.treats(func(q mailRequest, _ int) *mailTreatment {
				if q.Verb != native.SessionCallVerbList {
					return nil
				}
				return &mailTreatment{answer: func(q mailRequest) []byte {
					result := r.svc.states(q.list, r.config.Rights)
					if result.Status == native.SessionListStatusChanged {
						result.Lacks = &native.SessionListLacks{Projects: []string{"ACME"}}
					}
					return must(native.EncodeSessionListAnswer(native.SessionCallAnswer[native.SessionListResult]{RequestID: q.id, Result: result}))
				}}
			})
			if restarts {
				want = saved
				r.Session.Close()
				r.anotherProgramStores(topicOne, topicTwo)
				after(time.Hour)
				r.start()
				if at := r.MailStatus().ListConfirmedAt; !at.IsZero() {
					t.Errorf("before its first heartbeat the program says %s, want no time: the host keeps the one that it has", at)
				}
			} else {
				r.anotherProgramStores(topicOne, topicTwo)
			}
			after(3*time.Minute + 10*time.Second)
			_, news := r.host.stored()
			var missing []nativeclient.MissingMail
			for _, n := range news {
				missing = append(missing, n.Missing...)
			}
			if len(missing) != 1 || missing[0].Project != "ACME" || !missing[0].Since.Equal(want) || !missing[0].Until.After(want) {
				t.Errorf("the host hears of missing mail %+v, want it once for ACME since %s", missing, want)
			}
			if at, sent := r.MailStatus().ListConfirmedAt, r.svc.last(native.HeartbeatVerb).At; !at.Equal(sent) {
				t.Errorf("then the list is confirmed at %s, want the time of the last heartbeat, %s", at, sent)
			}
			r.judge([]string{topicOne, topicTwo}, "one")
		})
	}
}

func TestSessionMail_R12_AnotherRolesMailGoesOnBesideTwoThatArePutOff(t *testing.T) {
	t.Parallel()
	playsMail(t, "and the fourth waits for both", func(t *testing.T, r *mailRig) {
		r.host.answersWith(nil)
		r.signedIn(topicOne)
		for _, text := range []string{"one", "two", "three"} {
			r.svc.stores(text)
		}
		after(time.Second)
		r.host.got("one", "two", "three")
		r.putsOff(3, 1)
		r.putsOff(2, 2)
		r.host.nth(1).answer(nativeclient.Handled)
		answered := time.Now()
		r.host.answersWith(handlesMail)
		after(time.Second)
		r.svc.stores("four")
		r.svc.roles.store(reviewer, "for the role")
		after(time.Second)
		if got := r.host.host.texts(reviewer); !slices.Equal(got, []string{"for the role"}) {
			t.Errorf("the role got %q while two of the session's messages are put off", got)
		}
		r.svc.placeIs(1)
		until(answered.Add(5*time.Second - time.Millisecond))
		r.host.got("one", "two", "three")
		after(time.Second)
		r.host.got("one", "two", "three", "two", "three", "four")
		after(time.Minute)
		r.judge([]string{topicOne}, "one", "two", "three", "two", "three", "four")
	}, reviewer)
}

func TestSessionMail_R12_TheSessionsMailGoesOnBesideARoleThatIsFull(t *testing.T) {
	t.Parallel()
	playsMail(t, "sixteen of the role's messages are open", func(t *testing.T, r *mailRig) {
		r.host.host.answers = nil
		for n := range 20 {
			r.svc.roles.store(reviewer, fmt.Sprint("role ", n+1))
		}
		r.signedIn(topicOne)
		after(time.Minute)
		if n := len(r.host.host.texts(reviewer)); n != 16 {
			t.Fatalf("the role has %d messages open, want 16", n)
		}
		var want []string
		for n := range 20 {
			want = append(want, fmt.Sprint("own ", n+1))
			r.svc.stores(want[n])
			after(20 * time.Second)
		}
		r.host.got(want...)
		r.svc.placeIs(20)
		if n := len(r.host.host.texts(reviewer)); n != 16 {
			t.Errorf("the role got %d messages, want the 16 of before", n)
		}
	}, reviewer)
}

func TestSessionMail_R17_TheFirstIsPutOffJustBeforeTheThirdStartsAgain(t *testing.T) {
	t.Parallel()
	playsMail(t, "and the library does not know it yet", func(t *testing.T, r *mailRig) {
		r.host.answersWith(nil)
		r.signedIn(topicOne)
		for _, text := range []string{"one", "two", "three"} {
			r.svc.stores(text)
		}
		after(time.Second)
		r.host.got("one", "two", "three")
		again := r.putsOff(3, 1).Add(5 * time.Second)
		after(3 * time.Second)
		release, isHeld := make(chan struct{}), true
		r.host.blocks = func() {
			if isHeld {
				isHeld = false
				<-release
			}
		}
		r.wishes(topicTwo, false)
		until(again.Add(100 * time.Millisecond))
		if isHeld {
			t.Fatal("the host is asked to store nothing")
		}
		r.host.got("one", "two", "three")
		second, first := r.putsOff(2, 2), r.putsOff(1, 3)
		close(release)
		after(100 * time.Millisecond)
		r.host.got("one", "two", "three", "three")
		r.carry(0, 0, 0, 1)
		third := r.putsOff(4, 4)
		r.host.answersWith(handlesMail)
		after(6 * time.Second)
		r.host.got("one", "two", "three", "three", "one", "two", "three")
		r.carry(0, 0, 0, 1, 4, 4, 4)
		r.comesAgain(5, first)
		r.comesAgain(6, second)
		r.comesAgain(7, third)
		after(time.Minute)
		r.judge([]string{topicOne, topicTwo}, "one", "two", "three", "three", "one", "two", "three")
	})
}

func TestSessionMail_R19_BothAnswersComeFromInsideTheCall(t *testing.T) {
	t.Parallel()
	playsMail(t, "that hands over the 16th", func(t *testing.T, r *mailRig) {
		r.hasList(topicOne)
		var texts []string
		for i := range 17 {
			texts = append(texts, fmt.Sprint("m", i+1))
			r.svc.stores(texts[i])
		}
		answered := false
		r.host.answersWith(func(g *mailItem) *nativeclient.Answer {
			switch {
			case answered:
				return &nativeclient.Handled
			case g.Text == "m16":
				answered = true
				r.host.nth(1).answer(nativeclient.Handled)
				time.Sleep(10 * time.Millisecond)
				for n := 16; n > 1; n-- {
					r.putsOff(n, uint64(17-n))
				}
			}
			return nil
		})
		r.start()
		after(2 * time.Second)
		r.host.got(texts[:16]...)
		put := r.host.nth(16).At.Add(10 * time.Millisecond)
		until(put.Add(5*time.Second - time.Millisecond))
		r.host.got(texts[:16]...)
		after(time.Second)
		all := append(slices.Clone(texts[:16]), texts[1:]...)
		r.host.got(all...)
		r.carry(append(make([]uint64, 16), slices.Repeat([]uint64{15}, 16)...)...)
		after(time.Minute)
		r.judge([]string{topicOne}, all...)
	})
}

func TestSessionMail_R20_TheThirdStartsBeforeTheSecondIsPutOff(t *testing.T) {
	t.Parallel()
	playsMail(t, "and its number says so", func(t *testing.T, r *mailRig) {
		r.host.answersWith(nil)
		r.signedIn(topicOne)
		r.svc.stores("one")
		r.svc.stores("two")
		after(time.Second)
		r.svc.stores("three")
		after(lag + 10*time.Millisecond)
		r.host.got("one", "two", "three")
		r.carry(0, 0, 0)
		second := r.putsOff(2, 1)
		after(10 * time.Millisecond)
		third := r.putsOff(3, 2)
		after(6 * time.Second)
		r.host.got("one", "two", "three", "two", "three")
		r.carry(0, 0, 0, 2, 2)
		r.comesAgain(4, second)
		r.comesAgain(5, third)
		for _, n := range []int{1, 4, 5} {
			r.host.nth(n).answer(nativeclient.Handled)
		}
		after(time.Minute)
		r.judge([]string{topicOne}, "one", "two", "three", "two", "three")
	})
}

func TestSessionMail_H1_OneCallNeverEnds(t *testing.T) {
	t.Parallel()
	playsMail(t, "and one line says so", func(t *testing.T, r *mailRig) {
		r.host.answersWith(nil)
		r.signedIn(topicOne)
		texts := []string{"m1"}
		r.svc.stores("m1")
		after(30 * time.Second)
		for i := 2; i <= 16; i++ {
			texts = append(texts, fmt.Sprint("m", i))
			r.svc.stores(texts[i-1])
		}
		after(time.Second)
		r.host.got(texts...)
		oldest := r.host.nth(1).At
		lines := func() []string {
			return slices.DeleteFunc(r.logs.lines("INFO"), func(line string) bool { return !strings.Contains(line, "the host has had an item") })
		}
		until(oldest.Add(2*time.Minute - time.Millisecond))
		if early := lines(); len(early) != 0 {
			t.Errorf("the log says %q before the call was open for two minutes", early)
		}
		after(time.Second)
		r.svc.roles.store(reviewer, "for the role")
		r.svc.stores("m17")
		after(10 * time.Minute)
		if all := lines(); len(all) != 1 || !strings.Contains(all[0], oldest.Format("15:04:05.0")) {
			t.Errorf("the log says %q, want one line since %s", all, oldest)
		}
		r.host.got(texts...)
		if got := r.host.host.texts(reviewer); !slices.Equal(got, []string{"for the role"}) {
			t.Errorf("the role got %q beside the open call", got)
		}
	}, reviewer)
}

func TestSessionMail_H1_ACallThatAnswersAndDoesNotReturn(t *testing.T) {
	t.Parallel()
	playsMail(t, "and one line says so", func(t *testing.T, r *mailRig) {
		goesOn := make(chan struct{})
		r.host.answersWith(func(g *mailItem) *nativeclient.Answer {
			g.answer(nativeclient.Handled)
			if g.Text == "one" {
				<-goesOn
			}
			return nil
		})
		r.signedIn(topicOne)
		r.svc.stores("one")
		after(time.Second)
		lines := func() []string {
			return slices.DeleteFunc(r.logs.lines("ERROR"), func(line string) bool {
				return !strings.Contains(line, "the host does not return") || !strings.Contains(line, `"method":"Give"`)
			})
		}
		since := r.host.nth(1).At
		r.svc.stores("two")
		until(since.Add(2*time.Minute - time.Millisecond))
		if early := lines(); len(early) != 0 {
			t.Errorf("the log says %q before the call ran for two minutes", early)
		}
		after(10 * time.Minute)
		if all := lines(); len(all) != 1 || !strings.Contains(all[0], since.Format("15:04:05.0")) {
			t.Errorf("the log says %q, want one line since %s", all, since)
		}
		r.host.got("one")
		close(goesOn)
		after(time.Second)
		r.host.got("one", "two")
		r.svc.placeIs(2)
	})
}

func TestSessionMail_HB8_AnItemThatTheHostNeverGotIsNotOpen(t *testing.T) {
	t.Parallel()
	playsMail(t, "new rights come just before it", func(t *testing.T, r *mailRig) {
		r.signedIn(topicOne)
		r.host.blocks = func() { time.Sleep(2 * time.Second) }
		r.wishes(topicTwo, false)
		after(200 * time.Millisecond)
		r.svc.stores("one")
		after(200 * time.Millisecond)
		r.svc.with(func() { r.svc.parcels[0].hidden = true })
		r.SetRights(rights("narrow"))
		after(30 * time.Minute)
		r.host.got()
		if since := r.mailbox().OldestOpenSince; !since.IsZero() {
			t.Errorf("an item is open since %s, and the host got none", since)
		}
		if strings.Contains(r.logs.String(), "the host has had an item") {
			t.Errorf("the log says that the host has an item, and it got none: %s", r.logs)
		}
	})
	playsMail(t, "and it comes again", func(t *testing.T, r *mailRig) {
		r.host.answersWith(nil)
		r.signedIn(topicOne)
		r.host.blocks = func() { time.Sleep(2 * time.Second) }
		r.wishes(topicTwo, false)
		after(200 * time.Millisecond)
		r.svc.stores("one")
		after(200 * time.Millisecond)
		r.SetRights(rights("other"))
		after(time.Minute)
		r.host.got("one")
		if since := r.mailbox().OldestOpenSince; !since.Equal(r.host.nth(1).At) {
			t.Errorf("the oldest open item is from %s, want %s", since, r.host.nth(1).At)
		}
	})
}

func TestSessionMail_FO14_TheHostHearsTheNewestAnswerOnATopic(t *testing.T) {
	t.Parallel()
	again := []nativeclient.TopicRefusal{{Topic: topicThree, Reason: "private_project", Instead: topicTwo}}
	for name, run := range map[string]struct {
		reason string
		want   []nativeclient.TopicRefusal
	}{
		"it is refused for another reason": {"private_project", again},
		"it is taken":                      {"", nil},
	} {
		playsMail(t, "one save answers a refused follow and the next one, and "+name, func(t *testing.T, r *mailRig) {
			r.signedIn(topicOne)
			r.host.saves = func(int) (time.Duration, error) { return 8 * time.Second, nil }
			r.svc.with(func() { r.svc.refused[topicThree] = "list_too_large" })
			r.wishes(topicTwo, false)
			after(time.Second)
			first := r.wishes(topicThree, false)
			after(time.Second)
			r.svc.with(func() { r.svc.refused[topicThree] = run.reason })
			second := r.wishes(topicThree, false)
			after(time.Minute)
			_, news := r.host.stored()
			last := news[len(news)-1]
			if !slices.Equal(last.Answered, []string{first, second}) || !slices.Equal(last.Refused, run.want) {
				t.Errorf("the save answers %q and refuses %+v, want %q and %+v", last.Answered, last.Refused, []string{first, second}, run.want)
			}
		})
	}
}

func TestSessionMail_H2_TheHostTakesNothingForLong(t *testing.T) {
	t.Parallel()
	for name, prepare := range map[string]func(r *mailRig, isOver *atomic.Bool){
		"it says not now": func(r *mailRig, isOver *atomic.Bool) {
			r.host.answersWith(func(*mailItem) *nativeclient.Answer {
				if isOver.Load() {
					return &nativeclient.Handled
				}
				return &nativeclient.NotNow
			})
		},
		"its call fails": func(r *mailRig, isOver *atomic.Bool) {
			r.host.fails = func(*mailItem) error {
				if isOver.Load() {
					return nil
				}
				return errors.New("the agent's program does not answer")
			}
		},
	} {
		playsMail(t, name, func(t *testing.T, r *mailRig) {
			var isOver atomic.Bool
			prepare(r, &isOver)
			r.signedIn(topicOne)
			before := strings.Count(r.logs.String(), "\n")
			r.svc.stores("one")
			after(time.Second)
			since := r.host.nth(1).At
			until(since.Add(time.Hour - time.Millisecond))
			r.host.got(slices.Repeat([]string{"one"}, 720)...)
			for n := 2; n <= 720; n++ {
				if d := r.host.nth(n).At.Sub(r.host.nth(n - 1).At); d != 5*time.Second {
					t.Fatalf("the message comes again after %s, want 5 seconds", d)
				}
			}
			r.isStill(since, since.Add(2*time.Minute+time.Second), "the host")
			if n := strings.Count(r.logs.String(), "\n") - before; n != 1 {
				t.Errorf("the log has %d lines of the hour, want one", n)
			}
			r.svc.placeIs(0)
			over := time.Now()
			isOver.Store(true)
			after(10 * time.Second)
			r.hasMoved(over)
			r.svc.placeIs(1)
		})
	}
}

func TestSessionMail_A4_EachCallStatesTheNewRights(t *testing.T) {
	t.Parallel()
	signed := func(approveOnly bool) nativeclient.Rights {
		_, answer := signIn(t, "", 7)
		answer.ApproveOnly = approveOnly
		stated, err := nativeclient.NewRights(mySession, answer)
		if err != nil {
			t.Fatal(err)
		}
		return stated
	}
	for name, run := range map[string]struct {
		old, new     nativeclient.Rights
		otherContext bool
	}{
		"which are of another context":       {rights("full"), rights("other"), true},
		"which differ in approve_only alone": {signed(false), signed(true), false},
	} {
		playsMail(t, name, func(t *testing.T, r *mailRig) {
			if other := run.old.Context != run.new.Context; other != run.otherContext || run.old.Authority == run.new.Authority {
				t.Fatalf("the rights go from %+v to %+v, want another authority and another context %t", run.old, run.new, run.otherContext)
			}
			r.config.Rights = run.old
			r.host.answersWith(func(g *mailItem) *nativeclient.Answer {
				if g.Text == "two" {
					return &nativeclient.Never
				}
				return &nativeclient.Handled
			})
			r.signedIn(topicOne)
			before := len(r.svc.state().requests)
			r.SetRights(run.new)
			after(time.Second)
			r.svc.stores("one")
			r.svc.stores("two")
			r.wishes(topicTwo, false)
			after(time.Minute)
			stated := map[string][]string{}
			for _, q := range r.svc.state().requests[before:] {
				stated[q.Verb] = append(stated[q.Verb], q.Authority)
			}
			delete(stated, native.HeartbeatVerb)
			if verbs := slices.Sorted(maps.Keys(stated)); !slices.Equal(verbs, []string{
				native.SessionCallVerbList, native.SessionCallVerbMail, native.SessionCallVerbReceipt, native.SessionCallVerbRefuse,
			}) {
				t.Errorf("after the change the calls %q go out, want each of the four", verbs)
			}
			for verb, all := range stated {
				if slices.ContainsFunc(all, func(authority string) bool { return authority != run.new.Authority }) {
					t.Errorf("the calls of %s state the rights %q, want %q", verb, all, run.new.Authority)
				}
			}
			r.judge([]string{topicOne, topicTwo}, "one", "two")
		})
	}
	t.Run("the service of the tests fails a call that states the old ones", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			present := rights("other")
			for authority, want := range map[string]int{"other": 0, "full": 1} {
				judge := &tenureJudge{TB: t}
				c, err := newReadService(judge, newService(judge)).dial(t.Context(), present, nativeclient.Events{})
				if err != nil {
					t.Fatal(err)
				}
				subject, err := native.SessionServiceSubject(native.SessionCallVerbMail, mySession, present.Context)
				if err != nil {
					t.Fatal(err)
				}
				id := fmt.Sprintf("%032x", 1)
				body := must(native.EncodeSessionMailRequest(native.SessionMailRequest{RequestID: id}))
				if _, err := c.Send(subject, nats.Header{native.RoleAuthorityHeader: {authority}}, body, id); err != nil {
					t.Fatal(err)
				}
				if judge.failures != want {
					t.Errorf("a call with the rights %q under %q fails the test %d times, want %d", authority, present.Authority, judge.failures, want)
				}
			}
			after(time.Second)
		})
	})
}
