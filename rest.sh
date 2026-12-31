# rest.sh: HEAD_IS=<head> [WORK="<breaks of the rows that a statement reads>"] [WHOLE=1: the past-time tests at the head, WHOLE=search: those of the search alone] [ALONE=<file>: each test of that file of the search tests by itself, with its time] [BREAKS="<breaks>"]. A break of the text of a document is put to the routes, each other one to the search
set -uo pipefail
J=${HEAD_IS:?name the head}; M=3925a28f2ea5b16ffe32d2d57276a4db87199bb4; [ "$(git rev-parse HEAD)" = $J ] || { echo NOT THE HEAD; exit 71; }
git cat-file -e "$M^{commit}" 2>/dev/null || git fetch -q --no-tags origin main || git fetch -q --no-tags https://github.com/cybermonklabs/legion.git main
M=$(git rev-parse "$M^{commit}") || exit 71
KIT=/work/tmp/kit; mkdir -p /work/out; [ -s $KIT/controls16.py ] || exit 71
D=./internal/dispatch; bad=0
echo "INPUT head=$J main=$M dirty=$(git status --porcelain | wc -l)"
tests() { local n=$1 want=$2 q rx l; shift 2; for q in "$@"; do rx=${RX:-$(grep "^$q " $KIT/pkgs.txt | cut -d' ' -f2-)}; l=/work/out/$n.$(echo $q | tr / _).log
  (cd packages/envoy && go test -tags testhooks -count=1 -v -timeout 50m -run "$rx" $D/$q/) > $l 2>&1; local rc=$?
  echo "RUN $n $q exit=$rc passed=$(grep -c -- '^--- PASS' $l) failed=$(grep -c -- '^--- FAIL' $l) skipped=$(grep -c -- '^--- SKIP' $l)"
  grep -ahE '^--- FAIL' $l | sed -E 's/--- FAIL: (\S+) .*/\1/' | sort -u | paste -sd' ' | cut -c1-1500 | sed "s|^|FAILED $n $q: |"
  grep -aE -- '_test\.go:[0-9]+:|build failed|^panic|^[a-z_/.]+\.go:[0-9]+' $l | grep -avE 'storetest: |cloned from|level=(INFO|WARN|DEBUG)' | cut -c1-330 | head -8 | sed "s/^/  $n: /"
  grep -ahE '^--- (PASS|SKIP)' $l | sed -E "s#^--- (PASS|SKIP): (\S+) .*#NAME $n $q \1 \2#"
  grep -ahE '^--- (PASS|FAIL): ' $l | sed -E 's/^--- (PASS|FAIL): (\S+) \((.*)s\)$/\3 \2 \1/' | sort -rn | head -12 | sed "s|^|TIME $n $q |"
  grep -ahoE 'ROWS (words|page) .*' $l | sed "s/^/$n: /"; grep -ahE 'GET .* rows, and then' $l | sed -E "s/^ +/$n: /" | cut -c1-300
  grep -qaE 'build failed|no tests to run' $l && { echo "PROVES NOTHING $n $q"; bad=1; }; [ $want = any ] || [ $rc = 0 ] || bad=1; done; }
T=packages/envoy/internal/dispatch/api/tests/search/z_tester_words_test.go; cp $KIT/z_tester_words_test.go $T
export RX='^(TestZTesterEachStatementOfASearchAtACutReadsNoAskOrMessageItsTextsDoNotReach|TestASearchAtACutTestsNoAskOrMessageItsTextsDoNotReach|TestADocumentsTextAtACutBuildsNoAskOfAnotherIssue)$'
[ -z "${WORK:-}" ] || tests head pass api/tests/search api/tests/routes
for n in ${WORK:-}; do python3 $KIT/controls16.py $n || { bad=1; git checkout -q HEAD -- .; continue; }; echo "BREAK $n: $(git diff --stat | tail -1)"; tests $n any api/tests/search; git checkout -q HEAD -- .; done
rm -f $T; unset RX
case "${WHOLE:-}" in '') ;; search) tests head-whole pass api/tests/search;; *) tests head-whole pass api/tests/search api/tests/routes;; esac
if [ -n "${ALONE:-}" ]; then f=packages/envoy/internal/dispatch/api/tests/search/$ALONE; for t in $(sed -nE 's/^func (Test[A-Za-z0-9_]+)\(t .*/\1/p' $f); do l=/work/out/alone-$t.log
  (cd packages/envoy && go test -tags testhooks -count=1 -v -timeout 10m -run "^$t\$" $D/api/tests/search/) > $l 2>&1; rc=$?; echo "ALONE $t exit=$rc $(grep -aoE "^--- (PASS|FAIL|SKIP): $t \([0-9.]+s\)" $l | grep -oE '[A-Z]+:|[0-9.]+s' | paste -sd' ') of a whole run of $(grep -aoE '^(ok|FAIL)[[:space:]].*[0-9.]+s$' $l | awk '{print $NF}')"; [ $rc = 0 ] || bad=1; done; fi
for n in ${BREAKS:-}; do python3 $KIT/controls16.py $n || { bad=1; git checkout -q HEAD -- .; continue; }; echo "BREAK $n: $(git diff --stat | tail -1)"; case $n in text-*|head-routes) q=api/tests/routes;; *) q=api/tests/search;; esac; tests $n any $q; git checkout -q HEAD -- .; done
echo "REST_DONE unexpected=$bad"; exit $bad
