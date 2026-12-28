#!/usr/bin/env bash
# record-A.sh: posts c-stream and c-import at #15475's head once no placeholder is open and the branch still stands there.
set -euo pipefail
W=$(cat /legion/scratch/tmp/infra9586-tester-current); H=a504ad61206ff6c8e1d67ac7d079a2bfba68e7d7; S=${H:0:8}; cd $W/rec
for k in cstream cimport; do for x in obs nc; do [ -s $k-$x-$S.txt ]; done; done
if grep -lE '@[A-Z0-9_]+@|RUNNING' c{stream,import}-*-$S.txt; then echo 'placeholder open'; exit 1; fi
N=$(timeout 20 git ls-remote -q "$(cat $W/origin-url)" refs/heads/legion/INFRA-9586-bus | cut -f1); [ "$N" = "$H" ] || { echo "head moved to $N"; exit 1; }; echo head-ok
rec() { timeout 40 dispatch result --issue INFRA-9586 --check "$1" --verdict pass --commit "$H" --surface cli --run "$3" --observed-file "$2-obs-$S.txt" --negative-control-file "$2-nc-$S.txt" 2>&1 | grep -E '^Recorded|refus|rror|problem|^- ' | head -4 | cut -c1-260; }
rec c-stream cstream "go test -race by name in ./internal/bus, and bazel test //packages/envoy/internal/bus/legacycap:legacycap_test, on the deployment's remote route"
rec c-import cimport "bazel test --config=ci of internal/textcheck:textcheck_orbit_imports_test in a full checkout, on the deployment's remote route"
timeout 25 dispatch results --issue INFRA-9586 2>/dev/null | grep -E "#15475 at $S" | cut -c1-200
