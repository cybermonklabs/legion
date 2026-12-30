import re
N='/legion/scratch/tmp/infra9024-r12.Vz7asB/topics/packages/envoy/nativeclient/'
def edit(p,subs):
    s=open(N+p).read()
    for a,b,n in subs:
        assert s.count(a)==n,(p,s.count(a),a); s=s.replace(a,b)
    open(N+p,'w').write(s)
def cut(p,start,new):
    s=open(N+p).read(); assert s.count(start)==1,(p,start,s.count(start)); i=s.index(start); j=s.index('\n}\n',i)+3
    open(N+p,'w').write(s[:i]+new+s[j:])
# the end
edit('follows.go',[
('''	case state == listWaitsToEnd && (a.Refusal == nil''','''	case state == listWaitsToEnd && !f.sent.stale && f.sent.start && a.Result != nil && a.Result.Status == native.SessionListStatusStored && a.Result.List != nil:
		f.isSignedIn(number, a.Result.List)
		f.tries = nil
		return
	case state == listWaitsToEnd && (a.Refusal == nil''',1),
('''	wasSignedIn := f.mail().signedIn
	n := f.answerNews()
''','''	n := followNews{answer: f.answers}
''',1),
('''	f.signs.paidBy(number)
	f.owes.paidBy(number)
	f.restate.paidBy(number)
''','''	f.isSignedIn(number, r.List)
	f.restate.paidBy(number)
''',1),
('''	if f.first.logID != r.List.LogID {
		f.first = listNumber{r.List.LogID, r.List.ListSeq}
	}
	if !wasSignedIn && f.mail().signedIn {
		f.sign++
	}
}
''','''}

func (f *follows) isSignedIn(number uint64, l *native.SessionList) {
	was := f.mail().signedIn
	f.signs.paidBy(number)
	f.owes.paidBy(number)
	if f.first.logID != l.LogID {
		f.first = listNumber{l.LogID, l.ListSeq}
	}
	if !was && f.mail().signedIn {
		f.sign++
	}
}
''',1),
# the gate
('		return len(f.endedBy(n.removals)) > 0 || slices','''		return slices.ContainsFunc(n.removals, func(r *followRemoval) bool { return slices.Contains(f.known.topics, r.topic) || f.pending(r.topic) != nil }) ||
			slices''',1),
# the tries of a wish
('	tried  bool\n','	tries  int\n',1),
('''func (c *followChange) setTried(tried bool) {
	c.tried = tried
	for i := range c.before {
		c.before[i].tried = tried
	}
}
''','''func (c *followChange) setTries(tries int) {
	c.tries = tries
	for i := range c.before {
		c.before[i].tries = tries
	}
}

func (c *followChange) didNothing(carried []uint64) {
	for i := range c.before {
		c.before[i].didNothing(carried)
	}
	if c.tries > 0 && slices.Contains(carried, c.number) {
		c.tries--
	}
}
''',1),
('		c.setTried(true)\n','		c.setTries(1)\n',1),
('			c.tried = c.tried || slices.Contains(f.sent.changes, c.number)\n','''			if slices.Contains(f.sent.changes, c.number) {
				c.tries++
			}
''',1),
('		c.tried = true\n','		c.tries++\n',1),
# the words
('	cameBy       uint64\n','	cameBy       uint64\n	untold       []string\n',1),
('''	own      map[string]ownWish
	later    []string
	added    []string
	back     []string
	untold   []string
	restored []string
''','''	lost     []string
	brought  map[string]string
	ours     []string
	restored []string
''',1),
('		a.news.own = f.ownChanges()\n','',1),
('			f.news[0] = f.compared(*f.news[0])\n','			f.news[0] = f.says(*f.news[0])\n',1),
('	n.later = slices.Clone(later)\n','',1),
('	n.added, n.own = slices.Clone(r.Added), f.ownChanges()\n','',1),
('''		f.untold = slices.DeleteFunc(append(f.untold, n.untold...), func(t string) bool {
			return n.takenOn[t] != "" || !slices.Contains(n.list.topics, t)
		})
''','',1),
('	n := followNews{list: &has, own: f.ownChanges()}\n','	n := followNews{list: &has}\n',1),
('''		for _, a := range n.answered {
			delete(old.own, a.topic)
			old.later = slices.DeleteFunc(old.later, func(t string) bool { return t == a.topic })
		}
		if n.list != nil {
			for _, t := range n.list.topics {
				isOwn := n.own[t].follows || slices.ContainsFunc(n.answered, func(a followAnswer) bool { return a.topic == t && !a.ends })
				if old.list != nil && !isOwn && !slices.Contains(old.list.topics, t) {
					old.back = append(old.back, t)
				}
			}
			old.list''','''		old.settles(&n)
		if n.list != nil {
			old.list''',1),
('''			for topic, wish := range n.own {
				if old.own == nil {
					old.own = map[string]ownWish{}
				}
				old.own[topic] = old.own[topic].with(wish)
			}
			old.later = append(old.later, n.later...)
			old.added = append(old.added, n.added...)
''','',1),
])
s=open(N+'follows.go').read(); s=re.sub(r'\n\tuntold +\[\]string\n(?=[^}]*\n\tremovals|[^}]*)','\n',s,count=0) if False else s
i=s.index('type follows struct {'); j=s.index('\n}\n',i); body=s[i:j]; assert len(re.findall(r'\n\tuntold +\[\]string',body))==1; body=re.sub(r'\n\tuntold +\[\]string','',body); s=s[:i]+body+s[j:]; open(N+'follows.go','w').write(s)
cut('follows.go','func (f *follows) compared(n followNews) *followNews {','''func (n *followNews) settles(next *followNews) {
	for _, a := range next.answered {
		delete(n.brought, a.topic)
		if n.list != nil && !slices.Contains(n.list.topics, a.topic) {
			n.lost = without(n.lost, a.topic)
		}
	}
	for _, t := range next.ours {
		n.lost = without(n.lost, t)
	}
	if next.list == nil {
		return
	}
	maps.DeleteFunc(n.brought, func(t, _ string) bool { return !slices.Contains(next.list.topics, t) })
	if n.brought == nil {
		n.brought = map[string]string{}
	}
	maps.Copy(n.brought, next.brought)
	for _, t := range next.lost {
		if !slices.Contains(n.lost, t) {
			n.lost = append(n.lost, t)
		}
	}
}

func without(topics []string, topic string) []string {
	return slices.DeleteFunc(slices.Clone(topics), func(t string) bool { return t == topic })
}

func (f *follows) judges(n *followNews, r *native.SessionListResult) {
	was, has := f.willHave(), n.list
	isComparable := was.compares(has.cameBy)
	answered := map[string]bool{}
	for _, a := range n.answered {
		answered[a.topic] = !a.ends && a.refused == nil
	}
	n.brought = map[string]string{}
	for _, t := range has.topics {
		follows, isAnswered := answered[t]
		isUntold := slices.Contains(was.untold, t) && !isAnswered
		had := slices.Contains(was.topics, t) && !isUntold
		if isAnswered {
			had = follows
		}
		switch {
		case had, f.isOwnName(t):
		case slices.Contains(r.Added, t):
			n.brought[t] = takenOnByMove
		case isUntold:
			if len(r.Added) == 0 {
				has.untold = append(has.untold, t)
			}
		case f.hasTried(t):
			n.ours = append(n.ours, t)
		case f.wished(t).follows:
		case isComparable:
			n.brought[t] = changedElsewhere
		default:
			has.untold = append(has.untold, t)
		}
	}
	if !isComparable {
		return
	}
	for _, t := range was.topics {
		follows, isAnswered := answered[t]
		switch {
		case slices.Contains(has.topics, t), has.takenOff[t] != "", slices.Contains(n.restored, t), f.isOwnName(t):
		case isAnswered && !follows, slices.Contains(was.untold, t), f.wished(t).ends:
		case r.Later != nil && slices.Contains(r.Later.Topics, t):
		default:
			n.lost = append(n.lost, t)
		}
	}
}

func (f *follows) says(n followNews) *followNews {
	if n.list == nil {
		return &n
	}
	n.takenOff, n.takenOn = map[string]string{}, map[string]string{}
	for _, r := range n.removals {
		n.takenOff[r.topic] = r.reason
	}
	for _, t := range n.restored {
		n.takenOn[t] = changedElsewhere
	}
	told := slices.Clone(f.known.topics)
	for _, a := range n.answered {
		told = without(told, a.topic)
		if !a.ends && a.refused == nil {
			told = append(told, a.topic)
		}
	}
	newest := func(t string) (c followChange) {
		if wishes := f.standing(t); len(wishes) > 0 {
			c = wishes[len(wishes)-1]
		}
		return c
	}
	for _, t := range n.lost {
		switch {
		case !slices.Contains(told, t) || n.takenOff[t] != "" || n.takenOn[t] != "":
		case slices.Contains(n.list.topics, t):
			n.takenOn[t] = changedElsewhere
		case newest(t).ends:
		default:
			n.takenOff[t] = changedElsewhere
		}
	}
	for t, reason := range n.brought {
		c := newest(t)
		if n.takenOn[t] == "" && (reason != changedElsewhere || c.topic == "" || c.ends) {
			n.takenOn[t] = reason
		}
	}
	n.answered = append(slices.Clone(n.answered), f.endedBy(n.removals)...)
	return &n
}
''')
cut('follows_recovery.go','func (f *follows) ownChanges() map[string]ownWish {','''func (f *follows) hasTried(topic string) bool {
	return slices.ContainsFunc(f.standing(topic), func(c followChange) bool { return !c.ends && c.tries > 0 })
}
''')
cut('follows_recovery.go','func (f *follows) answerNews() followNews {','')
s=open(N+'follows_recovery.go').read()
s=s.replace('func (w ownWish) explains(present bool) bool { return present && w.follows || !present && w.ends }\n\n','')
open(N+'follows_recovery.go','w').write(s)
edit('follows_recovery.go',[
('		if c.tried || i == len(wishes)-1 {\n','		if c.tries > 0 || i == len(wishes)-1 {\n',1),
('	n := f.answerNews()\n','''	for _, c := range f.changes {
		c.didNothing(f.sent.changes)
	}
	n := followNews{answer: f.answers}
''',1),
('	f.hearsRemovals(&n, listNumber{r.List.LogID, r.List.ListSeq}, sent.saves, stored)\n','	f.hearsRemovals(&n, listNumber{r.List.LogID, r.List.ListSeq}, sent.saves, stored)\n	f.judges(&n, r)\n',1),
('		c.setTried(false)\n','		c.setTries(0)\n',1),
])
edit('follows_removal.go',[
('	has.leaves = maps.Clone(has.leaves)\n','	has.untold = slices.DeleteFunc(slices.Clone(has.untold), func(t string) bool { return has.takenOff[t] != "" })\n	has.leaves = maps.Clone(has.leaves)\n',1),
])
edit('mailcore.go',[
('''	counts, err := c.box.paged(number, a, now)
''','''	if c.list.mail().hasEnded {
		return nil
	}
	counts, err := c.box.paged(number, a, now)
''',1),
])
# the rig and the older cases
edit('mailcore_loop_test.go',[
('''	if forGood {
		w.c.list.end(''','''	if forGood {
		w.c.list.held = true
		w.c.list.end(''',1),
])
