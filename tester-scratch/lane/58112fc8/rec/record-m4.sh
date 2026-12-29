#!/usr/bin/env bash
# record-m4.sh cstream|cimport: posts that check at 58112fc8 while that commit is #15475's head.
set -uo pipefail
W=$(cat /legion/scratch/tmp/infra9586-tester-current); H=58112fc880d3b92e0a547b4c040da0331a9e4b4f; S=${H:0:8} WHICH=$1; cd $W/rec; N=$(timeout 20 git ls-remote -q "$(cat $W/origin-url)" refs/heads/legion/INFRA-9586-bus | cut -f1); [ "$N" = "$H" ] || { echo "head is $N"; exit 1; }; echo head-ok
r() { timeout 40 dispatch result --issue INFRA-9586 --check "$1" --verdict pass --commit "$H" --surface cli --run "$3" --observed-file "$2-obs-$S.txt" --negative-control-file "$2-nc-$S.txt" 2>&1 | grep -E '^Recorded|refus|rror|problem' | cut -c1-200; }
[ "$WHICH" = cstream ] && r c-stream cstream "go test -race by name in packages/envoy/internal/bus at this head, with three planted faults; bazel test of internal/bus/legacycap at 7ad9d627; the drive of real listeners carried from 63f960f3"
[ "$WHICH" = cimport ] && r c-import cimport "bazel test --config=ci of //packages/envoy/internal/orbitimports:orbitimports_test in a full checkout; its controls carried from 63f960f3"
