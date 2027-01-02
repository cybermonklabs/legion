# run.sh <name> <label>... : one cluster run at c3, with a repeat only where the upload never reached the cluster
D=$TMPDIR/impl10507; C=${COMMIT:-$(cat $D/c3)}; n=$1; shift; cd "$LEGION_WORKSPACE"; L=""; for t in "$@"; do L="$L --bazel $t"; done
for try in 1 2 3; do
  for i in $(seq 1 18); do [ "$(awk '/MemAvailable/{print int($2/1024)}' /proc/meminfo)" -gt 5000 ] && break; sleep 10; done
  while ! mkdir $D/upload.lock 2>/dev/null; do sleep 5; done
  ( for i in $(seq 1 400); do grep -q 'runs the test\|rc ' $D/$n.out 2>/dev/null && break; sleep 4; done; rmdir $D/upload.lock 2>/dev/null ) &
  : > $D/$n.out; "$LEGION_REMOTE_TEST" --ref $C $L ${SIZE:---cpus 32 --mem 96Gi --deadline 7200} --out $D/$n.log --tail 40 > $D/$n.out 2>&1; rc=$?; echo "rc $rc" >> $D/$n.out; wait
  grep -q 'runs the test' $D/$n.out && break; echo "try $try never reached the cluster: $(tail -2 $D/$n.out | head -1 | cut -c1-200)"
done
sed -E 's/\x1b\[[0-9;]*[A-Za-z]//g' $D/$n.log | tr -d '\000-\010\013-\037' > $D/$n.txt
echo "$n rc $rc passed $(grep -cE '^//\S+\s+.*PASSED' $D/$n.txt)"; grep -E '^//\S+\s+.*(FAILED|TIMEOUT|NO STATUS|FLAKY)|^Executed|^ERROR|is no test rule|not_tested|left out' $D/$n.txt | cut -c1-240 | sort -u | head -40
echo "== failed"; grep -E '^\s*--- FAIL' $D/$n.txt | cut -c1-200 | sort -u | head -40; grep -oE 'gs://[^ ]*artifacts.tar.gz' $D/$n.txt | sort -u | head -2
exit $rc
