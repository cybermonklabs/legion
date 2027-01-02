import sys


def edit(p, *pairs):
    s = open(p).read()
    for a, b in pairs:
        if s.count(a) != 1:
            sys.exit(f"{p}: {s.count(a)} times: {a}")
        s = s.replace(a, b)
    open(p, "w").write(s)


F = "cmd/envoy-follow/follow/"
edit(
    F + "topics.go",
    (
        '''func (l *topicList) isReadyFor(mail native.SessionMailCopy) bool {
	isOfNewerList := mail.LogID == l.at.LogID && mail.ListSeq > l.at.ListSeq
	return l.isKnown && !l.owesGap && !isOfNewerList && !slices.ContainsFunc(l.followed, l.isOfAnotherCopy)
}
''',
        '''func (l *topicList) holds(mail native.SessionMailCopy) (why string) {
	switch {
	case !l.isKnown:
		return "Envoy has not said yet which topics this program follows"
	case slices.ContainsFunc(l.followed, l.isOfAnotherCopy):
		others := slices.DeleteFunc(slices.Clone(l.followed), func(topic string) bool { return !l.isOfAnotherCopy(topic) })
		return "the list of topics still holds " + strings.Join(others, ", ") + ", which this command does not follow"
	case mail.LogID == l.at.LogID && mail.ListSeq > l.at.ListSeq:
		return "Envoy has a newer list of topics than the one that this command knows"
	case l.owesGap:
		return "the program gets a gap first"
	}
	return ""
}
''',
    ),
    (
        '''func (l *topicList) hasItsGap() { l.isJudged, l.owesGap = true, false }
''',
        '''func (l *topicList) owes(gap bool) { l.isJudged, l.owesGap = true, gap }
''',
    ),
    (
        '''	l.isKnown, l.isWhole = true, true
	l.hasItsGap()
''',
        '''	l.isKnown, l.isWhole = true, true
	l.owes(false)
''',
    ),
    (
        '''	if hasBegun || n.Gap != nil {
		l.hasItsGap()
	}
''',
        '''	if hasBegun || n.Gap != nil {
		l.owes(true)
	}
''',
    ),
)
edit(
    F + "host.go",
    (
        '''	mu     sync.Mutex
	list   *topicList
	owedAt time.Time
	shown  string
	asks   []func(changes []nativeclient.TopicChange, known bool, err error)
''',
        '''	mu      sync.Mutex
	list    *topicList
	savedAt time.Time
	shown   string
	asks    []func(changes []nativeclient.TopicChange, known bool, err error)
''',
    ),
    (
        '''	default:
		h.mu.Lock()
		h.list.hasItsGap()
		h.mu.Unlock()
	}
''',
        '''	default:
		defer h.gapIsQueued()
	}
''',
    ),
    (
        '''	i.isHeld = func() bool {
		h.mu.Lock()
		defer h.mu.Unlock()
		return !h.list.isReadyFor(mail)
	}
''',
        '''	i.held = func() string {
		h.mu.Lock()
		defer h.mu.Unlock()
		return h.list.holds(mail)
	}
''',
    ),
    (
        '''	h.mu.Lock()
	isDue := false
	switch now := h.clock.Now(); {
	case !h.list.owesGap:
	case h.owedAt.IsZero():
		h.owedAt = now
	case now.Sub(h.owedAt) >= askedEvery:
		isDue = true
		h.list.hasItsGap()
	}
	h.mu.Unlock()
	if isDue {
		h.handsOnGaps(nativeclient.SessionNews{Missing: []nativeclient.MissingMail{{}}}, func(error) {})
	}
}
''',
        '''	h.mu.Lock()
	isDue := h.list.owesGap && h.clock.Now().Sub(h.savedAt) >= askedEvery
	h.mu.Unlock()
	if isDue {
		h.handsOnGaps(nativeclient.SessionNews{Missing: []nativeclient.MissingMail{{}}}, func(error) {})
		h.gapIsQueued()
	}
}

func (h *host) gapIsQueued() {
	h.mu.Lock()
	h.list.owes(false)
	h.mu.Unlock()
	h.out.looksAgain()
}
''',
    ),
    (
        '''	bringsAGap := h.list.takes(n)
''',
        '''	bringsAGap := h.list.takes(n)
	h.savedAt = h.clock.Now()
''',
    ),
    (
        '''	h.handsOnGaps(n, stored)
}
''',
        '''	h.handsOnGaps(n, stored)
	if bringsAGap || n.Gap != nil {
		h.gapIsQueued()
	} else {
		h.out.looksAgain()
	}
}
''',
    ),
    (
        '''	for _, i := range slices.Backward(items) {
		h.out.addNext(i)
	}
''',
        '''	h.out.addNext(items...)
''',
    ),
)
edit(
    F + "handover.go",
    (
        '''	mostAnswerRead   = 64 << 10
''',
        '''	mostAnswerRead   = 64 << 10
	waitSaidAfter    = 15 * time.Second
''',
    ),
    (
        '''	isOwn                   bool
	isHeld                  func() bool
''',
        '''	isOwn                   bool
	isNext                  bool
	held                    func() (why string)
''',
    ),
    (
        '''func (i *item) waitsForTheList() bool { return i.isHeld != nil && i.isHeld() }

''',
        '',
    ),
    (
        '''	news    chan struct{}

''',
        '''	news    chan struct{}
	isNewly chan struct{}
	wait    struct {
		why, said string
		since     time.Time
	}

''',
    ),
    (
        '''		news:    make(chan struct{}, 1),
''',
        '''		news:    make(chan struct{}, 1),
		isNewly: make(chan struct{}, 1),
''',
    ),
    (
        '''func (h *handover) add(i *item) { h.insert(i, false) }

func (h *handover) addNext(i *item) { h.insert(i, true) }

func (h *handover) insert(i *item, isNext bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.isOver || !i.isAlone && i.putOffs < h.putOffs {
		h.putsOff(i)
		return
	}
	at := len(h.queue)
	if isNext {
		at = 0
		if h.endTry != nil && h.queue[0].waitsForTheList() {
			h.endTry()
			h.endTry = nil
		} else if h.endTry != nil {
			at = 1
		}
	}
	h.queue = slices.Insert(h.queue, at, i)
	select {
	case h.news <- struct{}{}:
	default:
	}
}
''',
        '''func (h *handover) add(i *item) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.isOver || !i.isAlone && i.putOffs < h.putOffs {
		h.putsOff(i)
		return
	}
	h.insert(len(h.queue), i)
}

func (h *handover) addNext(gaps ...*item) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, gap := range gaps {
		gap.isNext = true
		if h.isOver {
			h.putsOff(gap)
		}
	}
	switch {
	case h.isOver:
	case h.endTry != nil:
		h.insert(1, gaps...)
	default:
		h.insert(0, gaps...)
	}
}

func (h *handover) insert(at int, items ...*item) {
	h.queue = slices.Insert(h.queue, at, items...)
	signals(h.news)
}

func signals(news chan struct{}) {
	select {
	case news <- struct{}{}:
	default:
	}
}

func (h *handover) looksAgain() { signals(h.isNewly) }

func (h *handover) letsAGapPass() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.endTry == nil || len(h.queue) < 2 || h.queue[0].isNext || !h.queue[1].isNext {
		return false
	}
	h.endTry()
	h.endTry = nil
	h.queue[0], h.queue[1] = h.queue[1], h.queue[0]
	return true
}
''',
    ),
    (
        '''		for !h.mayPost(ctx, i.isOwn) || i.waitsForTheList() {
			if h.clock.Sleep(ctx, askedEvery) != nil {
				return false
			}
		}
		if ctx.Err() != nil {
			return false
		}
''',
        '''		if !h.isFree(ctx, i, tries == 1) {
			return false
		}
''',
    ),
    (
        '''func (h *handover) post(ctx context.Context, i *item) error {
''',
        '''func (h *handover) isFree(ctx context.Context, i *item, isNew bool) bool {
	for {
		mayPost, why := h.mayPost(ctx, i.isOwn), ""
		if i.held != nil {
			why = i.held()
		}
		if ctx.Err() != nil || (isNew || why != "") && h.letsAGapPass() {
			return false
		}
		if mayPost {
			if i.held != nil {
				h.saysWhy(why)
			}
			if why == "" {
				return true
			}
		}
		again := h.clock.NewTimer(askedEvery)
		select {
		case <-again.C():
		case <-h.isNewly:
		case <-ctx.Done():
		}
		again.Stop()
	}
}

func (h *handover) saysWhy(why string) {
	now, w := h.clock.Now(), &h.wait
	if why != w.why {
		w.why, w.since = why, now
	}
	switch {
	case why == w.said:
	case why == "":
		w.said = ""
		h.say("the list of topics is right now, so messages go on")
	case now.Sub(w.since) >= waitSaidAfter:
		w.said = why
		h.say("no message is handed on: " + why)
	}
}

func (h *handover) post(ctx context.Context, i *item) error {
''',
    ),
)
edit(
    F + "host_test.go",
    (
        '''	"errors"
	"net/http"
''',
        '''	"errors"
	"fmt"
	"net/http"
''',
    ),
    (
        '''				posts("while the list holds the topic of another copy", 0)
				_, ids := saysOf(l.changes)
				l.host.Save(t.Context(), nativeclient.SessionNews{List: at(3, row.left...), Answered: ids}, func(error) {})
				posts("after the answer", 2)
''',
        '''				posts("while the list holds the topic of another copy", 0)
				for _, why := range []string{"Envoy has not said yet", "Envoy has a newer list", "the list of topics still holds " + dropped} {
					if l.said("no message is handed on: "+why) != 1 {
						t.Errorf("the command does not say once that it waits since %q:\\n%s", why, strings.Join(l.lines, "\\n"))
					}
				}
				_, ids := saysOf(l.changes)
				answered := time.Now()
				l.host.Save(t.Context(), nativeclient.SessionNews{List: at(3, row.left...), Answered: ids}, func(error) {})
				synctest.Wait()
				if got := l.bodies(); len(got) != 2 || time.Since(answered) != 0 || l.said("so messages go on") != 1 {
					t.Errorf("right after the answer the program gets %q, want both messages, and the command says:\\n%s", got, strings.Join(l.lines, "\\n"))
				}
''',
    ),
    (
        '''func TestHost_AStartBringsTheGapAgainUntilAMessageOfTheListIsHandled(t *testing.T) {
''',
        '''func TestHost_ACopyAloneHandsOnWithoutAWait(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const sent = 400
		l := newLibrary(t, pushes)
		l.host.Tell(nativeclient.Word{Kind: nativeclient.WordLastHandled, LogID: "log", LogSeq: 8})
		l.host.Save(t.Context(), nativeclient.SessionNews{List: at(7, pushes)}, func(error) {})
		l.says(false, false)
		began := time.Now()
		for n := range sent {
			l.gives(fmt.Sprint(n), under(7, "notifications.github.acme.app.push", fmt.Sprint("e-", n)))
		}
		synctest.Wait()
		if got := len(l.bodies()); got != sent || time.Since(began) != 0 {
			t.Errorf("while Envoy does not say whether a newer copy runs, a copy alone hands on %d of %d messages in %v, want all at once", got, sent, time.Since(began))
		}
	})
}

func TestHost_AStartBringsTheGapAgainUntilAMessageOfTheListIsHandled(t *testing.T) {
''',
    ),
    (
        '''		l.host.Save(l.t.Context(), nativeclient.SessionNews{List: at(6, pushes)}, func(error) {})
		l.host.list.followed = nil
	}
''',
        '''		l.host.Save(l.t.Context(), nativeclient.SessionNews{List: at(6)}, func(error) {})
		synctest.Wait()
	}
''',
    ),
    (
        '''		start []func(*library)
		gaps  int
	}{
		"the last message is older than the list":          {[]func(*library){list, handled(6)}, 1},
		"the same, and the list comes later":               {[]func(*library){handled(6), list}, 1},
		"a message of the list has been handled":           {[]func(*library){list, handled(8)}, 0},
		"the same, and the list comes later than the word": {[]func(*library){handled(8), list}, 0},
		"no message has ever been handled":                 {[]func(*library){list, handled(0)}, 1},
		"the command's own sign-in writes the list anew":   {[]func(*library){list, signsIn, handled(8)}, 0},
		"Envoy brings a gap itself":                        {[]func(*library){list, handled(6), envoys}, 1},
		"a topic that comes onto the list brings one":      {[]func(*library){handled(6), shorter, list}, 1},
		"Envoy asks for the whole list, and owes its gap":  {[]func(*library){whole, list}, 0},
	} {
''',
        '''		start []func(*library)
		want  string
	}{
		"the last message is older than the list":          {[]func(*library){list, handled(6)}, "gap one two"},
		"the same, and the list comes later":               {[]func(*library){handled(6), list}, "gap one two"},
		"a message of the list has been handled":           {[]func(*library){list, handled(8)}, "one two"},
		"the same, and the list comes later than the word": {[]func(*library){handled(8), list}, "one two"},
		"no message has ever been handled":                 {[]func(*library){list, handled(0)}, "gap one two"},
		"the command's own sign-in writes the list anew":   {[]func(*library){list, signsIn, handled(8)}, "one two"},
		"Envoy brings a gap itself":                        {[]func(*library){handled(6), list, envoys}, "one gap two"},
		"a topic that comes onto the list brings one":      {[]func(*library){handled(5), shorter, list}, "gap one two"},
		"Envoy asks for the whole list, and owes its gap":  {[]func(*library){whole, list}, "one two"},
	} {
''',
    ),
    (
        '''				for _, step := range row.start {
					step(l)
				}
				l.gives("one", under(7, "notifications.github.acme.app.push", "e-1"))
				time.Sleep(time.Minute)
				synctest.Wait()
				got := l.bodies()
				if len(got) != row.gaps+1 || !strings.Contains(got[row.gaps], "e-1") || strings.Count(strings.Join(got, ""), `"kind":"gap"`) != row.gaps {
					t.Errorf("the program gets %q, want %d gaps and then the message", got, row.gaps)
				}
''',
        '''				if len(row.start) > 2 || !strings.HasPrefix(row.want, "one") {
					l.gives("one", under(7, "notifications.github.acme.app.push", "one"))
				}
				for _, step := range row.start {
					step(l)
				}
				if len(row.start) < 3 && strings.HasPrefix(row.want, "one") {
					l.gives("one", under(7, "notifications.github.acme.app.push", "one"))
				}
				l.gives("two", under(7, "notifications.github.acme.app.push", "two"))
				time.Sleep(time.Minute)
				synctest.Wait()
				var got []string
				for _, body := range l.bodies() {
					var one messageBody
					if err := json.Unmarshal([]byte(body), &one); err != nil {
						t.Fatal(err)
					}
					if one.Kind == "gap" {
						one.EventID = "gap"
					}
					got = append(got, one.EventID)
				}
				if strings.Join(got, " ") != row.want {
					t.Errorf("the program gets %q, want %q", got, row.want)
				}
''',
    ),
    (
        '''func TestHost_AGapPassesAMessageThatWaitsForTheList(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := newLibrary(t, pushes)
		l.host.Save(t.Context(), nativeclient.SessionNews{List: listOf(pushes, dropped)}, func(error) {})
		l.gives("other", mailOn(dropped, "e-1"))
		synctest.Wait()
		stored := false
		l.host.Save(t.Context(), nativeclient.SessionNews{Missing: []nativeclient.MissingMail{{}, {Since: time.UnixMilli(1)}}}, func(err error) { stored = err == nil })
		time.Sleep(time.Minute)
		synctest.Wait()
		if got := l.bodies(); len(got) != 2 || !stored || strings.Contains(strings.Join(got, ""), "e-1") {
			t.Fatalf("while the list holds the message's topic the program gets %q, and the news are stored: %v", got, stored)
		}
		if got := l.bodies(); !strings.Contains(got[1], `"since":1`) {
			t.Errorf("the program gets the gaps as %q, want them in their order", got)
		}
		_, ids := saysOf(l.changes)
		l.host.Save(t.Context(), nativeclient.SessionNews{List: listOf(pushes), Answered: ids}, func(error) {})
		time.Sleep(time.Minute)
		synctest.Wait()
		l.wantsAnswers("other", "handled")
	})
}
''',
        '''func TestHost_AGapPassesAMessageThatWaitsForTheList(t *testing.T) {
	for name, tried := range map[string]int{"before its first try": 0, "after a try that the program refused": 1} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				l := newLibrary(t, pushes)
				l.hasItsList()
				l.answer = func(w http.ResponseWriter, _ *http.Request, n int) {
					if n <= tried {
						w.WriteHeader(http.StatusServiceUnavailable)
					}
				}
				waits := func() {
					l.gives("one", mailOn("notifications.github.acme.app.push", "e-1"))
					synctest.Wait()
				}
				if tried > 0 {
					waits()
				}
				l.host.Save(t.Context(), nativeclient.SessionNews{List: listOf(pushes, dropped)}, func(error) {})
				if tried == 0 {
					waits()
				}
				stored := false
				l.host.Save(t.Context(), nativeclient.SessionNews{Missing: []nativeclient.MissingMail{{}, {Since: time.UnixMilli(1)}}}, func(err error) { stored = err == nil })
				time.Sleep(time.Minute)
				synctest.Wait()
				got := l.bodies()
				if len(got) != tried+2 || !stored || strings.Contains(strings.Join(got[tried:], ""), "e-1") {
					t.Fatalf("while the list holds a topic of another copy the program gets %q after %d tries, and the news are stored: %v", got, tried, stored)
				}
				if !strings.Contains(got[tried+1], `"since":1`) {
					t.Errorf("the program gets the gaps as %q, want them in their order", got[tried:])
				}
				_, ids := saysOf(l.changes)
				l.host.Save(t.Context(), nativeclient.SessionNews{List: listOf(pushes), Answered: ids}, func(error) {})
				time.Sleep(time.Minute)
				synctest.Wait()
				l.wantsAnswers("one", "handled")
			})
		})
	}
}
''',
    ),
)
edit(
    "nativeclient/session_mail_cases_test.go",
    (
        '''		if heard := r.host.hears(nativeclient.WordLastHandled); len(heard) != 0 {
			t.Errorf("a session that has handled nothing hears %+v", heard)
		}
''',
        '''		if heard := r.host.hears(nativeclient.WordLastHandled); len(heard) != 1 || heard[0].MessageID != "" || heard[0].LogSeq != 0 {
			t.Errorf("a session that has handled nothing hears %+v, want that once", heard)
		}
''',
    ),
    (
        '''		if len(heard) != 1 || heard[0].MessageID != messageID(3) || heard[0].Role != (nativeclient.Role{}) {
			t.Fatalf("the host hears %+v, want the message three once", heard)
		}
		if first := r.host.nth(4); first.At.Before(heard[0].At) {
			t.Errorf("the host gets %q at %s, before the word at %s", first.Text, first.At, heard[0].At)
		}
''',
        '''		if len(heard) != 2 || heard[1].MessageID != messageID(3) || heard[1].Role != (nativeclient.Role{}) {
			t.Fatalf("the host hears %+v, want the message three once after the start", heard)
		}
		if first := r.host.nth(4); first.At.Before(heard[1].At) {
			t.Errorf("the host gets %q at %s, before the word at %s", first.Text, first.At, heard[1].At)
		}
''',
    ),
)
edit(
    "cmd/envoy-follow/follow_live_test.go",
    (
        '''		t.Logf("PROBE %s: %d gaps, want %d", when, len(p.taken("gap")), want)
''',
        '''		if got := len(p.taken("gap")); got != want {
			t.Errorf("for %s the program has %d gaps, want %d", when, got, want)
		}
''',
    ),
    (
        '''	refused := second.gaps()
	newer = e.startsFollowing(t, second, ownTopic, oneMore)
''',
        '''	refused := second.gaps()
	if slices.ContainsFunc(refused, func(p post) bool { return p.EventID != refused[0].EventID }) {
		t.Errorf("a program that refuses gets %v, want one gap again and again", refused)
	}
	newer = e.startsFollowing(t, second, ownTopic, oneMore)
''',
    ),
)
edit("cmd/envoy-follow/zz_kill_live_test.go", ("time.Sleep(10 * time.Second)", "time.Sleep(20 * time.Second)"))
edit(
    F + "follow.go",
    (
        '''// The command keeps that gap nowhere. So a start brings it again where the program has handled no message since the list
// last changed, which Envoy's word on the last handled message shows. For that a handled message has to prove that the
// gap of its list was taken: a message waits until the command knows the list under which it came. It also waits while
''',
        '''// The command keeps that gap nowhere. So a start brings it again where the program has handled no message since the run
// before signed in or last changed the list, which Envoy's word on the last handled message shows. For that a handled
// message has to prove that the gap of its list was taken: a message waits until the command knows the list under which
// it came, and until that gap stands before it. It also waits while
''',
    ),
)
edit(
    "ARCHITECTURE.md",
    (
        '''a start brings it again where the program has handled no message since the list last changed.
''',
        '''a start brings it again where the program has handled no message since the run before signed in or last changed the list.
''',
    ),
)
edit(
    "../../docs/site/src/content/docs/dispatch/follow-from-a-program.md",
    (
        '''- again at a start, if the program has handled no message since its list last changed
''',
        '''- at a start, if the program has handled no message since the start before it or its last change of topics. Nothing has
  to be missing then
''',
    ),
    (
        '''| `the program has not taken …` |''',
        '''| `no message is handed on: …` | The line names the reason, such as a topic of another copy that is still on the list. The command goes on by itself once the list is right. If it does not, ask whoever runs your deployment |
| `the program has not taken …` |''',
    ),
)
