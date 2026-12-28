#!/usr/bin/env bash
# record-C.sh: posts c-burst, c-order and c-import at #12926's 70242d50 once no placeholder is open and the branch still stands there, or stands on it.
set -euo pipefail
W=$(cat /legion/scratch/tmp/infra9586-tester-current); H=70242d5045a51eb43d2fe4944e4918d496a1b4cf; S=${H:0:8}; cd $W/rec
for k in cburst corder cimport; do for x in obs nc; do [ -s $k-$x-$S.txt ]; done; done
if grep -lE '@[A-Z0-9_-]+@|RUNNING|\?, \?|= 0 ms' c{burst,order,import}-{obs,nc}-$S.txt; then echo 'placeholder open'; exit 1; fi
N=$(timeout 20 git ls-remote -q "$(cat $W/origin-url)" refs/heads/legion/INFRA-9586 | cut -f1); [ "$N" = "$H" ] || { echo "head moved to $N"; exit 1; }; echo head-ok
rec() { timeout 40 dispatch result --issue INFRA-9586 --check "$1" --verdict pass --commit "$H" --surface cli --run "$3" --observed-file "$2-obs-$S.txt" --negative-control-file "$2-nc-$S.txt" 2>&1 | grep -E '^Recorded|refus|rror|problem|^- ' | head -4 | cut -c1-260; }
rec c-burst cburst "go test -run '^TestACommitOfManyEventsInOneLaneReachesTheBusWithinASecond\$' ./internal/dispatch/outbox, on the deployment's remote route"
rec c-import cimport "bazel test --config=ci of internal/textcheck:textcheck_orbit_imports_test in a full checkout, on the deployment's remote route"
rec c-order corder "go test -run by name, the roll of two real builds and the 2.10.29 label, on the deployment's remote route"
timeout 25 dispatch results --issue INFRA-9586 2>/dev/null | grep -E "#12926 at $S" | cut -c1-200
