N='/legion/scratch/tmp/infra9024-r12.Vz7asB/topics/packages/envoy/nativeclient/'
def edit(p,subs):
    s=open(N+p).read()
    for a,b,n in subs:
        assert s.count(a)==n,(p,s.count(a),a); s=s.replace(a,b)
    open(N+p,'w').write(s)
edit('follows_recovery.go',[
('	listWaitsForHost\n	listEnds\n)\n','''	listWaitsForHost
	listWaitsToEnd
	listEnds
)

func (s listState) isTheEnd() bool { return s == listWaitsToEnd || s == listEnds }
''',1),
('''	case f.ending:
		return listEnds
	case f.asksHost:
''','''	case f.closing:
		return listEnds
	case f.ending:
		return listWaitsToEnd
	case f.asksHost:
''',1),
('		return f.closing && !f.ended\n','		return !f.ended\n',1),
('	restores := f.sent.isWhole || f.sent.start && f.listWasAsked && isSameBase(b, saved.at)\n','	restores := f.sent.isWhole || f.sent.start && f.listWasAsked\n',1),
('''func isSameBase(a, b *native.SessionListBase) bool { return a == b || a != nil && b != nil && *a == *b }

''','',1),
('''	if r.ContextID == f.context && f.owesNothing() {
		f.restate.is = false
	}
	if f.log''','''	f.hasOurRights(r)
	if f.log''',1),
('''func (f *follows) restored(''','''func (f *follows) hasOurRights(r *native.SessionListResult) {
	if r.ContextID == f.context && f.owesNothing() {
		f.restate.is = false
	}
}

func (f *follows) restored(''',1),
('''	context, stored := r.ContextID, []string(nil)
	if r.Status == native.SessionListStatusStored {
		context, stored = sent.context, slices.Concat(sent.request.Add, sent.request.Remove)
	}
''','''	context, stored := r.ContextID, native.SessionListRequest{}
	if r.Status == native.SessionListStatusStored {
		context, stored = sent.context, sent.request
	}
''',1),
('	return !f.ending && f.rights.context != ""','	return !f.state().isTheEnd() && f.rights.context != ""',1),
('''	if f.ending {
		return
	}
	f.context, f.tokenAsked''','''	if f.state().isTheEnd() {
		return
	}
	f.context, f.tokenAsked''',1),
('''	m := followMail{
		signedIn: f.online && !f.owes.is,
		listDue:  f.signs.is,
		sign:     f.sign, first: f.first,
		slept: f.recovering != 0,
	}
	m.reads = m.signedIn && !m.listDue && !f.ending
''','''	state := f.state()
	m := followMail{
		signedIn: f.online && !f.owes.is,
		listDue:  f.signs.is && !state.isTheEnd(),
		sign:     f.sign, first: f.first,
		slept:    f.recovering != 0,
		isEnding: state.isTheEnd(), hasEnded: state == listEnds,
		cannotRead: state.isTheEnd() && f.owes.is,
		awaitsList: state == listWaitsToEnd && len(f.tries) > 0,
	}
	m.reads = m.signedIn && !m.listDue && !m.isEnding
''',1),
('''	slept      bool
	answerGaps []string
}''','''	slept      bool
	answerGaps []string

	isEnding, hasEnded, cannotRead, awaitsList bool
}''',1),
('	return b.isNone && b.noneIn == cameBy || b.cameBy == cameBy && b.hasList()\n','''	if b.isNone {
		return b.noneIn == cameBy
	}
	return b.cameBy == cameBy && b.hasList()
''',1),
])
edit('follows_removal.go',[
('saves uint64, stored []string) {','saves uint64, stored native.SessionListRequest) {',1),
('		case slices.Contains(stored, t):\n','		case slices.Contains(stored.Add, t), slices.Contains(stored.Remove, t) && r.isOlderThan(list):\n',1),
])
edit('follows.go',[
('	f.hearsRemovals(&n, h.list, h.saves, nil)\n','	f.hearsRemovals(&n, h.list, h.saves, native.SessionListRequest{})\n',1),
('	if f.closing {\n		f.call.at = again','	if f.state() == listEnds {\n		f.call.at = again',1),
('''	if f.ending {
		return 0
	}
''','''	if f.state().isTheEnd() {
		return 0
	}
''',1),
('''			if !c.ends {
				topics, numbers = append(topics, c.topic), append(numbers, c.number)
			}
			f.addChange(c)
''','''			f.addChange(c)
			if !c.ends && !f.pending(c.topic).at.After(now) {
				topics, numbers = append(topics, c.topic), append(numbers, c.number)
			}
''',1),
('''		a.news.own = f.ownChanges()
		f.adopt(''','''		a.news.own = f.ownChanges()
		f.hasOurRights(a.result)
		f.adopt(''',1),
('''func (f *follows) strikesAChange() bool {
	return slices.ContainsFunc(f.news, func(n *followNews) bool {
		return slices.ContainsFunc(n.answered, func(a followAnswer) bool { return a.number != 0 })
	})
}
''','''func (f *follows) changesWhatTheHostGives() bool {
	return slices.ContainsFunc(f.news, func(n *followNews) bool {
		return len(f.endedBy(n.removals)) > 0 || slices.ContainsFunc(n.answered, func(a followAnswer) bool { return a.number != 0 }) ||
			n.list != nil && slices.ContainsFunc(n.list.topics, func(t string) bool { return !slices.Contains(f.known.topics, t) })
	})
}
''',1),
('!f.strikesAChange()','!f.changesWhatTheHostGives()',1),
('''	f.owes = followNeed{true, f.calls}
	if f.ending {
		return
	}
''','''	f.owes = followNeed{true, f.calls}
	if f.state().isTheEnd() {
		return
	}
''',1),
('	if f.closing || !f.ending || f.held || len(f.tries) > 0','	if f.state() != listWaitsToEnd || f.held || len(f.tries) > 0',1),
('''		f.listID = a.Result.List.ListID
	}
	switch {
''','''		f.listID = a.Result.List.ListID
	}
	state := f.state()
	switch {
''',1),
('a.Refusal == nil, f.closing && a.Refusal != nil &&','a.Refusal == nil, state == listEnds && a.Refusal != nil &&',1),
('	case f.ending && !f.closing && (a.Refusal == nil','	case state == listWaitsToEnd && (a.Refusal == nil',1),
('	case f.ending && !f.closing:\n','	case state == listWaitsToEnd:\n',1),
('''	if f.ending {
		f.ended = true
''','''	if state == listEnds {
		f.ended = true
''',1),
('''		f.callEnds(now)
		return
	}
	before := f.call.at
''','''		signIns, out := f.signInsAfter(f.sent), f.call
		f.callEnds(now)
		if len(signIns) > 0 {
			f.tries, f.call = signIns, out
		}
		return
	}
	before := f.call.at
''',1),
('			if !slices.ContainsFunc(n.answered, func(a followAnswer) bool { return a.topic == topic }) {\n','			if !slices.ContainsFunc(n.answered, func(a followAnswer) bool { return a.topic == topic }) && !f.isBeingRefused(topic, refusals[topic].Reason) {\n',1),
('func (f *follows) savedTopics() {','''func (f *follows) isBeingRefused(topic, reason string) bool {
	return slices.ContainsFunc(f.news, func(n *followNews) bool {
		return slices.ContainsFunc(n.answered, func(a followAnswer) bool {
			return a.topic == topic && a.number == 0 && a.refused != nil && a.refused.Reason == reason
		})
	})
}

func (f *follows) savedTopics() {''',1),
('	if f.ending || n.list == nil && len(n.answered) == 0','	if f.state().isTheEnd() || n.list == nil && len(n.answered) == 0',1),
('	if f.ending && !f.closing {\n','	if f.state() == listWaitsToEnd {\n',1),
('''	if !f.online {
		return false
	}
	if h.names''','''	if !f.online {
		return false
	}
	if f.state().isTheEnd() {
		return confirmed
	}
	if h.names''',1),
])
edit('mailcore.go',[
('''	if c.box.count(open) > 0 || c.list.ending && !c.list.closing && len(c.list.tries) > 0 {
		return true
	}
	if c.list.ending && c.box.reading == noReading && (c.list.owes.is || c.list.signs.is) {
		return false
	}
	return c.box.owes()
''','''	m := c.list.mail()
	switch {
	case c.box.count(open) > 0, m.awaitsList:
		return true
	case m.hasEnded, m.cannotRead && c.box.reading == noReading:
		return false
	}
	return c.box.owes()
''',1),
('	c.box.ending = c.box.ending || c.list.ending\n','	c.box.ending = c.box.ending || m.isEnding\n',1),
('''	due.box = c.box.next(now)
''','''	if !c.list.mail().hasEnded {
		due.box = c.box.next(now)
	}
''',1),
('''	for _, t := range []time.Time{c.list.wake(now), c.box.wake(now)} {
''','''	wakes := []time.Time{c.list.wake(now)}
	if !c.list.mail().hasEnded {
		wakes = append(wakes, c.box.wake(now))
	}
	for _, t := range wakes {
''',1),
])
