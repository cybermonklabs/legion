N='/legion/scratch/tmp/infra9024-r12.Vz7asB/topics/packages/envoy/nativeclient/'
def edit(p,subs):
    s=open(p if p.startswith('/') else N+p).read()
    for a,b,n in subs:
        assert s.count(a)==n,(p,s.count(a),a); s=s.replace(a,b)
    open(p if p.startswith('/') else N+p,'w').write(s)
edit('follows.go',[
('	restateTries int\n','	restateTries int\n	overtaken    int\n',1),
('''	f.closes(now)
	at := slices.IndexFunc''','''	f.closes(now)
	if f.isThrough(now) {
		f.overtaken = 0
	}
	at := slices.IndexFunc''',1),
])
edit('follows_recovery.go',[
('''		f.restateAt = now.Add(f.limits.spread(doubled(f.limits.repeat, f.restateTries-1, f.limits.repeatMost)))
	}
''','''		f.restateAt = now.Add(f.limits.spread(doubled(f.limits.repeat, f.restateTries-1, f.limits.repeatMost)))
	} else if f.call.number == 0 {
		f.pausesAfter(f.overtaken, now)
		f.overtaken++
	}
''',1),
('''		if whole.noLists > 0 {
			f.call.at = f.call.earliest(now.Add(f.limits.spread(doubled(f.limits.repeat, whole.noLists-1, f.limits.repeatMost))))
		}
		whole.noLists++
''','''		f.pausesAfter(whole.noLists, now)
		whole.noLists++
''',1),
('''func (f *follows) recovers(now time.Time) {
''','''func (f *follows) isThrough(now time.Time) bool {
	return f.isPassive() || f.state() == listRests && !f.goes(now) && !slices.ContainsFunc(f.changes, f.isHeld)
}

func (f *follows) pausesAfter(times int, now time.Time) {
	if times == 0 {
		return
	}
	at := f.call.earliest(now.Add(f.limits.spread(doubled(f.limits.repeat, times-1, f.limits.repeatMost))))
	if at.After(f.call.at) {
		f.call.at = at
	}
}

func (f *follows) recovers(now time.Time) {
''',1),
])
