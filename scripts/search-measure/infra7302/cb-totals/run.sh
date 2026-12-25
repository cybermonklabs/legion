#!/usr/bin/env bash
set -uo pipefail
export LC_ALL=C

usage='usage: run.sh <head> <bazel memory MiB> <names file> [<controls file>]'
head=${1:?$usage}
memory=${2:?$usage}
names_file=$(realpath -e -- "${3:?$usage}") || { printf 'run.sh: no names file %s\n' "$3" >&2; exit 64; }
controls_file=""
if [[ -n ${4:-} ]]; then
  controls_file=$(realpath -e -- "$4") || { printf 'run.sh: no controls file %s\n' "$4" >&2; exit 64; }
fi
here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
tree=${RT_SECOND_ROOT:?legion-remote-test --second-ref <head> names the head checkout}
name=$(basename "$(dirname "$names_file")")
out=/work/out/$name
work=/work/tmp/$name
pkg=packages/envoy/internal/dispatch/api
cpus=${GOMAXPROCS:-}
[[ $head =~ ^[0-9a-f]{40}$ && $memory =~ ^[1-9][0-9]*$ && $cpus =~ ^[1-9][0-9]*$ ]] ||
  { printf 'run.sh: give a 40-hex head and the MiB Bazel may plan for; GOMAXPROCS names the CPUs\n' >&2; exit 64; }
mkdir -p "$out" "$work/bin" || exit 2
: >"$out/steps.tsv"
mapfile -t names < <(awk -F'\t' 'NF { print $1 }' "$names_file")
pattern="^($(IFS='|'; echo "${names[*]}"))\$"
patches=()
patch_keys=()
if [[ -n $controls_file ]]; then
  awk -F'\t' 'NR == FNR { names[$1] = 1; next }
    NF && !($4 in names) { printf "run.sh: control test %s is absent from names\n", $4; bad = 1 }
    END { exit bad }' "$names_file" "$controls_file" >&2 || exit 64
  while IFS= read -r patch; do
    patch_path=$(realpath -e -- "$(dirname "$controls_file")/$patch") ||
      { printf 'run.sh: no patch %s\n' "$patch" >&2; exit 64; }
    patches+=("$patch_path")
    patch_keys+=("$patch")
  done < <(awk -F'\t' 'NF && !seen[$1]++ { print $1 }' "$controls_file")
fi

step() {
  local step_name=$1 rc
  shift
  printf '%s\tstart\t%s\n' "$step_name" "$(date -u +%FT%TZ)" >>"$out/steps.tsv"
  "$@" >"$out/$step_name.log" 2>&1
  rc=$?
  printf '%s\texit %d\t%s\n' "$step_name" "$rc" "$(date -u +%FT%TZ)" >>"$out/steps.tsv"
  printf '== %s: exit %d\n' "$step_name" "$rc"
  tail -n 40 "$out/$step_name.log"
  return "$rc"
}

identity() {
  local test where patch status=0
  [[ $(git -C "$tree" rev-parse HEAD) == "$head" ]] || { echo "the second checkout is $(git -C "$tree" rev-parse HEAD), not $head"; return 1; }
  git -C "$tree" log -1 --format='head %H %s'
  for test in "${names[@]}"; do
    if ! where=$(git -C "$tree" grep -n "^func $test(t \*testing.T)" -- "$pkg/*_test.go"); then
      echo "$test: no such test in $pkg at $head"
      status=1
    elif grep -q "\"$test\"" "$tree/$pkg/BUILD.bazel" || [[ -e $tree/$pkg/no_database_tests/$test ]]; then
      echo "$test: $pkg/BUILD.bazel lists it for a part target, which this script does not run"
      status=1
    else
      echo "$test: $where"
    fi
  done
  for patch in "${patches[@]}"; do
    git -C "$tree" apply --check "$patch" && echo "${patch##*/} applies" || status=1
  done
  return "$status"
}

source_identity() {
  git -C "$tree" log -1 --format='head %H tree %T' &&
    [[ $(git -C "$tree" rev-parse HEAD) == "$head" ]] &&
    git -C "$tree" diff --exit-code "$head" --
}
step identity identity || exit 1

export BAZELISK_HOME=$work/bazelisk PATH=$work/bin:$PATH
row() {
  awk -v want="$1" '/^  - name: / { name = $3; next }
    name == want && $1 == "version:" { v = $2 } name == want && $1 == "digest:" { d = $2 } name == want && $1 == "primary:" { p = $2 }
    END { print v, d, p }' "$tree/.github/ci-tools.yaml"
}
install_bazel() {
  local bazelisk_sha bazelisk_url bazel_version bazel_sha bazel_url pinned cached
  read -r _ bazelisk_sha bazelisk_url < <(row bazelisk)
  read -r bazel_version bazel_sha bazel_url < <(row bazel)
  pinned=$(tr -d '[:space:]' <"$tree/.bazelversion")
  [[ $bazel_version == "$pinned" && $bazelisk_sha =~ ^[0-9a-f]{64}$ && $bazel_sha =~ ^[0-9a-f]{64}$ && $bazelisk_url == https://* && $bazel_url == https://* ]] ||
    { echo "the rows bazelisk and bazel of .github/ci-tools.yaml do not pin .bazelversion's $pinned with a digest and an https address"; return 1; }
  cached=$BAZELISK_HOME/downloads/sha256/$bazel_sha/bin/bazel
  mkdir -p "${cached%/*}" "$BAZELISK_HOME/downloads/metadata/bazelbuild" &&
    curl -fsSL --retry 3 -o "$work/bin/bazel" "$bazelisk_url" && sha256sum -c - <<<"$bazelisk_sha  $work/bin/bazel" &&
    curl -fsSL --retry 3 -o "$cached" "$bazel_url" && sha256sum -c - <<<"$bazel_sha  $cached" &&
    chmod 0755 "$work/bin/bazel" "$cached" &&
    printf '%s' "$bazel_sha" >"$BAZELISK_HOME/downloads/metadata/bazelbuild/bazel-$bazel_version-linux-x86_64" &&
    (cd "$tree" && BAZELISK_VERIFY_SHA256=$bazel_sha bazel --version)
}
step bazel install_bazel || exit 1
read -r _ BAZELISK_VERIFY_SHA256 _ < <(row bazel)
export BAZELISK_VERIFY_SHA256
bz() { (cd "$tree" && bazel --output_user_root="$work/bazel-root" "$@"); }

step bun bash -c 'cd "$1" && /work/bin/rt-npm-cache bun install --frozen-lockfile --ignore-scripts' _ "$tree" || exit 1

flags=(--config=ci --nocache_test_results "--build_metadata=COMMIT_SHA=$head" --nozip_undeclared_test_outputs
  "--jobs=$cpus" "--local_resources=cpu=$cpus" "--local_resources=memory=$memory")

targets() {
  bz query "attr(name, '^api_test(_shard_[0-9]+)?\$', //$pkg:all)" | sort -t_ -k4,4n >"$out/targets.txt" &&
    awk -v p="//$pkg:" 'NR == 1 && $0 != p "api_test" { bad = 1 } NR > 1 && $0 != p "api_test_shard_" NR { bad = 1 } END { exit bad || NR < 2 }' "$out/targets.txt" &&
    echo "$(wc -l <"$out/targets.txt") shard targets: api_test and api_test_shard_2 to api_test_shard_$(wc -l <"$out/targets.txt")"
}
step targets targets || exit 1
mapfile -t labels <"$out/targets.txt"
printf "bazel test %s --test_arg='-test.run=%s' %s\n" "${flags[*]}" "$pattern" "${labels[*]}" >"$out/command.txt"

run() {
  local run_name=$1 rc log dir target mutation_patch=""
  shift
  if [[ ${1:-} == --mutation ]]; then
    mutation_patch=$2
    shift 2
  fi
  mkdir -p "$out/$run_name"
  {
    printf '%q ' bazel "--output_user_root=$work/bazel-root" test "${flags[@]}" \
      "--build_event_json_file=$out/$run_name/bep.json" --nobuild_event_json_file_path_conversion "$@"
    printf '\n'
  } >"$out/$run_name/command.txt"
  if [[ -n $mutation_patch ]]; then
    (cd "$tree" && bash "$here/local-mutation.sh" "$tree" "$head" "$mutation_patch" "$out/$run_name" -- \
      bazel --output_user_root="$work/bazel-root" test "${flags[@]}" --build_event_json_file="$out/$run_name/bep.json" --nobuild_event_json_file_path_conversion "$@")
  else
    bz test "${flags[@]}" --build_event_json_file="$out/$run_name/bep.json" --nobuild_event_json_file_path_conversion "$@"
  fi
  rc=$?
  [[ -n $mutation_patch ]] || printf '%s\n' "$rc" >"$out/$run_name/raw.exit"
  while IFS= read -r log; do
    dir=${log%/test.log}
    target=${dir##*/}
    mkdir -p "$out/$run_name/$target/test.outputs"
    cp -p "$log" "$out/$run_name/$target/" || echo "run.sh: could not copy $log"
    [[ ! -f $dir/test.outputs/shard-tests.txt ]] || cp -p "$dir/test.outputs/shard-tests.txt" "$out/$run_name/$target/test.outputs/"
  done < <(grep -o "\"uri\":\"file://[^\"]*/testlogs/$pkg/[^/\"]*/test\\.log\"" "$out/$run_name/bep.json" 2>/dev/null |
    sed 's#^"uri":"file://##; s#"$##' | sort -u)
  echo "run.sh: copied the test logs of $(compgen -G "$out/$run_name/*/test.log" | wc -l) targets to $run_name/"
  return "$rc"
}

restored_proof() {
  local run_name=$1 subset=$2 view=$out/restored-proofs/$1 test log found status=0
  mkdir -p "$view" &&
    ln -s "../../$run_name" "$view/positive" &&
    ln -s "../../$run_name.log" "$view/positive.log" &&
    ln -s ../../deal "$view/deal" &&
    ln -s ../../targets.txt "$view/targets.txt" &&
    ln -s "../../$run_name/command.txt" "$view/command.txt" || return 2
  awk -F'\t' -v n="$run_name" 'BEGIN { OFS = "\t" }
    $1 == "deal" || $1 == n { if ($1 == n) $1 = "positive"; print }' "$out/steps.tsv" >"$view/steps.tsv" || return 2
  bash "$here/summarize.sh" "$view" "$head" "$subset" || status=1
  while IFS=$'\t' read -r test _; do
    [[ -n $test ]] || continue
    found=no
    for log in "$out/$run_name"/api_test*/test.log; do
      [[ -f $log ]] || continue
      if tr -d '\026\r' <"$log" | grep -E "^[[:space:]]*--- SKIP: $test(/|[[:space:]])" >/dev/null; then
        printf '%s: selected test or subtest skipped in %s\n' "$test" "$log"
        status=1
      fi
      if tr -d '\026\r' <"$log" | grep -E "^[[:space:]]*--- PASS: $test \(" >/dev/null; then
        found=yes
        if tr -d '\026\r' <"$log" | grep -E "^[[:space:]]*=== RUN[[:space:]]+$test[[:space:]]*$" >/dev/null; then
          printf '%s: own RUN and PASS in %s\n' "$test" "$log"
        else
          printf '%s: no own RUN in its PASS log %s\n' "$test" "$log"
          status=1
        fi
      fi
    done
    [[ $found == yes ]] || status=1
  done <"$subset"
  source_identity || status=1
  return "$status"
}

step deal run deal "//$pkg:api_test_shards_test"
step positive run positive "--test_arg=-test.run=$pattern" "${labels[@]}"
verdict=0
if ((${#patches[@]})); then
  printf '\n### Mutation exits and restored positives\n\n| Control | Raw mutation exit | Restore exit | Restored proof exit | Evidence |\n| --- | --- | --- | --- | --- |\n' >"$out/restored-summary.md"
fi
for at in "${!patches[@]}"; do
  patch=${patches[$at]}
  stem=${patch##*/}
  stem=${stem%.patch}
  control=control-$stem
  restored=restored-$stem
  mapfile -t affected < <(awk -F'\t' -v p="${patch_keys[$at]}" '$1 == p && !seen[$4]++ { print $4 }' "$controls_file")
  affected_pattern="^($(IFS='|'; echo "${affected[*]}"))\$"
  mkdir -p "$out/$restored" || exit 2
  subset=$out/$restored/names.txt
  awk -F'\t' 'NR == FNR { selected[$1] = 1; next } $1 in selected' \
    <(printf '%s\n' "${affected[@]}") "$names_file" >"$subset" || exit 2
  step "$control" run "$control" --mutation "$patch" "--test_arg=-test.run=$affected_pattern" "${labels[@]}"
  raw=$(cat "$out/$control/raw.exit" 2>/dev/null)
  restore=$(cat "$out/$control/restore.exit" 2>/dev/null)
  [[ $raw =~ ^[1-9][0-9]*$ ]] || verdict=1
  if [[ $restore != 0 ]] || ! step "$restored-identity" source_identity; then
    printf '| `%s` | %s | %s | not run | Restore or source identity failed; no later controls run. |\n' \
      "$control" "${raw:-missing}" "${restore:-missing}" >>"$out/restored-summary.md"
    verdict=2
    break
  fi
  step "$restored" run "$restored" "--test_arg=-test.run=$affected_pattern" "${labels[@]}"
  step "$restored-proof" restored_proof "$restored" "$subset"
  proof_status=$?
  ((proof_status == 0)) || verdict=1
  printf '| `%s` | %s | %s | %s | `%s/`, `restored-proofs/%s/summary.md`, `%s-proof.log` |\n' \
    "$control" "${raw:-missing}" "$restore" "$proof_status" "$restored" "$restored" "$restored" >>"$out/restored-summary.md"
done

bash "$here/summarize.sh" "$out" "$head" "$names_file" ${controls_file:+"$controls_file"}
summary_status=$?
((verdict != 0)) || verdict=$summary_status
if ((${#patches[@]})); then
  cat "$out/restored-summary.md" | tee -a "$out/summary.md"
  if ((verdict == 0)); then
    printf '\nCombined verdict: pass: initial positives, controls, mutation exits and restored proofs hold.\n'
  else
    printf '\nCombined verdict: FAIL: control summary exit %s; combined exit %s.\n' "$summary_status" "$verdict"
  fi | tee -a "$out/summary.md"
fi
exit "$verdict"
