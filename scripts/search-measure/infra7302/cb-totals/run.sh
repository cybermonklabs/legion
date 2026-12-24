#!/usr/bin/env bash
# cb-totals of INFRA-7302's Verification v63. legion-remote-test runs it with --script at a commit
# that holds this directory and --second-ref <head>, the search pull request's head:
#
#   run.sh <head> <bazel memory MiB>
#
# In the head's checkout (RT_SECOND_ROOT) it installs the Bazel that the head's
# .github/ci-tools.yaml pins, as legion-remote-test --bazel does, lets api_test_shards_test deal the
# race binary's tests to its shards, and runs bazel test with --config=ci and
# --test_arg=-test.run=^(NAMES)$ on every shard target of //packages/envoy/internal/dispatch/api's
# race binary (api_test, api_test_shard_2 to _N), NAMES being the tests of names.txt; then it
# applies cap-10000.patch to the checkout and runs the same targets again. summarize.sh reads the
# logs into summary.md. Every log is under /work/out/cb-totals, which the launch stores with
# --artifacts. The exit is summarize.sh's.
set -uo pipefail
export LC_ALL=C

head=${1:?usage: run.sh <head> <bazel memory MiB>}
memory=${2:?usage: run.sh <head> <bazel memory MiB>}
here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
tree=${RT_SECOND_ROOT:?legion-remote-test --second-ref <head> names the head checkout}
out=/work/out/cb-totals
work=/work/tmp/cb-totals
pkg=packages/envoy/internal/dispatch/api
patch=$here/cap-10000.patch
cpus=${GOMAXPROCS:-}
[[ $head =~ ^[0-9a-f]{40}$ && $memory =~ ^[1-9][0-9]*$ && $cpus =~ ^[1-9][0-9]*$ ]] ||
  { printf 'run.sh: give a 40-hex head and the MiB Bazel may plan for; GOMAXPROCS names the CPUs\n' >&2; exit 64; }
mkdir -p "$out" "$work/bin" || exit 2
: >"$out/steps.tsv"
mapfile -t names < <(awk -F'\t' 'NF { print $1 }' "$here/names.txt")
pattern="^($(IFS='|'; echo "${names[*]}"))\$"

step() {
  local name=$1 rc
  shift
  printf '%s\tstart\t%s\n' "$name" "$(date -u +%FT%TZ)" >>"$out/steps.tsv"
  "$@" >"$out/$name.log" 2>&1
  rc=$?
  printf '%s\texit %d\t%s\n' "$name" "$rc" "$(date -u +%FT%TZ)" >>"$out/steps.tsv"
  printf '== %s: exit %d\n' "$name" "$rc"
  tail -n 40 "$out/$name.log"
  return "$rc"
}

# Each name is a test of the package at the head, and no part target of api/BUILD.bazel lists it
# (a part runs its own tests, and the shards skip them).
identity() {
  local name where status=0
  [[ $(git -C "$tree" rev-parse HEAD) == "$head" ]] || { echo "the second checkout is $(git -C "$tree" rev-parse HEAD), not $head"; return 1; }
  git -C "$tree" log -1 --format='head %H %s'
  for name in "${names[@]}"; do
    if ! where=$(git -C "$tree" grep -n "^func $name(t \*testing.T)" -- "$pkg/*_test.go"); then
      echo "$name: no such test in $pkg at $head"
      status=1
    elif grep -q "\"$name\"" "$tree/$pkg/BUILD.bazel" || [[ -e $tree/$pkg/no_database_tests/$name ]]; then
      echo "$name: $pkg/BUILD.bazel lists it for a part target, which this script does not run"
      status=1
    else
      echo "$name: $where"
    fi
  done
  git -C "$tree" apply --check "$patch" && echo "cap-10000.patch applies" || status=1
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

# run <name> <bazel test arguments...>: one bazel test, each test log and undeclared output of its
# targets copied to <name>/<target>/.
run() {
  local name=$1 rc label target logs=$tree/bazel-testlogs/$pkg
  shift
  mkdir -p "$out/$name"
  bz test "${flags[@]}" --build_event_json_file="$out/$name/bep.json" --nobuild_event_json_file_path_conversion "$@"
  rc=$?
  for label in "$@"; do
    [[ $label == //* ]] || continue
    target=${label##*:}
    [[ -d $logs/$target ]] || continue
    mkdir -p "$out/$name/$target"
    cp -p "$logs/$target/test.log" "$out/$name/$target/" 2>/dev/null
    cp -pr "$logs/$target/test.outputs" "$out/$name/$target/" 2>/dev/null
  done
  return "$rc"
}

step deal run deal "//$pkg:api_test_shards_test"
step positive run positive "--test_arg=-test.run=$pattern" "${labels[@]}"
git -C "$tree" apply "$patch" || { echo "cap-10000.patch does not apply"; exit 1; }
step control run control "--test_arg=-test.run=$pattern" "${labels[@]}"
git -C "$tree" apply -R "$patch" || echo "cap-10000.patch did not come off; the checkout keeps it"

bash "$here/summarize.sh" "$out" "$head"
