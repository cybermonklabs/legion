#!/usr/bin/env bash
# Runs in a build Job at the checkout under test (the working directory is the repository root).
# job-inbound.sh   c-controller-inbound (INFRA-6331) in one Job: the control arm, then the candidate.
#
# Builds from the checkout: the listener, natsd, fixturebuckets, dev-oidc-issuer and envoy-dispatch
# (-tags testhooks); packs pi-envoy and pi-legion (scripts/e2e/lib/pack-plugin.sh); packs the control
# pi-envoy (inbound/mutate.py: its context handler drops the closed-issue feed card from model input).
# Each arm runs inbound/rig.py (real Oh My Pi, LEGION_TEST_OMP, in RPC mode against a stand-in model
# and daemon) and inbound/verify.py judges it.
# Writes /work/out/inbound/: checkout.txt, buildinfo.txt, sha256.txt, control.diff and for each arm
# <arm>-rig.log, <arm>-verdict.log, <arm>-verdict.json, <arm>-readings.json and <arm>-run.tar.gz
# (transcripts, model requests, stream dumps, logs).
# Exit 0 only when the candidate passed (verify exit 0) and the control failed on F-CLOSED (verify exit 64).
set -euo pipefail
here=/work/tmp/drivers
ev=/work/out/inbound
mkdir -p "$ev"
root=$PWD
printf 'c-controller-inbound checkout %s tree %s at %s\n' "$(git rev-parse HEAD)" "$(git write-tree)" "$(date -u +%FT%TZ)" | tee "$ev/checkout.txt"
[ -x "${LEGION_TEST_OMP:-}" ] || { echo "harness: no Oh My Pi (LEGION_TEST_OMP is '${LEGION_TEST_OMP:-}'): submit with --omp" >&2; exit 90; }
echo "omp $LEGION_TEST_OMP $("$LEGION_TEST_OMP" --version 2>&1 | head -n 1)" | tee -a "$ev/checkout.txt"
scratch=$(mktemp -d)
out=$scratch/ctlin-out
mkdir -p "$out/bin" "$out/pack"
go version | tee -a "$ev/checkout.txt"
(cd packages/envoy && for p in cmd/listener internal/testnats/cmd/natsd internal/testnats/cmd/fixturebuckets cmd/dev-oidc-issuer; do
  echo "build $p"
  CGO_ENABLED=0 go build -o "$out/bin/$(basename "$p")" "./$p"
done
echo "build cmd/dispatch -tags testhooks"
CGO_ENABLED=0 go build -tags testhooks -o "$out/bin/dispatch" ./cmd/dispatch)
for b in "$out"/bin/*; do go version -m "$b" | awk '$1=="path"||($1=="build"&&$2~/^vcs\./)' | sed "s|^|$(basename "$b"): |"; done | tee "$ev/buildinfo.txt"
/work/bin/rt-npm-cache bun install --frozen-lockfile
NATS_TRANSPORT_MODULE=$(cd packages/envoy-client && bun -e 'console.log(Bun.resolveSync("@nats-io/transport-node", process.cwd()))')
NATS_JETSTREAM_MODULE=$(cd packages/envoy-client && bun -e 'console.log(Bun.resolveSync("@nats-io/jetstream", process.cwd()))')
export NATS_TRANSPORT_MODULE NATS_JETSTREAM_MODULE
printf 'nats modules %s %s\n' "$NATS_TRANSPORT_MODULE" "$NATS_JETSTREAM_MODULE" | tee -a "$ev/checkout.txt"
bash scripts/e2e/lib/pack-plugin.sh pi-envoy "$out/pack/pi-envoy"
bash scripts/e2e/lib/pack-plugin.sh pi-legion "$out/pack/pi-legion"
python3 -I "$here/inbound/mutate.py"
git diff -- packages/pi-envoy/extensions/envoy.ts | tee "$ev/control.diff"
[ -s "$ev/control.diff" ] || { echo "harness: the control change did not apply" >&2; exit 90; }
bash scripts/e2e/lib/pack-plugin.sh pi-envoy "$out/pack/pi-envoy-control"
git restore -- packages/pi-envoy/extensions/envoy.ts
git diff --exit-code
(cd "$out" && find bin pack -type f -exec sha256sum {} + | tee "$ev/sha256.txt")
for pack in pi-envoy pi-legion pi-envoy-control; do
  mkdir -p "$scratch/plugins/$pack"
  archives=("$out/pack/$pack/"*.tgz)
  [[ ${#archives[@]} == 1 && -f ${archives[0]} ]]
  tar -xzf "${archives[0]}" --strip-components=1 -C "$scratch/plugins/$pack"
done
envoy_pack=$scratch/plugins/pi-envoy/dist/envoy.js
legion_pack=$scratch/plugins/pi-legion/dist/legion.js
envoy_control=$scratch/plugins/pi-envoy-control/dist/envoy.js
[[ -s "$envoy_pack" && -s "$legion_pack" && -s "$envoy_control" ]]
sha256sum "$envoy_pack" "$legion_pack" "$envoy_control" | tee -a "$ev/sha256.txt"
pg_base=$(python3 -I -c 'import os,urllib.parse; p=urllib.parse.urlsplit(os.environ["LEGION_TEST_PG_DSN"]); print(urllib.parse.urlunsplit((p.scheme,p.netloc,"","","")))')
declare -A verdict
for arm in control candidate; do
  plugin=$envoy_pack
  [[ $arm == control ]] && plugin=$envoy_control
  echo "== arm $arm plugin $plugin at $(date -u +%FT%TZ)" | tee -a "$ev/checkout.txt"
  set +e
  python3 -I "$here/inbound/rig.py" --run-dir "$scratch/$arm" --bin "$out/bin" --pi-envoy "$plugin" --pi-legion "$legion_pack" \
    --natsjs "$here/inbound" --pg "$pg_base" --worktree "$root" --omp "${LEGION_TEST_OMP:?}" --settle 200 --hold 40 \
    >"$ev/$arm-rig.log" 2>&1
  rig=$?
  python3 -I "$here/inbound/verify.py" "$scratch/$arm" >"$ev/$arm-verdict.log" 2>&1
  verdict[$arm]=$?
  set -e
  cat "$ev/$arm-rig.log" "$ev/$arm-verdict.log"
  cp "$scratch/$arm/readings.json" "$ev/$arm-readings.json" 2>/dev/null || true
  cp "$scratch/$arm/verdict.json" "$ev/$arm-verdict.json" 2>/dev/null || true
  tar -czf "$ev/$arm-run.tar.gz" -C "$scratch" --exclude="$arm/nats-store" "$arm" 2>/dev/null || true
  echo "arm $arm rig exit $rig verify exit ${verdict[$arm]} at $(date -u +%FT%TZ)" | tee -a "$ev/checkout.txt"
done
rc=0
if [[ ${verdict[control]} == 64 ]] && awk '/^FAIL F-CLOSED/ {a=1} END {exit !a}' "$ev/control-verdict.log"; then
  echo "CONTROL_OUTCOME control failed on F-CLOSED, as it must" | tee -a "$ev/checkout.txt"
else
  echo "CONTROL_OUTCOME_BAD control verify exit ${verdict[control]} without a FAIL F-CLOSED line" | tee -a "$ev/checkout.txt"
  rc=1
fi
if [[ ${verdict[candidate]} == 0 ]]; then
  echo "CANDIDATE_OUTCOME pass" | tee -a "$ev/checkout.txt"
else
  echo "CANDIDATE_OUTCOME_BAD candidate verify exit ${verdict[candidate]}" | tee -a "$ev/checkout.txt"
  rc=1
fi
exit "$rc"
