N='/legion/scratch/tmp/infra9024-r12.Vz7asB/topics/packages/envoy/nativeclient/'
def edit(p,subs):
    s=open(p if p.startswith('/') else N+p).read()
    for a,b,n in subs:
        assert s.count(a)==n,(p,s.count(a),a); s=s.replace(a,b)
    open(p if p.startswith('/') else N+p,'w').write(s)
edit('follows.go',[
('''	case state == listWaitsToEnd && !f.sent.stale && (f.sent.start || f.owes.is) && a.Result != nil && a.Result.Status == native.SessionListStatusStored && a.Result.List != nil:
		f.isSignedIn(number, a.Result.List)
		f.tries = nil
		return
''','',1),
('''	case state == listWaitsToEnd && (a.Refusal == nil || a.Refusal.Code == native.SessionCallRefusalListTooLarge):
''','''	case state == listWaitsToEnd && (a.Refusal == nil || a.Refusal.Code == native.SessionCallRefusalListTooLarge):
		if r := a.Result; r != nil && r.Status == native.SessionListStatusStored && r.List != nil && !f.sent.stale {
			f.isSignedIn(number, r.List)
		}
''',1),
('	if f.state().isTheEnd() || n.list == nil && len(n.answered) == 0','	if n.list == nil && len(n.answered) == 0',1),
])
edit('follows_test.go',[
('	if w.toldRemovals[t] > w.removals[t] {\n','	if w.toldRemovals[t] > w.removals[t]+int(w.losses) {\n',1),
])
open(N+'follows_restored_test.go','a').write('''
func TestFollows_FO21_AnOwnFollowThatIsStoredIsNoOneElses(t *testing.T) {
	t.Parallel()
	r := behindASlowSave(t, topicB)
	r.wishes(topicD, false)
	r.f.next(r.now)
	r.hears(changedList("l1", 13, topicB, topicC))
	followed := r.wishes(topicC, false)
	r.isRefused(native.SessionCallRefusalUnavailable, 1000)
	r.now = r.now.Add(time.Second)
	r.f.next(r.now)
	r.hears(storedList("l1", 14, topicB, topicC, topicD))
	r.saves()
	if due := r.f.next(r.now); due.news == nil || len(due.news.takenOn) != 0 || !strings.Contains(saveText(due.news), followed) {
		t.Fatalf("%+v comes, want that C is followed and nothing else of it", due.news)
	}
}

func TestFollows_FO12_AListEndsWhatAnEarlierTryCanHaveBrought(t *testing.T) {
	t.Parallel()
	r := behindASlowSave(t, topicB, topicC)
	r.wishes(topicD, false)
	r.f.next(r.now)
	r.hears(changedList("l1", 13, topicB))
	r.wishes(topicC, false)
	r.f.next(r.now)
	r.now = r.now.Add(5 * time.Second)
	r.f.next(r.now)
	r.hears(changedList("l1", 14, topicB))
	r.f.next(r.now)
	r.hears(changedList("l1", 15, topicB, topicC))
	r.saves()
	if due := r.f.next(r.now); due.news == nil || due.news.takenOn[topicC] != changedElsewhere {
		t.Fatalf("%+v comes, want that C is back: list 14 shows that no earlier try had brought it", due.news)
	}
}

func TestFollows_FO18_AHeartbeatAfterTheEndTellsNothing(t *testing.T) {
	t.Parallel()
	r := signedInWith(t, topicC)
	r.f.held = true
	r.f.end(r.now.Add(20 * time.Second))
	r.beats("l1", 11, namesGone(topicC))
	r.brings()
}
''')
open(N+'mailcore_loop_test.go','a').write('''
func TestMailCore_EN4_ASignInThatNeverGoesHoldsNoPage(t *testing.T) {
	t.Parallel()
	w := signedCore(t)
	w.hears(1)
	w.page(pageOf(1, 1))
	w.handles(nameOf(1))
	receipts := len(w.receipts)
	w.reconnects("ours")
	at := listAt(100)
	w.c.beats(followBeat{list: listNumber{at.LogID, at.ListSeq}, write: at.Write, answers: w.c.list.answers, names: true, sent: w.now}, boxBeat{at: w.now, store: storeOne, newest: 1}, w.now)
	w.c.settles()
	w.ends(true)
	if w.list != nil && w.list.Start {
		t.Fatalf("the sign-in %+v has gone, want one that is due and does not go", w.list)
	}
	w.passes(5 * time.Second)
	if w.read == nil {
		t.Fatal("no page is read for the receipt that waits")
	}
	w.page(pageOf(1, 1))
	if len(w.receipts) != receipts+1 {
		t.Fatalf("%d receipts have gone, want one more", len(w.receipts)-receipts)
	}
}
''')
edit('/legion/scratch/tmp/core62/topics/builds.py',[
("put('v38-35',(F,'		if isAnswered {\\n			had = follows\\n		}\\n','		if isAnswered {\\n			had = follows || !follows\\n		}\\n'))\n","retire('v38-35','no answer names a topic on its list that it refuses or ends, so there is nothing to explain wrongly')\n",1),
("put('topics-251',(F,'	if f.state().isTheEnd() || n.list == nil &&','	if n.list == nil &&'))\n","retire('topics-251','after the end nothing calls `tell`: each way to it asks for the state first')\n",1),
("new('v46-5','14 EN4 | a sign-in that is stored after the end counts for nothing',(F,'		f.isSignedIn(number, a.Result.List)\\n		f.tries = nil\\n		return\\n','		f.tries = nil\\n		return\\n'))","new('v46-5','14 EN4 | a sign-in that is stored after the end counts for nothing',(F,'			f.isSignedIn(number, r.List)\\n		}\\n		f.tries','			_ = r\\n		}\\n		f.tries'))",1),
])
