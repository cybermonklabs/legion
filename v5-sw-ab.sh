#!/usr/bin/env bash
# Scratch for INFRA-9380 lane V5, never merged. Times TestTheVocabularyNamesEveryFactType, the body
# of //packages/daemon/internal/intake:intake_source_walk_test, on one pod: tree "head" is this
# checkout, tree "main" is $RT_SECOND_ROOT. Both test binaries are built first; then each runs
# <runs> times, alternating, each run with a fresh GOCACHE (as a sandbox has), with nothing else
# running. Exits 1 unless every run printed a duration.
set -u
head_root=$(cd "$(dirname "$0")" && pwd)
main_root=${RT_SECOND_ROOT:?RT_SECOND_ROOT is unset}
runs=${1:-5}
test_name=TestTheVocabularyNamesEveryFactType
work=$(mktemp -d)
root_of() { if [ "$1" = head ]; then echo "$head_root"; else echo "$main_root"; fi; }
echo "go: $(go version); cpus: $(nproc); cgroup cpu.max: $(cat /sys/fs/cgroup/cpu.max 2>/dev/null)"
for side in head main; do
  root=$(root_of "$side")
  python3 - "$root/packages/daemon/internal/intake/BUILD.bazel" "$side" <<'EOF'
import re, sys
s = open(sys.argv[1]).read()
i = s.find('"intake_source_walk_test"')
block = s[s.rfind("\n", 0, i):s.find("\n)", i)] if i >= 0 else ""
print(sys.argv[2], "rule:", " ".join(l.strip() for l in block.splitlines() if re.search(r"deadline|timeout|size", l)) or "not found")
EOF
  (cd "$root/packages/daemon" && go test -c -o "$work/$side.test" ./internal/intake) >"$work/$side-build.log" 2>&1 || { echo "$side: test binary build failed"; tail -20 "$work/$side-build.log"; exit 70; }
  echo "$side: built $(cd "$root" && git rev-parse HEAD 2>/dev/null || echo '(no git)')"
done
measured=0
for r in $(seq 1 "$runs"); do
  for side in head main; do
    root=$(root_of "$side")
    cache=$(mktemp -d "$work/gocache.XXXX")
    cd "$root/packages/daemon/internal/intake" || exit 70
    s=$(date +%s.%N)
    GOCACHE=$cache "$work/$side.test" -test.run "^${test_name}\$" -test.count=1 -test.v >"$work/$side-$r.log" 2>&1
    rc=$?
    e=$(date +%s.%N)
    dur=$(python3 -c 'import re,sys; m=re.findall(r"--- (PASS|FAIL): '"$test_name"' \(([0-9.]+)s\)", open(sys.argv[1]).read()); print(f"{m[-1][0]} {m[-1][1]}s" if m else "")' "$work/$side-$r.log")
    echo "round=$r side=$side rc=$rc wall=$(python3 -c "print(f'{$e-$s:.1f}')")s test=${dur:-NONE}"
    [ -n "$dur" ] && measured=$((measured + 1)) || tail -15 "$work/$side-$r.log"
    rm -rf "$cache"
  done
done
echo "measured=$measured of $((2 * runs))"
[ "$measured" = $((2 * runs)) ] || exit 1
