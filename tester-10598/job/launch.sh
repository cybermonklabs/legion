# launch.sh <mode> <head> <name> [<scratch main, for real>]
mode=$1; head=$2; name=$3; main=$4; here=$TMPDIR/tester10598
b=$(gzip -9c $here/job/job.sh | base64 -w0)
exec "$LEGION_REMOTE_TEST" --ref $head --postgres-cpus 4 --cpus 8 --artifacts /work/out --out $here/runs/$name.log --sh "mkdir -p /work/out && echo $b | base64 -d | gunzip > /work/out/job.sh && bash /work/out/job.sh $mode $head $main"
