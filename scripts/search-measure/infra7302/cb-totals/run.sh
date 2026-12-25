#!/usr/bin/env bash
# Runs named tests of //packages/envoy/internal/dispatch/api's race binary at a head, as
# INFRA-7302's Verification v63 runs them, and optional head-mutation controls. legion-remote-test
# runs it with --script at a commit that holds this directory and --second-ref <head>:
#
#   run.sh <head> <bazel memory MiB> <names file> [<controls file>]
#
# The names file holds "<test>\t<label>" lines; the controls file "<patch>\t<heading>\t<what>\t<test>\t<regex>"
# lines, the patch relative to the controls file: each patch is one control, and each of its lines
# names a test that must fail under it with own output lines that match regex. Both paths are
# relative to the repository root. The run's name is the names file's directory's name.
#
# In the head's checkout (RT_SECOND_ROOT) it installs the Bazel that the head's
# .github/ci-tools.yaml pins, as legion-remote-test --bazel does, lets api_test_shards_test deal the
# binary's tests to its shards, and runs bazel test with --config=ci and
# --test_arg=-test.run=^(NAMES)$ on every shard target (api_test, api_test_shard_2 to _N), NAMES
# being the names file's tests; then, for each control, it applies the patch, runs the same targets
# again and takes the patch off. summarize.sh reads the logs into summary.md. Every log is under
# /work/out/<run name>, which the launch stores with --artifacts. The exit is summarize.sh's.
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
if [[ -n $controls_file ]]; then
  while IFS= read -r patch; do
    patches+=("$(cd "$(dirname "$controls_file")" && realpath -e -- "$patch")") || { printf 'run.sh: no patch %s\n' "$patch" >&2; exit 64; }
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

# Each name is a test of the package at the head, and no part target of api/BUILD.bazel lists it
# (a part runs its own tests, and the shards skip them).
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
step identity identity || exit 1

# The Bazel of the rows bazelisk and bazel of the head's .github/ci-tools.yaml, each held to its
# digest, with Bazel in bazelisk's cache as .github/actions/setup-bazel lays it out, so bazelisk
# downloads nothing.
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

# The workspace's node_modules, as CI's test leg and legion-remote-test --bazel install them first.
step bun bash -c 'cd "$1" && /work/bin/rt-npm-cache bun install --frozen-lockfile --ignore-scripts' _ "$tree" || exit 1

# Bazel counts the node's RAM and CPUs, not this container's limits, so the run names its own.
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

# run <name> <bazel test arguments...>: one bazel test; each test.log and shard-tests.txt that its
# build event file names under the package's test logs is copied to <name>/<target>/. The head's
# .bazelrc sets --symlink_prefix=/, so the workspace holds no bazel-testlogs link to read them by.
run() {
  local run_name=$1 rc log dir target mutation_patch=""
  shift
  if [[ ${1:-} == --mutation ]]; then
    mutation_patch=$2
    shift 2
  fi
  mkdir -p "$out/$run_name"
  if [[ -n $mutation_patch ]]; then
    (cd "$tree" && bash "$here/local-mutation.sh" "$tree" "$head" "$mutation_patch" "$out/$run_name" -- \
      bazel --output_user_root="$work/bazel-root" test "${flags[@]}" --build_event_json_file="$out/$run_name/bep.json" --nobuild_event_json_file_path_conversion "$@")
  else
    bz test "${flags[@]}" --build_event_json_file="$out/$run_name/bep.json" --nobuild_event_json_file_path_conversion "$@"
  fi
  rc=$?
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

step deal run deal "//$pkg:api_test_shards_test"
step positive run positive "--test_arg=-test.run=$pattern" "${labels[@]}"
for patch in "${patches[@]}"; do
  stem=${patch##*/}
  stem=control-${stem%.patch}
  step "$stem" run "$stem" --mutation "$patch" "--test_arg=-test.run=$pattern" "${labels[@]}"
  [[ $(cat "$out/$stem/restore.exit" 2>/dev/null) == 0 ]] ||
    { echo "${patch##*/} did not restore; no later control runs"; exit 2; }
done

bash "$here/summarize.sh" "$out" "$head" "$names_file" ${controls_file:+"$controls_file"}
