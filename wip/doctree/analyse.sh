set -euo pipefail
export GOWORK=off GOFLAGS=-mod=mod
mkdir -p packages/envoy/internal/zzmove
cp /work/tool/tool/analyse.go packages/envoy/internal/zzmove/main.go
cd packages/envoy
go build -o /work/movetool ./internal/zzmove
rm -r internal/zzmove
git checkout -q go.mod go.sum 2>/dev/null || true
unset GOWORK GOFLAGS
/work/movetool /work/tool/decl.tsv /work/moved 2>&1 | tee /work/moved/log.txt
