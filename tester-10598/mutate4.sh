# mutate4.sh <commit> <name> <break ids...> : each break alone, then the tests of the package that should see it
H=$TMPDIR/tester10598; c=$1; n=$2; shift 2; b=$(gzip -9c $H/job/mutate4.py | base64 -w0)
"$LEGION_REMOTE_TEST" --ref $c --postgres-cpus 6 --cpus 12 --deadline 10800 --artifacts /work/out --out $H/runs/$n.log --sh "echo $b | base64 -d | gunzip > /tmp/mutate.py && python3 -I /tmp/mutate.py $*" > $H/runs/$n.out 2>&1; echo "exit $?"
grep -ao "run 2027[0-9TZ]*-[0-9a-f]*-[0-9a-f]*" $H/runs/$n.out | head -1; grep -a '^@@' $H/runs/$n.log | cut -c1-420
