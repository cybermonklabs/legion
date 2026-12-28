#!/usr/bin/env bash
# ab-round.sh <8-digit head>: fetch a round's archives, read each named test's own result, and c-burst's comparison with its probes and throttling.
W=$(cat /legion/scratch/tmp/infra9586-tester-current); S=$1
for p in outbox cmd main roll label two ab; do l=$(grep -lE 'stored as gs://' $W/logs/$S-$p.log $W/logs/$S-$p.launch? 2>/dev/null | head -1); [ -n "$l" ] && echo "$p $(bash $W/fetch.sh $l $W/arch/$S/$p | tail -1)" || echo "$p NO ARCHIVE"; done
python3 - $W $S <<'PY'
import json,glob,sys,collections
W,S=sys.argv[1:]; bad=[]
for p in('outbox','cmd','main'):
    for x in json.load(open(f'{W}/jobs/{S}/plan-{p}.json'))['positive']:
        fs=glob.glob(f"{W}/arch/{S}/{p}/**/{x['label']}.jsonl",recursive=True)
        if not fs: bad.append(x['label']); print(x['label'],'NO OUTPUT'); continue
        c=collections.Counter(); race=0
        for l in open(fs[0],errors='replace'):
            try: e=json.loads(l)
            except ValueError: continue
            if e.get('Test') and e['Action'] in('pass','fail','skip'): c[(e['Test'],e['Action'])]+=1
            race+='DATA RACE' in (e.get('Output') or '')
        want=3 if '-count=3' in x['args'] else 1; miss=[t for t in x['roots'] if c[(t,'pass')]!=want]; ns=[k for k in c if k[1]!='pass']
        print(x['label'],len(x['roots'])-len(miss),'of',len(x['roots']),'x',want,'missing',miss[:5],'fail/skip',ns[:5],'races',race); bad+=miss+ns
print('BAD',bad)
PY
P=$(dirname "$(find $W/arch/$S/ab -name jitter.txt 2>/dev/null | head -1)"); [ -d "$P" ] && python3 $W/rec/ab550e.py $P | cut -c1-300; grep -hoE '^(alone|group) .*throttled.*' $W/logs/$S-ab.log | awk '{match($0,/\[.*\]/);r=substr($0,RSTART+1,RLENGTH-2);split(r,a,/ *-> */);split(a[1],b," ");split(a[2],c," ");if(c[1]>b[1])print $1,$2,$3,"throttled",c[1]-b[1],"times",(c[2]-b[2])/1000,"ms"}' | sort -k7 -rn | head -8
