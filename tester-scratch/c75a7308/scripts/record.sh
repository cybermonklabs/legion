#!/usr/bin/env bash
# record.sh <full head>: posts the four checks from rec/*-<8 digits>.txt once no placeholder is open and #12926 still stands at that head.
set -euo pipefail
W=$(cat /legion/scratch/tmp/infra9586-tester-current); H=$1; S=${H:0:8}; cd $W/rec
if grep -lE '@[A-Z_]+@' *-$S.txt; then echo 'placeholder open'; exit 1; fi
U=$(git --git-dir="$(jj -R "$LEGION_WORKSPACE" git root 2>/dev/null)" remote get-url origin)
[ "$(timeout 20 git ls-remote -q "$U" refs/heads/legion/INFRA-9586 | cut -f1)" = "$H" ] && echo head-ok || { echo 'head moved'; exit 1; }
ONLY=" ${2:-c-burst c-stream c-import c-order} "
rec() { [[ $ONLY == *" $1 "* ]] || return 0; timeout 40 dispatch result --issue INFRA-9586 --check "$1" --verdict pass --commit "$H" --surface cli --run "$3" --observed-file "$2-obs-$S.txt" --negative-control-file "$2-nc-$S.txt" 2>&1 | grep -E '^Recorded|refus|rror|problem|^- ' | head -4 | cut -c1-260; }
rec c-burst cburst "go test -run '^TestACommitOfManyEventsInOneLaneReachesTheBusWithinASecond\$' ./internal/dispatch/outbox, on the deployment's remote route"
rec c-stream cstream "go test -race by name in ./internal/bus, and bazel test //packages/envoy/internal/bus/legacycap:legacycap_test, on the deployment's remote route"
rec c-import cimport "bazel test --config=ci of internal/textcheck:textcheck_orbit_imports_test in a full checkout, on the deployment's remote route"
rec c-order corder "go test -run by name, the roll of two real builds and the 2.10.29 label, on the deployment's remote route"
timeout 25 dispatch results --issue INFRA-9586 2>/dev/null | grep -E "#12926 at $S" | cut -c1-200
