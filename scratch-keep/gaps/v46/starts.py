"""starts.py BINARY ids...: plays the mailbox's search for each start alone, one run at a time under 60 seconds and `ulimit -v 5000000`; `-` is the unbroken code."""
import os,re,subprocess,sys,time
G='/legion/scratch/tmp/core62/gaps/'; E='/legion/scratch/tmp/infra9024-r12.Vz7asB/box/packages/envoy/nativeclient'; binary=sys.argv[1]
s=open(G+'snap/inbox_test.go').read(); s=s[s.index('func mailStarts()'):]; s=s[s.index('return map'):s.index('\n}\n')]
names=re.findall(r'^\t\t"([^"]+)":',s,re.M); only=os.environ.get('ONLY')
for id in sys.argv[2:]:
    for n in names:
        if only and not re.search(only,n): continue
        began=time.time(); pick='TestInbox_EveryOrderOfAFewEvents/starts/^'+re.escape(n.replace(' ','_')).replace('/','.')+'$'
        r=subprocess.run(['bash','-c','ulimit -v 5000000; exec timeout 60 "$@"','x',binary,'-test.run',pick,'-test.timeout','55s','-test.v'],cwd=E,env=dict(os.environ,NATIVECLIENT_BROKEN='' if id=='-' else id),capture_output=True,text=True,errors='replace')
        t=r.stdout+r.stderr; why=[x[:420] for x in re.findall(r'_test\.go:\d+: (.*)',t) if 'no run of the search has met' not in x]
        print(f"[{id}] {n}: {'timeout' if 'timed out' in t or r.returncode==124 else ''} {time.time()-began:.0f} s | {'; '.join(why)}",flush=True)
