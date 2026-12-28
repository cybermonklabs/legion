"""mk005d.py: the four records at 005d294e, from the filled ones at 2fd67368."""
import re,glob
H='005d294e1c9842f365566e839bbe788918ac132b'
new=(f"For the head {H} (tree f697a87f), against Verification v50 and spec v38, 2026-12-28. The head is one commit past 2fd67368: it restores one of main's tests in internal/dispatch/model/delivery_intent_test.go and adds a sentence to internal/dispatch/outbox/THROUGHPUT.md, which no Go file, build file or script names. It changes no product code and no other test, so what ran at 2fd67368 is carried. "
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
    open(f+'-005d.txt','w').write(s)
for f in ('cburst-nc','cstream-nc','cimport-nc','corder-nc'):
    s=open(f+'-2fd6.txt').read()
    if f=='cburst-nc' or f=='cstream-nc' or f=='corder-nc': s=s.replace("Main's merge changes no function","The merge of main fd17fb18, and the commit after it, change no function")
    s=s.replace('ran again at this head','ran again at 2fd67368').replace('At this head: the same label','At 2fd67368: the same label')
    open(f+'-005d.txt','w').write(s)
for f in sorted(glob.glob('*-005d.txt')):
    s=open(f).read(); print(f,len(s),re.findall(r'@[A-Z0-9]+@',s),[m.group(0) for m in re.finditer(r'.{30}this head.{25}',s)])
