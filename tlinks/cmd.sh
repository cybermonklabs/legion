#!/bin/bash
# cmd.sh [commit]: the check c-old-links in the loop pod, on one commit of T. COMMIT is the one thing to change.
# The result is runs/tlinks.last without the pictures; the pictures go to tlinks/shots/<commit>/.
COMMIT=${1:-e13a25c7acb5711dff853ea90514b201300a24fe}
RELEASE_ONE=${RELEASE_ONE:-abbb4dc7d8bb6ac1cc62ce4c52d19fb46431d551}
STAGES=${STAGES:-release1 after}
# SERVED=$RELEASE_ONE is the wrong input: the tables stand, so step 0 and the run must fail.
SERVED=${SERVED:-$COMMIT}; KEY=$COMMIT; [ "$SERVED" = "$COMMIT" ] || KEY=$COMMIT-served-by-$SERVED
W=/legion/scratch/tmp/i10495; D=$W/tlinks; export GIT_OPTIONAL_LOCKS=0
if ! pgrep -f "tlinks/start.sh" > /dev/null; then
  nohup bash "$D/start.sh" "$COMMIT" > /dev/null 2>&1 & echo "started the pod tlinks"
fi
"$W/loop-run-commit.sh" "$COMMIT" tlinks "$(
  echo "export COMMIT=$COMMIT RELEASE_ONE=$RELEASE_ONE SERVED=$SERVED STAGES='$STAGES'"
  echo "echo $(base64 -w0 "$D/tlinks-scratch.e2e.ts") | base64 -d > packages/dispatch/e2e/tlinks-scratch.e2e.ts"
  echo "echo $(base64 -w0 "$D/pod.sh") | base64 -d > /tmp/tlinks-pod.sh; bash /tmp/tlinks-pod.sh"
)"
mkdir -p "$D/shots/$KEY"; rm -f "$D/shots/$KEY"/*
sed -n 's/^.*SHOT \([A-Za-z0-9._-]*\) \([A-Za-z0-9+\/=]*\)$/\1 \2/p' "$W/runs/tlinks.last" | while read -r name data; do echo "$data" | base64 -d > "$D/shots/$KEY/$name"; done
grep -a -v "SHOT [A-Za-z0-9._-]* " "$W/runs/tlinks.last" > "$D/last-$KEY.txt"; cat "$D/last-$KEY.txt"
want=$(wc -w <<< "$STAGES"); got=$(grep -a -c "playwright exit 0 " "$D/last-$KEY.txt")
if [ "$want" = "$got" ] && grep -a -q "^== end" "$D/last-$KEY.txt"; then echo "PASS: c-old-links on $KEY, $got of $want stages"; else echo "FAIL: c-old-links on $KEY, $got of $want stages"; exit 1; fi
