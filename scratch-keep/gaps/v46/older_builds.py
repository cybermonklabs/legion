"""older_builds.py : one answer for each older build whose text is gone: a new text, the build that covers it, or why the rule is gone.
Run from builds.py, with b(), R, M, I and G."""
import json
SAME={
'mailbox34-49':('mailbox34-38','a higher answer replaces the own place'),
'v39-24':('rec-30','a receipt confirms a gap before its list is saved. The clause that this build took out did nothing beside `owedGaps`, so it is gone'),
'mailbox34-25':('rev-15','a gap that a list answer has saved holds the end while the host has it'),
'mailbox34-42':('rec-11','the end of a page stays a place after its copy has come to light'),
'mailbox34-45':('rec-5','what was dropped and is only heard of holds the place for ever'),
'mailbox34-46':('rec-16','places at or below the answered one are kept for ever'),
'mailbox34-56':('rec-22','a copy at or below the answered place holds it'),
'mailbox34-60':('rec-1','a second number in the same mailbox changes the one that holds and is refused'),
'mailbox34-61':('mailbox34-53','a dropped live copy gives no number, so a refusal gets none either'),
'F14-wait':('rec-48','the read after a recovery goes in spite of a named wait'),
'v39-rc6-1':('rec-16','each own place is kept for ever'),
'v39-rc6-2':('rec-17','another mailbox keeps the own places'),
'v39-rc6-3':('rec-15','a message that was confirmed and is forgotten leaves no place'),
'v39-6':('rec-25','a dropped page says no numbers'),
'v39-10':('mailbox34-53','a dropped live copy says no number'),
'v39-13':('rec-26','an id goes although a read is still owed'),
'v39-14':('rec-25','a dropped page says no numbers, for a finished message too'),
'v39-20':('rec-3','a handled message forgets its number of the mailbox that comes back'),
'v39-22':('rec-29','a gap that comes back is not confirmed again'),
'v39-27':('mailbox34-59','a refusal goes out under the number of the mailbox that was left'),
'v44-2':('rec-10','a handled message of the mailbox before does not count at the host'),
}
GONE={
'mailbox34-40':'Rules 1 and 5 now want the opposite: the answered place falls with a lower answer. `rev-7` checks that.',
'mailbox34-43':'A page end and a copy no longer share one list, so neither can take the other\'s entry. The hold comes from the records alone (rule 4).',
'mailbox34-47':'A page end stands in `places`, and nothing there can hold the place: only a record can. There is no line left to break (rule 4).',
'v39-11':'Rule 1 now wants the opposite: the numbers of a mailbox that was left stay, "also if another mailbox seemed to be the present one in between". `rec-3` checks that.',
'v39-25':'Rule 9 now wants the opposite: the id of a saved gap is kept while the program runs. `rec-28` checks that.',
}
def add(b,R,M,I):
    told='	if !c.isGap && c.id != "" && c.Seq > m.answered.Seq {\n'
    b('mailbox34-8','4 RD14 | a page that does not name the mailbox proves the end',(M,'	if named {\n		m.passes(','	{\n		m.passes('))
    b('mailbox34-41','4 HB12 | the end of a page is no place',(M,'	if through.Seq != 0 {\n		m.takesPlace(through)\n	}\n',''))
    b('mailbox34-44','1 | a new reading forgets what is finished',(M,'	m.reading, m.number = noReading, spot{}\n','	m.reading, m.number = noReading, spot{}\n	m.forgets(^uint64(0), func(string) bool { return false })\n'))
    b('mailbox34-53','1 RC15 | the number of a dropped live copy is forgotten',(M,told,'	if false {\n'))
    b('mailbox34-54','1 RC15 | the number of a dropped live copy is kept for a finished message alone',(M,told,'	if k := m.known[c.id]; !c.isGap && c.Seq > m.answered.Seq && k != nil && k.end != endNone {\n'))
    b('mailbox34-55','1 RC15 | the number of a dropped live copy is kept for an unfinished message alone',(M,told,'	if k := m.known[c.id]; !c.isGap && c.Seq > m.answered.Seq && (k == nil || k.end == endNone) {\n'))
    b('mailbox34-57','2 | a dropped live copy of a known message moves the number',(M,told,'	if !c.isGap && c.Seq > m.number.Seq && !m.isNew(c.id, isHeld) {\n		m.number = c.spot\n	}\n'+told))
    b('mailbox34-58','13 LO1 | a refusal of the mailbox before does not keep the message from the host',(I,'	return b.refusals[id] != nil || slices.ContainsFunc','	return b.refusals[id] != nil && b.refusals[id].store == b.store || slices.ContainsFunc'))
    b('mailbox34-59','13 LO1 | a refusal goes out under the number of the mailbox before',(I,'Seq: seq, Reason: r.reason,','Seq: b.known[id].copies[0].Seq, Reason: r.reason,'))
    b('mailbox34-62','2 LV12 | a live copy of another mailbox gives its number in the present one',(M,'m.isTold(c.id, c.store, c.spot, read)','m.isTold(c.id, m.store, c.spot, read)'))
    b('v35-3','5 | a new mailbox keeps the highest place sent',(M,'m.answered, m.stands, m.reach, m.sentMost = spot{}, spot{}, 0, 0','m.answered, m.stands, m.reach = spot{}, spot{}, 0'))
    b('mailbox34-50','13 | the answered place outlives its mailbox',(M,'m.answered, m.stands, m.reach, m.sentMost = spot{}, spot{}, 0, 0','m.stands, m.reach, m.sentMost = spot{}, 0, 0'))
    b('F14','3 RD11 | the read after a recovery waits for an older pause',(I,'b.read.tries, b.read.at = 0, b.read.until','b.read.tries = 0'))
    b('core-end-refusal','14 EN1 | the end does not wait for a refusal',(I,'	for id := range b.refusals {\n		if b.numberOf(id) != 0 {\n			return true\n		}\n	}\n	_, owes','	_, owes'))
    b('F4','5 RC8 | a message handled after its mailbox was left is not named',(R,'		if !c.isShown {\n			continue\n		}\n','		if !c.isShown || c.store != m.store {\n			continue\n		}\n'))
    b('F5-mail','11 RD8 | the answer to an older heartbeat frees a refused read',(I,'	switch {\n	case h.store == b.store:\n','	b.freed(now)\n	switch {\n	case h.store == b.store:\n'))
    b('v38-5','13 HB6 | a heartbeat from before a move brings the old mailbox back',(I,'	case h.at.Before(b.enteredAt), !b.until','	case !b.until'))
    b('v38-7','11 HB4 | the pause of a receipt grows on after other_mailbox',(I,'		b.receipt.tries = 0\n		b.otherStore','		b.otherStore'))
    b('v38-19','13 LO1 | a "not now" holds the read of the next mailbox',(I,'b.enteredAt, b.restUntil = now, time.Time{}','b.enteredAt = now'))
    b('v39-3','5 | an old answer counts after a page with a lower place',(I,'		if b.shown != 0 && b.shown <= place.Seq {\n			place = b.placeBelow(b.shown)\n		}\n',''))
    b('v39-7','4 | a dropped page takes no place back',(M,'named && after == nil && isPresent {','named && after == nil && isPresent && false {'))
    b('v39-8','4 | a dropped page behind a number takes the place back',(M,'named && after == nil && isPresent {','named && isPresent {'))
    b('v39-9','4 | a dropped page of another mailbox takes the place back',(M,'named && after == nil && isPresent {','named && after == nil {'))
    b('v39-12','1 | what was only heard of stays known after the answered place has passed it',(R,'k.end != endHandled && !m.isNew(id, isHeld) ||','k.end != endHandled ||'))
    b('v39-15','11 RD13 | a wait that a dropped first page names holds each mailbox',(I,'		if b.store == "" {\n			b.enters(a.Result.MailboxID)\n		}\n		b.pageIsDropped(','		b.pageIsDropped('),(I,'		if b.store == a.Result.MailboxID {\n','		if b.store == "" || b.store == a.Result.MailboxID {\n'))
    b('v39-19','1 | the numbers of a mailbox go when it is left',(R,'{ m.store, m.places, m.hostHad = store, nil, 0 }','{\n	m.store, m.places, m.hostHad = store, nil, 0\n	for _, k := range m.known {\n		k.copies = slices.DeleteFunc(k.copies, func(c messageCopy) bool { return c.store != store })\n	}\n}'))
    b('v39-21','9 | an answer clears a gap that a page still names',(I,'		b.sent.Gaps = slices.DeleteFunc(slices.Clone(b.sent.Gaps), func(told native.SessionGapID) bool { return told.GapID == g.GapID })\n',''))
    b('v39-30','13 | a "not now" for a copy that the new mailbox has not shown holds the mail',(I,'		if seq == 0 {\n			b.items','		if seq == 0 && false {\n			b.items'))
    b('v39-32','2 LV12 | a full row holds the read for another mailbox',(I,'b.reading == readingAgain || isForOther || b.isFree(now)','b.reading == readingAgain || b.isFree(now)'))
    b('v39-33','2 LV12 | a "not now" holds the read for another mailbox',(I,'now.Before(b.restUntil) && !isForOther ||','now.Before(b.restUntil) ||'))
    b('v39-34','3 | the numbers of a dropped page are not heard of',(M,'		if isPresent {\n			m.hears(c.Seq)\n		}\n',''))
    b('v39-39','13 | a "not now" goes by the number of the mailbox that was left',(I,'		seq := b.numberOf(i.key)\n','		seq := i.copy.Seq\n'))
    b('F3','3 RD5 | a new connection shortens the pause',(I,'	b.online, b.restUntil = true, time.Time{}\n','	b.online, b.restUntil = true, time.Time{}\n	clear(b.pauses)\n'))
    b('v39-18','1 RD14 | the page of a try that was given up is heard',(I,'	if a == nil || !b.read.ends(number) {\n		return false, nil\n	}\n	learned :=','	if a != nil && a.Result != nil && b.read.number != number {\n		b.pageIsDropped(*a.Result, b.readAfter, b.calls)\n	}\n	if a == nil || !b.read.ends(number) {\n		return false, nil\n	}\n	learned :='))
    own='return i.gap != nil && i.gap.Session == b.session && !b.isSaved(i) })'
    for i,case,new in (
        ('mailbox34-21','a gap with the host does not hold the end',own.replace(' })',' && i.state != open })')),
        ('mailbox34-22','a gap that was put off does not hold the end',own.replace(' })',' && i.state != putOff })')),
        ('mailbox34-23','a gap that waits for a slot does not hold the end',own.replace(' })',' && i.state != waiting })')),
        ('mailbox34-24','a gap of another session holds the end',own.replace('i.gap.Session == b.session && ','')),
        ('mailbox34-26','only a gap with the word holds the end',own.replace(' })',' && i.slept })'))):
        b(i,'14 FO31 | '+case,(I,own,new))
