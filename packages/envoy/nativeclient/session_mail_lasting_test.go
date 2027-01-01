package nativeclient_test

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
	"github.com/cybermonklabs/legion/packages/envoy/nativeclient"
)

const (
	lastingTime  = 10 * time.Minute
	growingCalls = 35
	lastingBeats = 65
	eachSecond   = int(lastingTime/time.Second) + 1
	eachThree    = int(lastingTime/(3*time.Second)) + 1
	eachFive     = int(lastingTime/(5*time.Second)) + 5
)

var lastingWords = []nativeclient.WordKind{
	nativeclient.WordStill, nativeclient.WordMoves, nativeclient.WordHeartbeatRefused, nativeclient.WordLastHandled, nativeclient.WordMailStill,
	nativeclient.WordMailMoves, nativeclient.WordTopicsWait, nativeclient.WordTopicsAnswered, nativeclient.WordCallRefused, nativeclient.WordRightsWanted,
}

type lastingFault struct {
	name                string
	calls, asks, tokens int
	begins              func(r *mailRig) (ends func())
}

func elsewhere(q mailRequest) []byte { return names(q, "m2") }

func names(q mailRequest, mailbox string) []byte {
	r := &native.SessionCallRefusal{Code: native.SessionCallRefusalOtherMailbox, MailboxID: mailbox}
	switch q.Verb {
	case native.SessionCallVerbMail:
		return must(native.EncodeSessionMailAnswer(native.SessionCallAnswer[native.SessionMailPage]{RequestID: q.id, Refusal: r}))
	case native.SessionCallVerbReceipt:
		return must(native.EncodeSessionReceiptAnswer(native.SessionCallAnswer[native.SessionPlaces]{RequestID: q.id, Refusal: r}))
	}
	return must(native.EncodeSessionRefuseAnswer(native.SessionCallAnswer[native.SessionRefuseResult]{RequestID: q.id, Refusal: r}))
}

func hearsItsOwn(q mailRequest) []byte {
	return names(q, cmp.Or(q.receipt.MailboxID, q.refuse.MailboxID, q.mail.MailboxID))
}

func namesAMailbox(q mailRequest) bool {
	return q.Verb == native.SessionCallVerbReceipt || q.Verb == native.SessionCallVerbRefuse || q.Verb == native.SessionCallVerbMail && q.mail.MailboxID != ""
}

type lastingSituation struct {
	comes func(r *mailRig)
	asks  bool
}

func faultsOfCalls() (all []lastingFault) {
	holds := func(name string, most int, how func(r *mailRig, q mailRequest) *mailTreatment) {
		all = append(all, lastingFault{name, most, growingCalls, 1, func(r *mailRig) func() {
			r.svc.treats(func(q mailRequest, _ int) *mailTreatment { return how(r, q) })
			return nil
		}})
	}
	for what, fault := range map[string]struct {
		most int
		how  mailTreatment
	}{
		"has no answer":             {growingCalls, mailTreatment{loseAnswer: true}},
		"never arrives":             {growingCalls, mailTreatment{loseRequest: true}},
		"can't be read":             {growingCalls, mailTreatment{answer: unreadable}},
		"is called wrong":           {growingCalls, mailTreatment{answer: malformed}},
		"is answered after 61 s":    {growingCalls, mailTreatment{answerDelay: 61 * time.Second}},
		"is told to wait 3 seconds": {eachThree, mailTreatment{answer: tryAgain(3 * time.Second)}},
		"is told to wait 1 ms":      {eachSecond, mailTreatment{answer: tryAgain(time.Millisecond)}},
	} {
		holds("each call "+what, fault.most, func(*mailRig, mailRequest) *mailTreatment { return &fault.how })
		for _, verb := range []string{native.HeartbeatVerb, native.SessionCallVerbList, native.SessionCallVerbMail, native.SessionCallVerbReceipt, native.SessionCallVerbRefuse} {
			holds("each "+verb+" "+what, fault.most, func(_ *mailRig, q mailRequest) *mailTreatment {
				if q.Verb != verb {
					return nil
				}
				return &fault.how
			})
		}
	}
	holds("another mailbox is the present one for each call that names one", 2*growingCalls, func(_ *mailRig, q mailRequest) *mailTreatment {
		if !namesAMailbox(q) {
			return nil
		}
		return &mailTreatment{answer: elsewhere}
	})
	holds("each call that names a mailbox hears that this one is another", 2*growingCalls, func(_ *mailRig, q mailRequest) *mailTreatment {
		if !namesAMailbox(q) {
			return nil
		}
		return &mailTreatment{answer: hearsItsOwn}
	})
	holds("no list is there for mail", growingCalls, func(_ *mailRig, q mailRequest) *mailTreatment {
		if q.Verb != native.SessionCallVerbMail {
			return nil
		}
		return &mailTreatment{answer: refuses(native.SessionCallRefusalNoList, 0)}
	})
	holds("the list is lost before each list", growingCalls, func(r *mailRig, q mailRequest) *mailTreatment {
		if q.Verb == native.SessionCallVerbList {
			r.svc.lists++
			r.svc.list, r.svc.lastWrite = nil, fmt.Sprintf("%032x", r.svc.lists)
		}
		return nil
	})
	for brings, renews := range map[string]func(own *nativeclient.Rights){
		"a connection": func(own *nativeclient.Rights) { own.Authority += "+" },
		"other rights": func(own *nativeclient.Rights) {
			own.Authority += "+"
			own.Context = fmt.Sprintf("a%063x", len(own.Authority))
		},
	} {
		all = append(all, lastingFault{"each list has other rights than the one before, and each token brings " + brings, growingCalls, growingCalls, growingCalls, func(r *mailRig) func() {
			r.host.renews = func() { r.signsInWith(renews) }
			r.svc.treats(r.svc.hasOtherRightsBeforeEachList)
			return nil
		}})
	}
	holds("another program stores a list before each list", growingCalls, func(r *mailRig, q mailRequest) *mailTreatment {
		if q.Verb == native.SessionCallVerbList {
			r.svc.storesAnother(r.svc.under)
		}
		return nil
	})
	return all
}

func faultsOfTheHost() []lastingFault {
	answers := func(a *nativeclient.Answer) func(r *mailRig) func() {
		return func(r *mailRig) func() {
			r.host.answersWith(func(*mailItem) *nativeclient.Answer { return a })
			return nil
		}
	}
	return []lastingFault{
		{"the host never answers a save", growingCalls, growingCalls, 1, func(r *mailRig) func() {
			var open []func(error)
			r.host.keeps = func(_ int, stored func(error)) bool {
				open = append(open, stored)
				return true
			}
			return func() {
				for _, stored := range open {
					stored(nil)
				}
			}
		}},
		{"the host can't store", growingCalls, eachFive, 1, func(r *mailRig) func() {
			r.host.saves = func(int) (time.Duration, error) { return 0, errors.New("the disk is full") }
			return nil
		}},
		{"a save never returns", growingCalls, growingCalls, 1, func(r *mailRig) func() {
			goesOn := make(chan struct{})
			r.host.blocks = func() { <-goesOn }
			return func() { close(goesOn) }
		}},
		{"a give never returns", growingCalls, growingCalls, 1, func(r *mailRig) func() {
			goesOn := make(chan struct{})
			r.host.answersWith(func(g *mailItem) *nativeclient.Answer { <-goesOn; return refusesTheSecond(g) })
			return func() { close(goesOn) }
		}},
		{"the host fails at each item", growingCalls, eachFive, 1, func(r *mailRig) func() {
			r.host.fails = func(*mailItem) error { return errors.New("no room") }
			return nil
		}},
		{"the host never answers an item", growingCalls, growingCalls, 1, func(r *mailRig) func() {
			r.host.answersWith(nil)
			return func() {
				for i := range r.host.texts() {
					g := r.host.nth(i + 1)
					g.answer(*refusesTheSecond(g))
				}
			}
		}},
		{"the host puts each item off", growingCalls, eachFive, 1, answers(&nativeclient.NotNow)},
	}
}

func faultsOfTheConnection() []lastingFault {
	all := []lastingFault{{"no connection comes", 0, growingCalls, 1, func(r *mailRig) func() {
		r.svc.roles.lose(errors.New("the network is away"))
		return nil
	}}}
	for _, stands := range []time.Duration{time.Millisecond, time.Second, 11 * time.Second, 50 * time.Second} {
		all = append(all, lastingFault{fmt.Sprintf("each connection breaks after %s", stands), lastingBeats, growingCalls, 1, func(r *mailRig) func() {
			r.stands.Store(int64(stands))
			time.AfterFunc(stands, r.breaks)
			return nil
		}})
	}
	return all
}

func (r *mailRig) breaksWhereItStandsTooLong() {
	dial := r.config.Dial
	r.config.Dial = func(ctx context.Context, rights nativeclient.Rights, events nativeclient.Events) (nativeclient.Connection, error) {
		c, err := dial(ctx, rights, events)
		if stands := time.Duration(r.stands.Load()); err == nil && stands > 0 {
			time.AfterFunc(stands, r.breaks)
		}
		return c, err
	}
}

func (s *readService) hasOtherRightsBeforeEachList(q mailRequest, n int) *mailTreatment {
	if q.Verb == native.SessionCallVerbList {
		s.storesAnother(fmt.Sprintf("%064x", n))
	}
	return nil
}

func (s *readService) storesAnother(under string) {
	s.lists++
	l := native.SessionList{
		SessionListBase: native.SessionListBase{LogID: s.log, ListSeq: s.lists, Write: fmt.Sprintf("%032x", s.lists)},
		ListID:          fmt.Sprint("sign-in-", s.lists), Topics: []string{topicOne}, TakenOff: map[string][]string{},
	}
	s.list, s.lastWrite, s.under = &l, l.Write, under
}

func (r *mailRig) signsInWith(renews func(own *nativeclient.Rights)) {
	time.AfterFunc(time.Second, func() {
		r.mu.Lock()
		own := &r.config.Rights
		renews(own)
		rights := *own
		r.mu.Unlock()
		r.SetRights(rights)
	})
}

func (r *mailRig) sharesItsList() {
	r.t.Helper()
	r.signedIn(topicOne)
	r.svc.with(func() { r.svc.storesAnother(rights("other").Context) })
	after(2 * time.Minute)
	if r.svc.state().list.ListSeq == 103 || len(r.host.hears(nativeclient.WordRightsWanted)) != 1 {
		r.t.Fatalf("the list is %+v after the other program's, want the own one under fresh rights", r.svc.state().list)
	}
	r.svc.with(func() { r.svc.storesAnother(rights("other").Context) })
	after(2 * time.Minute)
}

func (r *mailRig) wordsHeard() map[nativeclient.WordKind]int {
	heard := map[nativeclient.WordKind]int{}
	for _, kind := range lastingWords {
		heard[kind] = len(r.host.hears(kind))
	}
	return heard
}

func TestSessionMail_AFaultThatLasts(t *testing.T) {
	t.Parallel()
	for _, faults := range [][]lastingFault{faultsOfCalls(), faultsOfTheHost(), faultsOfTheConnection()} {
		for _, fault := range faults {
			for when, meets := range map[string]lastingSituation{
				"from the start":                     {asks: true},
				"in a session that is signed in":     {comes: func(r *mailRig) { r.signedIn(topicOne) }, asks: true},
				"beside a program with other rights": {comes: (*mailRig).sharesItsList},
			} {
				playsMail(t, fault.name+", "+when, func(t *testing.T, r *mailRig) { r.countsWhile(fault, meets) })
			}
		}
	}
}

func refusesTheSecond(g *mailItem) *nativeclient.Answer {
	if g.Text == "m1" {
		return &nativeclient.Never
	}
	return &nativeclient.Handled
}

func (r *mailRig) hasAllAfter(ends func()) {
	r.t.Helper()
	r.stands.Store(0)
	r.svc.treats(nil)
	r.svc.roles.with(func() { r.svc.roles.refuse = nil })
	r.host.answersWith(refusesTheSecond)
	r.host.mu.Lock()
	r.host.keeps, r.host.saves, r.host.fails = nil, nil, nil
	r.host.mu.Unlock()
	if ends != nil {
		ends()
	}
	after(lastingTime)
	r.svc.stores("last")
	after(2 * time.Minute)
	r.svc.placeIs(r.svc.state().seq)
	got := r.host.texts()
	for _, text := range []string{"m0", "m1", "m2", "m3", "m4", "last"} {
		if !slices.Contains(got, text) {
			r.t.Errorf("the host has never got %q, and the fault is over since %s", text, lastingTime)
		}
	}
	if still, moves := len(r.host.hears(nativeclient.WordMailStill)), len(r.host.hears(nativeclient.WordMailMoves)); still != moves {
		r.t.Errorf("the host hears %d times that the mail stands still and %d times that it moves again", still, moves)
	}
}

func (r *mailRig) countsWhile(fault lastingFault, meets lastingSituation) {
	r.t.Helper()
	r.breaksWhereItStandsTooLong()
	r.host.answersWith(refusesTheSecond)
	if meets.comes != nil {
		meets.comes(r)
	} else {
		r.hasList(topicOne)
	}
	_, news := r.host.stored()
	saves, heard, begun := len(news), r.wordsHeard(), time.Now()
	ends := fault.begins(r)
	if meets.comes == nil {
		r.start()
	}
	for i := range 5 {
		r.svc.stores(fmt.Sprint("m", i))
		if meets.asks {
			r.wishes(topicTwo, i%2 == 1)
		}
		after(lastingTime / 5)
	}
	calls := map[string]int{}
	for _, q := range r.svc.state().requests {
		if !q.At.Before(begun) {
			calls[q.Verb]++
		}
	}
	for verb, n := range calls {
		most := fault.calls
		if verb == native.HeartbeatVerb {
			most = max(most, lastingBeats)
		}
		if n > most {
			r.t.Errorf("%d calls of %s go in %s, want %d at most", n, verb, lastingTime, most)
		}
	}
	for kind, n := range r.wordsHeard() {
		most := 1
		switch kind {
		case nativeclient.WordCallRefused:
			most = 4
		case nativeclient.WordRightsWanted:
			most = fault.tokens
		}
		if n -= heard[kind]; n > most {
			r.t.Errorf("the host hears %q %d times in %s, want %d at most", kind, n, lastingTime, most)
		}
	}
	_, news = r.host.stored()
	if saves, items := len(news)-saves, len(r.host.texts()); saves > fault.asks || items > fault.asks {
		r.t.Errorf("the host is asked to store %d times and gets %d items in %s, want %d at most of each", saves, items, lastingTime, fault.asks)
	}
	r.hasAllAfter(ends)
}

func TestSessionMail_LV12_TwoCopiesOfTheServiceDiffer(t *testing.T) {
	t.Parallel()
	for name, answer := range map[string]nativeclient.Answer{"each receipt": nativeclient.Handled, "each refusal": nativeclient.Never} {
		playsMail(t, name+" hears of another mailbox", func(t *testing.T, r *mailRig) {
			r.host.answersWith(func(*mailItem) *nativeclient.Answer { return &answer })
			r.signedIn(topicOne)
			r.svc.treats(func(q mailRequest, _ int) *mailTreatment {
				if !namesAMailbox(q) {
					return nil
				}
				return &mailTreatment{answer: elsewhere}
			})
			for i, text := range []string{"one", "two"} {
				stored := time.Now()
				r.svc.stores(text)
				after(150 * time.Second)
				if took := r.host.nth(i + 1).At.Sub(stored); took > time.Second {
					t.Errorf("%q reaches the host after %s, want it live or with the next page", text, took)
				}
			}
			if still := r.host.hears(nativeclient.WordMailStill); len(still) != 0 {
				t.Errorf("the host hears %+v, and its mail comes", still)
			}
			r.svc.treats(nil)
			after(2 * time.Minute)
			r.host.got("one", "two")
			r.svc.placeIs(2)
		})
	}
}

func TestSessionMail_FO24_NoTokenCutsAPauseShort(t *testing.T) {
	t.Parallel()
	for name, context := range map[string]string{"the same rights": "", "other rights": fmt.Sprintf("a%063x", 1)} {
		playsMail(t, "the fourth token brings a connection with "+name, func(t *testing.T, r *mailRig) {
			tokens := 0
			r.host.renews = func() {
				r.signsInWith(func(own *nativeclient.Rights) {
					own.Authority += "+"
					if tokens++; tokens == 4 && context != "" {
						own.Context = context
					}
				})
			}
			r.signedIn(topicOne)
			before := len(r.svc.sent(native.SessionCallVerbList))
			r.svc.treats(r.svc.hasOtherRightsBeforeEachList)
			r.svc.with(func() { r.svc.storesAnother(rights("other").Context) })
			after(4 * time.Minute)
			lists := r.svc.sent(native.SessionCallVerbList)[before:]
			if len(lists) < 5 {
				t.Fatalf("%d lists go, want five", len(lists))
			}
			for i, pause := range []time.Duration{time.Second, 5 * time.Second, 10 * time.Second, 20 * time.Second} {
				if waited := lists[i+1].At.Sub(lists[i].At); waited < pause || waited > pause+pause/4+2*lag || lists[i+1].Conn != lists[i].Conn+1 {
					t.Errorf("list %d goes %s after the one before, on connection %d after %d, want it after %s on the next connection", i+2, waited, lists[i+1].Conn, lists[i].Conn, pause)
				}
			}
		})
	}
}
