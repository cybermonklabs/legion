#!/usr/bin/env bash
# consumers.sh [extra label...]: run once every test on the prepared server, and the extra labels;
# then run each one that failed at the base too (RT_SECOND_ROOT), alone, on both sides.
set -euo pipefail
cd "$(git rev-parse --show-toplevel)"
candidate=$PWD base=${RT_SECOND_ROOT:?} evidence=/work/evidence work=${RUNNER_TEMP:?}/pairwork
mkdir -p "$work" "$evidence"
tool=$work/bazel
curl -sSfL --retry 5 -o "$tool" https://github.com/bazelbuild/bazelisk/releases/download/v1.31.0/bazelisk-linux-amd64
echo "37c6c243a5a0d2cb6a16a74012c108c47ae9eb5c0455251881e66e7f393a4ce1  $tool" | sha256sum -c -
chmod +x "$tool"
export BAZELISK_HOME=$work/bazelisk
bazel() { local side=$1; shift; (cd "${!side}" && "$tool" --output_base="$work/$side" "$@"); }
flags=(--config=ci --keep_going --nocache_test_results --flaky_test_attempts=1 --disk_cache= --remote_cache=)
(/work/bin/rt-npm-cache bun install --frozen-lockfile --ignore-scripts) >"$evidence/bun.log" 2>&1 || echo "FACT bun install failed"
bazel candidate query --keep_going "kind('.*test rule', rdeps(//packages/... + //bazel/..., //bazel/postgres:server_dispatch)) except attr(tags, '\\bmanual\\b|requires-docker|requires-userns', //packages/... + //bazel/...)" --output=label 2>"$evidence/query.log" | sort >"$evidence/labels" || true
printf '%s\n' "$@" >>"$evidence/labels"
sed -i '/^$/d' "$evidence/labels"
[[ $(wc -l <"$evidence/labels") -gt 100 ]] || { tail -20 "$evidence/query.log"; exit 1; }
echo "FACT candidate=$(git rev-parse HEAD) base=$(git -C "$base" rev-parse HEAD) labels=$(wc -l <"$evidence/labels") libc=$(getconf GNU_LIBC_VERSION) cpus=$(nproc)"
summary() { grep -E '^(//|@).* (PASSED|FAILED|TIMEOUT|NO STATUS|FLAKY|INCOMPLETE)' "$1" || true; }
started=$SECONDS status=0
bazel candidate test "${flags[@]}" --build_event_json_file="$evidence/bep.json" --target_pattern_file="$evidence/labels" >"$evidence/test.log" 2>&1 || status=$?
echo "FACT exit $status after $((SECONDS - started)) s"
summary "$evidence/test.log" | sed 's/^/RESULT /'
grep -E '^Executed|^ERROR' "$evidence/test.log" | head -20 | sed 's/^/FACT /'
summary "$evidence/test.log" | grep -v ' PASSED' | awk '{print $1}' >"$evidence/failed" || true
while read -r label; do
  path=${label#//}; name=${path##*:}
  mkdir -p "$evidence/failed-logs/$name"
  cp -rL "$work/candidate/execroot/_main/bazel-out/k8-fastbuild/testlogs/${path%%:*}/$name/." "$evidence/failed-logs/$name/" 2>/dev/null || true
done <"$evidence/failed"
bazel candidate info 2>/dev/null | grep -E '^bazel-testlogs' || true
if [[ -s $evidence/failed ]]; then
  for side in candidate base; do
    bazel "$side" test "${flags[@]}" --local_test_jobs=1 --target_pattern_file="$evidence/failed" >"$evidence/alone-$side.log" 2>&1 || true
    summary "$evidence/alone-$side.log" | sed "s/^/ALONE $side /"
    bazel "$side" shutdown
  done
fi
