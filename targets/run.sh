#!/usr/bin/env bash
# One setup's part of the reached-targets run: each label targets.tsv gives $TARGETS_SETUP, in
# order, run once at HEAD_COMMIT as `bazel test --config=ci --nocache_test_results <label>`, each
# in a bazel test of its own, so one failure hides no other. Before them it does what a leg's
# prepare and service steps (.github/scripts/ci-leg.sh) do for such a part: the checkout's
# node_modules, the listener image where a label reads it, and the frozen runtime.bazelrc that each
# test command reads. Each label keeps, under $TARGETS_OUT/<setup>/<label as a path>/: bazel.log,
# bazel.exit, bep.json, testlogs/ (test.log, test.xml, test.outputs/), wall-seconds, the log lines
# of both Dockers while it ran and allocator-retries; results.tsv and summary.md hold one row a
# label. A failed target is evidence: it runs every label, then exits 1 if any did not pass.
#
# Usage: run.sh   (in the checkout, with TARGETS_SETUP, TARGETS_KIT, TARGETS_OUT and HEAD_COMMIT set)
set -euo pipefail

fail() {
  echo "::error::run.sh: $*" >&2
  exit 2
}

: "${TARGETS_SETUP:?the workflow names the setup in TARGETS_SETUP}"
: "${TARGETS_KIT:?the workflow names the kit directory in TARGETS_KIT}"
: "${TARGETS_OUT:?the workflow names the evidence directory in TARGETS_OUT}"
: "${HEAD_COMMIT:?the workflow names the tested commit in HEAD_COMMIT}"
: "${RUNNER_TEMP:?RUNNER_TEMP names the runner temporary directory}"
case "$TARGETS_SETUP" in
  arm64-test-docker | arm64-job-docker) job=test-arm64 ;;
  x86_64-test-docker | x86_64-job-docker) job=test-x86_64 ;;
  *) fail "TARGETS_SETUP=$TARGETS_SETUP is no setup of targets.tsv's" ;;
esac
mapfile -t labels < <(awk -F'\t' -v setup="$TARGETS_SETUP" '!/^#/ && $1 == setup { print $2 }' "$TARGETS_KIT/targets.tsv")
[ "${#labels[@]}" -gt 0 ] || fail "targets.tsv gives the setup $TARGETS_SETUP no label"
checkout=$(git rev-parse HEAD)
[ "$checkout" = "$HEAD_COMMIT" ] || fail "the checkout is $checkout, not HEAD_COMMIT $HEAD_COMMIT"
out=$TARGETS_OUT/$TARGETS_SETUP
mkdir -p "$out"
rc=$RUNNER_TEMP/runtime.bazelrc
test_docker_log=$RUNNER_TEMP/legion-test-docker/dockerd.log

# machine <file>: what the runner is and holds now.
machine() {
  {
    echo "date: $(date -u +%Y-%m-%dT%H:%M:%SZ)"
    echo "checkout: $(git rev-parse HEAD)"
    echo "runner image: ${ImageOS:-unknown} ${ImageVersion:-unknown}, runner ${RUNNER_NAME:-unknown}, arch ${RUNNER_ARCH:-unknown}"
    echo "go caches restored: ${TARGETS_GO_CACHES:-unknown}"
    echo "go: $(go version) at $(command -v go); GOCACHE=${GOCACHE:-unset}"
    uname -a
    echo "nproc: $(nproc)"
    free -m
    df -h / "$RUNNER_TEMP"
    docker version --format 'job docker: client {{.Client.Version}}, server {{.Server.Version}}'
    if [ -n "${LEGION_TEST_DOCKER_HOST:-}" ]; then
      DOCKER_HOST=$LEGION_TEST_DOCKER_HOST docker version --format 'test docker: server {{.Server.Version}}'
    fi
    docker ps --all
  } > "$1" 2>&1 || true
}

# query <what> <query expression>: the labels a bazel query prints, one a line, as ci-leg.sh's
# query_part reads them.
query() {
  local file=$RUNNER_TEMP/targets-part.query
  printf '%s\n' "$2" > "$file"
  bazel query --query_file="$file" --output=label || fail "the query of $1 failed"
}

machine "$out/machine-before.txt"
printf '%s\n' "${labels[@]}" > "$out/labels.txt"
quoted=()
for label in "${labels[@]}"; do
  quoted+=("\"$label\"")
done
part="set(${quoted[*]})"

# The other two things prepare builds for the tests whose env_inherit names them, read by the same
# query; this kit builds neither, so a label that reads one stops the run here.
unprepared=$(query "the labels that inherit ENVOY_SMOKE_HELD_PORT_IMAGE or LEGION_ENVOY_STACK_BIN" \
  "attr(env_inherit, \"\\b(ENVOY_SMOKE_HELD_PORT_IMAGE|LEGION_ENVOY_STACK_BIN)\\b\", $part)")
[ -z "$unprepared" ] || fail "these labels inherit a variable whose input a leg's prepare builds and this kit does not: $(paste -sd' ' - <<< "$unprepared")"

# ci-leg.sh exports this before every Bazel command where the job's Postgres runs; the external
# tests that read that server inherit it (bazel/go/services.bzl's JOB_URLS).
if [ -n "${DISPATCH_TEST_DATABASE_URL:-}" ]; then
  export DISPATCH_TEST_SLOTS_DIR=$RUNNER_TEMP/dispatch-test-slots
fi

# prepare: node_modules, as a leg whose entry says no bun_checkout makes them.
bun install --frozen-lockfile --ignore-scripts > "$out/bun-install.log" 2>&1 || fail "bun install failed ($out/bun-install.log)"

# prepare: the listener image, built for the labels that read it, under a tag of this commit.
image_failed=
smoke=$(query "the labels that inherit ENVOY_SMOKE_IMAGE" "attr(env_inherit, \"\\bENVOY_SMOKE_IMAGE\\b\", $part)")
if [ -n "$smoke" ]; then
  export ENVOY_SMOKE_IMAGE=legion-envoy-smoke:$HEAD_COMMIT
  echo "::group::the listener image $ENVOY_SMOKE_IMAGE, for $(paste -sd' ' - <<< "$smoke")"
  status=0
  bazel test --config=ci --nocache_test_results --test_timeout=1200 --test_env=ENVOY_SMOKE_IMAGE \
    //packages/envoy:smoke_image 2>&1 | tee "$out/smoke-image.log" || status=$?
  echo "::endgroup::"
  identity=$(docker image inspect --format '{{.Id}} {{.Os}}/{{.Architecture}}' "$ENVOY_SMOKE_IMAGE" 2>&1) || identity=
  echo "$status $identity" > "$out/smoke-image.result"
  if [ "$status" != 0 ] || ! [[ $identity =~ ^sha256:[0-9a-f]{64}\ linux/amd64$ ]]; then
    image_failed="the listener image did not build (bazel exit $status, image '${identity:-none}', smoke-image.log)"
    echo "::error::run.sh: $image_failed" >&2
  fi
fi

# service: the frozen runtime.bazelrc a host leg writes: the identities of no service, and on
# test-arm64 GOCACHE at the path the go-daemon restore fills.
[ ! -e "$rc" ] || fail "$rc exists already"
bazel run --config=ci //tools/bazelci/cmd/runtime-inputs -- services \
  --images-json '{}' --settings-json '{}' --bazelrc "$rc"
[ -s "$rc" ] || fail "runtime-inputs services wrote no $rc"
if [ "$job" = test-arm64 ]; then
  echo "test:ci --test_env=GOCACHE=/home/runner/.cache/go-build" >> "$rc"
fi
chmod a-w "$rc"
cp "$rc" "$out/runtime.bazelrc"

testlogs=$(bazel --bazelrc="$rc" info --config=ci bazel-testlogs) || fail "bazel info bazel-testlogs failed"

printf 'label\tsetup\tresult\tstatus\tattempts\tduration\tbazel_exit\twall_seconds\tallocator_retries\tdetail\n' > "$out/results.tsv"
failed=0
for label in "${labels[@]}"; do
  path=${label#//}
  path=${path/://}
  dir=$out/${path//\//_}
  mkdir -p "$dir"
  if [ -n "$image_failed" ] && grep -qxF "$label" <<< "$smoke"; then
    printf '%s\t%s\tFAILED\tNOT_RUN\t-\t-\t-\t-\t-\t%s\n' "$label" "$TARGETS_SETUP" "$image_failed" >> "$out/results.tsv"
    failed=1
    continue
  fi
  started=$(date +%s)
  from=0
  if [ -f "$test_docker_log" ]; then
    from=$(stat -c %s "$test_docker_log")
  fi
  echo "::group::bazel test --config=ci --nocache_test_results $label"
  status=0
  bazel --bazelrc="$rc" test --config=ci --nocache_test_results --experimental_remote_cache_eviction_retries=0 \
    --build_event_json_file="$dir/bep.json" --nobuild_event_json_file_path_conversion \
    --nozip_undeclared_test_outputs "$label" 2>&1 | tee "$dir/bazel.log" || status=$?
  echo "::endgroup::"
  echo "$status" > "$dir/bazel.exit"
  wall=$(($(date +%s) - started))
  echo "$wall" > "$dir/wall-seconds"
  if [ -d "$testlogs/$path" ]; then
    mkdir -p "$dir/testlogs"
    cp -R "$testlogs/$path/." "$dir/testlogs/"
  else
    echo "no test logs at $testlogs/$path" > "$dir/testlogs-missing.txt"
  fi
  # shellcheck disable=SC2024 # sudo reads the daemon's journal; this user writes the file.
  sudo -n journalctl -u docker.service --since "@$started" --no-pager -o short-iso-precise > "$dir/job-dockerd.log" 2>&1 || true
  if [ -f "$test_docker_log" ]; then
    tail -c "+$((from + 1))" "$test_docker_log" > "$dir/test-dockerd.log" || true
  fi
  retries=$(cat "$dir"/*-dockerd.log | grep -cE 'Failed to allocate (and map )?port' || true)
  echo "$retries" > "$dir/allocator-retries"
  docker ps --all --no-trunc > "$dir/containers-after.txt" 2>&1 || true

  read -r bep_status attempts duration cached < <(jq -s -r '
    [.[] | select(.id.testSummary != null) | .testSummary] as $summary
    | [.[] | select(.id.testResult != null) | .testResult] as $results
    | [($summary[0].overallStatus // "NO_SUMMARY"),
       ($summary[0].attemptCount // ($results | length)),
       ($summary[0].totalRunDuration // "-"),
       ([$results[] | (.cachedLocally // false) or (.executionInfo.cachedRemotely // false)] | any)]
    | map(tostring) | join(" ")' "$dir/bep.json" 2> /dev/null || echo "NO_BEP 0 - false")
  detail=
  [ "$status" = 0 ] || detail="bazel exited $status"
  [ "$bep_status" = PASSED ] || detail="${detail:+$detail; }the BEP's status is $bep_status"
  [ "$cached" = false ] || detail="${detail:+$detail; }a cached result served it"
  result=PASSED
  if [ -n "$detail" ]; then
    result=FAILED
    failed=1
  fi
  printf '%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n' "$label" "$TARGETS_SETUP" "$result" "$bep_status" "$attempts" \
    "$duration" "$status" "$wall" "$retries" "${detail:--}" >> "$out/results.tsv"
  echo "$label: $result ($bep_status, $attempts attempt(s), $duration, bazel exit $status, ${wall}s)"
done
machine "$out/machine-after.txt"

{
  echo "## Row 113 reached targets: $TARGETS_SETUP at $HEAD_COMMIT"
  echo
  echo "| Target | Result | Attempts | Test duration | Bazel exit | Wall s | Allocator retries | Detail |"
  echo "| --- | --- | --- | --- | --- | --- | --- | --- |"
  tail -n +2 "$out/results.tsv" | while IFS=$'\t' read -r label _ result _ attempts duration status wall retries detail; do
    echo "| \`$label\` | $result | $attempts | $duration | $status | $wall | $retries | ${detail//|/\\|} |"
  done
} > "$out/summary.md"
cat "$out/summary.md"
if [ -n "${GITHUB_STEP_SUMMARY:-}" ]; then
  cat "$out/summary.md" >> "$GITHUB_STEP_SUMMARY"
fi
exit "$failed"
