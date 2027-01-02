#!/usr/bin/env bash
set -u
version=$1
shift
stages=${*:-proof one crowd crowd-mixed heap}
root=$(git rev-parse --show-toplevel) || exit 1
trial=${TRIAL:-$TMPDIR/trial}
runs=$trial/engine/runs
mkdir -p "$runs"
cd "$root" || exit 1
python3 -I packages/proof-editor/speed/take.py "$trial/published/$version" "$trial/rules/legion/packages/proof-editor/tests-$version" packages/proof-editor || exit 1
git add packages/proof-editor packages/envoy/internal/dispatch/editorengine
git diff --cached --quiet || git -c user.name="$(git log -1 --format=%an)" -c user.email="$(git log -1 --format=%ae)" commit -q -m "test(dispatch): measure the engine with $version of the merge rules" || exit 1
git push -q gh HEAD:refs/heads/legion/INFRA-10515-engine-speed || exit 1
commit=$(git rev-parse HEAD)
start() {
  local name=$1 cpus=$2 mem=$3 class=$4
  shift 4
  "$LEGION_REMOTE_TEST" --ref "$commit" --class "$class" --request-limits --no-timing --cpus "$cpus" --mem "$mem" --postgres-mem 2Gi --deadline 7200 \
    --artifacts /work/speed-out --out "$runs/$version-$name.log" --tail 5 --sh "packages/proof-editor/speed/run.sh /work/speed-out $*" >"$runs/$version-$name.runner.txt" 2>&1
  echo "$version $name ended with $?: $runs/$version-$name.log"
}
timed=
for stage in $stages; do
  if [ "$stage" = proof ]; then start proof 40 80Gi build-nosandbox-spot proof & else timed+=" $stage"; fi
done
[ -z "$timed" ] || start times 14 40Gi build-nosandbox $timed &
wait
