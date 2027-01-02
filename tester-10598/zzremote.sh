# zzremote.sh <commit> <name> <run regexp>
H=$TMPDIR/tester10598; B=packages/envoy/internal/dispatch/store/cmd/baseline
b=$(tar -C $H -cz zz_tester_test.go zz_attack_test.go $(cd $H; ls zz_extra*_test.go 2>/dev/null) | base64 -w0)
"$LEGION_REMOTE_TEST" --ref $1 --postgres-cpus 4 --cpus 8 --artifacts /work/out --out $H/runs/$2.log --sh "mkdir -p /work/out && echo $b | base64 -d | tar -xz -C $B && go -C packages/envoy test -v -tags testhooks -count=1 -timeout 60m ./internal/dispatch/store/cmd/baseline -run '$3' > /work/out/zz.log 2>&1; r=\$?; grep -aE '^ZZ|^#|\.go:[0-9]+:[0-9]+: |^panic|^ *--- FAIL|^ok|^FAIL' /work/out/zz.log | cut -c1-700; exit \$r" > $H/runs/$2.out 2>&1; echo "exit $?"
grep -ao "run 2027[0-9TZ]*-[0-9a-f]*-[0-9a-f]*" $H/runs/$2.out | head -1
grep -aE '^ZZ|^#|\.go:[0-9]+:[0-9]+: |^panic|^ *--- FAIL|^ok|^FAIL' $H/runs/$2.log | cut -c1-520
