import sys
exec(open('/legion/scratch/tmp/core62/topics/r2/step5.py').read().split("edit('follows.go'")[0])
if sys.argv[1]=='tests':
    s=open(N+'follows_removal_test.go').read()
    open(N+'follows_removal_test.go','w').write(s.rstrip('\n')+'''

func TestFollows_FO12_ARemovalIsNewerThanAListThatStillWaitsForTheHost(t *testing.T) {
	t.Parallel()
	r := signedInWith(t, topicC)
	r.beats("l1", 9)
	r.brings("list on l1:11")
	r.hears(changedList("l1", 9, topicC))
	r.brings("asks the host")
	r.beats("l1", 5, namesGone(topicC))
	r.brings("save l1:11 [], " + cGone)
	r.saves()
	r.f.hostList(nil, true, r.now)
	r.brings("save l1:9 []", "list saved c, on l1:9")
	r.saves()
	r.hears(withoutTopic(changedList("l1", 5), topicC))
	r.brings("asks the host")
	r.f.hostList(nil, true, r.now)
	r.now = r.now.Add(5 * time.Second)
	r.brings("save l1:5 []", "list saved c, on l1:5")
	r.saves()
	r.hears(changedList("l1", 6, topicC))
	r.brings("save l1:6 [c], on c changed_elsewhere")
}
''')
    edit('follows_test.go',[('	clear(w.overtakenAt)\n	w.core.connect(true, w.now)\n','	clear(w.overtaken)\n	clear(w.overtakenAt)\n	w.core.connect(true, w.now)\n',1)])
else:
    edit('follows.go',[('''	n := followNews{list: &has}
	f.hearsRemovals(&n, h.list, h.saves, native.SessionListRequest{})
''','''	n, list := followNews{list: &has}, h.list
	if a := f.adoption; a != nil && a.result.List.LogID == list.logID {
		list.seq = max(list.seq, a.result.List.ListSeq)
	}
	f.hearsRemovals(&n, list, h.saves, native.SessionListRequest{})
''',1)])
    edit('../ARCHITECTURE.md',[('  Where no list is in force a heartbeat names no removal,','  A heartbeat goes out after the answer whose list still waits for the host, so a removal that it names is newer than that list, whatever their numbers say.\n  Where no list is in force a heartbeat names no removal,',1)])
    p='/legion/scratch/tmp/core62/topics/builds.py'; s=open(p).read()
    a="NOLISTS='		f.pausesAfter(whole"; assert s.count(a)==1
    s=s.replace(a,"""new('v46-33','10 FO12 | a list that waited for the host ends a removal that a heartbeat has named since',(F,'		list.seq = max(list.seq, a.result.List.ListSeq)\\n','		list.seq = max(list.seq, 0)\\n'))
"""+a); open(p,'w').write(s)
