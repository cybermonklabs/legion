#!/bin/bash
# run.sh PLAYS FIRST [DEPTH]: the scripts, the known seeds of seeds.txt, PLAYS random orders and PLAYS from the named
# starts (seeds from 4*FIRST on), and every order of DEPTH events. SHARES is how many go side by side, RANDOM_MINUTES
# and SHORT_MINUTES cut those two parts, and a part that is cut says so. BUILDS plays the broken builds as the last part,
# that many side by side.
cd "$(dirname "$0")" || exit 1
export GOFLAGS=-mod=mod GOWORK=off
mkdir -p out && go test -c -vet=off -o out/s.test ./nativeclient || exit 1
sha256sum nativeclient/lease*.go | tee out/state.txt | cut -c1-12,65-
bad=()
# A part passes if its last line is PASS and nothing in it was cut. The part before is only there to be compared.
say() {
  [ "$1" = before ] || { [ "$(tail -1 "out/$1.log")" = PASS ] || bad+=("$1: last line $(tail -1 "out/$1.log" | cut -c1-40)"); grep -q ': CUT ' "out/$1.log" && bad+=("$1: cut"); }
  echo "$1: last line $(tail -1 "out/$1.log"), pass $(grep -cE '^ *--- PASS' "out/$1.log"), fail $(grep -cE '^ *--- FAIL' "out/$1.log"), cut $(grep -c ': CUT ' "out/$1.log"), $(grep -hoE ': [0-9]+ orders( played.*)?$' "out/$1.log" | awk '{n+=$2} END {print n+0}') orders, ${SECONDS}s"
}
play() { out/s.test -test.v -test.timeout=5h -test.parallel=${PARALLEL:-20} -test.run "$1" "${@:2}"; }
SECONDS=0; play '^TestLease' -test.skip 'RandomOrders|EveryOrder' > out/scripts.log 2>&1; say scripts
grep -E '^ *--- FAIL' out/scripts.log
SECONDS=0; EACH=1 SEEDS="$(tr '\n' ' ' < seeds.txt)" play '^TestLeaseRandomOrders' > out/seeds.log 2>&1; say seeds
python3 each.py out/seeds.log | cut -c1-600
SECONDS=0; EACH=1 PLAYS=$1 FIRST=$2 MINUTES=${RANDOM_MINUTES:-0} play '^TestLeaseRandomOrders' > out/random.log 2>&1; say random
if [ -d before ]; then
  go test -c -vet=off -o out/before.test ./before || exit 1
  SECONDS=0; EACH=1 PLAYS=$1 FIRST=$2 MINUTES=${RANDOM_MINUTES:-0} out/before.test -test.v -test.timeout=5h -test.parallel="${PARALLEL:-20}" -test.run '^TestLeaseRandomOrders' > out/before.log 2>&1; say before
  python3 kinds.py out/random.log out/before.log
else
  python3 kinds.py out/random.log
fi
SECONDS=0; EACH=1 DEPTH=${3:-3} MINUTES=${SHORT_MINUTES:-0} play '^TestLeaseEveryOrder' > out/short.log 2>&1; say short
grep -hE '_test.go:[0-9]+: .*, in [0-9]+ of [0-9]+ orders' out/short.log | sed 's/, such as:.*//'
grep -h 'orders played\|: CUT ' out/short.log | cut -c1-200
[ -n "$BUILDS" ] && { SECONDS=0; python3 builds.py "$BUILDS" > out/builds.log 2>&1 || bad+=("builds: $(tail -1 out/builds.log | cut -c1-200)"); cut -c1-600 out/builds.log; echo "builds: ${SECONDS}s"; }
echo; echo "run.sh is through, on the part and the judge of:"; cut -c1-12,65- out/state.txt | grep -E "lease(_due|_events|_judge|_watch_test|_search_test)?\.go"
[ ${#bad[@]} = 0 ] && { echo "ALL PARTS PASSED"; exit 0; }
printf 'FAILED %s\n' "${bad[@]}"; exit 1
