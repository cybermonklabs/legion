# usage: job-run.sh <branch> <script> <name>
. /legion/scratch/tmp/mirror.env
set -uo pipefail
sha=$(git -C /legion/repos/github.com/cybermonklabs/legion ls-remote origin refs/heads/$1 | cut -f1); [ -n "$sha" ] || exit 1
echo "$sha" > $TMPDIR/rw/$3.sha; L=$TMPDIR/rw/$3-${sha:0:8}
for n in 1 2 3 4 5; do
  "$LEGION_REMOTE_TEST" --ref $sha --sh "$(cat $2)" --cpus 16 --cpu-request 8 --mem 40Gi --deadline 10800 --artifacts /work/rows --out $L.log > $L.out 2>&1; c=$?
  grep -q "LEGION_REMOTE_TEST_EXIT" $L.log 2>/dev/null && ! grep -q "LEGION_REMOTE_TEST_EXIT=70" $L.log && break
  echo "start $n made no result ($c): $(tail -1 $L.out | cut -c1-200)"; sleep 10
done
echo "$3 at $sha exit $c"; grep -aE '^== |exit [0-9]|^(ok|FAIL|---|#)|\.go:[0-9]+:[0-9]*:?|--- FAIL|no skip|panic' $L.log | cut -c1-260 | head -140
