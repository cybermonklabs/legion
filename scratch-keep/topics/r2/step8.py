exec(open('/legion/scratch/tmp/core62/topics/r2/step5.py').read().split("edit('follows.go'")[0])
edit('follows_tries_test.go',[('	t.Run("a query is no list of the agent", func','''	t.Run("another program has named the removal, and nothing is left to send", func(t *testing.T) {
		t.Parallel()
		r := signedInWith(t, topicC, topicB)
		r.beats("l1", 11, namesGone(topicB))
		r.contends(4, func(seq uint64, _ *native.SessionListRequest) native.SessionListResult {
			return withoutTopic(changedList("l1", seq, topicC), topicB)
		})
		r.hears(changedList("l1", 24, topicC))
		r.brings("save l1:24 [c]")
		r.saves()
		r.now = r.now.Add(time.Minute)
		r.brings()
		r.wishes(topicA, false)
		isAnew(t, r)
	})
	t.Run("a query is no list of the agent", func''',1)])
p='/legion/scratch/tmp/core62/topics/builds.py'; s=open(p).read()
a="NOLISTS='		f.pausesAfter(whole"; assert s.count(a)==1
s=s.replace(a,"""MOST='	if len(f.saved) == 0 && !slices.ContainsFunc(f.changes, func(c *followChange) bool { return c.ends }) {\\n		f.most = 0\\n	}\\n'
new('v46-32','7 FO24 | only stored ends the pauses, not that nothing is left to send',(F,'	if f.isThrough(now) {\\n		f.overtaken = 0\\n	}\\n',''),(F,MOST,MOST+'	if f.isThrough(now) {\\n		f.overtaken = 0\\n	}\\n'))
"""+a); open(p,'w').write(s)
