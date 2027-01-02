# launch2.sh <commit of the trial head> <GitHub main> <name> : job/second.sh with both files of rows
head=$1; main=$2; name=$3; here=$TMPDIR/tester10598
b=$(tar -C $here -c job/second.sh rows/both | xz -9e | base64 -w0); echo "argument ${#b}"
exec "$LEGION_REMOTE_TEST" --ref $head --postgres-cpus 4 --cpus 8 --artifacts /work/out --out $here/runs/$name.log --sh "mkdir -p /work/out && echo $b | base64 -d | xz -d | tar -x -C /work/out && mv /work/out/rows/both /work/out/r && rmdir /work/out/rows && mv /work/out/r /work/out/rows && bash /work/out/job/second.sh second $head $main"
