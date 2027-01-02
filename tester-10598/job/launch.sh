mode=$1; name=${2:-$1}; here=$TMPDIR/tester10598
b=$(gzip -9c $here/job/job.sh | base64 -w0)
exec "$LEGION_REMOTE_TEST" --ref 7b9197f781719db06f6e66b681cab0bff1f91c5f --postgres-cpus 4 --cpus 8 --artifacts /work/out --out $here/runs/$name.log --sh "mkdir -p /work/out && echo $b | base64 -d | gunzip > /work/out/job.sh && bash /work/out/job.sh $mode"
