# besiderun.sh <commit> <name> <label...>
H=$TMPDIR/tester10598; c=$1; n=$2; shift 2; L=(); for l in "$@"; do L+=(--bazel "$l"); done
"$LEGION_REMOTE_TEST" --ref $c "${L[@]}" --out $H/runs/$n.log > $H/runs/$n.out 2>&1; echo "exit $?"
grep -ao "run 2027[0-9TZ]*-[0-9a-f]*-[0-9a-f]*" $H/runs/$n.out | head -1
grep -aE "^//.*(PASSED|FAILED|TIMEOUT|NO STATUS)" $H/runs/$n.log | sort -u | awk '{print $2,$3}' | sort | uniq -c
grep -aE "^//.*(FAILED|TIMEOUT|NO STATUS)" $H/runs/$n.log | sort -u | cut -c1-200
grep -aE -- '--- FAIL|slow test case' $H/runs/$n.log | sort -u | cut -c1-240 | head -40
grep -aE '^not tested|not_tested|No such target|no such target' $H/runs/$n.log $H/runs/$n.out | cut -c1-300 | head -5
