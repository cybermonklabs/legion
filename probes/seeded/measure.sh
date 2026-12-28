#!/usr/bin/env bash
# Scratch, never merged (INFRA-9656). Usage: measure.sh NAME STEPS
set -uo pipefail
run_name=$1 steps=$2
here=$(dirname "$(readlink -f "$0")")
root=$(git -C "$here" rev-parse --show-toplevel)
export PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin
work=/work/cache/seeded out=/work/cache/seeded/out
mkdir -p "$work/home" "$work/tmp" "$work/bin" "$out" || exit 1
say() {
  printf 'MEASURE %s %s\n' "$(date -u +%FT%TZ)" "$*" | tee -a "$work/progress.txt"
  /work/bin/rt-store put "$work/progress.txt" "$run_name/progress/$(printf %03d "$(wc -l < "$work/progress.txt")")" > /dev/null 2>&1 || :
}
store() { for file in "$out"/*; do [[ -f $file ]] && { /work/bin/rt-store put "$file" "$run_name/$(basename "$file")" || say "not stored: $file"; }; done; }
fail() { say "FAILED: $*"; store; exit 1; }
cp -a /work/bazel-repository-cache "$work/repository-cache" || fail "no repository cache"
say "$run_name; CPUs $(cut -d' ' -f1-2 /sys/fs/cgroup/cpu.max), memory $(< /sys/fs/cgroup/memory.max), $(grep -m1 'model name' /proc/cpuinfo); head $(git -C "$root" rev-parse HEAD)"
df -h /work | tail -1
curl -fsSL -o "$work/bin/bazel" https://github.com/bazelbuild/bazel/releases/download/8.9.0/bazel-8.9.0-linux-x86_64 &&
  echo "bc4b5efbaf8b1d85913fb0e6873e40e4d9b33244d30cbbbbcd1b7835d940f8fa  $work/bin/bazel" | sha256sum -c --quiet &&
  chmod +x "$work/bin/bazel" || fail "no Bazel"
sandbox=processwrapper-sandbox
if unshare --user --map-root-user true 2> /dev/null; then sandbox=linux-sandbox; fi
say "sandbox: $sandbox"
{
  echo "startup --host_jvm_args=-Xmx4g"
  echo "common:ci --color=no"
  echo 'common:ci --repo_env=GOPROXY=https://proxy.golang.org|direct'
  echo "common --repository_cache=$work/repository-cache"
  echo "common --repo_contents_cache=$work/repo-contents"
  echo "common --remote_cache=grpc://127.0.0.1:18902"
  echo "common --remote_upload_local_results=false"
  echo "common --remote_local_fallback"
  echo "common --incompatible_remote_local_fallback_for_remote_cache"
  echo "common --remote_timeout=120s"
  echo "common --remote_max_connections=1"
  echo "common --remote_max_concurrency_per_connection=100"
  echo "build --spawn_strategy=worker,$sandbox,local"
} > "$work/home/.bazelrc"
(exec 3<> /dev/tcp/127.0.0.1/18902) 2> /dev/null || fail "the pod has no cache daemon"
bz() { # <seconds> <bazel argument>...
  local seconds=$1
  shift
  (cd "$root" && env -i PATH="$work/bin:/usr/local/bin:/usr/bin:/bin" HOME="$work/home" USER=runner TMPDIR="$work/tmp" CI=true GITHUB_ACTIONS=true \
    timeout --kill-after=30s "$seconds" bazel --output_user_root="$work/root" "$@")
}
export root work out run_name
export -f bz say store
source "$here/$steps.sh"
store
say "memory.peak $(cat /sys/fs/cgroup/memory.peak 2> /dev/null), events $(tr '\n' ' ' < /sys/fs/cgroup/memory.events)"
say DONE
