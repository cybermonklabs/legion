#!/usr/bin/env bash
# people-ends-whole.sh: the vets, and every test of cmd/cipherd and of the packages that parts 6, 7 and 9 of the ends change
set -uo pipefail; cd packages/envoy
go vet ./... ; echo "vet $?"; go vet -tags testhooks ./... ; echo "vet testhooks $?"
p="./internal/cipher/api ./internal/cipher/oauth ./internal/cipher/oauthstore ./internal/cipher/ends ./internal/cipher/enroll ./internal/cipher/requests ./internal/cipher/store/... ./internal/cipher/natscallout ./cmd/cipher-refgen"
go test -tags testhooks -json -timeout 40m $p ./cmd/cipherd > /tmp/whole.json; echo "tests $?"
python3 - <<'P'
import json,collections
o=collections.defaultdict(list); r=collections.defaultdict(collections.Counter); bad=[]; skip=[]
for l in open('/tmp/whole.json'):
    try: e=json.loads(l)
    except ValueError: continue
    k=(e.get('Package'),e.get('Test'))
    if e.get('Action')=='output': o[k].append(e['Output'])
    if e.get('Action') in('pass','fail','skip') and e.get('Test'):
        r[k[0]][e['Action']]+=1
        if e['Action']=='fail': bad.append(k)
        if e['Action']=='skip': skip.append(k)
    if e.get('Action')=='fail' and not e.get('Test'): print('RED package',k[0])
for p,c in sorted(r.items()): print('COUNT',p,dict(c))
for k in skip: print('SKIP',*k)
for k in bad: print('RED',*k); print(''.join(o[k])[-3000:])
P
