def edit(p,*pairs):
    s=open(p).read()
    for a,b in pairs:
        assert s.count(a)==1,(p,s.count(a),a); s=s.replace(a,b)
    open(p,"w").write(s)
F="cmd/envoy-follow/follow/"
edit("nativeclient/host.go",('''	// handled, as the service has it. It comes once at most, before the first message. Where a message comes
	// first, the service knows of none. A host whose record lacks that message has gone back to an older state.
	// Word.LogSeq is the message's number in the log Word.LogID. SavedList.At counts in the same log, so a host can
	// tell whether it has handled a message of that list yet.
''','''	// handled, as the service has it, and Word.LogSeq its number in the log Word.LogID, in which SavedList.At counts
	// too. It comes once, before the first message. Word.MessageID is empty and Word.LogSeq 0 where the service
	// knows of none. A host whose record lacks that message has gone back to an older state.
'''))
edit("nativeclient/mailcore.go",('''			c.hadPage, c.lastHandled = true, a.Result.HostHandled
''','''			c.hadPage, c.lastHandled = true, cmp.Or(a.Result.HostHandled, &native.SessionHandled{LogID: a.Result.LogID})
'''))
edit(F+"topics.go",('''	isJudged  bool
	at        nativeclient.ListAt
''','''	at        nativeclient.ListAt
	found     *nativeclient.ListAt
	handled   *nativeclient.Word
	isJudged  bool
	owesGap   bool
'''),('''	return l.isKnown && !isOfNewerList && !slices''','''	return l.isKnown && !l.owesGap && !isOfNewerList && !slices'''),('''func (l *topicList) owesAGapSince(handled nativeclient.Word) bool {
	if l.isJudged || !l.isKnown {
		return false
	}
	l.isJudged = true
	return handled.LogID != l.at.LogID || handled.LogSeq < l.at.ListSeq
}
''','''func (l *topicList) judgesTheRunBefore() {
	if l.isJudged || l.found == nil || l.handled == nil {
		return
	}
	l.isJudged = true
	l.owesGap = l.handled.LogID != l.found.LogID || l.handled.LogSeq < l.found.ListSeq
}

func (l *topicList) hasItsGap() { l.isJudged, l.owesGap = true, false }
'''),('''	l.isKnown, l.isWhole, l.isJudged = true, true, true
	clear(l.open)
''','''	l.isKnown, l.isWhole = true, true
	l.hasItsGap()
	clear(l.open)
'''),('''func (l *topicList) takes(n nativeclient.SessionNews) (hasBegun bool) {
''','''func (l *topicList) takes(n nativeclient.SessionNews) (bringsAGap bool) {
'''),('''		l.at = n.List.At
''','''		if l.at = n.List.At; l.found == nil {
			l.found = &n.List.At
		}
'''),('''	return wasKnown && slices.ContainsFunc(l.followed, func(topic string) bool {
		return slices.Contains(l.wants, topic) && !slices.Contains(before, topic)
	})
}
''','''	hasBegun := wasKnown && slices.ContainsFunc(l.followed, func(topic string) bool {
		return slices.Contains(l.wants, topic) && !slices.Contains(before, topic)
	})
	if hasBegun || n.Gap != nil {
		l.hasItsGap()
	}
	l.judgesTheRunBefore()
	return hasBegun && n.Gap == nil
}
'''))
edit(F+"host.go",('''	handled *nativeclient.Word
''','''	owedAt  time.Time
'''),('''	default:
		h.mu.Lock()
		h.list.isJudged = true
		h.mu.Unlock()
	}
	h.hearsHandled(nativeclient.Word{})
''','''	default:
		h.mu.Lock()
		h.list.hasItsGap()
		h.mu.Unlock()
	}
'''),('''func (h *host) hearsHandled(last nativeclient.Word) {
	h.mu.Lock()
	if h.handled == nil {
		h.handled = &last
	}
	owesGap := h.list.owesAGapSince(*h.handled)
	h.mu.Unlock()
	if owesGap {
		h.handsOnGaps(nativeclient.SessionNews{Missing: []nativeclient.MissingMail{{}}}, func(error) {})
	}
}
''','''func (h *host) bringsTheGapOfTheRunBefore() {
	h.mu.Lock()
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
'''),('''	owesGap := h.list.takes(n)
	if h.handled != nil && h.list.owesAGapSince(*h.handled) {
		owesGap = true
	}
''','''	bringsAGap := h.list.takes(n)
'''),('''	if owesGap && n.Gap == nil {
''','''	if bringsAGap {
'''),('''		h.hearsHandled(w)
''','''		h.mu.Lock()
		h.list.handled = &w
		h.list.judgesTheRunBefore()
		h.mu.Unlock()
'''),('''			h.changesTheList()
		}
''','''			h.changesTheList()
		}
		h.bringsTheGapOfTheRunBefore()
'''))
edit(F+"host_test.go",('''func (l *library) hasItsList() {
''','''func (l *library) hasItsList() {
	l.host.Tell(nativeclient.Word{Kind: nativeclient.WordLastHandled})
'''),('''		"no message has ever been handled":                 {[]func(*library){list}, 1},
		"Envoy brings a gap itself":                        {[]func(*library){list, envoys}, 1},
''','''		"no message has ever been handled":                 {[]func(*library){list, handled(0)}, 1},
		"the command's own sign-in writes the list anew":   {[]func(*library){list, signsIn, handled(8)}, 0},
		"Envoy brings a gap itself":                        {[]func(*library){list, handled(6), envoys}, 1},
		"a topic that comes onto the list brings one":      {[]func(*library){handled(6), shorter, list}, 1},
'''),('''	whole := func(l *library) {
''','''	signsIn := func(l *library) {
		l.host.Save(l.t.Context(), nativeclient.SessionNews{List: at(9, pushes)}, func(error) {})
	}
	shorter := func(l *library) {
		l.host.Save(l.t.Context(), nativeclient.SessionNews{List: at(6, pushes)}, func(error) {})
		l.host.list.followed = nil
	}
	whole := func(l *library) {
'''),('''				l.gives("one", under(7, "notifications.github.acme.app.push", "e-1"))
				list(l)
				time.Sleep(time.Minute)
				synctest.Wait()
				got := l.bodies()
''','''				l.gives("one", under(7, "notifications.github.acme.app.push", "e-1"))
				time.Sleep(time.Minute)
				synctest.Wait()
				got := l.bodies()
'''))
