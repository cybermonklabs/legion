import sys
exec(open('/legion/scratch/tmp/core62/topics/r2/step5.py').read().split("edit('follows.go'")[0])
if sys.argv[1]=='tests':
    s=open(N+'follows_restored_test.go').read()
    open(N+'follows_restored_test.go','w').write(s.rstrip('\n')+'''

func TestFollows_FO21_ATopicThatCameWithoutAWordIsToldOnceItIsGone(t *testing.T) {
	t.Parallel()
	for _, starts := range []bool{false, true} {
		t.Run(fmt.Sprintf("the program starts again %t", starts), func(t *testing.T) {
			t.Parallel()
			r := runsWith(t, savedList(10, topicB))
			r.brings("list start, on l1:10")
			r.hears(changedIn(7, 5, topicB, topicC))
			r.brings("save l2:5 [b c]", "list start, on l2:5")
			r.saves()
			if starts {
				r = runsWith(t, followRecord{followed: r.f.known.followed})
				r.brings("list start, on l2:5")
			}
			a := changedIn(7, 6, topicB)
			a.Status = native.SessionListStatusStored
			r.hears(a)
			r.brings("save l2:6 [b], off c changed_elsewhere")
		})
	}
	t.Run("both lists wait behind one save", func(t *testing.T) {
		t.Parallel()
		r := behindASlowSave(t, topicB)
		r.wishes(topicD, false)
		r.f.next(r.now)
		r.hears(changedIn(7, 5, topicB, topicC))
		r.f.next(r.now)
		r.isOvertaken(changedIn(7, 6, topicB), 5*time.Second)
		r.saves()
		if due := r.f.next(r.now); due.news == nil || len(due.news.takenOff)+len(due.news.takenOn) != 0 {
			t.Fatalf("%+v comes, want no word on C, which the host never had", due.news)
		}
	})
}
''')
    edit('follows_test.go',[('''			for _, number := range c.numbers {
				w.settled[number] = true
			}
''','''			for _, number := range c.numbers {
				w.settled[number] = true
				delete(w.overtaken, number)
			}
''',1)])
else:
    edit('follows.go',[('		case isAnswered && !follows, slices.Contains(was.untold, t), f.wished(t).ends:\n','		case isAnswered && !follows, f.wished(t).ends:\n',1)])
    p='/legion/scratch/tmp/core62/topics/builds.py'; s=open(p).read()
    a="NOLISTS='		f.pausesAfter(whole"; assert s.count(a)==1
    s=s.replace(a,"""new('v46-34','10 FO21 | a topic that came without a word goes without one too',(F,'		case isAnswered && !follows, f.wished(t).ends:\\n','		case isAnswered && !follows, slices.Contains(was.untold, t), f.wished(t).ends:\\n'))
"""+a); open(p,'w').write(s)
