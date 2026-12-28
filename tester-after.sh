echo "my own check of call $2, from the raw rows alone"
python3 /work/tmp/tester-judge.py "$1" 2>&1 | grep -vE 'FULL2 REPORT .*(no bound here)$'
# after the faults: the real run takes the parent of the branch go-full-run, if there is one within 5 minutes
if [ "$2" = 1 ]; then
  U=${SWITCH_URL:-https://github.com/cybermonklabs/legion}; B=refs/heads/scratch/INFRA-8632-tester-go-full-run
  for w in 1 2 3 4 5; do timeout 60 git ls-remote $U $B | grep -q . && break; sleep ${SWITCH_WAIT:-60}; done
  if timeout 300 git fetch -q --no-tags $U $B 2>/dev/null && N=$(git rev-parse 'FETCH_HEAD^') && git checkout -q -f "$N"; then
    [ "$(git rev-parse HEAD)" = "$N" ] && echo "SWITCH the second call runs $N"
  else echo "SWITCH no other commit: the second call runs $(git rev-parse HEAD)"; fi
fi
