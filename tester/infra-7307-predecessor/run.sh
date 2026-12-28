#!/usr/bin/env bash
# INFRA-7307 tester scratch, never merged. One native Job, in this order:
#   1. builds legion-envoy-v52.0.0 once, with //packages/envoy/scripts:dispatch_previous_release, whose
#      action runs build-dispatch-build.sh --commit <release> --archive <source.tar>;
#   2. runs the two positive scenarios against it;
#   3. applies control.diff, the original control patch, to the two tester test files and runs both again.
# Everything it keeps is under $out, which the runner stores with --artifacts.
# `run.sh --judge <dir>` reads the logs of an earlier run alone.
set -euo pipefail

readonly product=41ee252af9cdb5fd91aee7eb842b49793788299c
readonly release=08fc28c0cda4ee6d92777e3033788187033a6ac0
readonly out=/work/proof
readonly package=packages/envoy/cmd/dispatch
readonly fence_target=t7307_tester_tb_test fence_test=TestT7307TesterEarlierBuildBesideTheFence
readonly holders_target=t7307_tester_rh_test holders_test=TestT7307TesterEarlierBuildRoleHolderStatement
readonly targets=("$fence_target" "$holders_target")
readonly ci_triggers='[check_states_owe_ci_role_holders_delete check_states_owe_ci_role_holders_insert check_states_owe_ci_role_holders_update]'

runs() { [[ " ${targets[*]} " == *" $1 "* ]]; }
say() { printf 'TESTER-RUN %s %s\n' "$(date -u +%FT%TZ)" "$*"; }
setup_fail() {
  say "SETUP FAIL (proves nothing about the product): $*"
  exit 2
}

misses=0
want() { # WHAT GOT WANTED
  if [[ $2 == "$3" ]]; then
    say "as wanted: $1: $2"
  else
    say "NOT AS WANTED: $1: got '$2', want '$3'"
    misses=$((misses + 1))
  fi
}
lines() { # FILE COUNT TEXT: FILE holds TEXT on COUNT lines
  local got
  got=$(grep -acF -- "$3" "$1") || got=${got:-unreadable}
  want "lines of ${1#"$judged"/} with \"$3\"" "$got" "$2"
}
judge_positive() {
  judged=$1
  local fence=$1/positive/$fence_target/test.log holders=$1/positive/$holders_target/test.log
  want "Bazel's exit of the positive phase" "$(<"$1/positive/exit")" 0
  if runs "$fence_target"; then
    lines "$fence" 1 "--- PASS: $fence_test"
    lines "$fence" 1 "PASS step 2: beside the earlier build the raise answered 503 FENCE_NOT_CHECKED"
    lines "$fence" 1 "PASS step 3: once the earlier build's row was gone the raise to 1 answered 200"
    lines "$fence" 1 "PASS step 4: the earlier build's second boot failed at the registration of its process"
  fi
  lines "$holders" 3 "--- PASS: $holders_test"
  lines "$holders" 2 "PASS step 2: after the earlier build's PUT of new pairs"
  lines "$holders" 2 "PASS step 3: after the earlier build's change of one pair"
  lines "$holders" 2 "answered 409 ROLE_HOLDERS_CHANGED and stored nothing"
  lines "$holders" 4 "PASS step 5:"
  local log
  for log in "$fence" "$holders"; do
    [[ $log == "$holders" ]] || runs "$fence_target" || continue
    lines "$log" 0 "CHECK FAIL"
    lines "$log" 0 "TESTER CONTROL"
  done
}
judge_control() {
  judged=$1
  local fence=$1/control/$fence_target/test.log holders=$1/control/$holders_target/test.log
  want "Bazel's exit of the control phase (3: built, and tests failed)" "$(<"$1/control/exit")" 3
  if runs "$fence_target"; then
    lines "$fence" 1 "TESTER CONTROL: dropped the trigger"
    lines "$fence" 1 "TESTER CONTROL: dropped the trigger server_processes_legion_fence_activation"
    lines "$fence" 1 "PASS step 3: once the earlier build's row was gone the raise to 1 answered 200"
    lines "$fence" 1 "OBSERVED step 4: the earlier build's second boot SERVES"
    lines "$fence" 1 "CHECK FAIL"
    lines "$fence" 1 "CHECK FAIL step 4: the earlier build ("
    lines "$fence" 1 "--- FAIL: $fence_test"
  fi
  lines "$holders" 6 "TESTER CONTROL: dropped the trigger"
  lines "$holders" 3 "TESTER CONTROL: dropped the trigger issue_role_holders_revise_"
  lines "$holders" 3 "TESTER CONTROL: dropped the trigger issue_role_session_holders_revise_"
  lines "$holders" 1 "TESTER CONTROL: triggers left on issue_role_session_holders: $ci_triggers"
  lines "$holders" 1 "PASS step 2: after the earlier build's PUT of new pairs"
  lines "$holders" 2 "CHECK FAIL"
  lines "$holders" 1 "CHECK FAIL step 2: the earlier build's change of a pair"
  lines "$holders" 1 "CHECK FAIL step 3: the earlier build's change of a pair"
  lines "$holders" 3 "--- FAIL: $holders_test"
}
judge() {
  judge_positive "$1"
  judge_control "$1"
  say "judged: $misses not as wanted"
  ((misses == 0))
}
if [[ ${1:-} == --judge ]]; then
  judge "$2"
  exit
fi
(($# == 0)) || setup_fail "run.sh takes no argument but --judge <dir>"

root=$(git rev-parse --show-toplevel)
cd "$root"
readonly here=$root/tester/infra-7307-predecessor
mkdir -p "$out"/{source,old-build,positive,control}
head=$(git rev-parse HEAD)
parents=$(git cat-file commit HEAD | sed -n '/^$/q; s/^parent //p')
say "HEAD $head, parents: ${parents//$'\n'/ }"
[[ $parents == "$product" ]] || setup_fail "HEAD's sole parent is not the product $product"
[[ -z $(git status --porcelain --untracked-files=no) ]] || setup_fail "a tracked file of the checkout has changes"
git cat-file -e "$product^{tree}" 2>/dev/null || git fetch -q --depth=1 --filter=blob:none origin "$product"
git diff --raw --no-renames --abbrev=40 "$product" HEAD | tee "$out/source/product-to-scratch.raw"
sha256sum "$here/run.sh" "$here/control.diff" | tee "$out/source/scripts.sha256"

source bazel/full-suite.sh
resources=$(full_suite_resource_args /sys/fs/cgroup)
mapfile -t resource_args <<<"$resources"
say "Bazel's resources: ${resource_args[*]}"
mkdir -p "$RUNNER_TEMP/tester-bin"
readonly bazel=$RUNNER_TEMP/tester-bin/bazel
bash -euo pipefail -c 'source .github/scripts/ci-tools.sh; ci_tools_fetch bazel "$1"' ci-tools "$bazel"
chmod 755 "$bazel"
/work/bin/rt-npm-cache bun install --frozen-lockfile --ignore-scripts

readonly startup=(--host_jvm_args=-Xmx4g)
bazel_run() { # PHASE COMMAND ARGUMENT...
  local phase=$1 command=$2 status=0
  shift 2
  say "BEGIN $phase: bazel $command $*"
  "$bazel" "${startup[@]}" "$command" --config=ci "${resource_args[@]}" --show_progress_rate_limit=30 \
    "--build_metadata=COMMIT_SHA=$head" "--build_event_json_file=$out/$phase/bep.json" \
    --nobuild_event_json_file_path_conversion "--execution_log_compact_file=$out/$phase/exec.log.zst" \
    "$@" 2>&1 | tee "$out/$phase/bazel.log" || status=$?
  printf '%s\n' "$status" >"$out/$phase/exit"
  say "END $phase: Bazel exited $status"
  return "$status"
}
info() { "$bazel" "${startup[@]}" info "$1"; }

bazel_run old-build build //packages/envoy/scripts:dispatch_previous_release ||
  setup_fail "the earlier build did not build"
bin=$(info bazel-bin)
base=$(info output_base)
testlogs=$(info bazel-testlogs)
readonly old=$bin/packages/envoy/scripts/dispatch_previous_release
mapfile -t sources < <(compgen -G "$base/external/*dispatch_previous_release_source/source.tar")
((${#sources[@]} == 1)) || setup_fail "found ${#sources[@]} source archives of the earlier build: ${sources[*]}"
archive_commit=$(git get-tar-commit-id <"${sources[0]}")
say "the earlier build's archive: ${sources[0]}, $(stat -Lc %s "${sources[0]}") bytes, commit $archive_commit, sha256 $(sha256sum <"${sources[0]}" | cut -d' ' -f1)" |
  tee "$out/old-build/archive.txt"
[[ $archive_commit == "$release" ]] || setup_fail "the archive is of $archive_commit, not $release"
[[ $(<"$old/COMMIT") == "$release" ]] || setup_fail "the earlier build is of $(<"$old/COMMIT"), not $release"
packages/envoy/scripts/build-dispatch-build.sh --commit "$release" --archive "${sources[0]}" --out "$old" \
  --receipt "$out/old-build/receipt.txt"
old_files() { (cd "$old" && find . -type f -print0 | sort -z | xargs -0 sha256sum); }
old_files >"$out/old-build/files.sha256"
say "the earlier build: $(wc -l <"$out/old-build/files.sha256") files, their list's sha256 $(sha256sum <"$out/old-build/files.sha256" | cut -d' ' -f1)"

scenarios() { # PHASE
  local phase=$1 target
  for target in "${targets[@]}"; do
    if [[ -e $testlogs/$package/$target ]]; then
      chmod -R u+w "$testlogs/$package/$target"
      rm -rf "${testlogs:?}/$package/$target"
    fi
  done
  bazel_run "$phase" test --nocache_test_results --nozip_undeclared_test_outputs --test_env=GOMAXPROCS \
    --test_arg=-test.count=1 "${targets[@]/#///$package:}" || :
  for target in "${targets[@]}"; do
    if [[ -d $testlogs/$package/$target ]]; then
      cp -RL "$testlogs/$package/$target" "$out/$phase/$target"
      chmod -R u+w "$out/$phase/$target"
      say "the $phase phase's $target: test.log sha256 $(sha256sum <"$out/$phase/$target/test.log" | cut -d' ' -f1)"
      grep -aE 'OBSERVED|CHECK FAIL|PASS step|TESTER|^--- |^(PASS|FAIL)$' "$out/$phase/$target/test.log" || :
    else
      say "the $phase phase wrote no logs of $target"
    fi
  done
}
scenarios positive
judge_positive "$out"
if ((misses > 0)); then
  say "STOP before control.diff: the positive baseline does not hold ($misses not as wanted), so no control runs; its raw logs are in $out/positive"
  "$bazel" "${startup[@]}" shutdown || :
  exit 1
fi

git apply --check "$here/control.diff" || setup_fail "control.diff does not apply"
git apply "$here/control.diff"
git diff | tee "$out/control/applied.diff"
[[ $(git diff --name-only) == "$package/twobuild_t7307_roleholders_test.go"$'\n'"$package/twobuild_t7307_tester_test.go" ]] ||
  setup_fail "control.diff changed more than the two tester test files"
scenarios control

old_files >"$out/old-build/files-after.sha256"
want "the earlier build after both phases" "$(sha256sum <"$out/old-build/files-after.sha256")" "$(sha256sum <"$out/old-build/files.sha256")"
"$bazel" "${startup[@]}" shutdown
judge "$out"
