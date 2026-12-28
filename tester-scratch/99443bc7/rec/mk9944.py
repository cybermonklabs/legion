"""mk005d.py: the four records at 99443bc7, from the filled ones at 2fd67368."""
import re,glob
H='99443bc7849963798abc8e4252f52faa71ef8ede'
new=(f"For the head {H} (tree ad784087), against Verification v50 and spec v38, 2026-12-28. The head is one commit past 2fd67368: it restores one of main's tests in internal/dispatch/model/delivery_intent_test.go and adds a paragraph to internal/dispatch/outbox/THROUGHPUT.md, which no Go file, build file or script names. It changes no product code and no other test, so what ran at 2fd67368 is carried. "
"2fd67368 merges main fd17fb18 into 0fcddb6c, where this check passed.")
def one(s,a,b,n=1):
    assert s.count(a)==n,(s.count(a),a); return s.replace(a,b)
for f in ('cburst-obs','cstream-obs','cimport-obs','corder-obs'):
    s=open(f+'-2fd6.txt').read(); i=s.index("Main's part changes no file"); s=new+' '+s[i:]
    if f=='cburst-obs': s=one(s,' The test ran at this head.',' The test ran at 2fd67368.')
    if f=='cstream-obs':
        s=one(s,'Everything below ran at this head, by the tester.','Everything below ran at 2fd67368, by the tester.'); s=one(s,"after this head's listener took over","after 2fd67368's listener took over")
        s=one(s,'main fd17fb18, the main','main fd17fb18, the main') if 'main fd17fb18, the main' in s else s
    if f=='cimport-obs': s=one(s,'so it ran again.','so it ran again, at 2fd67368; the head adds one import since, of "time".'); s=one(s,'full checkout of the head','full checkout of 2fd67368')
    if f=='corder-obs':
        s=one(s,'AT THIS HEAD, all on',"AT THIS HEAD, issue pod: main's restored test, TestAnIntentPastItsBoundGivesUpWhetherTriedOrNot, in its own place and word for word main's: 10 of 10 with -race; all 26 tests of internal/dispatch/model passed. With GivesUp made to answer false for an intent that was tried, it fails, \"past its bound, tried and backed off: GivesUp() = false, want true\". With it no test of main is missing at this head, over every Go test file that differs from main fd17fb18.\n\nAT 2fd67368, all on")
        s=one(s,'main fd17fb18 and this head, in both directions','main fd17fb18 and 2fd67368, in both directions'); s=one(s,'natsd of this head)','natsd of 2fd67368)')
    open(f+'-9944.txt','w').write(s)
for f in ('cburst-nc','cstream-nc','cimport-nc','corder-nc'):
    s=open(f+'-2fd6.txt').read()
    if f=='cburst-nc' or f=='cstream-nc' or f=='corder-nc': s=s.replace("Main's merge changes no function","The merge of main fd17fb18, and the commit after it, change no function")
    s=s.replace('ran again at this head','ran again at 2fd67368').replace('At this head: the same label','At 2fd67368: the same label')
    open(f+'-9944.txt','w').write(s)
for f in sorted(glob.glob('*-9944.txt')):
    s=open(f).read(); print(f,len(s),re.findall(r'@[A-Z0-9]+@',s),[m.group(0) for m in re.finditer(r'.{30}this head.{25}',s)])
print('--- corrections')
def ed(f,rs):
    p=f+'-9944.txt'; s=open(p).read()
    for a,b in rs: s=one(s,a,b)
    open(p,'w').write(s)
A1='gs://theorem-build-io/out/legion/20261228T041501Z-2fd673682508-1002/artifacts.tar.gz, sha256 8011842bad4e84a547acb1cb216b8e72c9aa3b0e5540fadd1cc120daac355818'
A2='gs://theorem-build-io/out/legion/20261228T041544Z-2fd673682508-4d3b/artifacts.tar.gz, sha256 49b555bf04930a7fd1de5953af5af1c1fc1391e1bbabc025fe7d8fe193ccd4db'
ed('corder-obs',[
 ('issue pod: main\'s restored test,','issue pod (at 005d294e, whose files of internal/dispatch/model are the same as this head\'s): main\'s restored test,'),
 ('Five tagged tests that main added or edited in infra are left out; they read nothing that this change edits.','@TAGGED@ The first runs of four of these infra groups, in the archives ending b0ac and 89f1, built nothing, since the tester started them in the wrong Go module; this archive holds their rerun.'),
 ('150 of 150 samples of api and worker were 200','150 of 150 samples of api (/healthz and /readyz) and worker (/healthz) were 200'),
 ('No failed attempt was counted.','No failed attempt was counted on the issue of the 30-event commits.'),
 ('Sending one event at a time costs what it costs on main: 200 events','Sending one event at a time cost there what it cost on main: 200 events'),
])
# the inputs main changed, per check
bus='files that its tests are built from (natslayout, natsversion, pgmigrate, holdrecordtest, clocktest and the secrets broker\'s packages)'
s=open('cstream-obs-9944.txt').read(); i=s.index('it changes files that their tests are built from'); j=s.index(')',i)+1
open('cstream-obs-9944.txt','w').write(s[:i]+'it changes '+bus+s[j:])
n=open('corder-obs-2fd6.names').read()
n=one(n,'differs between main fd17fb18 and this head: 37','differs between main fd17fb18 and 2fd67368: 37')
i=n.index('One test of main is removed:')
n=n[:i]+f"Archives of the edited tests: {A1}; the NATS sign-in roll test: {A2}.\nAt 2fd67368 one test of main was missing, TestAnIntentPastItsBoundGivesUpWhetherTriedOrNot of internal/dispatch/model, removed by bc5dc636; this head restores it. The record at 0fcddb6c said that no test of main is removed: that was true only of the packages it had compared.\n"
open('corder-obs-9944.names','w').write(n)
for f in sorted(glob.glob('*-9944.*')):
    s=open(f).read(); print(f,len(s),re.findall(r'@[A-Z0-9]+@',s))
print('--- second corrections')
ed('corder-obs',[
 ('10 of 10 with -race;','10 of 10 (CGO_ENABLED=1 go test -race -count=10 -v -run \'^TestAnIntentPastItsBoundGivesUpWhetherTriedOrNot$\' ./internal/dispatch/model/);'),
 ("The first runs of four of these infra groups, in the archives ending b0ac and 89f1, built nothing, since the tester started them in the wrong Go module; this archive holds their rerun.","The first runs of these six infra groups, in the archives ending b0ac, 89f1 and 57f3, built nothing, since the tester started them in the wrong Go module; this archive holds their rerun."),
 ('Sending one event at a time cost there what it cost on main:','Sending one event at a time cost there about what it cost on main:'),
])
for f in ('cburst-obs','cimport-obs','corder-obs'):
    ed(f,[('it changes files that their tests are built from (','it changes files that the outbox\'s tests are built from (')])
ed('cstream-obs',[("the listener's /readyz was 200 after each.","the listener's /readyz was 200 after each. This is the second drive: in the first the tester's script overwrote main's listener while it ran, and the stack died before the head's listener started.")])
for f in sorted(glob.glob('*-9944.*')):
    s=open(f).read(); print(f,len(s),re.findall(r'@[A-Z0-9]+@',s))
