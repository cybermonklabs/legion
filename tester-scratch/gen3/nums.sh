#!/usr/bin/env bash
# nums.sh <dir with logs/> <suffix>: the times and counts of c-burst's tests and of its window-of-1 control, from the archives.
D=$1 x=$2; W=$(mktemp -d); cd $W
get(){ u=$(grep -hoE 'gs://[^ ,]*artifacts\.tar\.gz' $D/logs/$1$x.log $D/logs/$1$x.launch 2>/dev/null | sort -u | tail -1); [ -n "$u" ] || { echo "no archive of $1$x"; return 1; }; mkdir -p $1; timeout 50 gcloud storage cp -q "$u" $1/a.tgz >/dev/null 2>&1 && tar xzf $1/a.tgz -C $1; echo "$1 $u"; }
get pos-outbox-race && { f=$(grep -rlE 'round trips to' pos-outbox-race | head -1); echo "file $f"; echo "judges the counts alone: $(grep -rc 'judges the counts alone' $f)"; grep -hE 'round trips to|three commits|last answered' $f | sed -E 's/^\s+//' | cut -c1-190; grep -hE -- '--- (PASS|FAIL): TestACommitOfMany' $f | cut -c1-140; }
get ctl-ob1 && { echo "== window of 1"; cat $(find ctl-ob1 -name "b-window-1*.log" | head -1) | grep -hE "round trips|three commits" | sed -E 's/^\s+//' | cut -c1-170; }
get ctl-ob2 && for f in $(grep -rlE 'round trips' ctl-ob2 | grep '/b-'); do echo "== $f"; grep -hE 'round trips' $f | sed -E 's/^\s+//' | cut -c1-190; done
rm -rf $W
