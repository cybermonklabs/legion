#!/bin/bash
# start.sh [commit]: the loop pod "tlinks", as loop-start.sh starts one, with the browser image (--browser)
W=/legion/scratch/tmp/i10495; N=tlinks
REF=${1:-e13a25c7acb5711dff853ea90514b201300a24fe}
"$LEGION_REMOTE_TEST" --ref "$REF" --class build-nosandbox-spot --cpus 12 --cpu-request 6 --mem 24Gi --postgres-cpus 4 --work-disk 80Gi --deadline 10800 --browser --out "$W/runs/$N.log" --sh 'U=https://github.com/cybermonklabs/legion.git; B=refs/heads/INFRA-10495/scratch-'"$N"'; last=; idle=0; export GIT_TERMINAL_PROMPT=0
while [ $idle -lt 120 ]; do
  h=$(git ls-remote $U $B 2>/tmp/lserr | cut -f1); [ -s /tmp/lserr ] && { cat /tmp/lserr; idle=$((idle+5)); }
  if [ -n "$h" ] && [ "$h" != "$last" ]; then
    git fetch -q --depth=1 $U $h && git checkout -qf $h && { echo "=== LOOP $h"; s=$SECONDS; if [ -f zz-loop.sh ]; then bash zz-loop.sh 2>&1; fi; echo "=== DONE $h exit $? in $((SECONDS-s)) s"; }
    last=$h; idle=0
  else sleep 15; idle=$((idle+1)); [ $((idle%3)) = 0 ] && echo "=== idle $idle"; fi
done' > "$W/runs/$N.out" 2>&1
