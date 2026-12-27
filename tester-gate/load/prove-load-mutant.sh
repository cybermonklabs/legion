#!/usr/bin/env bash
set -euo pipefail
unset GIT_INDEX_FILE
export LC_ALL=C
export GOMAXPROCS=${GOMAXPROCS:-4} GOFLAGS=-p=4

fail() {
  printf 'LOAD_PROOF_ERROR %s\n' "$*" >&2
  exit 1
}

if (( $# < 1 || $# > 2 )); then
  printf 'Usage: bash %s PROFILE [MUTANT_PATCH_BASENAME]\n' "$0" >&2
  exit 64
fi
profile=$1
mutant=${2-}
subtest=
case "$profile" in
  mixed) test=TestCatchupLoadMixed ;;
  ten-times) test=TestCatchupLoadTenTimes ;;
  ten-times-rollout) test=TestCatchupLoadTenTimesRollout ;;
  rollout) test=TestCatchupLoadRollout ;;
  three-double) test=TestCatchupLoadThreeReplicas; subtest=double ;;
  three-single) test=TestCatchupLoadThreeReplicas; subtest=single ;;
  guard) test=TestCatchupLoadGuard ;;
  follows) test=TestCatchupLoadFollows ;;
  *) fail "Unknown profile: $profile" ;;
esac
pattern="^${test}\$"
required=("$test")
artifact=$test.json
if [[ -n $subtest ]]; then
  pattern+="/^${subtest}\$"
  required+=("$test/$subtest")
  artifact=$test-$subtest.json
elif [[ $profile == follows ]]; then
  required+=("$test/contexts-10000" "$test/contexts-100000")
fi

control_id=
patch_sha=
target=
if (( $# == 2 )); then
  case "$mutant" in
    guard-on-ordinary-updates.patch)
      control_profile=guard; control_id=c826c894b0876840c2ca
      patch_sha=7aec7617d953218977b80f0fce3ac3b9189954a2ba543da37ece8c06be05562c
      target='ordinary follow/unfollow listed its head ' ;;
    follows-topic-wildcard-listing.patch)
      control_profile=follows; control_id=64f38b039c107e128eae
      patch_sha=d112c661b9253751a445819711e3af79781a43c1238c4f21f664c1e2e4299918
      target='followers (p99|leader CPU above baseline) grows from .+, above 1\.5x$' ;;
    follows-whole-bucket-listing.patch)
      control_profile=follows; control_id=cbc6ce0e54c595eeb2c2
      patch_sha=98bc57b7073c0b566ef1e68dfc7cd353be45f6201062363c3c596c48fce3d6c1
      target='100000 contexts: [0-9]+ of [0-9]+ followers reads exceed 500ms, want at most 2$' ;;
    follows-180ms-per-page.patch)
      control_profile=follows; control_id=9bdd68f7ee9655656232
      patch_sha=2b4e3a6d13b0c7a5c7e32838f0aa4cfb132a25274d649a6e8fecad88b4dbd9aa
      target='[0-9]+ contexts: [0-9]+ of [0-9]+ followers reads exceed 500ms, want at most 2$' ;;
    follows-one-250ms-landing-wait.patch)
      control_profile=follows; control_id=568d95028dec8b50771a
      patch_sha=0b697c61e82b049b8551f695b9fb09af0e67f229dc2232f63d21e70494c14a40
      target='[0-9]+ contexts followers p95 [0-9.]+s exceeds 200ms$' ;;
    read-share-from-ping-count.patch)
      control_profile=rollout; control_id=d789920999c84a146e0a
      patch_sha=6c80fa349ea40328a685185f402da5b18fc85ed27d0d82270136c2edb163aa23
      target='replica [0-9]+ kind (session|daemon) seconds .+ admitted [0-9]+ above slot allowance ' ;;
    impl-rp-third-always.patch)
      control_profile=three-double; control_id=8c964b15b784a1e21b9a
      patch_sha=42e947c1f5e2766202ef94e12ee3f0a8a0811b79f66067466b822939293cac89
      target='page .+ has an extra pass without a short second: ' ;;
    read-extra-pass-in-both-modes.patch)
      control_profile=three-single; control_id=ad3d6f1f725d7eca6419
      patch_sha=1db3eb60ff2e5517ce5064605162aab7e4ec83a987ddf535df20d8d5820ba679
      target='page .+ has an extra pass without a short second: ' ;;
    *) fail "Unknown mutant patch basename: $mutant" ;;
  esac
  [[ $profile == "$control_profile" ]] || fail "$mutant requires profile $control_profile"
  control_id=catchup-v-load/$control_id
fi

[[ -f packages/envoy/go.mod ]] || fail 'Run this driver at the repository root inside the remote runner.'
[[ $(git rev-parse --show-prefix) == '' ]] || fail 'The working directory is not the repository root.'
head=$(git rev-parse HEAD)
git diff --quiet && git diff --cached --quiet || fail 'Tracked source or the index differs from HEAD.'
out_root=/work/out/load-proof
mkdir -p "$out_root"
out=$(mktemp -d "$out_root/$profile-${mutant%.patch}.XXXXXX")
command=(go -C packages/envoy test -tags catchupload -count=1 -p 1 -parallel 1 -timeout 2h -v -run "$pattern" ./internal/catchup/loadrun)
{
  printf 'head=%s\nprofile=%s\npattern=%s\nmutant=%s\ncontrol=%s\n' "$head" "$profile" "$pattern" "$mutant" "$control_id"
  printf 'GOMAXPROCS=%s\nGOFLAGS=%s\n' "$GOMAXPROCS" "$GOFLAGS"
  printf 'command='; printf '%q ' "${command[@]}"; printf '\n'
} > "$out/invocation.txt"
printf 'LOAD_PROOF head=%s profile=%s control=%s out=%s\n' "$head" "$profile" "${control_id:-none}" "$out"

applied=0
patch=$out/mutant.patch
restore_patch() {
  if (( applied )); then
    if git apply --check -R "$patch" >> "$out/patch-reverse.log" 2>&1 &&
       git apply -R "$patch" >> "$out/patch-reverse.log" 2>&1; then
      applied=0
    else
      printf 'LOAD_PROOF_ERROR Patch reversal failed. Inspect %s\n' "$out/patch-reverse.log" >&2
      return 1
    fi
  fi
}
cleanup() {
  local code=$?
  trap - EXIT
  if ! restore_patch; then code=70; fi
  exit "$code"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

phase_code=0
run_phase() {
  local phase=$1 dir=$out/$1
  local -a codes
  mkdir -p "$dir/artifacts"
  printf '%s\n' "$dir/artifacts" > "$dir/TEST_UNDECLARED_OUTPUTS_DIR"
  printf 'LOAD_PROOF_PHASE phase=%s head=%s artifacts=%s\n' "$phase" "$head" "$dir/artifacts"
  set +e
  TEST_UNDECLARED_OUTPUTS_DIR="$dir/artifacts" "${command[@]}" 2>&1 | tee "$dir/test.log"
  codes=("${PIPESTATUS[@]}")
  set -e
  phase_code=${codes[0]}
  printf '%s\n' "$phase_code" > "$dir/exit-code"
  printf 'LOAD_PROOF_PHASE_END phase=%s exit=%s tee_exit=%s\n' "$phase" "$phase_code" "${codes[1]}"
  [[ ${codes[1]} == 0 ]] || fail "Cannot preserve the $phase output."
}

check_phase() {
  local phase=$1 expected=$2 dir=$out/$1 name status scan=0
  local bad='\[build failed\]|\[setup failed\]|--- SKIP:|no tests to run|\[no test files\]|(^|[[:space:]])panic:|fatal error:|timed out|signal:|WARNING: DATA RACE|race detected|transport_or_codec|codec error|decode follower index|invalid character|cannot unmarshal|context deadline exceeded|i/o timeout|^go:.*(error|cannot|failed)|^# '
  grep -Ein "$bad" "$dir/test.log" > "$dir/nonassertion.log" || scan=$?
  [[ $scan == 1 ]] || fail "$phase contains a nonassertion failure, skipped test, or unreadable log. See $dir/nonassertion.log"
  for name in "${required[@]}"; do
    grep -Eq "^=== RUN[[:space:]]+${name}$" "$dir/test.log" || fail "$phase did not start $name"
    status=$expected
    if [[ $expected == FAIL && $name != "$test" ]]; then status='(PASS|FAIL)'; fi
    grep -Eq "^[[:space:]]*--- ${status}: ${name} \\(" "$dir/test.log" || fail "$phase has no required $status result for $name"
  done
  [[ -s $dir/artifacts/$artifact ]] || fail "$phase has no nonempty $artifact artifact."
  if [[ $expected == PASS ]]; then
    [[ $phase_code == 0 ]] || fail "$phase exited $phase_code instead of 0."
    if grep -Eq '^[[:space:]]*--- FAIL:' "$dir/test.log"; then fail "$phase contains a failed test."; fi
    grep -qx PASS "$dir/test.log" || fail "$phase has no package PASS result."
  else
    [[ $phase_code == 1 ]] || fail "$phase exited $phase_code instead of assertion exit 1."
    grep -Eq '^FAIL[[:space:]]+github.com/sjawhar/envoy/internal/catchup/loadrun[[:space:]]' "$dir/test.log" || fail "$phase has no loadrun package failure."
  fi
}

check_mutant_assertions() {
  local dir=$out/mutant source allowed line unexpected=0
  case "$profile" in
    follows)
      source='^[[:space:]]+follows_test\.go:[0-9]+: '
      allowed='([0-9]+ contexts: [0-9]+ of [0-9]+ followers reads exceed 500ms, want at most 2|[0-9]+ contexts followers p95 [0-9.]+s exceeds 200ms|followers (p99|leader CPU above baseline) grows from .+, above 1\.5x)$' ;;
    guard)
      source='^[[:space:]]+guard_test\.go:[0-9]+: '
      allowed='(ordinary follow/unfollow listed its head .+|registration p99 [0-9.]+s is not below landing_wait 10s)$' ;;
    *)
      source='^[[:space:]]+(reads_test|artifact|admission)\.go:[0-9]+: '
      allowed='(page .+ has an extra pass without a short second: .+|stored-read p99 [0-9.]+s exceeds 30s|replica [0-9]+ kind (session|daemon) seconds .+ admitted [0-9]+ above slot allowance .+|kind (session|daemon) seconds .+ admitted [0-9]+ above .+)$' ;;
  esac
  grep -Eq "$source$target" "$dir/test.log" || fail "The mutant has no required assertion for $control_id."
  while IFS= read -r line || [[ -n $line ]]; do
    if [[ $line =~ ^[[:space:]]+[[:alnum:]_./-]+\.go:[0-9]+:[[:space:]] ]]; then
      if [[ $line =~ testnats:[[:space:]]/dev/shm[[:space:]]has[[:space:]][0-9]+[[:space:]]bytes[[:space:]]free\;[[:space:]]the[[:space:]]stores[[:space:]]need[[:space:]][0-9]+$ ]]; then continue; fi
      if [[ ! $line =~ $source$allowed ]]; then
        printf '%s\n' "$line" >> "$dir/nonassertion.log"
        unexpected=1
      fi
    fi
  done < "$dir/test.log"
  (( unexpected == 0 )) || fail "The mutant has other source diagnostics. See $dir/nonassertion.log"
}

if [[ -z $mutant ]]; then
  run_phase positive
  check_phase positive PASS
else
  cp -- "_gate/$mutant" "$patch"
  printf '%s  %s\n' "$patch_sha" "$patch" | sha256sum -c - > "$out/patch-sha256.log" 2>&1 || fail 'The staged patch differs from the approved patch.'
  git apply --check "$patch" > "$out/patch-check.log" 2>&1 || fail "Patch application check failed. See $out/patch-check.log"
  git apply "$patch" > "$out/patch-apply.log" 2>&1 || fail "Patch application failed. See $out/patch-apply.log"
  applied=1
  run_phase mutant
  mutant_code=$phase_code
  restore_patch || exit 70
  git diff --quiet && git diff --cached --quiet || fail 'The tracked source or index was not restored to HEAD.'
  phase_code=$mutant_code
  check_phase mutant FAIL
  check_mutant_assertions
fi
git diff --quiet && git diff --cached --quiet || fail 'The tracked source or index differs from HEAD after the run.'
printf 'LOAD_PROOF_PASS head=%s profile=%s control=%s out=%s\n' "$head" "$profile" "${control_id:-none}" "$out" | tee "$out/result.txt"
