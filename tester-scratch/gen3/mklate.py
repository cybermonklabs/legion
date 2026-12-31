"""mklate.py: controls 19 and 28 on tests that go on past their first finding, as parts/late.tsv."""
import subprocess,re,os
G=os.path.dirname(os.path.abspath(__file__)); S=G+'/src/'; g=lambda *a: subprocess.run(['git','-C',S,*a],capture_output=True,text=True)
def make(label,base,rows):
    files=sorted(set(re.findall(r'^\+\+\+ b/(\S+)',open(f'{G}/ctl/{base}.patch').read(),re.M))|{f for f,_,_ in rows})
    r=g('apply',f'{G}/ctl/{base}.patch'); assert not r.returncode,r.stderr
    for f,a,b in rows:
        s=open(S+f).read(); assert s.count(a)==1,(label,a[:60],s.count(a)); open(S+f,'w').write(s.replace(a,b))
    open(f'{G}/ctl/{label}.patch','w').write(g('diff','--',*files).stdout); g('checkout','-q','HEAD','--',*files); print(label,'written')
T='packages/envoy/internal/bus/reply_path_state_test.go'; s=open(S+T).read(); i=s.index('func TestARefusalQueuedBeforeAReconnectCountsInItsOwnLife'); body=s[i:s.index('\n}\n',i)]
ls=[l+'\n' for l in body.split('\n') if "after life 1's refusal, handled while" in l or "after life 1's disconnect" in l]; assert len(ls)==2
make('c19b','c19',[(T,l,'') for l in ls])
P='packages/envoy/internal/dispatch/outbox/prior_sends_test.go'
make('c28b','c28',[(P,'		t.Fatalf("'+a,'		t.Errorf("'+a) for a in ("the first take's scan ended %+v, want it fenced by its record\", end)",'the turn whose take was written over ended %q, want %q", end, holdLost)')])
open(G+'/parts/late.tsv','w').write('c19b\t19, the test goes on to the new life\tinternal/bus\t^(TestARefusalQueuedBeforeAReconnectCountsInItsOwnLife)$\t\nc28b\t28, the tests go on past their first finding\tinternal/dispatch/outbox\t^(TestABatchRecordedAfterItsProcessTookTheHoldAgainMarksNothing|TestAnEarlierTakeThatLandsLateEndsTheTurn)$\t\n')
