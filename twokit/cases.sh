# usage: [BEFORE=<full commit>] cases.sh <full head that holds #22449> <out prefix> '<test pattern>'...
set -u
K=/legion/scratch/tmp/t22449/kitgap; W=$(mktemp -d /legion/scratch/tmp/cases.XXXX); H=$1; O=$2; shift 2
cp $K/*_live_test.go $K/old.py $W/; grep -v 'git apply' $K/run.sh | sed 's/ with the patch of #22449 at c9c9b400c35b//' > $W/run.sh
packed=$(tar -C $W -cz . | base64 -w0); cd /legion/scratch/tmp; B=""
test -z "${BEFORE:-}" || B="git cat-file -e $BEFORE 2>/dev/null || git fetch -q origin $BEFORE || exit 6; export BEFORE=$BEFORE RATE_SLOWER=${RATE_SLOWER:-0s}; "
"$LEGION_REMOTE_TEST" --ref "$H" --shm 8Gi --cpus 16 --mem 32Gi --deadline 3000 --sh "${B}mkdir -p /tmp/k && echo $packed | base64 -d | tar -C /tmp/k -xz && bash /tmp/k/run.sh /tmp/k '$*'" --out "$O.log" > "$O.out" 2>&1; echo "code $?"
grep -a 'run 2027' "$O.log" | head -1 | cut -c1-170; tail -3 "$O.out" | cut -c1-250
grep -aE 'build failed|undefined:|(AGAIN|PLAIN|TOGETHER|ATONCE|OWED|ROLLBACK|BUSY) |BAD |^MINE|ONLY THE LIMIT|^ *--- (FAIL|PASS)' "$O.log" | cut -c1-520
rm -r "$W"
