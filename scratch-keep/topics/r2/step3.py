N='/legion/scratch/tmp/infra9024-r12.Vz7asB/topics/packages/envoy/nativeclient/'
def edit(p,subs):
    s=open(N+p).read()
    for a,b,n in subs:
        assert s.count(a)==n,(p,s.count(a),a); s=s.replace(a,b)
    open(N+p,'w').write(s)
edit('follows.go',[
('''func (c *followChange) didNothing(carried []uint64) {
	for i := range c.before {
		c.before[i].didNothing(carried)
	}
	if c.tries > 0 && slices.Contains(carried, c.number) {
		c.tries--
	}
}
''','''func (c *followChange) countsTry(carried []uint64, by int) {
	for i := range c.before {
		c.before[i].countsTry(carried, by)
	}
	if slices.Contains(carried, c.number) {
		c.tries = max(0, c.tries+by)
	}
}
''',1),
('''			if slices.Contains(f.sent.changes, c.number) {
				c.tries++
			}
''','''			c.countsTry(f.sent.changes, 1)
''',1),
('	f.tries = slices.DeleteFunc(f.tries, func(s followSent) bool { return !s.start })\n}\nfunc','	f.tries = slices.DeleteFunc(f.tries, func(s followSent) bool { return !s.start && !f.owes.is })\n}\nfunc',1) if '}\nfunc (f *follows) closes' in open(N+'follows.go').read() else
('	f.tries = slices.DeleteFunc(f.tries, func(s followSent) bool { return !s.start })\n','	f.tries = slices.DeleteFunc(f.tries, func(s followSent) bool { return !s.start && !f.owes.is })\n',1),
('	if f.state() != listWaitsToEnd || f.held || len(f.tries) > 0 && now.Before(f.endsBy) {\n','	if f.state() != listWaitsToEnd || f.held || f.isASignInOut() && now.Before(f.endsBy) {\n',1),
('func (f *follows) closes(now time.Time) {','''func (f *follows) isASignInOut() bool {
	return slices.ContainsFunc(f.tries, func(s followSent) bool { return s.start })
}

func (f *follows) closes(now time.Time) {''',1),
('	case state == listWaitsToEnd && !f.sent.stale && f.sent.start && a.Result != nil','	case state == listWaitsToEnd && !f.sent.stale && (f.sent.start || f.owes.is) && a.Result != nil',1),
])
edit('follows_recovery.go',[
('		c.didNothing(f.sent.changes)\n','		c.countsTry(f.sent.changes, -1)\n',1),
('		cannotRead: state.isTheEnd() && f.owes.is,\n		awaitsList: state == listWaitsToEnd && len(f.tries) > 0,\n','''		cannotRead: state.isTheEnd() && f.owes.is && (state == listEnds || len(f.tries) == 0),
		awaitsList: state == listWaitsToEnd && f.isASignInOut(),
''',1),
])
edit('follows_restored_test.go',[('	r.hears(a)\n	r.brings("save l1:13 [c a]")\n','	r.hears(a)\n	r.brings("save l1:13 [c a]", "list saved a, on l1:13")\n',1)])
edit('mailcore_loop_test.go',[
('''			if w.list != nil && !w.list.Start {
				w.passes(5 * time.Second)
			}
			if w.list == nil || !w.list.Start {
				t.Fatalf("the list %+v goes, want a sign-in", w.list)
			}
''','''			if w.list == nil {
				t.Fatal("no list goes")
			}
''',1),
('''names: true, sent: w.now}, boxBeat{at: w.now, store: storeOne, newest: 1}, w.now)
			w.pump()
		},
''','''names: true, sent: w.now}, boxBeat{at: w.now, store: storeOne, newest: 1}, w.now)
			w.passes(5 * time.Second)
			if w.list == nil || !w.list.Start {
				w.t.Fatalf("the list %+v goes, want a sign-in for the names", w.list)
			}
		},
''',1)])
edit('follows_test.go',[
('	carries []uint64\n','	carries []uint64\n	numbers []uint64\n',1),
('	w.out = append(w.out, w.air)\n','''	for _, t := range append(slices.Clone(r.Add), r.Remove...) {
		w.air.numbers = append(w.air.numbers, w.disk.pending[t].number)
	}
	w.out = append(w.out, w.air)
''',1),
('''		for _, number := range c.carries {
			w.given[number] = false
		}
''','',1),
('	list := (*native.SessionList)(nil)\n	if a.Result != nil {\n','''	if isDefinite {
		for _, number := range c.numbers {
			w.given[number] = false
		}
	}
	list := (*native.SessionList)(nil)
	if a.Result != nil {
''',1),
])
