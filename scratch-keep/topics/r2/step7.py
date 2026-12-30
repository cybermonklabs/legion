exec(open('/legion/scratch/tmp/core62/topics/r2/step5.py').read().split("edit('follows.go'")[0])
def within(p,start,subs):
    s=open(N+p).read(); assert s.count(start)==1,(p,start,s.count(start)); i=s.index(start); j=s.index('\n}\n',i)
    b=s[i:j]
    for a,c,n in subs:
        assert b.count(a)==n,(p,start,b.count(a),a); b=b.replace(a,c)
    open(N+p,'w').write(s[:i]+b+s[j:])
edit('follows.go',[
('	passive bool\n}\n','	passive bool\n	isOwed  bool\n}\n',1),
('	f.sent.topics = r.Add\n	return r\n','	f.sent.topics = r.Add\n	f.sent.isOwed = !f.sent.passive && (state != listRests || f.restate.is || len(r.Add)+len(r.Remove)+len(r.Saved) > 0)\n	return r\n',1),
])
edit('follows_recovery.go',[('	} else if f.call.number == 0 {\n','	} else if f.sent.isOwed && f.call.number == 0 {\n',1)])
edit('follows_rules_test.go',[('func (r *followRun) isRefused(','''func (r *followRun) isOvertaken(a native.SessionListResult, pause time.Duration) {
	r.Helper()
	r.hears(a)
	if at := r.now.Add(pause); r.f.call.at != at {
		r.Fatalf("the list goes again after %s, want %s", r.f.call.at.Sub(r.now), pause)
	}
	r.now = r.now.Add(pause)
}

func (r *followRun) isRefused(''',1)])
S='5*time.Second'
later=lambda a,p=S:(f'r.hears({a})',f'r.isOvertaken({a}, {p})',1)
R='follows_rules_test.go'; T='follows_restored_test.go'; O='follows_removal_test.go'; M='follows_mark_test.go'
within(R,'func TestFollows_FO23_EachForeignListNeedsAFreshTokenForAChange(',[('	for seq := uint64(13); seq < 17; seq += 2 {\n		foreign','	for i, pause := range []time.Duration{0, 5 * time.Second} {\n		seq := uint64(13 + 2*i)\n		foreign',1),later('foreign','pause')])
within(R,'func TestFollows_FO4_GoneEmptiesTheSavedList(',[later('changedIn(9, 6, topicA)')])
within(R,'func TestFollows_FO4_TheEmptyListCountsInItsOwnStayAndUntilTheNextList(',[later('changedIn(7, 6, topicC)')])
within(R,'func TestFollows_LO3_ALiveCopyOfAnotherLogSignsInAlsoWhileTheHostIsAsked(',[('''		r.brings("save l1:9 [c]", "list start")
		r.saves()
		r.hears(changedList("l2", 5, topicC))
''','''		r.brings("save l1:9 [c]", "list start")
		r.saves()
		r.isOvertaken(changedList("l2", 5, topicC), 5*time.Second)
''',1)])
within(R,'func TestFollows_FO21_AWishThatWasAnsweredBehindASlowSaveExplainsNothing(',[
('		brings(r, changedList("l1", 16, topicB))\n','		brings(r, changedList("l1", 16, topicB))\n		r.now = r.now.Add(5 * time.Second)\n',1),
('''		r.isRefused(native.SessionCallRefusalListTooLarge, 0)
		r.wishes(topicD, false)
		brings(r, changedList("l1", 14, topicB, topicC))
''','''		r.isRefused(native.SessionCallRefusalListTooLarge, 0)
		r.wishes(topicD, false)
		brings(r, changedList("l1", 14, topicB, topicC))
		r.now = r.now.Add(5 * time.Second)
''',1)])
within(T,'func TestFollows_FO6_OneLossIsToldOnce(',[('	if d = f.next(boxStart); d.news == nil','	if d = f.next(boxStart.Add(5 * time.Second)); d.news == nil',1),('want no second notice and the sign-in at once','want no second notice and the sign-in after 5 seconds',1)])
within(T,'func TestFollows_FO12_AStartDoesNotKnowWhatWentOutBefore(',[later('changedList("l1", 14, topicC, topicB)')])
within(T,'func TestFollows_FO21_AWaitingFollowHidesNoTimeAway(',[later('changedList("l1", 14, topicA, topicC)')])
within(T,'func TestFollows_FO12_AnEndThatDidNothingExplainsNoLaterList(',[later('changedList("l1", 14, topicA)')])
within(T,'func TestFollows_FO21_WhatATimeAwayIsToldBesideAnOwnFollow(',[('''		r.f.next(r.now)
		r.hears(changedList("l1", 14, topicB, topicC))
		r.f.next(r.now)
''','''		r.f.next(r.now)
		r.isOvertaken(changedList("l1", 14, topicB, topicC), 5*time.Second)
		r.f.next(r.now)
''',1)])
within(T,'func TestFollows_FO12_AListEndsWhatAnEarlierTryCanHaveBrought(',[later('changedList("l1", 14, topicB)')])
within(T,'func TestFollows_FO21_ARefusalTakesThePlaceOfALoss(',[later('changedList("l1", 14, topicB, topicC)')])
within(O,'func TestFollows_FO12_ARemovalIsToldOnce(',[('''"list add a, on l1:12")
		r.hears(changedList("l1", 13, topicC))
''','''"list add a, on l1:12")
		r.isOvertaken(changedList("l1", 13, topicC), 5*time.Second)
''',1)])
within(O,'func TestFollows_FO21_TheOwnNamesAreToldInNeitherDirection(',[later('changedList("l1", 14)'),later('changedList("l1", 9)','10*time.Second')])
within(O,'func TestFollows_FO21_ATopicThatWasAwayBehindASlowSaveIsToldAsBack(',[('r.hears(changedList("l1", 14, topicA, topicC))','r.isOvertaken(changedList("l1", 14, topicA, topicC), 5*time.Second)',2),later('changedList("l1", 14, topicC, topicA)')])
within(M,'func TestFollows_FO6_ALaterSaveHoldsUpNoSignIn(',[later('changedList("l1", 13, topicB)')])
within(M,'func TestFollows_FO6_AMarkedStartAsksTheHostAlsoWhileItsListWaits(',[('			if fails {\n				r.now = r.now.Add(5 * time.Second)\n','			r.now = r.now.Add(5 * time.Second)\n			if fails {\n',1)])
within('follows_cases_test.go','func TestFollows_TheHostHearsWhatAnotherProgramChanged(',[
('"another program follows C", "the list is answered", "the list is answered", "the host saves", "the host saves"}','"another program follows C", "the list is answered", "time passes", "the list is answered", "the host saves", "the host saves"}',1),
('"another program follows C", "the list is answered", "the list is answered", "time passes", "the host saves", "the host saves"}','"another program follows C", "the list is answered", "time passes", "the list is answered", "the host saves", "the host saves"}',1)])
within('follows_tries_test.go','func TestFollows_FO24_ThePausesEndWithTheirList(',[('	t.Run("a new connection tries at once, one time"','''	t.Run("a removal that is being told leaves a newer follow its pauses", func(t *testing.T) {
		t.Parallel()
		r := signedInWith(t, topicC)
		r.wishes(topicA, false)
		r.contends(4, contested("l1", "", topicC))
		r.hears(changedList("l1", 24, topicC))
		r.f.next(r.now)
		r.saves()
		r.beats("l1", 24, namesGone(topicA))
		r.f.next(r.now)
		r.f.next(r.now)
		r.saves()
		if got := r.contends(3, contested("l1", "", topicC)); !slices.Equal(got, []string{"20s", "30s", "30s"}) {
			t.Fatalf("the lists go after %v", got)
		}
	})
	t.Run("a query beside a follow that waits", func(t *testing.T) {
		t.Parallel()
		r := signedInWith(t, topicC)
		r.f.wishes(topicA, false, false, r.now)
		r.f.pending(topicA).at = r.now.Add(time.Minute)
		for seq := uint64(12); seq < 16; seq++ {
			r.beats("l1", seq)
			r.f.next(r.now)
			r.hears(changedList("l1", seq, topicC))
			r.f.next(r.now)
			r.saves()
		}
		r.wishes(topicD, false)
		isAnew(t, r)
	})
	t.Run("a new connection tries at once, one time"''',1)])
