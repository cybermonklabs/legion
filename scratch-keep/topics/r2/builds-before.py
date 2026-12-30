"""builds.py: writes builds.json, the broken builds of the topics' files: each one that lost its place with its new text under the same id, and the new ones. Checks that each old text stands exactly once."""
import json
root='/legion/scratch/tmp/infra9024-r12.Vz7asB/topics/'; T='/legion/scratch/tmp/core62/'; N='packages/envoy/nativeclient/'
F,R,V=N+'follows.go',N+'follows_recovery.go',N+'follows_removal.go'
B={x['id']:x for x in json.load(open(T+'builds-now38.json'))}
for x in json.load(open(T+'gaps/v39/builds-follows.json')): B[x['id']]=x
mine=lambda f: f.split('/')[-1].startswith(('follows','coverage'))
src={}
def text(f): return src.setdefault(f,open(root+f).read())
def fits(x): return all(text(e['file']).count(e['old'])==1 for e in x['edits'])
B={i:x for i,x in B.items() if any(mine(e['file']) for e in x['edits'])}
lost={i for i,x in B.items() if not fits(x)}
out,retired,done={}, {}, set()
def put(i,*edits,case=None):
    assert i in B,i
    out[i]={'id':i,'case':case or B[i]['case'],'edits':[{'file':f,'old':a,'new':b} for f,a,b in edits]}; done.add(i)
def retire(i,why): retired[i]={'id':i,'case':B[i]['case'],'why':why}; done.add(i)
def new(i,case,*edits):
    assert i not in B,i
    out[i]={'id':i,'case':case,'edits':[{'file':f,'old':a,'new':b} for f,a,b in edits]}

BOTH='f.signs, f.owes = followNeed{true, f.calls}, followNeed{true, f.calls}\n'
SAVES='		case n.listWasAsked || n.gone:\n'
MARK='	f.tell(followNews{listWasAsked: true})\n}'
REMEMBER='if f.log != "" && saved.cameBy == r.CameBy {'
GONE='		f.tell(followNews{gone: true, stay: f.recovery.stay})\n		return\n'
CONF='if !f.online || !h.listRead || h.gaps || h.answers != f.answers || slices.ContainsFunc(f.news, func(n *followNews) bool { return n.list != nil }) {'
NAMED='native.SessionListBase{LogID: h.list.logID, ListSeq: h.list.seq, Write: h.write}\n}'
WAITS='	case listWaitsForNotice, listWaitsForSave, listWaitsForHost:\n'
BEAT='	switch f.state() {\n	case listRests, listOwesSignIn, listWaitsForNotice:\n		if f.log == ""'
AGAIN='	f.log = ""\n	'+BOTH+'	f.givesUp()\n'
WHOLE='r.Whole, r.LastWrite, r.CameBy, r.Add = true, f.recovery.lastWrite, f.recovery.stay, slices.Clone(f.recovery.topics)'
CHANGED='	f.reconciled(number, r.List.SessionListBase)\n	b, saved := f.sent.base, f.willHave()\n'
CARRY='	case state == listRests && !f.restate.is:\n'
CONTEXT='	context, stored := r.ContextID, []string(nil)\n'
NAMES='names != *f.base() {'
OLDBEAT='	if f.log == "" && !f.hasTaken || h.answers != f.answers {\n'
ADDS='	addsBack := lower || restores && (b == nil || otherLog || saved.cameBy != r.List.CameBy && saved.hasList())\n'
NONE='		b.topics, b.leaves, b.isNone, b.noneIn = nil, nil, true, n.stay\n'
COMPARES='return b.isNone && b.noneIn == cameBy || b.cameBy == cameBy && b.hasList()'
KEEPS='if whole := &f.recovery; f.sent.isWhole && whole.stay == r.CameBy {'
TAKES='	f.log, f.hasTaken = l.LogID, true\n'
OTHER='if !f.hasTaken || f.log == "" || id == f.log || f.left[id] {'
DUE='slices.ContainsFunc(f.changes, func(c *followChange) bool { return !now.Before(c.at) && !f.isHeld(c) })'
TRIM='		f.recovery.topics = slices.DeleteFunc(f.recovery.topics, func(t string) bool {\n			return t == r.topic && f.removals[t] == r && (f.recovery.isRemembered || f.pending(t) == nil)\n		})\n'
CARRIED='		case now.Before(c.at) || f.isHeld(c) || c.ends && isFull(r.Remove):\n'
LATER='		if !c.ends && slices.Contains(later, c.topic) {\n'
OWES='return f.state() == listRests && len(f.saved) == 0 &&'
HOSTGIVES='			if !c.ends {\n				topics, numbers = append(topics, c.topic), append(numbers, c.number)\n			}\n'
ADOPT='		f.adopt(a.result, a.news, a.sent)\n		if a.isLeft {\n			f.signInAgain()\n		}\n		return\n'
STANDS='		case isTold && !(valid && slices.Contains(n.back, t)), explains(t, true):\n'

put('topics34-6',(R,SAVES,'		case n.listWasAsked && f.recoveries == 1 || n.gone:\n'))
put('topics34-9',(R,'	saved := f.willHave()\n	f.recovery = followRecovery{stay','	f.log = ""\n	saved := f.willHave()\n	f.recovery = followRecovery{stay'))
put('topics34-10',(R,'	if !f.recovery.isRemembered {\n','	if true {\n'))
put('topics34-11',(R,MARK,'	f.recovers(now)\n}'))
put('topics34-12',(R,MARK,'	f.tell(followNews{listWasAsked: true})\n	if f.recovery.isRemembered {\n		f.sendsWhole(f.recovery.topics, nil, now)\n	}\n}'),(R,SAVES,'		case n.gone:\n'))
put('topics34-14',(R,REMEMBER,'if saved.at != nil && saved.cameBy == r.CameBy {'))
put('topics34-15',(R,REMEMBER,'if f.log != "" {'))
put('topics34-16',(R,REMEMBER,'if f.log != "" && (saved.cameBy == r.CameBy || saved.cameBy == 0) {'))
put('topics34-17',(R,REMEMBER,'if f.log != "" && (saved.cameBy == r.CameBy || r.CameBy == 0) {'))
put('topics34-21',(F,'	f.sendsWhole(topics, numbers, now)\n','	f.sendsWhole(topics, nil, now)\n'))
put('topics34-22',(F,GONE,'		f.tell(followNews{gone: true, stay: f.recovery.stay})\n		f.sendsWhole(nil, nil, now)\n		return\n'),(R,SAVES,'		case n.listWasAsked:\n'))
put('topics34-23',(F,GONE,'		f.sendsWhole(nil, nil, now)\n		return\n'))
put('topics34-34',(F,'		f.listWasAsked = true\n		f.recovers(now)\n','		f.recovers(now)\n'))
put('topics34-46',(R,CONF,CONF.replace('!f.online || ','')))
put('topics34-47',(R,CONF,CONF.replace('!h.listRead || ','')))
put('topics34-48',(R,CONF,CONF.replace('h.gaps || ','')))
put('topics34-49',(R,CONF,CONF.replace('h.answers != f.answers || ','')))
put('topics34-50',(R,WAITS,'	case listWaitsForNotice, listWaitsForSave:\n'))
put('topics34-51',(R,CONF,CONF.replace(' || slices.ContainsFunc(f.news, func(n *followNews) bool { return n.list != nil })','')))
put('topics34-54',(F,'	f.adopt(r, n, f.sent)\n','	n.own = map[string]ownWish{}\n	for _, t := range append(slices.Clone(f.known.topics), r.List.Topics...) {\n		n.own[t] = ownWish{follows: slices.Contains(r.List.Topics, t), ends: !slices.Contains(r.List.Topics, t)}\n	}\n	f.adopt(r, n, f.sent)\n'))
put('topics34-60',(F,BEAT,BEAT.replace('listWaitsForNotice:','listWaitsForNotice, listWaitsForHost:')))
ONLY=lambda what: '	state := f.state()\n	if state == listWaitsForSave && slices.ContainsFunc(f.news, func(n *followNews) bool { return '+what+' }) {\n		state = listRests\n	}\n'+BEAT.replace('switch f.state()','switch state')
OTHERLOG='	switch f.state() {\n	case listRests, listOwesSignIn, listWaitsForNotice:\n	case listWaitsForHost:\n'
put('topics34-62',(F,BEAT,ONLY('n.gone')),(F,OTHERLOG,ONLY('n.gone').replace(BEAT.replace('switch f.state()','switch state'),OTHERLOG.replace('switch f.state()','switch state'))))
put('topics34-63',(F,AGAIN,AGAIN.replace(BOTH,'f.owes = followNeed{true, f.calls}\n')))
put('topics34-64',(F,AGAIN,AGAIN.replace('f.log = ""','f.log, f.first = "", listNumber{}').replace(BOTH,'f.signs = followNeed{true, f.calls}\n')))
put('topics34-65',(F,AGAIN,AGAIN.replace('	f.givesUp()\n','	f.recovery.isWhole, f.recovery.topics = true, f.willHave().topics\n	f.givesUp()\n')))
put('topics-17',(F,'		f.log = saved.at.LogID\n',''))
put('topics-23',(F,WHOLE,WHOLE.replace('r.Add = ','r.Add, r.Base = ')+', nil'))
put('topics-25',(R,'	case listGoesWhole, listOwesSignIn:\n		return true\n','	case listOwesSignIn:\n		return f.owes.is && len(f.changes) > 0\n	case listGoesWhole:\n		return true\n'))
AT=CHANGED.split('\n')[0]+'\n'
def before(what): return CHANGED.replace(AT,AT+what)
put('topics-26',(R,CHANGED,before('	f.signs.paidBy(number)\n	f.owes.paidBy(number)\n')))
put('topics-27',(R,CHANGED,before('	f.owes.paidBy(number)\n')))
put('topics-68',(R,CHANGED,before('	f.changes = slices.DeleteFunc(f.changes, func(c *followChange) bool { return slices.Contains(f.sent.changes, c.number) })\n')))
put('topics-28',(F,CARRY,'	default:\n'))
put('topics-29',(F,CARRY,'	case !f.signs.is && !f.restate.is:\n'))
put('topics-30',(F,CARRY,'	case state == listRests:\n'))
put('topics-31',(F,'		'+WHOLE,'		r.Start = false\n		'+WHOLE))
put('topics-32',(R,'	'+BOTH+'	if whole :=','	if whole :='))
put('topics-40',(F,'path: f.willHave().path, ',''))
put('topics-53',(F,HOSTGIVES,'			topics, numbers = append(topics, c.topic), append(numbers, c.number)\n'))
put('topics-54',(F,'			f.addChange(c)\n		}\n	}\n	if a := f.adoption','		}\n	}\n	if a := f.adoption'))
put('topics-58',(F,'	if n.gone {\n		f.sendsWhole(nil, nil, now)\n	}\n',''))
put('topics-59',(R,NONE,''))
put('topics-62',(F,'range append(slices.Clone(c.before), *c) {\n		n.answered','range []followChange{*c} {\n		n.answered'))
put('topics-70',(F,'case f.oneByOne && (apart || len(r.Add) > 0):','case f.oneByOne && (apart && false || len(r.Add) > 0):'))
put('topics-71',(F,'case f.oneByOne && (apart || len(r.Add) > 0):','case f.oneByOne && apart:'))
put('topics-74',(F,'		f.tell(n)\n	default:\n		f.oneByOne = true\n','	default:\n		f.oneByOne = true\n'))
put('topics-89',(F,'	if f.foreignRights() && !f.rights.isFresh {','	if false {'))
put('topics-90',(F,'	if f.foreignRights() && !f.rights.isFresh {','	if f.foreignRights() && !f.rights.isFresh && f.owesNothing() {'))
put('topics-91',(F,'	if f.foreignRights() && !f.rights.isFresh {','	if f.foreignRights() {'))
put('topics-92',(R,CONTEXT,'	context, stored := "", []string(nil)\n'))
put('topics-93',(R,'context, stored = sent.context, ','context, stored = "", '))
put('topics-94',(R,'context, stored = sent.context, ','context, stored = f.rights.context, '))
put('topics-95',(R,'		f.rights = followRights{context: context}\n','		f.rights.context = context\n'))
put('topics-98',(R,' || f.foreignRights() || len(f.saved) > 0 ||\n',' || len(f.saved) > 0 ||\n'))
put('topics-116',(R,'	f.tell(n)\n	f.savedTopics()\n	for','	if n.gap != nil {\n		f.tell(followNews{list: n.list, isAdopted: true, gap: n.gap, followsSlept: n.followsSlept, listAskIsOver: n.listAskIsOver})\n		n.gap, n.followsSlept, n.listAskIsOver = nil, false, false\n	}\n	f.tell(n)\n	f.savedTopics()\n	for'))
put('topics-123',(F,'		f.recovery = followRecovery{}\n	}\n	f.signs.paidBy','		f.recovery = followRecovery{}\n		f.listWasAsked = false\n	}\n	f.signs.paidBy'))
put('topics-143',(R,NAMED,NAMED.replace('h.list.logID','f.known.at.LogID')))
put('topics-144',(R,NAMED,NAMED.replace('h.list.seq','f.known.at.ListSeq')))
put('topics-145',(R,NAMED,NAMED.replace('h.write','f.known.at.Write')))
put('topics-155',(R,'	'+BOTH+'	if whole :=','	f.signs = followNeed{true, f.calls}\n	if whole :='),(R,'		listDue:  f.signs.is,\n','		listDue:  false,\n'))
put('topics-156',(F,'		case valid:\n			n.takenOn[t] = changedElsewhere\n		default:\n','		case valid:\n		default:\n'))
put('topics-158',(F,STANDS,STANDS.replace(', explains(t, true)','')))
put('topics-176',(R,' || f.foreignRights() || len(f.saved) > 0 ||\n',' || f.foreignRights() ||\n'))
put('topics-187',(F,'			old.list, old.isAdopted = n.list, old.isAdopted || n.isAdopted\n','			old.isAdopted = old.isAdopted || n.isAdopted\n'))
put('topics-193',(R,'	if f.log == "" {\n		return nil\n	}\n	return f.willHave().at\n','	return f.willHave().at\n'))
put('topics-197',(F,OTHER,OTHER.replace(' || f.left[id]','')))
put('topics-198',(F,'	if f.log != "" {\n		f.left[f.log] = true\n	}\n	f.log = ""\n','	f.log = ""\n'))
put('topics-200',(F,'	default:\n		return\n	}\n	f.signInAgain()\n','	case listEnds:\n		return\n	}\n	f.signInAgain()\n'))
put('topics-201',(F,OTHER,'if id == f.log || f.left[id] {'))
put('topics-204',(F,'		if f.log == "" || h.list.logID != f.log {\n','		if f.log == "" {\n'))
put('topics-210',(F,NAMES,'names != *f.base() && names.ListSeq <= f.base().ListSeq {'))
put('topics-211',(F,NAMES,'names != *f.base() && names.ListSeq >= f.base().ListSeq {'))
put('topics-212',(F,NAMES,'names != *f.base() && names.ListSeq != 0 {'))
put('topics-213',(F,NAMES,'names.ListSeq != f.base().ListSeq {'))
put('topics-214',(F,'			f.differs = names\n','			f.differs, f.known.at = names, &names\n'))
put('topics-215',(F,'			f.differs = names\n','			f.differs, f.first.seq = names, min(f.first.seq, names.ListSeq)\n'))
put('topics-216',(F,'			if !f.reconcile.is {\n','			if true {\n'))
put('topics-217',(F,BEAT,BEAT.replace('listWaitsForNotice:','listWaitsForNotice, listGoesWhole:')))
put('topics-221',(F,OLDBEAT,'	if f.log == "" && !f.hasTaken {\n'))
put('topics-223',(F,CARRY,'	case state == listRests && !f.restate.is && !f.reconcile.is:\n'))
put('topics-224',(F,'			f.differs = names\n','			f.differs, f.asksHost, f.asked = names, true, false\n'))
put('topics-246',(F,'	if f.ending {\n		return\n	}\n	f.call.at = f.call.earliest(now.Add','	f.call.at = f.call.earliest(now.Add'),case="14 | mail's no_list after the end puts the end off")
put('topics-247',(F,'	case listRests, listOwesSignIn, listWaitsForNotice:\n	case listWaitsForHost:\n','	case listRests, listOwesSignIn, listWaitsForNotice, listEnds:\n	case listWaitsForHost:\n'))
put('topics-250',(F,'	f.asksHost, f.adoption, f.recovery = false, nil, followRecovery{}\n',''))
put('topics-263',(R,'	if f.sent.isWhole {\n		f.recovery = followRecovery{}\n	}\n',''))
put('topics-264',(F,LATER+'			c.at = again\n',LATER+'			if !f.sent.isWhole {\n				c.at = again\n			}\n'))
put('topics-265',(F,'		case len(wishes) == 0 && (!isCarried ||','		case (!isCarried ||'))
put('topics-275',(R,COMPARES,COMPARES.replace(' && b.hasList()','')))
put('topics-289',(F,ADOPT,ADOPT.replace('		return\n','		if !known {\n			f.sendsWhole(nil, nil, now)\n		}\n		return\n')))
put('list34-0',(R,MARK,'	if f.log == "" {\n		f.asks(nil, now)\n		return\n	}\n'+MARK))
put('list34-2',(R,'	if f.sent.isWhole || f.fresh {\n','	if f.sent.isWhole {\n'))
put('list34-7',(R,MARK,'	if f.listWasAsked {\n		f.recovers(now)\n		return\n	}\n'+MARK))
put('list34-17',(R,SAVES,'		case n.listWasAsked:\n'))
put('list34-24',(R,'		case len(n.restored) > 0:\n','		case len(n.restored) > 0 || n.list != nil:\n'))
put('list34-25',(R,WAITS,'	case listWaitsForNotice, listWaitsForHost:\n'))
put('list34-26',(F,BEAT,ONLY('n.listWasAsked')),(F,OTHERLOG,ONLY('n.listWasAsked').replace(BEAT.replace('switch f.state()','switch state'),OTHERLOG.replace('switch f.state()','switch state'))))
put('list35-18',(F,'f.splits(f.sent) {\n		f.callEnds(now)\n','f.splits(f.sent) {\n		f.call = boxCall{at: now}\n'))
put('list33-0',(R,'c.provesFollow() || saved.had','saved.had'))
put('list33-8',(R,' && isSameBase(b, saved.at)',''))
put('list33-9',(R,'f.sent.start && f.listWasAsked && isSameBase(b, saved.at)','f.listWasAsked'))
put('list33-16',(F,'			case slices.Contains(n.restored, t), f.isOwnName(t):\n','			case f.isOwnName(t):\n'))
put('list33-24',(R,'return f.foreignRights() && f.owesNothing() }','return f.foreignRights() }'))
put('list33-26',(R,'	if r.ContextID == f.context && f.owesNothing() {\n		f.restate.is = false\n	}\n',''))
put('list33-33',(F,HOSTGIVES,'			numbers = append(numbers, c.number)\n			if !c.ends {\n				topics = append(topics, c.topic)\n			}\n'))
put('list33-34',(R,OWES,'return (f.state() == listRests || f.signs.is && !f.owes.is) && len(f.saved) == 0 &&'))
put('list33-35',(R,OWES,'return (f.state() == listRests || f.owes.is && !f.signs.is) && len(f.saved) == 0 &&'))
put('list33-36',(R,REMEMBER,'if f.log != "" && (r.CameBy == 0 || saved.cameBy == r.CameBy) {'))
put('v35-11',(R,'		return f.closing && !f.ended\n','		return !f.ended && (f.closing || f.call.number != 0)\n'))
put('v35-25',(F,CARRIED,CARRIED.replace(' || f.isHeld(c)','')))
put('v35-27',(R,DUE,DUE.replace(' && !f.isHeld(c)','')))
put('v35-36',(R,' || f.removals[c.topic] != nil || f.isOwnName',' || f.isOwnName'))
put('v35-39',(F,OLDBEAT,'	if f.log == "" && !f.hasTaken {\n'))
put('v35-41',(R,ADDS,ADDS.replace('b == nil ||','b == nil && f.sent.isWhole ||')))
put('v35-43',(R,KEEPS,'if whole := &f.recovery; f.sent.isWhole {'))
put('v35-44',(R,KEEPS,KEEPS.replace(' {',' && f.known.cameBy == r.CameBy {')))
NOLISTS='		if whole.noLists > 0 {\n			f.call.at = f.call.earliest(now.Add(f.limits.spread(doubled(f.limits.repeat, whole.noLists-1,'
put('v35-45',(R,'		if whole.noLists > 0 {\n','		if false {\n'))
put('v35-46',(R,NOLISTS,NOLISTS.replace('whole.noLists > 0','true').replace('whole.noLists-1','max(whole.noLists-1, 0)')))
put('v35-48',(R,'	case f.asksHost:\n		return listWaitsForHost\n',''))
put('topics34-18',(F,'	f.sendsWhole(topics, numbers, now)\n','	f.sendsWhole(topics, numbers, now)\n	f.tell(followNews{listWasAsked: true})\n	f.listWasAsked = false\n'))
put('topics34-56',(F,TAKES,'	if f.first.seq > l.ListSeq {\n		f.first = listNumber{}\n	}\n'+TAKES))
put('topics34-67',(F,'	f.owes = followNeed{true, f.calls}\n	if f.ending {\n','	f.reconcile = followNeed{true, f.calls}\n	if f.ending {\n'))
put('list34-13',(F,TAKES,TAKES+'	if f.first.seq > l.ListSeq {\n		f.first = listNumber{l.LogID, l.ListSeq}\n	}\n'))
put('list34-14',(F,TAKES,TAKES+'	if f.first.seq > l.ListSeq {\n		f.first = listNumber{}\n	}\n'))
put('list35-8',(R,'true, topics, changes\n	f.call.at = f.call.earliest(now)\n','true, topics, changes\n	f.call.at = now\n'))
put('list35-16',(F,TAKES,'	if f.log != "" && f.log != l.LogID {\n		f.first = listNumber{l.LogID, l.ListSeq}\n	}\n'+TAKES))
put('list33-5',(R,ADDS,ADDS.replace(' && saved.hasList()',' && false')))
put('list33-6',(R,ADDS,'	addsBack := lower || restores && (b == nil || otherLog) || saved.cameBy != r.List.CameBy && saved.hasList()\n'))
put('list33-7',(R,ADDS,'	addsBack := lower || otherLog && (restores || f.sent.start) || restores && (b == nil || saved.cameBy != r.List.CameBy && saved.hasList())\n'))
put('list33-14',(R,'		case len(n.restored) > 0:\n			state = listWaitsForNotice\n',''))
put('list33-15',(R,'		case len(n.restored) > 0:\n','		case n.list != nil:\n'))
put('topics-22',(R,'	return f.willHave().at\n','	return f.known.at\n'))
put('topics-48',(R,KEEPS,KEEPS.replace(' {',' && false {')))
put('topics-69',(F,'	default:\n		f.oneByOne = true\n	}\n	return true\n','	}\n	return true\n'))
put('topics-72',(F,'	case len(r.Add)+ends == 1:\n','	case len(r.Add) > 0:\n'))
put('topics-78',(R,DUE+'\n',DUE+' && !slices.ContainsFunc(f.changes, func(c *followChange) bool { return now.Before(c.at) })\n'))
put('topics-79',(F,CARRIED,CARRIED.replace('now.Before(c.at) || ','')))
put('topics-252',(R,'		return f.closing && !f.ended\n','		return f.closing && !f.ended && f.sent.request.End == ""\n'))
put('topics-270',(F,' || !f.goes(now) || f.tokenAsked || ',' || !f.goes(now) || '))
put('topics-271',(F,' || !f.goes(now) || f.tokenAsked || ',' || !f.goes(now) || '),(F,'	if f.foreignRights() && !f.rights.isFresh {','	if f.foreignRights() && !f.rights.isFresh && !f.tokenAsked {'))
put('topics-276',(V,'return r != nil && r.isTold\n','return r != nil\n'))
put('v35-50',(F,AGAIN,AGAIN.replace('f.log = ""','f.log, f.first = "", listNumber{}')))
put('v35-52',(F,WHOLE,WHOLE.replace('r.LastWrite, ','').replace('f.recovery.lastWrite, ','')))
put('v35-53',(R,'		whole.lastWrite = r.LastWrite\n',''))
put('v35-57',(F,TRIM,''))
put('v35-58',(F,'(f.recovery.isRemembered || f.pending(t) == nil)','true'))
put('v35-59',(F,'(f.recovery.isRemembered || f.pending(t) == nil)','f.pending(t) == nil'))
put('v35-63',(R,CONTEXT,'	context, stored := r.ContextID, sent.request.Add\n'))
put('v35-64',(R,NONE,'		*b = followBaseline{isNone: true, noneIn: n.stay}\n'))
put('v35-65',(R,COMPARES,'return (b.isNone && b.noneIn == cameBy || b.cameBy == cameBy) && b.hasList()'))
put('v35-66',(R,COMPARES,'return b.cameBy == cameBy && (b.isNone || b.hasList())'))
put('v35-67',(R,'b.isNone && !n.isAdopted','b.isNone'))
put('v35-68',(R,NONE,'		b.isNone, b.noneIn = true, n.stay\n'))
put('v35-69',(R,COMPARES,COMPARES.replace('b.isNone && b.noneIn == cameBy','b.isNone')))
put('v35-71',(R,KEEPS,'if whole := &f.recovery; f.sent.isWhole && (whole.stay == r.CameBy || !whole.isRemembered) {'))
put('v35-72',(R,' && f.recovery.stay == r.List.CameBy\n','\n'))
put('F1',(F,OTHER,OTHER.replace('!f.hasTaken || ','')))
put('F1-wide',(F,OTHER,OTHER.replace('!f.hasTaken || ','!f.hasTaken || f.signs.is || ')))
put('F5-list',(F,OLDBEAT,'	f.freed(now)\n'+OLDBEAT))
put('v38-2',(R,'	for _, n := range f.news {\n		b.saves(n)\n','	for _, n := range f.news[:0] {\n		b.saves(n)\n'))
put('v38-3',(R,'return b.compares(cameBy) && slices.Contains(b.topics, topic)','return slices.Contains(b.topics, topic)'))
put('v38-9',(R,MARK,'	f.tell(followNews{listWasAsked: true})\n	f.asks(nil, now)\n}'))
put('v38-10',(F,WHOLE,WHOLE.replace('r.CameBy, ','').replace('f.recovery.stay, ','')))
put('v38-11',(F,WHOLE,WHOLE.replace('f.recovery.stay','f.known.cameBy')))
put('v38-32',(F,'(!isCarried || saved.had(topic, r.List.CameBy)):\n','(!isCarried || saved.had(topic, r.List.CameBy) || true):\n'))
put('v38-38',(F,'			f.differs = names\n			if !f.reconcile.is {\n				f.reconcile','			if !f.reconcile.is {\n				f.differs = names\n				f.reconcile'))
put('v38-39',(F,OLDBEAT,'	if f.log == "" || h.answers != f.answers {\n'))
put('v38-40',(R,'!slices.ContainsFunc(f.changes, func(c *followChange) bool { return len(f.standing(c.topic)) > 0 })\n','len(f.changes) == 0\n'))
HOST='	case listWaitsForHost:\n		if f.adoption == nil || id == f.adoption.result.List.LogID {\n			return\n		}\n		f.adoption.isLeft = true\n'
put('v38-46',(F,HOST,''))
put('v38-47',(F,ADOPT,'		f.adopt(a.result, a.news, a.sent)\n		return\n'))
put('v39-36',(R,'slices.Concat(sent.request.Add, sent.request.Remove)','sent.request.Add'))
put('v39-26',(V,'return r != nil && r.isTold\n','return r != nil && r.isTold && f.willHave().takenOff[topic] != ""\n'))
put('topics-18',(F,'		f.log = saved.at.LogID\n','		f.log, f.known.at = saved.at.LogID, &native.SessionListBase{LogID: saved.at.LogID, ListSeq: saved.at.ListSeq}\n'))
put('topics-104',(R,'	f.restate, f.restateAt = followNeed{true, f.calls}, time.Time{}\n','	f.restate, f.restateAt = followNeed{true, f.calls}, time.Time{}\n	f.recovery.isWhole = false\n'))
put('topics-166',(F,'	told := slices.Clone(f.known.topics)\n','	told := slices.Clone(f.willHave().topics)\n'))
put('list33-25',(R,'f.restateTries-1, f.limits.repeatMost)))\n','f.restateTries-1, f.limits.repeatMost)))\n		f.rights.isFresh = false\n'))
put('list33-30',(R,'	if f.sent.passive {\n','	if f.sent.passive {\n		f.restated[followContexts{f.sent.context, f.sent.other}], f.rights.isFresh = now, false\n'))
put('topics-39',(F,'r.PathChangeSaved = f.known.path\n','r.PathChangeSaved = f.willHave().path\n'))
put('v35-54',(F,'	if at < 0 || a != nil','	if at < 0 && a != nil && a.Result != nil && a.Result.Status == native.SessionListStatusNoList {\n		f.recovery.lastWrite = a.Result.LastWrite\n	}\n	if at < 0 || a != nil'))
put('topics-24',(F,'		f.addChange(c)\n	}\n	return f\n','		f.addChange(c)\n	}\n	if saved.at != nil {\n		f.sendsWhole(saved.topics, nil, time.Time{})\n	}\n	return f\n'))
put('topics-36',(F,'		f.first = listNumber{}\n		f.owes = followNeed{true, f.calls}\n','		f.first = listNumber{}\n'))
retire('v35-38','`isRemoved` goes by `isTold` alone since version 39 (FO12): what this build broke is the rule now. v39-26 is its other side.')
retire('v35-70','The empty list of "gone" holds its own stay, and an answer of another stay never compares with it: no line ends it at a move any more, so none can be left out. v35-69 breaks that rule.')

MARKED='	if at >= 0 && f.news[at].listWasAsked && f.listWasAsked {\n'
put('topics34-0',(F,MARKED,MARKED.replace('&& f.listWasAsked {','&& (f.listWasAsked || f.recoveries > 1) {')))
put('topics34-20',(F,MARKED,MARKED.replace('if at >= 0','if false && at >= 0')))
put('list34-3',(F,MARKED,MARKED.replace(' {',' && f.ending {')))
put('v38-28',(F,MARKED,MARKED.replace(' {',' && at == 0 && !f.given {')))
retire('v38-30','It left out the wait for the save of the own mark. That wait could never happen: a mark goes to the host only while none is saved, and only its own save changes that. So the condition is gone.')
retire('v35-19','`answered` has returned by then for every ending session whose end has not gone out, so `f.ending` and `f.closing` are the same word on that line.')
retire('list33-32','The same text as v35-19.')
ASK='	f.givesUp()\n	if f.call.number != 0 {\n		f.call = boxCall{at: f.call.earliest(now), until: f.call.until}\n	}\n'
new('v41-1','13 LO12 order 1 | a repeat passes the question to the host',(R,ASK,''),(F,'!f.goes(now) || f.tokenAsked','f.call.number == 0 && !f.goes(now) || f.tokenAsked'))
new('v41-2','13 LO12 order 1 | the late answer to a sign-in that was given up counts',(R,'	f.givesUp()\n	if f.call.number','	if f.call.number'))
new('v41-3','14 FO18 | the end does not wait for a sign-in that was given up',(R,'	f.givesUp()\n	if f.call.number','	f.tries = nil\n	if f.call.number'))
new('v41-4','13 LO12 | after the question the sign-in waits for the pause of the one that was given up',(R,ASK,'	f.givesUp()\n'))
new('v41-5','7 order 2 | a second whole list answers the follows of the first one',(R,'	if f.sent.isWhole {\n		f.recovery = followRecovery{}\n	}\n','	if f.sent.isWhole {\n		f.recovery = followRecovery{changes: f.recovery.changes}\n	}\n'),(R,'f.recovery = followRecovery{stay: r.CameBy, lastWrite: r.LastWrite}','f.recovery = followRecovery{stay: r.CameBy, lastWrite: r.LastWrite, changes: f.recovery.changes}'),(R,'f.sendsWhole(f.recovery.topics, nil, now)','f.sendsWhole(f.recovery.topics, f.recovery.changes, now)'))
new('v41-6','7 order 3 | a token counts once more when the rights come back',(R,'		f.rights = followRights{context: context}\n','		f.rights = followRights{context: context, isFresh: !f.restated[followContexts{f.context, context}].IsZero()}\n'))
new('v41-7','7 order 4 | a start is compared with the list on the disk',(R,'isSameBase(b, saved.at)','isSameBase(b, f.known.at)'))
new('v41-8','7 10 order 5 | the notice of a heartbeat ends the empty list',(R,'b.isNone && !n.isAdopted','false'))
new('v41-9','7 order 6 | a newer follow of a topic in later goes at once',(F,LATER,'		if !c.ends && slices.Contains(later, c.topic) && slices.Contains(f.sent.changes, c.number) {\n'))
new('v41-10','7 order 6 | an end of a topic in later waits too',(F,LATER,'		if slices.Contains(later, c.topic) {\n'))
new('v41-11','7 order 6 | after a lower list of other rights no pause',(R,'	if f.sent.passive {\n','	if f.sent.passive && (!addsBack || isGiven) {\n'))
new('v41-12','10 order 7 | the name of an own subagent is told',(F,'		return owner == f.session\n','		return false && owner == f.session\n'))
new('v41-13','10 order 7 | the own name is told',(F,'	return slices.Contains([]string{topic, twin}, contracts.LegacyAgentSubject(f.session))\n','	return false && twin == topic\n'))
new('v41-14','10 order 7 | the own name under a project is told',(F,'[]string{topic, twin}, contracts','[]string{topic, twin}[:1], contracts'))
new('v41-15','10 order 7 | another session\'s subagent counts as an own one',(F,'		return owner == f.session\n','		return owner != ""\n'))
new('v41-16','10 order 7 | an own name is told as taken on',(F,'		isTold := slices.Contains(told, t)\n		switch {\n		case f.isOwnName(t):\n','		isTold := slices.Contains(told, t)\n		switch {\n'))
new('v41-17','10 order 7 | an own name is told as restored',(R,' || f.isOwnName(c.topic) {',' {'))
new('v41-18','10 order 7 | a topic from a move is told at each answer',(F,'slices.Contains(n.added, t) && (!isTold || slices.Contains(f.untold, t)):','slices.Contains(n.added, t):'))
new('v41-19','7 | a saved wish and a new one share a number',(F,'	if c.number < madeHere {\n','	if c.id == "" {\n'))
new('v41-20','7 FO7 | ends that are too long together go again as they were',(F,'		f.most = ends / 2\n','		return false\n'))
new('v41-21','7 FO7 | after a long call the ends stay apart for good',(F,'		f.most = 0\n','		f.most = max(f.most, 0)\n'))
new('v41-22','7 FO7 | a follow goes with the words that made the call too long',(F,'f.oneByOne && (len(f.saved) > 0 || slices','f.oneByOne && (false || slices'))
new('v41-23','7 FO7 | a follow beside an end is dropped',(F,'	case len(r.Add)+ends == 1:\n','	case len(r.Add) == 1:\n'))
new('v41-24','7 FO7 | the saved words go together again',(F,'		if !isFull(r.Saved) {\n','		if true {\n'))
new('v41-25','10 | the answer does not say that a removal ended the wish',(V,', isRemoved: true}','}'))
new('v41-26','10 FO12 | a late list from in between ends a removal',(V,'			if list.logID != r.list.logID || r.isOlderThan(list) {\n				r.list = list\n			}\n',''))
new('v41-27','10 FO21 | a topic that was away behind a slow save is not told',(F,'					old.back = append(old.back, t)\n','					_ = t\n'))
new('v41-28','10 FO21 | an own change is told as another program\'s',(F,'				isOwn := n.own[t].follows || slices.ContainsFunc(n.answered, func(a followAnswer) bool { return a.topic == t && !a.ends })\n','				isOwn := false\n'))
new('v41-29','10 FO12 | the word of a removal goes with a list that has the topic again',(F,' && !f.isBack(f.news[last]) {',' {'))
GONE=lambda *a: None
GONE('v41-31','10 | the whole list has a topic whose refusal waits',(F,'waits != nil && (c.ends || waits.refused != nil)','waits != nil && c.ends'))
new('v41-32','13 log | a heartbeat of another log counts beside a query no more',(F,BEAT,BEAT.replace('	switch f.state() {','	if f.reconcile.is && f.call.number != 0 && h.list.logID != f.log {\n		return confirmed\n	}\n	switch f.state() {')))
REFUSED='		case refusals[topic] != nil:\n			if !'
put('topics-82',(F,'			f.deferred(&n, r.List.ListID, topic, again, now)\n',''))
put('topics-266',(F,'		case len(wishes) != 0 && wishes[len(wishes)-1].ends:\n',''))
put('topics-268',(F,REFUSED,'		case refusals[topic] != nil:\n			if c := f.pending(topic); c != nil {\n				f.answersChange(&n, c, refusals[topic])\n				f.changes = slices.DeleteFunc(f.changes, func(other *followChange) bool { return other == c })\n			}\n			if !'))
put('topics-269',(F,'				n.answered = append(n.answered, followAnswer{topic: topic, refused: refusals[topic]})\n',''))
put('topics-162',(F,'slices.Contains(f.untold, t)):\n			n.takenOn[t] = takenOnByMove\n','slices.Contains(f.untold, t)):\n'))
put('topics-267',(F,'			if !slices.ContainsFunc(n.answered, func(a followAnswer) bool { return a.topic == topic }) {\n','			if true {\n'))
put('v37-4',(F,'		wishes, isCarried := f.standing(topic), slices.Contains(f.sent.topics, topic)\n','		var wishes []followChange\n		if c := f.pending(topic); c != nil {\n			wishes = []followChange{*c}\n		}\n		isCarried := slices.Contains(f.sent.topics, topic)\n'))
new('v43-1','MV2 | a topic from a move that came without a word is not told',(F,'(!isTold || slices.Contains(f.untold, t)):','!isTold:'))
new('v43-2','MV2 | a topic that came without a word is told as another program\'s',(F,'		case isTold && !(valid && slices.Contains(n.back, t)), explains(t, true):\n','		case isTold && !(valid && (slices.Contains(n.back, t) || slices.Contains(f.untold, t))), explains(t, true):\n'))
new('v43-3','MV2 | a topic from a move is told once more in the next list',(F,'			return n.takenOn[t] != "" || !slices.Contains(n.list.topics, t)\n','			return !slices.Contains(n.list.topics, t)\n'))
ENDS='		f.tries = slices.DeleteFunc(f.tries, func(s followSent) bool { return s.stale || !f.sent.stale })\n'
put('v35-13',(F,ENDS,''))
put('topics-16',(F,ENDS,ENDS+'		if a.Result != nil && a.Result.Status == native.SessionListStatusNoList {\n			f.listID = ""\n		}\n'))
put('topics-287',(F,ENDS,ENDS+'		if a.Result != nil && a.Result.Status == native.SessionListStatusChanged && a.Result.List != nil {\n			f.isChanged(number, a.Result, now)\n		}\n'))
put('v38-34',(F,'			delete(old.own, a.topic)\n',''))
put('v38-37',(F,'			old.later = slices.DeleteFunc(old.later, func(t string) bool { return t == a.topic })\n',''))
new('v43-7','10 FO21 | a call that was refused as a whole leaves its wish to explain a waiting list',(F,'		for _, a := range n.answered {\n			delete(old.own, a.topic)\n','		for _, a := range n.answered {\n			if n.list == nil {\n				continue\n			}\n			delete(old.own, a.topic)\n'))
GATE='	if f.asksHost && !f.asked && !f.strikesAChange() {\n'
STRIKES='	return slices.ContainsFunc(f.news, func(n *followNews) bool {\n		return slices.ContainsFunc(n.answered, func(a followAnswer) bool { return a.number != 0 })\n'
new('v45-1','LO11 | the host is asked while a save strikes one of its changes',(F,GATE,'	if f.asksHost && !f.asked {\n'))
put('v38-1',(F,GATE,'	if f.asksHost && !f.asked && len(f.news) == 0 {\n'))
new('v45-2','LO11 | the question waits for a refusal that strikes no change',(F,'return a.number != 0 })\n	})\n','return true })\n	})\n'))
new('v45-3','LO11 | only the first waiting save holds the question',(F,STRIKES,STRIKES.replace('f.news, func','f.news[:min(1, len(f.news))], func')))
new('v45-4','LO11 | a save that was put off holds the question no more',(F,GATE,'	if f.asksHost && !f.asked && !(f.given && f.strikesAChange()) {\n'))
new('v43-4','14 FO18 | the answer to a sign-in that was given up ends the wait for the newer one',(F,'return s.stale || !f.sent.stale })','return true })'))
new('v43-5','14 FO18 | after a definite answer the end waits for a sign-in that was given up',(F,'return s.stale || !f.sent.stale })','return s.stale && f.sent.stale || !s.stale && !f.sent.stale })'))
new('v43-6','10 FO12 | a heartbeat without a list in force ends a removal',(F,'	if h.list.seq == 0 {\n		return confirmed\n	}\n	has := f.willHave()','	has := f.willHave()'))
new('v42-7','MV2 | a refusal of a topic of the old path is not told',(F,REFUSED,'		case refusals[topic] != nil && !isCarried:\n'+REFUSED))
new('v42-8','MV2 | a topic of the old path in later is forgotten',(F,'(!isCarried || saved.had(','(isCarried && saved.had('))
new('v42-9','FO14 | the refusal of an older wish is told beside the newer one',(F,'		case isCarried && !f.sent.isWhole:\n',''))
new('v42-1','10 FO12 | an older wish explains a topic though no call has carried it',(R,'		if c.tried || i == len(wishes)-1 {\n','		if c.tried || i >= 0 {\n'))
new('v42-2','10 FO12 | what an own try has brought names another program',(R,'		if c.tried || i == len(wishes)-1 {\n','		if i == len(wishes)-1 {\n'))
new('v42-3','10 FO12 | a try that is answered counts for good',(R,'		c.setTried(false)\n','		c.setTried(c.tried)\n'))
new('v42-4','10 FO12 | after a start an older wish counts as never sent',(F,'		c.setTried(true)\n','		c.setTried(false)\n'))
new('v42-5','10 FO12 | the whole list without an answer brought nothing',(F,'			c.tried = c.tried || slices.Contains(f.sent.changes, c.number)\n','			c.tried = c.tried || false\n'))
new('v42-6','10 FO12 | a waiting follow explains that its topic is missing',(R,'present && w.follows || !present && w.ends }','present && w.follows || !present && (w.ends || w.follows) }'))

for i,x in B.items():
    if i in out or i in retired: continue
    if i in lost:
        print('NO NEW TEXT',i,'|',x['case'])
        for e in x['edits']: print('     ',e['file'].split('/')[-1],repr(e['old'][:260]),'->',repr(e['new'][:260]))
    else: out[i]=x
bad=[(x['id'],e['old'][:120],text(e['file']).count(e['old'])) for x in out.values() for e in x['edits'] if text(e['file']).count(e['old'])!=1]
for b in bad: print('NO PLACE',b)
O=T+'topics/'
order=[x for x in out.values() if x['id'] in lost or x['id'] in done or x['id'] not in B]
json.dump(order,open(O+'builds.json','w'),indent=1)
json.dump(list(out.values()),open(O+'builds-all.json','w'))
json.dump(list(retired.values()),open(O+'builds-retired.json','w'),indent=1)
print(len(order),'builds in builds.json,',len(out),'on these files in all,',len(retired),'retired,',len(bad),'without a place')
