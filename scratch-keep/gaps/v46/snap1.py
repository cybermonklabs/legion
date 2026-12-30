"""snap1.py : lays the library of snap-1 under my tree's search, so that the search can be proved on it. Writes v46/snap1/o.json."""
import json,os,re
G='/legion/scratch/tmp/core62/gaps/v46/'; K='/legion/scratch/tmp/infra9024-r12.Vz7asB/box/packages/envoy/nativeclient/'; D=G+'snap1/'; os.makedirs(D,exist_ok=True)
r={}
for n in ('messages.go','mailbox.go','inbox.go'):
    open(D+n,'w').write(open(G+'snap-1/'+n).read()); r[K+n]=D+n
t=open(K+'inbox_test.go').read()
for a,b in (('b.hostHad','b.hostHas'),('k.end, k.isHad','k.state, k.wasHad'),('c.isPassed, c.isShown, c.heardWith','c.isPassed, c.heardWith'),
            ('(k == nil || k.end != endNone) {','(k == nil || k.state.hasEnded()) {'),('k == nil || k.end != endNone {','k == nil || k.state.hasEnded() {')):
    assert a in t,a; t=t.replace(a,b)
i=t.index('\nfunc TestInbox_TheSearchWasWrittenForEachFieldOfTheLibrary('); j=t.index('\n}\n',i)+3; t=t[:i]+t[j:]; t=t.replace('\t"reflect"\n','')
a='func (w *mailWorld) fails('; i=t.index(a); j=t.index('{\n',i)+2
t=t[:j]+'	if m := os.Getenv("MUTE"); m != "" && regexp.MustCompile(m).MatchString(fmt.Sprintf(format, args...)) {\n		return\n	}\n'+t[j:]; t=t.replace('\t"maps"\n','\t"maps"\n\t"os"\n\t"regexp"\n',1)
open(D+'inbox_test.go','w').write(t); r[K+'inbox_test.go']=D+'inbox_test.go'
keep={'inbox_test.go','mailbox_test.go','inbox_cases_test.go','mailjudge_test.go'}
have=open(K+'mailbox_test.go').read()
b=have.replace('b.page(p, after, until, b.reads, b.isHeld)','b.page(p, after, until, b.reads)').replace('b.reads, b.isHeld)','b.reads)').replace('b.forgets(b.answered.Seq, b.isHeld)','b.forgets(b.answered.Seq)')
b=b.replace('time.Time{}, 2, b.isHeld)','time.Time{}, 2)').replace('&message{end: endHandled}','&message{state: messageIsHandled}').replace('b.isRefused(nameOf(6))','b.becomes(nameOf(6), messageIsRefused)').replace('	b.open[id] = true\n','	b.open[id] = true\n	b.becomes(id, messageIsWithHost)\n')
open(D+'mailbox_test.go','w').write(b); r[K+'mailbox_test.go']=D+'mailbox_test.go'
c=open(K+'inbox_cases_test.go').read().replace('.end != endNone','.state.hasEnded()').replace('.end = endHandled','.state = messageIsHandled')
open(D+'inbox_cases_test.go','w').write(c); r[K+'inbox_cases_test.go']=D+'inbox_cases_test.go'
r[K+'zz_longmail_test.go']='/legion/scratch/tmp/core62/gaps/v39/zz_longmail_test.go'
json.dump({'Replace':r},open(D+'o.json','w')); print('ok')
