#!/usr/bin/env bash
# nums2.sh: round trips and times of the b-* controls at the join.
J=$(cd "$(dirname "$0")" && pwd); W=$(mktemp -d)
for k in ob1 ob2; do u=$(grep -hoE 'gs://[^ ,]*artifacts\.tar\.gz' $J/logs/ctl-$k-j1.log $J/logs/ctl-$k-j1.launch | sort -u | tail -1); mkdir $W/$k; gcloud storage cp -q "$u" $W/$k/a.tgz 2>&1 | tail -1; tar xzf $W/$k/a.tgz -C $W/$k; echo "$k $u $(find $W/$k -name '*.log' | wc -l) logs"; done
for f in $(find $W -name 'b-*.log'); do echo "== $(basename $f)"; grep -hE 'round trips|three commits' $f | sed -E 's/^\s+//' | cut -c1-190; grep -hE -- '--- FAIL' $f | cut -c1-120; done; rm -rf $W
