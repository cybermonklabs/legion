#!/usr/bin/env bash
# people-join-green.sh: the joined follower: vet of both modules' packages in both modes, and every package under the change
set -uo pipefail
export GOMAXPROCS=8; bad=0 n=0
for tag in none testhooks; do
  flags=(); [ "$tag" = none ] || flags=(-tags "$tag")
  go -C packages/envoy vet "${flags[@]}" ./...; rc=$?; printf 'JOIN_VET_%s_EXIT %d\n' "$tag" "$rc"; [ "$rc" = 0 ] || bad=1
done
for p in "./accesswire/... ./internal/login/... ./internal/cipher/sessionlist ./internal/cipher/sessionpath ./internal/cipher/ends ./internal/cipher/closer ./internal/cipher/projectaccess/... ./internal/cipher/logindb/... ./internal/cipher/config ./internal/cipher/oauth ./internal/cipher/natscallout" ./cmd/cipherd; do
  j=$TMPDIR/join-$((++n)).json
  go -C packages/envoy test -tags testhooks -count=1 -timeout 25m -json $p >"$j"; rc=$?
  python3 - "$j" <<'P'
import json,sys
out={}; res={}
for l in open(sys.argv[1]):
    try: e=json.loads(l)
    except ValueError: continue
    k=(e['Package'].split('/envoy/')[-1],e.get('Test',''))
    if e['Action']=='output': out.setdefault(k,[]).append(e['Output'])
    elif e['Action'] in('pass','fail','skip'): res[k]=(e['Action'],e.get('Elapsed',0))
for k,(a,t) in sorted(res.items()):
    if not k[1]: print('JOIN_PACKAGE',a,k[0],t)
    elif a=='fail': print('JOIN_FAIL',*k); print(''.join(o for o in out.get(k,[]) if '_test.go:' in o or 'panic' in o)[:900])
    elif a=='skip' and '/' not in k[1]: print('JOIN_SKIP',*k)
P
  printf 'JOIN_TEST_EXIT %d %s\n' "$rc" "$p"; [ "$rc" = 0 ] || bad=1
done
exit "$bad"
