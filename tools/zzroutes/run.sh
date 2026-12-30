set -euo pipefail
out=/work/out/routes
mkdir -p "$out"
(cd packages/envoy && go build -o /work/out/zzroutes ./internal/zzroutes)
one="docs.(*Service).settleRoomWithin refs.interactionFrames api.(*server).judgeStep"
two="$one usecases/asking.(*Asks).appendAskEvent dispatch/api.v1Route"
for side in cut1 cut2; do
  case $side in cut1) cut=$one ;; cut2) cut=$two ;; esac
  date -u +%T
  (cd packages/envoy && ZZROUTES_CUT=$cut /work/out/zzroutes github.com/sjawhar/envoy github.com/sjawhar/envoy/internal/dispatch/store.OwnerRule "$out/$side.json" ./cmd/dispatch)
done
date -u +%T
