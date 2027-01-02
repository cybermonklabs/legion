H=$TMPDIR/tester10598; b=$(gzip -9c $H/job/mutate.py | base64 -w0)
"$LEGION_REMOTE_TEST" --ref 7b9197f781719db06f6e66b681cab0bff1f91c5f --postgres-cpus 6 --cpus 12 --artifacts /work/out --out $H/runs/mutate.log --sh "echo $b | base64 -d | gunzip > /tmp/mutate.py && python3 -I /tmp/mutate.py" > $H/runs/mutate.out 2>&1; echo "exit $?"
grep -ao "run 2027[0-9TZ]*-[0-9a-f]*-[0-9a-f]*" $H/runs/mutate.out | head -1; grep -a '^@@' $H/runs/mutate.log | cut -c1-700
