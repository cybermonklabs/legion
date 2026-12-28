#!/usr/bin/env bash
# edge-run.sh <packages/envoy of a checkout> <name>: the edge sweep case on that source.
W=$(cat /legion/scratch/tmp/infra9586-tester-current); cd $1 || exit 1; F=$PWD/internal/store/zz_tester_edge_reap_test.go; echo "{\"Replace\":{\"$F\":\"$W/zz_tester_edge_reap_test.go\"}}" > $W/edge-overlay-$2.json
export GOWORK=off CGO_ENABLED=0 GOFLAGS=-p=3; go test -c -overlay $W/edge-overlay-$2.json -o $W/edge-$2.test ./internal/store/ 2>&1 | grep -v downloading | head -20; cd internal/store && timeout 100 $W/edge-$2.test -test.v -test.timeout 90s -test.run '^TestZZAnEdgeSweep' > $W/edge-$2.txt 2>&1; echo "$2 exit $?"; grep -E '^\s*--- |zz_tester_edge|panic' $W/edge-$2.txt | cut -c1-420
