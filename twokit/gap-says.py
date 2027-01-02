def edit(p, *pairs):
    s = open(p).read()
    for a, b in pairs:
        assert s.count(a) == 1, (p, s.count(a), a)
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
		return "the program first gets a gap for the run before this one"
	}
	return ""
}
''',
    ),
)
edit(
    F + "host.go",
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
        '''	h.mu.Unlock()
	if isDue {
		h.wakes()
	}
''',
        '''	h.mu.Unlock()
	h.out.looksAgain()
	if isDue {
		h.wakes()
	}
''',
    ),
)
edit(
    F + "handover.go",
    (
        '''	mostAnswerRead   = 64 << 10
''',
        '''	mostAnswerRead   = 64 << 10
	heldSaidAfter    = 15 * time.Second
''',
    ),
    ('''	isHeld                  func() bool
''', '''	held                    func() (why string)
'''),
    (
        '''func (i *item) waitsForTheList() bool { return i.isHeld != nil && i.isHeld() }
''',
        '''func (i *item) whyItWaits() string {
	if i.held == nil {
		return ""
	}
	return i.held()
}
''',
    ),
    ('''h.queue[0].waitsForTheList() {''', '''h.queue[0].whyItWaits() != "" {'''),
    ('''	news    chan struct{}

''', '''	news    chan struct{}
	isNewly chan struct{}

'''),
    ('''		news:    make(chan struct{}, 1),
''', '''		news:    make(chan struct{}, 1),
		isNewly: make(chan struct{}, 1),
'''),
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
        '''		if !h.isFree(ctx, i) {
			return false
		}
''',
    ),
    (
        '''func (h *handover) post(ctx context.Context, i *item) error {
''',
        '''func (h *handover) isFree(ctx context.Context, i *item) bool {
	heldSince, isSaid := time.Time{}, false
	for ctx.Err() == nil {
		if h.mayPost(ctx, i.isOwn) {
			why := i.whyItWaits()
			switch now := h.clock.Now(); {
			case why == "":
				if isSaid {
					h.say("the list of topics is right again, so messages go on")
				}
				return ctx.Err() == nil
			case heldSince.IsZero():
				heldSince = now
			case !isSaid && now.Sub(heldSince) >= heldSaidAfter:
				isSaid = true
				h.say("no message is handed on: " + why)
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
	return false
}

func (h *handover) looksAgain() {
	select {
	case h.isNewly <- struct{}{}:
	default:
	}
}

func (h *handover) post(ctx context.Context, i *item) error {
''',
    ),
)
edit(
    F + "host_test.go",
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
					t.Errorf("right after the answer the program gets %q, want both messages at once, and the command says:\\n%s", got, strings.Join(l.lines, "\\n"))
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
			t.Errorf("while Envoy says nothing, a copy alone hands on %d of %d messages in %v, want all at once", got, sent, time.Since(began))
		}
	})
}

func TestHost_AStartBringsTheGapAgainUntilAMessageOfTheListIsHandled(t *testing.T) {
''',
    ),
)
edit(
    "../../docs/site/src/content/docs/dispatch/follow-from-a-program.md",
    (
        '''| `the program has not taken …` |''',
        '''| `no message is handed on: …` | The line names the reason, such as a topic of another copy that is still on the list. The command goes on by itself once the list is right. If it does not, ask whoever runs your deployment |
| `the program has not taken …` |''',
    ),
    (
        '''- again at a start, if the program has handled no message since its list last changed
''',
        '''- at a start, if the program has handled no message in its run before, also where nothing is missing
''',
    ),
)
