# zzround1.sh <commit> <name> <run regexp> [wait] : my sets at a commit; with "wait", the cut keeps its minute between the replays
H=$TMPDIR/tester10598; B=packages/envoy/internal/dispatch/store/cmd/baseline; W=true
[ "$4" = wait ] && W="sed -i 's/nextCut{noWait: true, /nextCut{/' $B/checkouts_test.go && ! grep -q 'nextCut{noWait' $B/checkouts_test.go"
b=$(cd $H && tar -cz zz_*_test.go | base64 -w0)
"$LEGION_REMOTE_TEST" --ref $1 --postgres-cpus 4 --cpus 8 --artifacts /work/out --out $H/runs/$2.log --sh "mkdir -p /work/out && echo $b | base64 -d | tar -xz -C $B && $W && go -C packages/envoy test -v -tags testhooks -count=1 -timeout 80m ./internal/dispatch/store/cmd/baseline -run '$3' > /work/out/zz.log 2>&1; r=\$?; grep -aE '^ZZ|^#|\.go:[0-9]+:[0-9]+: |^panic|^ *--- FAIL|^ok|^FAIL' /work/out/zz.log | cut -c1-900; exit \$r" > $H/runs/$2.out 2>&1; echo "exit $?"
grep -ao "run 2027[0-9TZ]*-[0-9a-f]*-[0-9a-f]*" $H/runs/$2.out | head -1
grep -aE '^ZZ|^#|\.go:[0-9]+:[0-9]+: |^panic|^ *--- FAIL|^ok|^FAIL' $H/runs/$2.log | grep -aE "NOT |^#|^panic|FAIL|^ok|\.go:" | cut -c1-420
echo "as wanted: $(grep -ac 'as wanted\]' $H/runs/$2.log); not: $(grep -ac '\[NOT AS WANTED\|NOT SAID' $H/runs/$2.log)"
