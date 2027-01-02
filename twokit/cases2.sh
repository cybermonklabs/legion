# usage: [BEFORE=<full commit> RATE_SLOWER=<d>] cases2.sh <full head that holds #22411 and #22449> <out prefix> '<test pattern>'...   Each pattern is a run of its own in one Job.
set -u
K=${KIT:?the directory of the tester kit}; W=$(mktemp -d /legion/scratch/tmp/cases.XXXX); H=$1; O=$2; shift 2
cp $K/*_live_test.go $K/old.py $K/run.sh $W/
sed -i 's/the list of topics is right now, so messages go on/messages go on/' $W/waits_live_test.go
cd /legion/scratch/tmp; packed=$(tar -C $W -cz . | base64 -w0); B=""
test -z "${BEFORE:-}" || B="git cat-file -e $BEFORE 2>/dev/null || git fetch -q origin $BEFORE || exit 6; export BEFORE=$BEFORE RATE_SLOWER=${RATE_SLOWER:-0s}; "
"$LEGION_REMOTE_TEST" --ref "$H" --shm 8Gi --cpus 16 --mem 32Gi --deadline 3400 --sh "${B}mkdir -p /tmp/k && echo $packed | base64 -d | tar -C /tmp/k -xz && bash /tmp/k/run.sh /tmp/k '$*'" --out "$O.log" > "$O.out" 2>&1; echo "code $?"
grep -a 'run 2027' "$O.log" | head -1 | cut -c1-170; tail -3 "$O.out" | cut -c1-250
grep -aE 'build failed|undefined:|^== |(AGAIN|PLAIN|TOGETHER|ATONCE|OWED|ROLLBACK|BUSY|BETWEEN|OLDREADER) |BAD |^MINE|ONLY THE LIMIT|^ *--- (FAIL|PASS)' "$O.log" | cut -c1-420
rm -r "$W"
