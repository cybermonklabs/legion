#!/usr/bin/env bash
# Scratch (INFRA-8856 c-key, the container target's key): write the test-browser leg's
# runtime.bazelrc as ci-leg.sh's service step writes it (`runtime-inputs browser full`), at the
# job's BROWSER_IMAGE and options, at another image digest, and at other options; run
# e2e_chromium_bus under each, as the ordinary step does (bazel --bazelrc=<rc> test --config=ci),
# and compare the test spawn's key with `bazel-cache ran --diff`; then the same with a package.json
# planted above the output base.
set -uo pipefail
target=//packages/dispatch:e2e_chromium_bus
out=$RUNNER_TEMP/ckey-container
mkdir -p "$out"
summary=$out/summary.txt
: > "$summary"
bun install --frozen-lockfile --ignore-scripts
bun packages/contracts/scripts/gen-api.ts
(cd packages/contracts && bun run build:dispatch)
bazel build --config=ci //tools/bazelci/cmd/runtime-inputs //tools/bazelci/cmd/bazel-cache //packages/dispatch:e2e_harness_data
root=$(bazel info --config=ci execution_root)
cp "$root/$(bazel cquery --config=ci --output=files //tools/bazelci/cmd/runtime-inputs)" "$out/runtime-inputs"
cp "$root/$(bazel cquery --config=ci --output=files //tools/bazelci/cmd/bazel-cache)" "$out/bazel-cache"
logs=$(bazel info --config=ci bazel-testlogs)/packages/dispatch/e2e_chromium_bus

# run <name> <image> <options>: the leg's rc at that image and options, then one uncached run.
run() {
  local name=$1 image=$2 options=$3 lines status
  mkdir -p "$out/$name"
  lines=$(BROWSER_IMAGE=$image BROWSER_CONTAINER_OPTIONS=$options "$out/runtime-inputs" browser full) || {
    echo "FAIL $name: runtime-inputs browser full failed" | tee -a "$summary"
    return
  }
  sed 's/^/test:ci --test_env=/' <<< "$lines" > "$out/$name/runtime.bazelrc"
  {
    echo "rc $name: BROWSER_IMAGE=$image BROWSER_CONTAINER_OPTIONS=$options"
    sed 's/^/    /' "$out/$name/runtime.bazelrc"
  } >> "$summary"
  bazel --bazelrc="$out/$name/runtime.bazelrc" test --config=ci --nocache_test_results \
    --nozip_undeclared_test_outputs --test_env=LC_ALL --test_env=LANG \
    --build_event_json_file="$out/$name/bep.json" \
    --execution_log_compact_file="$out/$name/execution-log.binpb.zst" "$target" > "$out/$name/bazel.log" 2>&1
  status=$?
  "$out/bazel-cache" ran "$out/$name" > "$out/$name/ran.txt" 2>&1
  echo "run $name: bazel exited $status; ran: $(tr '\n' ' ' < "$out/$name/ran.txt")" | tee -a "$summary"
  cp "$logs/test.log" "$out/$name/test.log" 2>/dev/null || true
}

# compare <name>: the test spawn's key against the run at the job's own image and options.
compare() {
  local name=$1 block verdict
  "$out/bazel-cache" ran --diff "$out/job" "$out/$name" > "$out/$name/diff.txt" 2>&1
  block=$(awk '/^target "\/\/packages\/dispatch:e2e_chromium_bus" spawn "TestRunner" outputs \[.*test\.outputs"/ {on=1; print; next} /^target / {on=0} on' "$out/$name/diff.txt")
  if [ -z "$block" ]; then
    verdict="FAIL $name: the test spawn's key is the same"
  elif grep -qE '^  (missing|extra) input_key' <<< "$block"; then
    verdict="FAIL $name: no test spawn on one side"
  else
    verdict="PASS $name: the test spawn's key differs"
  fi
  echo "$verdict" | tee -a "$summary"
  [ -z "$block" ] || cut -c1-400 <<< "$block" | sed -n 2,6p >> "$summary"
}

: "${BROWSER_IMAGE:?}" "${BROWSER_CONTAINER_OPTIONS:?}"
# Another digest of the same repository: the image's own digest with its last hex digit changed.
other_image=${BROWSER_IMAGE%?}$( [ "${BROWSER_IMAGE: -1}" = 0 ] && echo 1 || echo 0 )
run job "$BROWSER_IMAGE" "$BROWSER_CONTAINER_OPTIONS"
run image "$other_image" "$BROWSER_CONTAINER_OPTIONS"
compare image
run options "$BROWSER_IMAGE" "$BROWSER_CONTAINER_OPTIONS --cpus 2"
compare options
# A package.json under /github/home above the output base, which @dispatch_e2e_host's
# host-runtime.json records: the key changes.
base=$(bazel info --config=ci output_base)
above=$(dirname "$base")/package.json
echo "change ancestor name: $above" | tee -a "$summary"
printf '{"name":"c-key-probe"}\n' > "$above"
# The harness's host-runtime repository, which records the planted file.
bazel fetch --config=ci --force --repo=@dispatch_e2e_host
run ancestor "$BROWSER_IMAGE" "$BROWSER_CONTAINER_OPTIONS"
python3 -c 'import json, sys; [print(json.dumps(a)) for a in json.load(open(sys.argv[1]))["ancestors"] if a["dir"] == sys.argv[2]]' \
  "$(ls -d "$base"/external/*+dispatch_e2e_host)/host-runtime.json" "$(dirname "$base")" | tee -a "$summary"
compare ancestor
rm -f -- "$above"
cat "$summary"
! grep -q '^FAIL' "$summary"
