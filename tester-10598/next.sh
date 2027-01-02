H=$TMPDIR/tester10598; B=packages/envoy/internal/dispatch/store/cmd/baseline
b=$(tar -C $H -cz zz_tester_test.go zz_next_test.go | base64 -w0); p=$(gzip -9c $H/job/next.py | base64 -w0)
"$LEGION_REMOTE_TEST" --ref 7b9197f781719db06f6e66b681cab0bff1f91c5f --postgres-cpus 4 --cpus 8 --out $H/runs/next.log --sh "echo $b | base64 -d | tar -xz -C $B && echo $p | base64 -d | gunzip > /tmp/next.py && python3 -I /tmp/next.py" > $H/runs/next.out 2>&1; echo "exit $?"
grep -ao "run 2027[0-9TZ]*-[0-9a-f]*-[0-9a-f]*" $H/runs/next.out | head -1; grep -a '^@@' $H/runs/next.log | cut -c1-500
