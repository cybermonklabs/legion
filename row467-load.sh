#!/usr/bin/env bash
set -uo pipefail
head=$PWD base=$RT_SECOND_ROOT target=//packages/envoy/internal/dispatch/mergewindow:mergewindow_test
out=$(mktemp -d "${RUNNER_TEMP:-/tmp}/row467.XXXXXX")
echo "head $(git -C "$head" rev-parse HEAD) base $(git -C "$base" rev-parse HEAD)"
echo "machine: $(grep -m1 'model name' /proc/cpuinfo | cut -d: -f2-), host $(hostname), $(go version)"
allowed=$(taskset -cp $$ | sed 's/.*: //')
pins=$(python3 -c 'import sys
a=[]
for p in sys.argv[1].split(","):
    l,_,h=p.partition("-"); a+=range(int(l),int(h or l)+1)
print(",".join(map(str,a[:2])))' "$allowed")
echo "allowed CPUs $allowed, pinned to $pins; load average $(cut -d' ' -f1-3 /proc/loadavg)"
git -C "$head" diff --stat "$(git -C "$base" rev-parse HEAD)" HEAD -- packages 2>/dev/null || diff -rq "$base/packages/envoy/internal/dispatch/mergewindow" "$head/packages/envoy/internal/dispatch/mergewindow"
for side in base head; do
  go -C "${!side}/packages/envoy" test -c -o "$out/$side.test" ./internal/dispatch/mergewindow || exit 71
  sha256sum "$out/$side.test"
done
go build -o "$out/check" "$head/bazel/casecap/check.go" || exit 71
n=0
one() {
  local side=$1 load=$2 what=$3 pids=() log
  n=$((n + 1)); log=$out/$(printf %02d $n)-$what-$side-load$load.log
  for _ in $(seq "$load"); do taskset -c "$pins" bash -c 'while :; do :; done' & pids+=($!); done
  (cd "${!side}/packages/envoy/internal/dispatch/mergewindow" && GOMAXPROCS=2 taskset -c "$pins" "$out/$side.test" -test.run '^TestTheAskOrderServesEverySubject' -test.v -test.count=1 -test.timeout 290s) > "$log" 2>&1
  status=$?
  [ "$load" = 0 ] || { kill "${pids[@]}"; wait "${pids[@]}" 2>/dev/null; }
  python3 - "$log" "$out/record.jsonl" <<'PY'
import json,re,sys
r=re.findall(r"^--- (PASS|FAIL|SKIP): (\S+) \(([\d.]+)s\)",open(sys.argv[1],errors="replace").read(),re.M)
with open(sys.argv[2],"w") as f:
    for s,c,t in r: f.write(json.dumps({"case":c,"status":s.lower(),"seconds":float(t)})+"\n")
    f.write('{"complete":true}\n')
print("   "+"; ".join(f"{c.replace('TestTheAskOrderServesEverySubject','T')} {s} {t}s" for s,c,t in r)+f"; subtests passed {len(re.findall('^    --- PASS',open(sys.argv[1],errors='replace').read(),re.M))}")
PY
  "$out/check" --runner go --target "$target" --caps default --records "$out/record.jsonl" 2>&1 | sed 's/^/   /'
  cap=${PIPESTATUS[0]}
  echo "== run $n $what $side load=$load: program exit $status, cap check exit $cap, load average $(cut -d' ' -f1-3 /proc/loadavg)"
  [ "$status" = 0 ] || [ "$cap" = 0 ] || echo "   the program itself did not pass"
}
echo "RULE: the base alone finds the lowest load, from 4 in steps of 2, at which its own test passes but the cap check fails, 3 of 3. Then base and head run in turn, 3 times each, at that load. A head that fails ends the series. A base that passes means too weak a load."
one base 0 quiet
setting=
for load in $(seq 4 2 24); do
  over=0
  for _ in 1 2 3; do one base "$load" search; [ "$cap" = 1 ] && over=$((over + 1)) || break; done
  [ "$over" = 3 ] && { setting=$load; break; }
done
[ -n "$setting" ] || { echo "RESULT: no load up to 24 takes the base past its cap"; exit 72; }
echo "SETTING: load=$setting"
bf=0 hp=0
for _ in 1 2 3; do
  one base "$setting" counted; [ "$cap" = 1 ] && bf=$((bf + 1))
  one head "$setting" counted; [ "$cap" = 0 ] && [ "$status" = 0 ] && hp=$((hp + 1)) || { echo "the head failed: the series ends"; break; }
done
echo "RESULT: load=$setting, the base ran past its cap $bf of 3, the head passed $hp of 3"
for f in "$out"/*.log; do echo "######## $(basename "$f")"; cat "$f"; done
[ "$bf" = 3 ] && [ "$hp" = 3 ]
