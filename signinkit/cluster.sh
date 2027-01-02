# usage: cluster.sh <head> <labels file> <out prefix>
set -u
cd /legion/scratch/tmp; args=(); while read -r l; do args+=(--bazel "$l"); done < <(tr ' ' '\n' < "$2" | grep . | sort -u)
"$LEGION_REMOTE_TEST" --ref "$1" "${args[@]}" --class build-nosandbox-spot --out "$3.log" > "$3.out" 2>&1; echo "code $?"
grep -a 'run 2027' "$3.log" | head -1 | cut -c1-200; grep -aE '^//.*(PASSED|FAILED|TIMEOUT|NO STATUS)|^Executed|^ERROR' "$3.log" | cut -c1-120; grep -a 'unknown argument' "$3.out"
