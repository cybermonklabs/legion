#!/bin/bash
# merge.sh <main commit last merged>: merge the newest main as a commit on top, resolve the generated list and seedfinish.go, stop on any other conflict, push to scratch-2
set -e
D=/legion/scratch/tmp/rq; W=/legion/workspaces/cybermonklabs/legion/infra-10507.ref-queues; G=/legion/repos/github.com/cybermonklabs/legion
O=$1; H=$(cat $D/head)
[ "$(jj -R $W log -r @ --no-graph -T empty)" = true ] || { echo "the working copy holds edits"; exit 4; }
jj -R $W git fetch --remote origin --branch 'exact:main' 2>&1 | tail -1
N=$(jj -R $W --ignore-working-copy log -r 'main@origin' --no-graph -T commit_id); echo "main $N"
jj -R $W new $H $N -m 'Merge main into legion/INFRA-10507.ref-queues' 2>&1 | tail -3
C=$(jj -R $W resolve --list 2>/dev/null | awk '{print $1}' | sed 's#.*infra-10507.ref-queues/##' | sort -u); echo "conflicts: $C"
for f in $C; do case $f in *store/sqlfunctions_generated.go|*loadtest/seedfinish.go|packages/dispatch/e2e/reset.ts|*store/migration_locks_test.go) ;; *) echo "STOP: $f needs a hand"; exit 5;; esac; done
case "$C" in *generated.go*|*seedfinish.go*) python3 -I $D/resolve.py $N $H $O;; esac
case "$C" in *reset.ts*) python3 -I $D/reset_ts.py $N $H $O;; esac
case "$C" in *migration_locks_test.go*) python3 -I $D/locks.py $N $H;; esac
for f in $C; do case $f in *.go) [ -z "$(gofmt -l $W/$f 2>&1)" ] || { echo "STOP: gofmt refuses $f"; exit 7; };; esac; done
[ -z "$(jj -R $W resolve --list 2>/dev/null)" ] || { echo "a conflict is left"; exit 6; }
jj -R $W commit -m "Merge main into legion/INFRA-10507.ref-queues

Conflicts: ${C:-none}. Both sides stand: the edits of main, and the lines
that this branch deletes beside them.

Omp-Session: 01a2cf7c-c33b-792d-b320-854ad2b3611b
Legion-Role: implementer" 2>&1 | tail -1
bash $D/push.sh; echo $N > $D/main; H1=$(cat $D/head)
d() { git -C $G diff -U0 $1 $2 | grep -E '^[-+]' | grep -vE '^(---|\+\+\+) ' | sed -E 's/[[:space:]]+/ /g'; }
echo "== own diff before and after, without alignment"; diff <(d $O $H) <(d $N $H1) | grep -E '^[<>]' | cut -c1-150 | head -40 || true; echo "(end)"
