#!/usr/bin/env bash
# run4.sh <folder> <name> <commit> <label>...: one cluster run; waits for 2 GiB of free memory and takes no lock
d=$1 n=$2 c=$3; shift 3
until awk '/MemAvailable/{exit !($2 >= 2097152)}' /proc/meminfo; do sleep 20; done
echo "launch $(date -u +%H:%M:%SZ)"
l=(); for t in "$@"; do l+=(--bazel "$t"); done
cd /legion/workspaces/cybermonklabs/legion/infra-10507
LEGION_REMOTE_TEST_SRC_BUNDLE=off "$LEGION_REMOTE_TEST" --ref "$c" "${l[@]}" --cpus 32 --cpu-request 16 --mem 64Gi --work-disk 96Gi --out "$d/$n.log" > "$d/$n.out" 2>&1
echo "exit $? $(date -u +%H:%M:%SZ)"
grep -a -o -m1 'run 2027[0-9A-Za-z-]*' "$d/$n.out"
LC_ALL=C grep -a -E -- '^ *--- FAIL|^//packages.*(PASSED|FAILED|TIMEOUT|NO STATUS)|^Executed|^ERROR|\.go:[0-9]+:[0-9]+: ' "$d/$n.log" | cut -c1-220 | head -60
tail -n 2 "$d/$n.out" | cut -c1-240
