#!/usr/bin/env bash
# record-m8.sh cstream|cimport <full head>: posts that check at it while that commit is #15475's head.
set -uo pipefail
W=$(cat /legion/scratch/tmp/infra9586-tester-current); H=$2; S=${H:0:8} WHICH=$1; cd $W/rec; N=$(timeout 20 git ls-remote -q "$(cat $W/origin-url)" refs/heads/legion/INFRA-9586-bus | cut -f1); [ "$N" = "$H" ] || { echo "head is $N"; exit 1; }; echo head-ok
r() { timeout 40 dispatch result --issue INFRA-9586 --check "$1" --verdict pass --commit "$H" --surface cli --run "$3" --observed-file "$2-obs-$S.txt" --negative-control-file "$2-nc-$S.txt" 2>&1 | grep -E '^Recorded|refus|rror|problem' | cut -c1-200; }
[ "$WHICH" = cstream ] && r c-stream cstream "go test -race by name in packages/envoy/internal/bus, with three planted faults; bazel test of internal/bus/legacycap on nats-server 2.10.29; real listeners of this head and of main in turn on one natsd"
[ "$WHICH" = cimport ] && r c-import cimport "bazel test --config=ci of //packages/envoy/internal/orbitimports:orbitimports_test in a full checkout, with three planted imports"
