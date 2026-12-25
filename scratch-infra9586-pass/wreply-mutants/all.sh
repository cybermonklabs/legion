#!/bin/bash
here=/legion/scratch/tmp/wreply-LE8Y
bus=/legion/scratch/tmp/infra9586-reply/packages/envoy/internal/bus
"$here/mutants.sh" m29 m31 m34 m35 flusherr flushfirst installed-dialedup began-first redial
cd /legion/scratch/tmp/infra9586-reply/packages/envoy || exit 1
printf '{"Replace":{"%s":"%s"}}' "$bus/zz_use_test.go" "$here/use/zz_use_test.go" >"$here/use/overlay.json"
echo "== use: go test -v -overlay -run ^TestZZUseTheReplyPath$"
go test -count=1 -v -overlay "$here/use/overlay.json" -run '^TestZZUseTheReplyPath$' ./internal/bus/ 2>&1 | grep -E 'zz_use_test|^(--- |ok|FAIL)'
"$here/checks.sh" verbose vet-natslive vet-odatrace rolelane
