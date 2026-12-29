#!/usr/bin/env bash
# drive-remote.sh <head> <main>: builds the stack of the head, and main's listener and Dispatch, then runs drive.sh on them.
set -uo pipefail
H=$1 M=$2 F=${RT_ROOT:?} P=/work/tester-proof R=/work/tmp/drive; mkdir -p $P $R/bin-a $R/bin-main $R/main
[ "$(git -C $F rev-parse HEAD)" = "$H" ] || exit 65; cd $F
git cat-file -e $M^{commit} 2>/dev/null || git fetch -q --depth 1 origin $M || exit 66
bash "$RT_INPUTS/labels-s3.sh" $H $(git rev-parse $H^{tree}) $M 2>&1 | tee /work/tmp/labels.txt; echo "S3 DONE exit=${PIPESTATUS[0]}"; bash "$RT_INPUTS/labelsall.sh" $H $(git rev-parse $H^{tree}) $M 2>&1 | tee -a /work/tmp/labels.txt; echo "IMPORTS DONE exit=${PIPESTATUS[0]}"; mkdir -p $P
export GOWORK=off CGO_ENABLED=0
git archive $M packages/envoy packages/contracts | tar x -C $R/main || exit 67
mkdir -p packages/envoy/zzstreamtool; cp "$RT_INPUTS/tool.go" packages/envoy/zzstreamtool/main.go
b() { (cd $1/packages/envoy && go build -o $2/ "${@:3}") >>$P/build.log 2>&1 || { tail -20 $P/build.log; exit 68; }; }
s=$SECONDS; b $F $R ./zzstreamtool; b $F $R/bin-a ./cmd/cipherd ./cmd/dev-oidc-issuer ./cmd/dispatch ./cmd/listener ./cmd/cipher ./cmd/cipher-helper ./internal/testnats/cmd/natsd ./cmd/natsprobe ./internal/testnats/cmd/fixturebuckets
mv $R/bin-a/cipherd $R/bin-a/broker; mv $R/bin-a/cipher $R/bin-a/agent-secrets; mv $R/bin-a/cipher-helper $R/bin-a/agent-secrets-helper
b $R/main $R/bin-main ./cmd/listener ./cmd/dispatch; rm -r packages/envoy/zzstreamtool; echo "built in $((SECONDS-s)) s: $(sha256sum $R/bin-a/listener $R/bin-main/listener $R/bin-main/dispatch | cut -c1-12 | tr '\n' ' ')"
timeout 900 bash "$RT_INPUTS/drive.sh" $R/bin-main/dispatch steps steps 2>&1 | tee $P/drive.txt; echo "DRIVE DONE exit=${PIPESTATUS[0]}"
