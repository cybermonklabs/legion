# points.py LOG...: which orders show the reviewer's points on d8de985b, by what happens in them and not only by the fault's name.
import re,sys
pts={k:[] for k in ('1a no claim once the rights are back','1b looks go on under refused rights','2 a release waits, and heartbeats bring neither a look nor a claim','3 a look from before the word ends a claim by force','4 a release that had to wait, a claim, and the next release goes past what is open','7 a late epoch is held while a receipt is owed',
 'A1 the host hears held, and its mail is not read, a release from over twelve minutes before','A2 a held below the known epoch comes last, and nobody claims the free role','A3 a look from before the word tells of another holder, and the claim by force ends with that','A4 a late epoch is released before its ten seconds, and a receipt is owed',
 'B1 a claim has to wait, and heartbeats bring no look','B2 a refusal crosses the word of a release, and nobody claims the free role')}
key=lambda n: next(k for k in pts if k.startswith(n+' '))
for f in sys.argv[1:]:
    for m in re.finditer(r'^EACH ([^\n]*)\n(.*?)\nEND$',open(f,errors='replace').read(),re.S|re.M):
        what,L=m[1],m[2].split('\n'); E=[(float(k[1]),re.sub(r'\s+',' ',k[2].strip())) for l in L if (k:=re.match(r'\s*([\d.]+) (.*)$',l))]
        i=next((i for i,(t,x) in enumerate(E) if x=='WRONG: '+what),None)
        if i is None: continue
        t0,B=E[i][0],E[:i]; s=re.search(r'= seed (\d+)( [^\n]*)?',m[2]); name=(s[1]+('w' if s[2] else '')) if s else ' | '.join(x[2:] for _,x in E if x.startswith('= '))[:150]
        words=[(t,x[10:]) for t,x in B if x.startswith('the host: ')]
        if 'new rights have come after a not_allowed' in what: pts[key('1a')].append((len(B),name))
        if 'the rights are refused, and a look goes' in what: pts[key('1b')].append((len(B),name))
        if 'neither a look nor the claim' in what or 'nothing has gone for it' in what or 'late' in what:
            w=[(t,re.search(r'wait ([\dhms.]+)',x)[1]) for t,x in B if x.startswith('the release: wait')]
            dur=lambda x: sum(float(n)*{'h':3600,'m':60,'s':1}[u] for n,u in re.findall(r'([\d.]+)([hms])',x))
            rw=[t+dur(re.search(r'wait ([\dhms.]+)',x)[1]) for t,x in B if x.startswith('the read: wait')]
            beats=[t for t,x in B if x=='a heartbeat']; goes=[t for t,x in B if re.match(r'(a look goes|claim \d+ goes)',x)]
            for t,d in w:
                wants=lambda x: ([q for q in words if q[0]<=x] or [(0,'claim')])[-1][1].startswith('claim')
                b=[x for x in beats if t+5<x<min(t+dur(d),t0) and wants(x) and not any(x-40<=g<=x+6 for g in goes) and not any(r>x for r in rw)]
                if dur(d)>=120 and len(b)>1: pts[key('2')].append((len(B),name)); break
        if 'claim by force waits for a look' in what and words and words[-1][1]=='claim by force':
            a=[float(re.search(r'asked at ([\d.]+)',x)[1]) for t,x in B if t>=words[-1][0] and x.startswith('the look:') and ', me,' in x.replace('01a2a80a-e8ad-7241-9081-1218b905fe01 process-1','me') and 'asked at' in x]
            if a and min(a)<words[-1][0]: pts[key('3')].append((len(B),name))
        if 'a release goes although the host has a message open' in what and len(words)>1 and words[-1][1] in ('release','hand back'):
            tw=words[-1][0]; c=[t for t,x in words[:-1] if x.startswith('claim')]
            if c and any(x.startswith('the release: wait') and any(t<=q for q in c) for t,x in B) and any(t<max(c) and re.match(r'a release goes under',x) for t,x in B) and re.search(r'under (\d+)',E[i-1][1]) and any(t<max(c) and x==E[i-1][1] for t,x in B): pts[key('4')].append((len(B),name))
        if 'mail' in what and ('does not run' in what or 'is not read' in what):
            r=[t for t,x in B if re.match(r'a release goes under',x)]
            if r and t0-r[-1]>700 and words and words[-1][1].startswith('claim'): pts[key('A1')].append((len(B),name))
        if 'nobody else has it' in what or 'nothing has gone for it' in what:
            top=0; late=None
            for t,x in B:
                k=re.search(r'the look: epoch (\d+), nobody',x)
                if k: top=max(top,int(k[1]))
                k=re.match(r'claim \d+: held (\d+)',x)
                if k: late=t if int(k[1])<top else None
                if re.match(r'claim \d+ goes',x): late=None
            if late is not None: pts[key('A2')].append((len(B),name))
        if ('nobody else has it' in what or 'nothing has gone for it' in what) and words and words[-1][1]=='claim by force':
            tw=words[-1][0]
            for t,x in B:
                k=re.match(r'the look: epoch \d+, 01a2a80a.*asked at ([\d.]+)',x)
                if k and t>=tw and float(k[1])<tw and 'fe01 process-1' not in x and any(q==t and y.startswith('the host hears lost') for q,y in B): pts[key('A3')].append((len(B),name)); break
        if 'a release goes although the host has a message open' in what:
            e=re.search(r'under (\d+)',E[i-1][1]); tw=words[-1][0] if words else 0
            if e:
                f0=next((t for t,x in B if re.search(r'(held |epoch )'+e[1]+r'(,|$)',x)),None)
                if f0 is not None and f0>tw and t0-f0<9.7: pts[key('A4')].append((len(B),name))
        if 'a heartbeat passes without a look' in what:
            w=[(t,re.search(r'wait ([\dhms.]+)',x)[1]) for t,x in B if x.startswith('the claim: wait')]
            d2=lambda x: sum(float(n)*{'h':3600,'m':60,'s':1}[u] for n,u in re.findall(r'([\d.]+)([hms])',x))
            hb=[t for t,x in B if x=='a heartbeat']
            if w and hb and any(t<hb[-1]<t+d2(d) for t,d in w): pts[key('B1')].append((len(B),name))
        if 'nobody else has it' in what or 'nothing has gone for it' in what:
            free=None; late=False
            for t,x in B:
                if re.search(r'the look: epoch \d+, nobody',x): free=t; late=False
                elif re.match(r'claim \d+: refused, 01a2a80a',x) and free is not None and 'fe01 process-1' not in x: late=True
                elif re.match(r'claim \d+ goes',x): late=False
            if late: pts[key('B2')].append((len(B),name))
        if 'and does not release it' in what and 'does not want' in what:
            owed=[x for t,x in B if x in ('= a receipt is owed','= the receipt is answered')]
            if owed and owed[-1]=='= a receipt is owed': pts[key('7')].append((len(B),name))
import os
for k,v in pts.items(): v=sorted(set(v)); print(f'{len(v):4d}x {k}: '+', '.join(n for _,n in v[:6]))
