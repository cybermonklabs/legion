#!/usr/bin/env python3
"""mkgrant.py <packages/envoy of the merged head> <dest>: the grant cases of c-order on the grant that a hub issues, with main's family denies, as an overlay of the test files that build a grant from natsgrant alone. Prints what each file already does."""
import json,os,re,sys
C,D=sys.argv[1].rstrip('/')+'/',sys.argv[2]
files=['cmd/dispatch/outbox_connection_test.go','cmd/dispatch/outbox_connection_live_test.go','cmd/dispatch/outbox_reads_connection_test.go','cmd/dispatch/outbox_machine_id_test.go','natsgrant/dispatch_inbox_live_test.go']
done=[]
for f in files:
    s=open(C+f).read(); bare=re.findall(r'(?<!FamilyDeny\()natsgrant\.(Dispatch|Host)\(',s); has=s.count('natsgrant.FamilyDeny(')
    print(f, 'issued:',has,'bare Dispatch/Host:',len(bare))
    n=re.sub(r'(?<!FamilyDeny\()natsgrant\.Dispatch\(((?:[^()]|\([^()]*\))*)\)',r'natsgrant.FamilyDeny(natsgrant.Dispatch(\1), natsgrant.FamilyGrantListener)',s)
    n=re.sub(r'(?<!FamilyDeny\()natsgrant\.Host\(((?:[^()]|\([^()]*\))*)\)',r'natsgrant.FamilyDeny(natsgrant.Host(\1), natsgrant.FamilyGrantHost)',n)
    if n!=s: os.makedirs(os.path.dirname(f'{D}/{f}'),exist_ok=True); open(f'{D}/{f}','w').write(n); done.append(f)
if done: json.dump({'files':done},open(D+'/files.json','w'))
print('changed:',done)
