import re
N='/legion/scratch/tmp/infra9024-r12.Vz7asB/topics/packages/envoy/nativeclient/'
def edit(p,subs):
    s=open(N+p).read()
    for a,b,n in subs:
        assert s.count(a)==n,(p,s.count(a),a); s=s.replace(a,b)
    open(N+p,'w').write(s)
def add(p,text): open(N+p,'a').write(text)
edit('follows_restored_test.go',[('''		{"a marked start without the saved base", true, func(f *follows) {
			f.hasSaved(t, f.hears(native.SessionListStatusStored, listIn("l1", 11, 0, topicC)))
			f.otherLog("l2")
			f.hears(native.SessionListStatusStored, listIn("l1", 12, 0, topicC))
		}, listIn("l2", 20, 0), true},
''','',1)])
edit('mailcore_loop_test.go',[
('''	w.reconnects("other")
	w.ends(true)
	w.answer(coreList(native.SessionListStatusStored, 130))
''','''	w.reconnects("other")
	w.ends(true)
	w.answer(coreList(native.SessionListStatusChanged, 130))
''',1),
('''			signsIn(w)
			if w.list == nil || !w.list.Start {
''','''			signsIn(w)
			if w.list != nil && !w.list.Start {
				w.passes(5 * time.Second)
			}
			if w.list == nil || !w.list.Start {
''',1)])
s=open(N+'follows_mark_test.go').read()
i=s.index('func TestFollows_FO12_NoOtherSaveHoldsTheQuestionToTheHost('); j=s.index('\n}\n',i)+3
s=s[:i]+'''func TestFollows_FO12_NoOtherSaveHoldsTheQuestionToTheHost(t *testing.T) {
	t.Parallel()
	r := signedInWith(t, topicB, topicC)
	r.beats("l1", 12)
	r.brings("list on l1:11")
	r.hears(changedList("l1", 12, topicB))
	r.brings("save l1:12 [b], off c changed_elsewhere")
	r.wishes(topicA, false)
	r.brings("list add a, on l1:12")
	r.hears(changedList("l1", 9, topicB))
	r.brings("asks the host")
}
'''+s[j:]
i=s.index('func TestFollows_LO11_TheHostIsAskedOnceNoRemovalEndsItsFollow('); j=s.index('\n}\n',i)+3
s=s[:i]+'''func TestFollows_LO11_TheHostIsAskedOnceNoRemovalEndsItsFollow(t *testing.T) {
	t.Parallel()
	for _, isWished := range []bool{false, true} {
		t.Run(fmt.Sprintf("the agent follows it once more %t", isWished), func(t *testing.T) {
			t.Parallel()
			r := signedInWith(t, topicC)
			r.beats("l1", 11, namesGone(topicC))
			r.brings("save l1:11 [], " + cGone)
			r.beats("l1", 5000000)
			r.brings("list on l1:11")
			r.hears(changedList("l1", 5000000, topicC))
			if isWished {
				r.follows(topicC, true)
			}
			r.brings()
			r.beats("l1", 9)
			r.brings("list on l1:5000000")
			r.hears(changedList("l1", 9))
			r.brings()
			r.saves()
			r.brings("save l1:5000000 [c], on c changed_elsewhere")
			r.saves()
			r.brings("asks the host")
			given := hostChange(topicC, false, 40)
			given.wasFollowed = true
			r.f.hostList([]followChange{given}, true, r.now)
			r.brings("save l1:9 [], on c changed_elsewhere")
			r.saves()
			r.brings("list add c, on l1:9")
		})
	}
}
'''+s[j:]
open(N+'follows_mark_test.go','w').write(s)
add('follows_restored_test.go','''
func TestFollows_FO21_WhatATimeAwayIsToldBesideAnOwnFollow(t *testing.T) {
	t.Parallel()
	misses := func(t *testing.T) (r *followRun, followed string) {
		r = behindASlowSave(t, topicB, topicC)
		r.wishes(topicD, false)
		r.f.next(r.now)
		r.hears(changedList("l1", 13, topicB))
		return r, r.wishes(topicC, false)
	}
	t.Run("the follow is stored while the topic is missing", func(t *testing.T) {
		t.Parallel()
		r, followed := misses(t)
		r.isRefused(native.SessionCallRefusalUnavailable, 1000)
		r.now = r.now.Add(time.Second)
		r.f.next(r.now)
		r.hears(storedList("l1", 14, topicB, topicC, topicD))
		r.saves()
		if due := r.f.next(r.now); due.news == nil || due.news.takenOn[topicC] != "" || !strings.Contains(saveText(due.news), followed) {
			t.Fatalf("%+v comes, want that C is followed and nothing else of it", due.news)
		}
	})
	t.Run("the topic is back before the follow is stored", func(t *testing.T) {
		t.Parallel()
		r, followed := misses(t)
		r.f.next(r.now)
		r.hears(changedList("l1", 14, topicB, topicC))
		r.f.next(r.now)
		r.hears(storedList("l1", 15, topicB, topicC, topicD))
		r.saves()
		if due := r.f.next(r.now); due.news == nil || due.news.takenOn[topicC] != changedElsewhere || !strings.Contains(saveText(due.news), followed) {
			t.Fatalf("%+v comes, want that C is back and that it is followed", due.news)
		}
	})
	t.Run("a try without an answer can have brought it", func(t *testing.T) {
		t.Parallel()
		r, _ := misses(t)
		r.f.next(r.now)
		r.now = r.now.Add(5 * time.Second)
		r.f.next(r.now)
		r.hears(changedList("l1", 14, topicB, topicC))
		r.saves()
		if due := r.f.next(r.now); due.news == nil || due.news.takenOn[topicC] != "" {
			t.Fatalf("%+v comes, want no word on C", due.news)
		}
	})
	t.Run("the service takes it off, with a reason", func(t *testing.T) {
		t.Parallel()
		r := behindASlowSave(t, topicB, topicC)
		r.wishes(topicD, false)
		r.f.next(r.now)
		r.hears(changedList("l1", 13, topicB))
		r.f.next(r.now)
		r.hears(withoutTopic(changedList("l1", 14, topicB), topicC))
		r.saves()
		if due := r.f.next(r.now); due.news == nil || due.news.takenOff[topicC] != closedWord {
			t.Fatalf("%+v comes, want the service's reason for C", due.news)
		}
	})
}

func TestFollows_MV2_ATopicThatTheAgentFollowsIsNoTopicWithoutAWord(t *testing.T) {
	t.Parallel()
	saved := savedList(10, topicC, topicA)
	saved.untold = []string{topicA}
	r := runsWith(t, saved)
	r.brings("list start, on l1:10")
	r.hears(storedList("l1", 11, topicC, topicA))
	r.brings("save l1:11 [c a]")
	r.saves()
	followed := r.wishes(topicA, false)
	r.brings("list add a, on l1:11")
	r.hears(storedList("l1", 12, topicC, topicA))
	r.brings("save l1:12 [c a], " + followed)
	r.saves()
	r.beats("l1", 12, wantsNames)
	r.brings("list start, on l1:12")
	a := storedList("l1", 13, topicC, topicA)
	a.Added, a.PathChangeSaved = []string{topicA}, "9.l1"
	r.hears(a)
	r.brings("save l1:13 [c a]")
}
''')
add('mailcore_loop_test.go','''
func TestMailCore_EN4_OnceTheEndIsOutNothingElseCounts(t *testing.T) {
	t.Parallel()
	isOut := func(t *testing.T) *coreCase {
		w := signedCore(t)
		w.hears(1)
		w.page(pageOf(1, 1))
		w.handles(nameOf(1))
		w.ends(true)
		w.c.list.letsEnd(w.now, time.Second)
		w.pump()
		if w.list == nil || w.list.End == "" {
			t.Fatalf("the list %+v goes, want the end", w.list)
		}
		return w
	}
	t.Run("the receipt that was out is answered", func(t *testing.T) {
		t.Parallel()
		w := isOut(t)
		receipts := len(w.receipts)
		w.confirmReceipt()
		if w.c.box.answered.Seq != 1 || len(w.receipts) != receipts || w.c.isBusy() {
			t.Fatalf("the answered place is %+v, %d receipts have gone since, the core is busy %t, want place 1 and nothing more", w.c.box.answered, len(w.receipts)-receipts, w.c.isBusy())
		}
	})
	t.Run("the host stops the program", func(t *testing.T) {
		t.Parallel()
		w := isOut(t)
		lists, receipts := len(w.lists), len(w.receipts)
		w.c.stops()
		w.passes(time.Second)
		if len(w.lists) != lists+1 || w.list.End == "" || len(w.receipts) != receipts || w.c.isBusy() {
			t.Fatalf("%d lists and %d receipts go, the core is busy %t, want the end once more and nothing else", len(w.lists)-lists, len(w.receipts)-receipts, w.c.isBusy())
		}
	})
	t.Run("a late first page", func(t *testing.T) {
		t.Parallel()
		w := newCoreCase(t, coreSaved(90))
		w.answer(coreList(native.SessionListStatusStored, 100))
		w.persist()
		if w.read == nil {
			t.Fatal("no read goes")
		}
		w.ends(true)
		w.c.list.letsEnd(w.now, time.Second)
		w.pump()
		p := pageOf(1, 1)
		p.HostHandled = &native.SessionHandled{}
		w.page(p)
		if w.c.hadPage || w.c.lastHandled != nil || len(w.given) != 0 {
			t.Fatalf("the page counts %t, hands on %+v and gives %d copies, want none of it", w.c.hadPage, w.c.lastHandled, len(w.given))
		}
	})
}
''')
