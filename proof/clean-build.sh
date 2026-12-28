#!/usr/bin/env bash
# Build Dispatch's prepared archive with no cache and print its digest and the machine's facts.
set -euo pipefail
cd "$(git rev-parse --show-toplevel)"
work=$(mktemp -d "${RT_WORK:-${RUNNER_TEMP:-/tmp}}/clean-build.XXXXXX")
tool=$work/bazel
case $(uname -m) in
  x86_64) arch=amd64 digest=37c6c243a5a0d2cb6a16a74012c108c47ae9eb5c0455251881e66e7f393a4ce1 ;;
  aarch64) arch=arm64 digest=202bd85dfd6b427187ffa0cf4892dbae7796ddd37a66f69c75519260492c4aaf ;;
esac
curl -sSfL --retry 5 -o "$tool" "https://github.com/bazelbuild/bazelisk/releases/download/v1.31.0/bazelisk-linux-$arch"
echo "$digest  $tool" | sha256sum -c -
chmod +x "$tool"
export BAZELISK_HOME=$work/bazelisk
echo "facts commit=$(git rev-parse HEAD) date=$(date -u +%FT%TZ) host=$(hostname | sha256sum | cut -c1-12) libc=$(getconf GNU_LIBC_VERSION) kernel=$(uname -r) cpus=$(nproc)"
echo "facts locales=$(locale -a 2>/dev/null | tr '\n' ' ')"
echo "facts cpu=$(sed -n 's/^model name[^:]*: //p' /proc/cpuinfo | head -1) boot=$(cut -c1-8 /proc/sys/kernel/random/boot_id)"
bazel() { "$tool" --output_user_root="$work/root" "$@"; }
targets=("$@")
[[ $# != 0 ]] || targets=(//bazel/postgres:dispatch_snapshot)
start=$SECONDS
bazel build --config=ci --disk_cache= --remote_cache= --remote_executor= --noremote_accept_cached --subcommands=pretty_print \
  --execution_log_json_file="$work/exec.json" "${targets[@]}" >"$work/build.log" 2>&1 || { grep -v "^SUBCOMMAND\|^  \|^#" "$work/build.log" | tail -80; exit 1; }
echo "facts build_seconds=$((SECONDS - start))"
grep -E 'PostgreSQL snapshot:|buildtemplate: built' "$work/build.log" || true
python3 - "$work/exec.json" <<'P'
import json, sys
text = open(sys.argv[1]).read(); decoder = json.JSONDecoder(); at = 0
while at < len(text):
    while at < len(text) and text[at].isspace(): at += 1
    if at >= len(text): break
    spawn, at = decoder.raw_decode(text, at)
    if spawn.get("mnemonic") == "PostgresSnapshot":
        print("spawn", spawn.get("runner"), "cacheHit", spawn.get("cacheHit", False), "time", spawn.get("metrics", {}).get("totalTime"))
        for o in spawn["actualOutputs"]: print("spawn output", o["path"], o["digest"]["hash"], o["digest"]["sizeBytes"])
P
archive=$(bazel info execution_root 2>/dev/null)/$(bazel cquery --config=ci --output=files //bazel/postgres:dispatch_snapshot 2>/dev/null)
echo "ARCHIVE $(sha256sum <"$archive" | cut -d' ' -f1) $(stat -Lc %s "$archive")"
bazel test --config=ci --disk_cache= --remote_cache= //bazel/postgres:dispatch_snapshot_bytes_test //bazel/postgres:dispatch_server_clock_test 2>&1 | grep -E '^//|FAILED|differ|sha256' || true
evidence=$PWD/evidence
[[ ! -d /work ]] || evidence=/work/evidence
mkdir -p "$evidence"; cp -L "$archive" "$evidence/"
bazel shutdown >/dev/null 2>&1 || true
rm -rf -- "$work" 2>/dev/null || { chmod -R u+w "$work"; rm -rf -- "$work"; }
