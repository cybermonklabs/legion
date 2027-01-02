#!/usr/bin/env bash
# run3.sh <folder> <name> <commit> <label>...: one cluster run under the pod's launch lock; frees only its own lock, as soon as the Job exists
d=$1 n=$2 c=$3; shift 3
K=/legion/scratch/tmp/launching-10507
until mkdir "$K" 2>/dev/null; do find "$K" -maxdepth 0 -mmin +6 -exec rmdir {} \; 2>/dev/null; sleep 10; done
own=$(stat -c '%i %W' "$K"); echo "lock taken $(date -u +%H:%M:%SZ)"
free() { [ -n "$own" ] && [ "$(stat -c '%i %W' "$K" 2>/dev/null)" = "$own" ] && rmdir "$K" && echo "lock freed $(date -u +%H:%M:%SZ)"; own=; }
trap free EXIT
l=(); for t in "$@"; do l+=(--bazel "$t"); done
cd /legion/workspaces/cybermonklabs/legion/infra-10507
LEGION_REMOTE_TEST_SRC_BUNDLE=off "$LEGION_REMOTE_TEST" --ref "$c" "${l[@]}" --cpus 32 --cpu-request 16 --mem 64Gi --work-disk 96Gi --out "$d/$n.log" > "$d/$n.out" 2>&1 & pid=$!
while kill -0 "$pid" 2>/dev/null && ! grep -q 'job builds/' "$d/$n.out" 2>/dev/null; do sleep 5; done
free; wait "$pid"; echo "exit $? $(date -u +%H:%M:%SZ)"
grep -a -o -m1 'run 2027[0-9A-Za-z-]*' "$d/$n.out"
LC_ALL=C grep -a -E -- '^ *--- FAIL|^//packages.*(PASSED|FAILED|TIMEOUT|NO STATUS)|^Executed|^ERROR|\.go:[0-9]+:[0-9]+: ' "$d/$n.log" | cut -c1-220 | head -60
tail -n 2 "$d/$n.out" | cut -c1-240
