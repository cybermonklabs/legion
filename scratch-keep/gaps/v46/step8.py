"""step8.py : the broken builds on the record without the row's states, and those of the two causes."""
G='/legion/scratch/tmp/core62/gaps/'
told="c.id != \"\" && c.Seq > m.answered.Seq"
FORG="k.end != endHandled && !m.isNew(id, isHeld) ||"
HOLD="		if k.end != endNone {\\n			continue\\n		}\\n		if seq := k.numberIn(m.store); seq != 0 && (lowest"
new={
"rec-4":f"b('rec-4','8 N3 | a refused message is forgotten',(R,'{FORG}','k.end == endNone && !m.isNew(id, isHeld) ||'))",
"rec-7":"b('rec-7','4 | a page lets go of a message that the host has',(R,'		if !m.isNew(id, isHeld) {\\n','		if k.end != endNone {\\n'))",
"rec-8":"b('rec-8','4 | what is only heard of owes no read',(R,'seq != 0 && seq <= number && m.isNew(id, isHeld) {\\n			return true','seq != 0 && seq <= number && m.isNew(id, isHeld) {\\n			return false'))",
"rec-10":"b('rec-10','HB13 | a handled message of the mailbox before does not count at the host',(R,'if k.isHad && c.store == m.store','if k.isHad && k.end == endNone && c.store == m.store'))",
"rec-12":f"b('rec-12','4 | a message that is only heard of holds no place',(R,'	for _, k := range m.known {{\\n{HOLD}','	for id, k := range m.known {{\\n{HOLD.replace('k.end != endNone','k.end != endNone || m.isOpen != nil && !m.isOpen(id)')}'),(R,'	hostHad uint64\\n','	hostHad uint64\\n	isOpen  func(string) bool\\n'))",
"rec-13":f"b('rec-13','4 RC7 | an open refusal holds no place',(I,'	b.refusals[i.key] = &boxRefusal{{','	b.isRefused(i.key)\\n	b.refusals[i.key] = &boxRefusal{{'))",
"rec-14":"b('rec-14','4 | a finished copy is no place before one that is open',(R,'if m.isPlace(k, c) && at.Seq < c.Seq','if false && at.Seq < c.Seq'))",
"rec-21":f"b('rec-21','4 | a late copy between the answered place and the number says nothing',(M,'{told}','c.id != \"\" && c.Seq > m.number.Seq'))",
"rec-22":f"b('rec-22','4 | a late copy at or below the answered place holds it',(M,'{told}','c.id != \"\"'))",
"rec-23":f"b('rec-23','LV11 | the entry of a gap counts as a message',(M,'!c.isGap && {told}','{told}'))",
"rec-31":None,"rec-32":None,
"rec-41":"b('rec-41','4 | a read is owed as long as the hold lasts, also for a number that no page has reached',(R,'seq != 0 && seq <= number && m.isNew(id, isHeld) {','seq != 0 && m.isNew(id, isHeld) {'))",
"rec-42":"b('rec-42','2 LV11 | the entry of a gap in another mailbox counts as a message there',(M,'		if !c.isGap && c.id != \"\" {\\n			m.isTold(c.id, c.store','		if c.id != \"\" {\\n			m.isTold(c.id, c.store'))",
"rec-53":"b('rec-53','HB13 | a \"not now\" takes the number at the host back',(I,'		b.hears(seq)\\n	}\\n	i.state = putOff\\n','		b.hears(seq)\\n		b.known[i.key].isHad = false\\n	}\\n	i.state = putOff\\n'))",
}
p=G+'v46/builds.py'; L=open(p).read().split('\n'); out=[]; done=set()
for l in L:
    i=next((i for i in new if l.startswith("b('"+i+"',")),None)
    if i is None: out.append(l); continue
    done.add(i)
    if new[i]: out.append(new[i])
assert done==set(new),set(new)-done
t='\n'.join(out); a="sys.path.insert(0,G+'v46'); import older_builds as O"; assert t.count(a)==1
t=t.replace(a,'''b('rev-1','4 RC8 | a number that was only heard of is named as handled',(R,'		if !c.isShown {\\n			continue\\n		}\\n		if h','		if h'))
b('rev-2','4 RD14 | a number that was only heard of is a place',(R,'k.end == endHandled && c.isShown || k.end == endRefused','k.end != endNone'))
b('rev-3','4 NF7 | a refused message gives only the numbers that were shown',(R,'k.end == endHandled && c.isShown || k.end == endRefused','k.end != endNone && c.isShown'))
b('rev-4','4 RD14 | a forgotten message leaves a place that no page has shown',(R,'k.end == endHandled && c.isShown {\\n				m.takesPlace','k.end == endHandled {\\n				m.takesPlace'))
b('rev-5','2 | a copy without an id gets a record',(M,'!c.isGap && c.id != "" && c.Seq > m.answered.Seq','!c.isGap && c.Seq > m.answered.Seq'))
b('rev-6','2 | a copy without an id gets a record in another mailbox',(M,'		if !c.isGap && c.id != "" {\\n','		if !c.isGap {\\n'))
b('rev-7','1 5 | the answered place only rises',(M,'	m.answered = at\\n}','	if at.Seq > m.answered.Seq {\\n		m.answered = at\\n	}\\n}'))
b('rev-8','4 RC8 | a dropped copy without its log place takes the known one',(R,'			heard.spot, heard.isShown = k.copies[i].spot, true\\n','			heard.isShown = true\\n'))
b('rev-9','2 | a mailbox that comes back forgets the highest number known there',(M,'spot{}, spot{}, m.highestHeardOf(isHeld), 0','spot{}, spot{}, 0, 0'))
b('rev-10','2 | the page that names the mailbox ends the word about a number above it',(M,'!m.rests() && !hasMoved','!m.rests()'))
b('rev-11','4 | what waits for the answer to a refusal is only heard of',(I,'	return b.refusals[id] != nil || slices.ContainsFunc','	return slices.ContainsFunc'))
b('rev-12','4 | what stands in the row is only heard of',(I,'return i.copy != nil && i.key == id })','return false && i.key == id })'))
b('rev-13','9 | a gap that a list answer has saved is confirmed once more after the word of the host',(I,'		if !b.isSaved(i) {\\n','		if true {\\n'))
b('rev-14','9 | a "not now" puts a saved gap off',(I,'	if word == boxNotNow && !b.isSaved(i) {\\n','	if word == boxNotNow {\\n'))
b('rev-15','9 | a saved gap in the row holds the end of the read',(I,'i.gap.Session == b.session && !b.isSaved(i)','i.gap.Session == b.session'))
'''+a)
open(p,'w').write(t)
p=G+'v46/older_builds.py'; t=open(p).read()
def q(a,b,n=1):
    global t; assert t.count(a)==n,(t.count(a),a); t=t.replace(a,b)
q("told='	if !c.isGap && c.Seq > m.answered.Seq {\\n'","told='	if !c.isGap && c.id != \"\" && c.Seq > m.answered.Seq {\\n'")
q("k != nil && k.state.hasEnded() {","k != nil && k.end != endNone {")
q("(k == nil || !k.state.hasEnded()) {","(k == nil || k.end == endNone) {")
q("c.Seq > m.number.Seq && !m.isNew(c.id) {","c.Seq > m.number.Seq && !m.isNew(c.id, isHeld) {")
q("(R,'	return k == nil || k.state == messageHeardOf\\n','	return k == nil || k.state == messageHeardOf || k.state == messageIsRefusing && k.numberIn(m.store) == 0\\n')","(I,'	return b.refusals[id] != nil || slices.ContainsFunc','	return b.refusals[id] != nil && b.refusals[id].store == b.store || slices.ContainsFunc')")
q("m.answered, m.stands, m.reach, m.sentMost = spot{}, spot{}, 0, 0','m.answered, m.stands, m.reach = spot{}, spot{}, 0'","m.answered, m.stands, m.reach, m.sentMost = spot{}, spot{}, m.highestHeardOf(isHeld), 0','m.answered, m.stands, m.reach = spot{}, spot{}, m.highestHeardOf(isHeld)'")
q("m.answered, m.stands, m.reach, m.sentMost = spot{}, spot{}, 0, 0','m.stands, m.reach, m.sentMost = spot{}, 0, 0'","m.answered, m.stands, m.reach, m.sentMost = spot{}, spot{}, m.highestHeardOf(isHeld), 0','m.stands, m.reach, m.sentMost = spot{}, m.highestHeardOf(isHeld), 0'")
q("'	for _, c := range k.copies {\\n		if h := m.handled;','	for _, c := range k.copies {\\n		if c.store != m.store {\\n			continue\\n		}\\n		if h := m.handled;'","'		if !c.isShown {\\n			continue\\n		}\\n','		if !c.isShown || c.store != m.store {\\n			continue\\n		}\\n'")
q("'k.state != messageHeardOf && k.state != messageIsHandled ||','k.state != messageIsHandled ||'","'k.end != endHandled && !m.isNew(id, isHeld) ||','k.end != endHandled ||'")
q("'		if seq == 0 {\\n			b.becomes','		if seq == 0 && false {\\n			b.becomes'","'		if seq == 0 {\\n			b.items','		if seq == 0 && false {\\n			b.items'")
open(p,'w').write(t)
