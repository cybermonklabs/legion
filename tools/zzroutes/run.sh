set -euo pipefail
out=/work/out/routes
mkdir -p "$out"
(cd packages/envoy && go build -o /work/out/zzroutes ./internal/zzroutes)
for side in ours base; do
  case $side in base) dir=$RT_SECOND_ROOT ;; ours) dir=$PWD ;; esac
  date -u +%T
  (cd "$dir/packages/envoy" && /work/out/zzroutes github.com/sjawhar/envoy github.com/sjawhar/envoy/internal/dispatch/store.OwnerRule "$out/$side.json" ./cmd/dispatch)
done
date -u +%T
