#!/usr/bin/env bash
# m8.sh <full head>: #15475's M8, M7 with main's one-line repair of outbox's step_recorded_test.go: the vets, outbox's own tests, and the rules that read every Go file. What ci's step from M7 names besides comes from the merger.
set -uo pipefail
W=$(cat /legion/scratch/tmp/infra9586-tester-current); L=$W/lane H=$1 S=${1:0:8}; E=$L/$S; mkdir -p $E/parts $E/logs; A=$L/302d4701
printf '//packages/envoy:%s\n' go_vet_linux go_vet_darwin code_rules_vet > $E/parts/v1.txt; cp $A/o1.held $E/parts/o1.txt; cp $A/o2.held $E/parts/o2.txt
grep '^//packages/envoy:\|^//bazel/go:vet' $A/parts/v3.txt > $E/parts/v3.txt; printf '%s\n' //:gazelle_test //packages/envoy/internal/orbitimports:orbitimports_test //packages/envoy/internal/textcheck:textcheck_block_texts_test //:check_private_names_dispatch_server >> $E/parts/v3.txt; wc -l $E/parts/*.txt
for p in v1 o1 v3 o2; do bash $L/again.sh $H 15475 $p 16 & sleep 6; done; wait; echo "$(date -u +%T) all ended"
