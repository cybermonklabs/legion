#!/bin/bash
# usage: openof.sh <name...>: per running log which labels have ended (from the event lines) and which have not
cd "$(dirname "$0")"; for n in "$@"; do python3 -I - $n <<'P'
import re,sys
n=sys.argv[1]; L=[l for l in open(f'miss.{n}.txt').read().split()]
t=open(f'rt-one-{n}.log',errors='replace').read().replace('\x16','')
p=set(re.findall(r'(?m)^(?:INFO: From Testing |PASSED: |FAIL: |TIMEOUT: )(//[^ :]+:[^ :]+)',t))|set(re.findall(r'(?m)^(//\S+) +(?:\(cached\) )?(?:PASSED|FAILED|TIMEOUT)',t))
print(n,'ended by name:',len(p&set(L)),'of',len(L)); print('  not named yet:',' '.join(x.split('/')[-1] for x in L if x not in p))
P
done
