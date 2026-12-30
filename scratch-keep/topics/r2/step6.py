import re
exec(open('/legion/scratch/tmp/core62/topics/r2/step5.py').read().split("edit('follows.go'")[0])
edit('follows_test.go',[
('	numbers []uint64\n	givenUp bool\n','	numbers []uint64\n	givenUp bool\n	losses  uint64\n',1),
('		a := w.serves(c.request)\n		c.made = &a\n','		a := w.serves(c.request)\n		c.made, c.losses = &a, w.losses\n',1),
('	toldRemovals   map[string]int\n','	toldRemovals   map[string]int\n	toldAgain      map[string]map[uint64]bool\n	overtaken      map[uint64]int\n	overtakenAt    map[uint64]time.Time\n',1),
('toldRemovals: map[string]int{},\n','toldRemovals: map[string]int{}, toldAgain: map[string]map[uint64]bool{},\n		overtaken: map[uint64]int{}, overtakenAt: map[uint64]time.Time{},\n',1),
('	if w.toldRemovals[t] > w.removals[t]+int(w.losses) {\n','	if w.toldRemovals[t] > w.removals[t]+len(w.toldAgain[t]) {\n',1),
('func (w *followWorld) isTakenOff(t string) {\n','''func (w *followWorld) mayTellAgain(losses uint64) {
	for t, told := range w.toldRemovals {
		if told > 0 && w.toldAgain[t] == nil {
			w.toldAgain[t] = map[uint64]bool{}
		}
		for loss := losses; told > 0 && loss < w.losses; loss++ {
			w.toldAgain[t][loss] = true
		}
	}
}

func (w *followWorld) isTakenOff(t string) {
''',1),
('		w.losses++\n','		w.losses++\n		w.mayTellAgain(w.losses - 1)\n',1),
('	isDefinite := a.Result != nil || a.Refusal.Code == native.SessionCallRefusalListTooLarge\n	isLast','	if a.Result != nil {\n		w.mayTellAgain(c.losses)\n	}\n	isDefinite := a.Result != nil || a.Refusal.Code == native.SessionCallRefusalListTooLarge\n	isLast',1),
('	if counts && list != nil {\n		w.lists','''	if counts && list != nil && a.Result.Status == native.SessionListStatusChanged && w.air == nil {
		for _, number := range c.numbers {
			w.overtaken[number]++
			w.overtakenAt[number] = w.now
		}
	}
	if counts && list != nil {
		w.lists''',1),
('	if w.asked && r.End == "" {\n','''	for _, t := range append(slices.Clone(r.Add), r.Remove...) {
		number := w.disk.pending[t].number
		if at, isOvertaken := w.overtakenAt[number]; isOvertaken && !r.Whole && w.overtaken[number] > 1 && w.now.Before(at.Add(5*time.Second)) {
			w.fails("the change of %s goes again without a pause after %d times \\"changed\\"", t, w.overtaken[number])
		}
	}
	if w.asked && r.End == "" {
''',1),
])
p=N+'follows_test.go'; s=open(p).read()
n=len(re.findall(r'\n(\t+)w\.core\.renewed\(w\.context, w\.now\)\n',s)); assert n==3,n
s=re.sub(r'\n(\t+)w\.core\.renewed\(w\.context, w\.now\)\n',r'\n\1w.core.renewed(w.context, w.now)\n\1clear(w.overtakenAt)\n',s)
s,n=re.subn(r'\n(\t+)w\.core\.connect\(event == "the rights change", w\.now\)\n',r'\n\1w.core.connect(event == "the rights change", w.now)\n\1clear(w.overtakenAt)\n',s); assert n==1
open(p,'w').write(s)
edit('../ARCHITECTURE.md',[('  The service alone counts the bytes of a call,','''  A list that others always overtake goes again at once after the first `changed` and then with growing pauses.
  The count ends only when no such list is owed any more, not at a sign-in that is stored in between: else two programs with different rights would store against each other without a pause.
  The service alone counts the bytes of a call,''',1)])
p='/legion/scratch/tmp/core62/topics/builds.py'; s=open(p).read()
a="for i in retired: out.pop(i,None)\n"; assert s.count(a)==1
s=s.replace(a,'''new('v46-28','14 FO18 | what the host answers after the end is taken',(F,'	if !f.asksHost {\\n		return\\n	}\\n',''))
new('v46-29','14 FO18 | a token that comes after the end is taken',(R,'func (f *follows) renewed(context string, now time.Time) {\\n	if f.state().isTheEnd() {\\n		return\\n	}\\n','func (f *follows) renewed(context string, now time.Time) {\\n'))
new('v46-30','14 FO18 | the word on a save that the end took back is still taken',(F,'	if !f.given || f.news[0].number != number {\\n','	if f.given && f.news[0].number != number {\\n'))
NOLISTS='		f.pausesAfter(whole.noLists, now)\\n'
put('v35-45',(R,NOLISTS,''))
put('v35-46',(R,NOLISTS,'		f.pausesAfter(max(whole.noLists, 1), now)\\n'))
OVERTAKEN='		f.pausesAfter(f.overtaken, now)\\n'
THROUGH='	if f.isThrough(now) {\\n		f.overtaken = 0\\n	}\\n'
new('v46-22','7 FO24 | a list that others overtake goes again at once each time',(R,OVERTAKEN,''))
new('v46-23','7 FO24 | the first changed brings a pause already',(R,OVERTAKEN,'		f.pausesAfter(f.overtaken+1, now)\\n'))
new('v46-24','7 FO24 | a sign-in between two tries begins the pauses anew',(F,'	f.sent.start = r.Start\\n','	f.sent.start = r.Start\\n	if r.Start || f.restate.is {\\n		f.overtaken = 0\\n	}\\n'))
new('v46-25','7 FO24 | each stored begins the pauses anew',(F,'	f.restateAt, f.restateTries = time.Time{}, 0\\n','	f.restateAt, f.restateTries, f.overtaken = time.Time{}, 0, 0\\n'))
new('v46-26','7 FO24 | the pauses outlive the list that they belong to',(F,THROUGH,''))
new('v46-27','7 FO24 | a new connection begins the pauses anew',(F,'	f.call.connected(now)\\n','	f.call.connected(now)\\n	f.overtaken = 0\\n'))
new('v46-21','6 | rights that come back pay for the list that is owed',(J,'	c.list.connect(changed, now)\\n','	c.list.connect(changed, now)\\n	if context == c.list.rights.context {\\n		c.list.owes.is, c.list.restate.is = false, false\\n	}\\n'))
'''+a)
import re as _r
s=_r.sub(r"new\('v46-21','6 \| a list is due only[^\n]*\n",'',s)
open(p,'w').write(s)
