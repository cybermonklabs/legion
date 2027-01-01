set -uo pipefail
# first of all, before anything is fetched or built: is this another machine than the one that must not be disturbed
here=$(curl -fsS --max-time 5 --retry 3 -H 'Metadata-Flavor: Google' http://metadata.google.internal/computeMetadata/v1/instance/id); [ -n "$here" ] || { echo "PROVES NOTHING: this machine's id cannot be read"; exit 1; }; [ "$here" != "${NOT_ON:?no machine named to stay away from}" ] || { echo 'REFUSED: this is the machine that must not be disturbed'; exit 1; }; echo "NAMED MACHINE $here, another one than $NOT_ON"
H=0b2a82802cf8e022553786178dbf9d14dc53b1df; B2=; M=3cdc0742bbd365e6410ca0c6ea834b7d0d983fed; WANT=c7a39bd2ef97886f5e9c651d6db06b737206b33b
[ "$(git rev-parse HEAD)" = $H ] || { echo "NOT THE HEAD"; exit 71; }
for c in $M $B2 012c2576388c8f45af4c84eec6bef50e7422692e; do git cat-file -e "$c^{commit}" 2>/dev/null || git fetch -q --no-tags https://github.com/cybermonklabs/legion.git $c || { echo "CANNOT FETCH $c"; exit 71; }; done
mc() { git -c user.name=tester -c user.email=tester@example.invalid commit-tree "$1" -p $2 -p $3 -m 'scratch merge in the pod, never pushed'; }
T1=$(git merge-tree --write-tree $M $H | head -1); C1=$(mc $T1 $M $H) || exit 71
if [ -n "$B2" ]; then TREE=$(git merge-tree --write-tree $C1 $B2 | head -1); MC=$(mc $TREE $C1 $B2) || exit 71; else TREE=$T1; MC=$C1; fi
[ "$TREE" = $WANT ] || { echo "MERGE GAVE $TREE"; exit 71; }
git -c advice.detachedHead=false checkout -q --detach "$MC" || exit 71
fix_build() { local f=packages/envoy/internal/dispatch/api/issue_list_equality_test.go; sed -i '342s/s\.queryListing(/s.queryListingAtCut(/' $f; [ -z "$(git status --porcelain)" ] || git -c user.name=tester -c user.email=tester@example.invalid commit -qam 'the build fix of #16010, in the pod'; }
true
echo "INPUT search=$H text=$B2 main=$M tree=$(git rev-parse 'HEAD^{tree}') dirty=$(git status --porcelain | wc -l)"
[ -n "${DISPATCH_TEST_DATABASE_URL:-}" ] || { echo "no test database"; exit 2; }
ROOT=$PWD; KIT=/work/tmp/kit; mkdir -p $KIT; cp -r /work/tmp/start/kit/. $KIT/ || exit 71
D=./internal/dispatch; bad=0
one() { local n=$1 want=$2 pkg=$3 run=$4; git diff > "$O/$n.patch"; (cd packages/envoy && go test ${TAGS:+-tags $TAGS} -count=1 -timeout ${LIMIT:-40m} -v -run "$run" $pkg) > "$O/$n.log" 2>&1; local rc=$?
  echo "RUN $n want=$want exit=$rc passed=$(grep -c -- '^ *--- PASS' "$O/$n.log") top=$(grep -c -- '^--- PASS' "$O/$n.log") failed=$(grep -c -- '^ *--- FAIL' "$O/$n.log") skipped=$(grep -c -- '^ *--- SKIP' "$O/$n.log")"
  grep -aE -- '--- (FAIL|SKIP)|_test\.go:[0-9]+:|build failed|^panic|^[a-z_/]+\.go:[0-9]+' "$O/$n.log" | grep -avE 'storetest: |cloned from|made in|level=(INFO|WARN|DEBUG)' | cut -c1-${WIDE:-420} | head -${5:-14}
  grep -qaE 'build failed|no tests to run|PROVES NOTHING' "$O/$n.log" && { echo "PROVES NOTHING $n"; bad=1; }; if [ $want = fail ]; then [ $rc != 0 ] || bad=1; elif [ $want = pass ]; then [ $rc = 0 ] || bad=1; fi; }
break_() { python3 $KIT/controls.py $1 || { bad=1; git checkout -q HEAD -- .; return 1; }; }
heal() { git checkout -q HEAD -- . ; git status --porcelain | head -3; }
