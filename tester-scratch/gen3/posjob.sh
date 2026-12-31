#!/usr/bin/env bash
# posjob.sh: each line of part: label, package, tags, race, tests. A named test with no result line of its own is reported as missing.
set -u
cd "$RT_ROOT"; here=/work/tmp/pos; proof=/work/tester-proof; mkdir -p $proof; export CGO_ENABLED=1 GOWORK=off GOFLAGS=''
export DISPATCH_TEST_DATABASE_URL="${DISPATCH_TEST_DATABASE_URL:-${LEGION_TEST_PG_DSN:-}}" LEGION_TEST_PG_DSN="${LEGION_TEST_PG_DSN:-${DISPATCH_TEST_DATABASE_URL:-}}"
echo "tester: head $(git rev-parse HEAD) tree $(git rev-parse 'HEAD^{tree}')"; bad=0; all=0
while IFS=$'\t' read -r label pkg tags race tests; do
  [ -n "$label" ] || continue; [ -n "$tests" ] || { echo "tester: $label NAMES NO TEST"; bad=$((bad+1)); continue; }; [ "$race" = race ] || race=; b=$SECONDS
  (cd packages/envoy && go test -tags "$tags" ${race:+-race} -count=1 -timeout 1500s -v -run "$tests" "./$pkg") > $proof/$label.log 2>&1; code=$?
  python3 - "$tests" $proof/$label.log $label $code $((SECONDS-b)) <<'P'
import re,sys
t=sys.argv[1][2:-2].split('|'); s=open(sys.argv[2],errors='replace').read()
got=dict((m[2],m[1]) for m in re.finditer(r'^--- (PASS|FAIL|SKIP): (\S+)',s,re.M))
n=lambda k: sum(got.get(x)==k for x in t); miss=[x for x in t if x not in got]
print(f'tester: {sys.argv[3]} exit={sys.argv[4]} {sys.argv[5]}s pass={n("PASS")} of {len(t)} fail={[x for x in t if got.get(x)=="FAIL"]} skip={[x for x in t if got.get(x)=="SKIP"]} missing={miss[:6]} others={len(set(got)-set(t))}')
E=sys.argv[4]!='0' or miss or n('SKIP') or len(got)!=len(t)
if E:
    seen=[]
    for l in s.splitlines():
        if re.search(r'_test\.go:\d+: |gave up waiting|^panic|\.go:\d+:\d+: |build failed|DATA RACE|^\s*--- FAIL',l) and not re.search(r'storetest:|seeded rows|solo template|stores are in memory',l) and l not in seen: seen.append(l)
    for l in seen[:14]: print('tester:      '+l[:400])
sys.exit(1 if E else 0)
P
  [ $? = 0 ] || bad=$((bad+1)); all=$((all+1))
done < $here/part
echo "tester: POSITIVES DONE bad=$bad of $all"
