#!/usr/bin/env bash
# record-h1.sh cstream|cimport: posts that check at fc300791 while that commit is #15475's head.
set -uo pipefail
W=$(cat /legion/scratch/tmp/infra9586-tester-current); H=fc3007911054f47bb18753459b431dfc7f200f1a; S=${H:0:8} WHICH=$1; cd $W/rec; N=$(timeout 20 git ls-remote -q "$(cat $W/origin-url)" refs/heads/legion/INFRA-9586-bus | cut -f1); [ "$N" = "$H" ] || { echo "head is $N"; exit 1; }; echo head-ok
r() { timeout 40 dispatch result --issue INFRA-9586 --check "$1" --verdict pass --commit "$H" --surface cli --run "$3" --observed-file "$2-obs-$S.txt" --negative-control-file "$2-nc-$S.txt" 2>&1 | grep -E '^Recorded|refus|rror|problem' | cut -c1-200; }
[ "$WHICH" = cstream ] && r c-stream cstream "bazel test of //packages/envoy/internal/bus and internal/bus/legacycap at ff0fdc2e, the commit before this head; go test -race and the drive of real listeners carried from 63f960f3"
[ "$WHICH" = cimport ] && r c-import cimport "bazel test --config=ci of //packages/envoy/internal/orbitimports:orbitimports_test in a full checkout; its controls carried from 63f960f3"
