N='/legion/scratch/tmp/infra9024-r12.Vz7asB/topics/packages/envoy/nativeclient/'
p='follows_test.go'; s=open(N+p).read()
def sub(a,b,n=1):
    global s
    assert s.count(a)==n,(s.count(a),a); s=s.replace(a,b)
def cut(start,new):
    global s
    assert s.count(start)==1,(start,s.count(start)); i=s.index(start); j=s.index('\n}\n',i)+3; s=s[:i]+new+s[j:]
cut('type heardList struct {','''type heardList struct {
	at     native.SessionListBase
	topics []string
	own    map[string]ownWish
	tried  map[string]ownWish
	stored map[string]bool
}

func (w ownWish) explains(present bool) bool { return present && w.follows || !present && w.ends }
''')
sub('''	tried  map[string]ownWish
	brings map[string]ownWish
	stay   uint64
''','''	out    []*airList
	before map[string]ownWish
	given  map[uint64]bool
	owesQuestion bool
	beatOff map[string]bool
	stay   uint64
''')
sub('''	w.tried, w.brings = map[string]ownWish{}, map[string]ownWish{}
''','''	w.out, w.before, w.given, w.owesQuestion, w.beatOff = nil, map[string]ownWish{}, map[uint64]bool{}, false, map[string]bool{}
''')
sub('			w.tried[t] = w.tried[t].with(ownWish{follows: !old.ends, ends: old.ends})\n','			w.before[t] = w.before[t].with(ownWish{follows: !old.ends, ends: old.ends})\n')
i=s.index('			for _, n := range w.core.news {\n				for _, a := range n.answered {'); j=s.index('\n			}\n',i)+5
s=s[:i]+'			w.owesQuestion = false\n'+s[j:]
sub('''	w.lists = w.lists[w.heardUpTo(at):]
	if len(w.lists) == 0 {
		w.brings = map[string]ownWish{}
	}
''','''	w.lists = w.lists[w.heardUpTo(at):]
''')
cut('func (w *followWorld) wasAway(n followNews, t string) bool {','''type followTime struct{ wasMissing, isLost, isOurs bool }

func (w *followWorld) timeOf(n followNews, t string) (at followTime) {
	at.isOurs = true
	had := slices.Contains(w.disk.saved.topics, t)
	for _, l := range w.lists[:w.heardUpTo(n.list.at)] {
		has := slices.Contains(l.topics, t)
		follows, isStored := l.stored[t]
		switch {
		case has == had:
			continue
		case has:
			at.isLost = at.isLost && !(isStored && follows) && !l.tried[t].follows
		default:
			at.wasMissing = true
			at.isLost = at.isLost || !l.own[t].ends && !(isStored && !follows)
		}
		at.isOurs = l.own[t].explains(has) || isStored && follows == has
		had = has
	}
	return at
}

func (w *followWorld) lastHeard() (topics []string, at *native.SessionListBase) {
	topics, at = w.disk.saved.topics, w.disk.saved.at
	if len(w.lists) > 0 {
		l := w.lists[len(w.lists)-1]
		topics, at = l.topics, &l.at
	}
	return slices.DeleteFunc(slices.Clone(topics), func(t string) bool { return w.beatOff[t] }), at
}
''')
sub('!isRestored(t) && !w.wasAway(n, t) {','!isRestored(t) && !w.timeOf(n, t).wasMissing {')
sub('''	for t := range has {
		if w.wasAway(n, t) && n.takenOn[t] == "" {
''','''	for t := range has {
		isAnswered := slices.ContainsFunc(n.answered, func(a followAnswer) bool { return a.topic == t })
		if w.timeOf(n, t).isLost && !isAnswered && n.takenOn[t] == "" && slices.Contains(n.list.topics, t) && slices.Contains(w.disk.saved.topics, t) {
''')
sub('!w.brings[t].with(w.tried[t]).explains(real)','!w.timeOf(n, t).isOurs')
sub('''		w.tried[t] = w.tried[t].with(ownWish{follows: true})
	}
	for _, t := range r.Remove {
		w.tried[t] = w.tried[t].with(ownWish{ends: true})
	}
''','''	}
	w.out = append(w.out, w.air)
''')
i=s.index('		w.lists = append(w.lists, heardList{list.SessionListBase, list.Topics})\n'); j=s.index('		w.tried = map[string]ownWish{}\n',i)+len('		w.tried = map[string]ownWish{}\n')
s=s[:i]+'''		w.lists = append(w.lists, w.hearsList(c, a.Result))
		w.out, w.before, w.beatOff = nil, map[string]ownWish{}, map[string]bool{}
		for _, number := range c.carries {
			w.given[number] = false
		}
'''+s[j:]
sub('func (w *followWorld) agent(topic string, ends bool) {','''func (w *followWorld) hearsList(c *airList, r *native.SessionListResult) heardList {
	l := heardList{at: r.List.SessionListBase, topics: r.List.Topics, own: map[string]ownWish{}, tried: maps.Clone(w.before), stored: map[string]bool{}}
	for _, other := range w.out {
		if other == c {
			continue
		}
		for _, t := range other.request.Add {
			l.tried[t] = l.tried[t].with(ownWish{follows: true})
		}
		for _, t := range other.request.Remove {
			l.tried[t] = l.tried[t].with(ownWish{ends: true})
		}
	}
	if r.Status == native.SessionListStatusStored {
		for _, t := range c.request.Add {
			l.stored[t] = true
		}
		for _, t := range c.request.Remove {
			l.stored[t] = false
		}
		for _, no := range r.Refused {
			delete(l.stored, no.Topic)
		}
	}
	maps.Copy(l.own, l.tried)
	for t, wish := range w.disk.pending {
		if _, isStored := l.stored[t]; !isStored || !slices.Contains(c.carries, wish.number) {
			l.own[t] = l.own[t].with(ownWish{follows: !wish.ends, ends: wish.ends})
		}
	}
	if r.Later != nil {
		for _, t := range r.Later.Topics {
			delete(l.stored, t)
			l.own[t] = l.own[t].with(ownWish{ends: true})
		}
	}
	return l
}

func (w *followWorld) agent(topic string, ends bool) {''')
sub('b != nil && !c.request.Whole && !w.asked && !w.core.asksHost && !w.over &&\n','b != nil && !c.request.Whole && !w.asked && !w.over &&\n')
i=s.index('		w.fails("%s:%d comes for %s:%d, and the host is not asked for its topics"'); j=s.index('\n	}\n',i)
s=s[:i]+'''		if w.owesQuestion = true; w.news == nil && w.failed.number == 0 {
			w.fails("%s:%d comes for %s:%d, and the host is not asked for its topics", list.LogID, list.ListSeq, b.LogID, b.ListSeq)
		}'''+s[j:]
sub('''	if w.core.asksHost {
		w.fails("the host is to be asked for its topics, and it is not")
	}
''','''	if w.owesQuestion {
		w.fails("a lower list has come, and the host has not been asked for its topics since")
	}
''')
sub('		w.keepsForeign(w.core.willHave().topics)\n','		w.keepsForeign(known)\n',2)
sub('		b := w.core.base()\n','		_, b := w.lastHeard()\n')
sub('			w.told[fmt.Sprintf("refused: %s:%d", a.topic, a.number)]++\n','''			w.told[fmt.Sprintf("refused: %s:%d", a.topic, a.number)]++
		}
		if isWaiting := w.given[a.number]; isWaiting && a.number != 0 && !a.isRemoved {
			w.fails("a save strikes the change %d of %s, which the host has given since the answer came", a.number, a.topic)
''')
sub('			w.forgets(t)\n		}\n		for t, reason := range n.takenOff {\n','			w.forgets(t)\n			delete(w.told, fmt.Sprintf("refused: %s:0", t))\n		}\n		for t, reason := range n.takenOff {\n')
sub('		w.core.hostList(changes, known, w.now)\n','''		for _, c := range changes {
			w.given[c.number] = true
		}
		w.core.hostList(changes, known, w.now)
''')
open(N+p,'w').write(s)
s=open(N+p).read()
sub('''		w.has, w.topics, w.takenOff, w.behind = false, nil, map[string]string{}, false
		w.keepsForeign(known)
''','''		known, _ := w.lastHeard()
		w.has, w.topics, w.takenOff, w.behind = false, nil, map[string]string{}, false
		w.keepsForeign(known)
''')
sub('''		delete(w.entries, w.seq)
		w.losses++
''','''		known, _ := w.lastHeard()
		delete(w.entries, w.seq)
		w.losses++
''')
sub('''		w.beat = nil
		before := w.core.log
''','''		w.beat = nil
		if h.answers == w.core.answers {
			for t := range reasons(h.takenOff) {
				w.beatOff[t] = true
			}
		}
		before := w.core.log
''')
sub('''func (w *followWorld) saves() {
	n := w.news
	w.news = nil
''','''func (w *followWorld) saves() {
	n := w.news
	w.news, w.failed = nil, failedNews{}
''')
sub('func TestFollows_EveryOrderOfAFewEvents(t *testing.T) {','''func playsFollows(events []string) (w *followWorld) {
	w = newFollowWorld()
	for _, e := range events {
		if w.happens(e); w.wrong != "" {
			return w
		}
	}
	w.settles()
	return w
}

func shortestFollows(events []string) []string {
	why := playsFollows(events).wrong
	for at := 0; at < len(events); {
		if less := slices.Delete(slices.Clone(events), at, at+1); playsFollows(less).wrong == why {
			events, at = less, 0
			continue
		}
		at++
	}
	return events
}

func TestFollows_RandomOrdersWithSlowSaves(t *testing.T) {
	t.Parallel()
	starts, rare := followStarts(), map[string]int{"the host saves": 4, "the host puts it off": 3, "the host ends the session": 6}
	names := slices.Sorted(maps.Keys(starts))
	events := append(slices.Clone(followEvents), "the list is answered", "the list is answered", "the list is answered", "an earlier list is answered", "time passes")
	wrong := map[string][]string{}
	for seed := range *slowFollowOrders {
		r := rand.New(rand.NewPCG(*slowFollowSeed, uint64(seed)))
		order := slices.Clone(starts[names[r.IntN(len(names))]])
		w, _ := replayFollows(order)
		for range 4 + r.IntN(20) {
			e := events[r.IntN(len(events))]
			if one := rare[e]; one > 0 && r.IntN(one) != 0 || w.wrong != "" || !w.happens(e) {
				continue
			}
			order = append(order, e)
		}
		if w.wrong == "" {
			w.settles()
		}
		if have, known := wrong[w.wrong]; w.wrong != "" && len(wrong) < 12 && (!known || len(order) < len(have)) {
			wrong[w.wrong] = order
		}
	}
	for _, why := range slices.Sorted(maps.Keys(wrong)) {
		t.Errorf("%s, after: %s", why, strings.Join(shortestFollows(wrong[why]), "; "))
	}
}

func TestFollows_EveryOrderOfAFewEvents(t *testing.T) {''')
i=s.index('var everyFollowOrder = flag.Bool('); j=s.index('\n',i)
s=s[:i]+'''var (
	'''+s[i+4:j]+'''
	slowFollowOrders = flag.Int("slow-follow-orders", 4000, "how many random orders with slow saves to play on the list of topics")
	slowFollowSeed   = flag.Uint64("slow-follow-seed", 1, "the seed of the random orders with slow saves")
)'''+s[j:]
sub('	"maps"\n','	"maps"\n	"math/rand/v2"\n')
open(N+p,'w').write(s)
q='follows_restored_test.go'; t=open(N+q).read(); assert t.count('	"slices"\n	"testing"\n')==1; open(N+q,'w').write(t.replace('	"slices"\n	"testing"\n','	"slices"\n	"strings"\n	"testing"\n'))
