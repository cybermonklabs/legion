#!/usr/bin/env bash
# Starts the pinned Bazel's server with the worker image's system rc, bazel.bazelrc beside this
# script, and reads the server's own command line and environment: the rc's java.io.tmpdir must
# reach the JVM. The client is also given JAVA_TOOL_OPTIONS naming a marker property, and neither
# the server's command line nor its environment may hold it, since Bazel's client unsets
# JAVA_TOOL_OPTIONS before it starts its server; a JVM reads no TMPDIR, so without the rc its
# temporary files go to the literal /tmp.
# The server has an output root of its own under TEST_TMPDIR, and its workspace is an empty
# module, so `info server_pid` loads no package and fetches nothing.
set -euo pipefail

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
bazel="${TEST_SRCDIR:?}/${BAZEL_RC_BAZEL:?}"
rc="$script_dir/bazel.bazelrc"
work=$(mktemp -d "${TEST_TMPDIR:?}/bazel-rc.XXXXXX")
mkdir "$work/workspace"
: > "$work/workspace/MODULE.bazel"

fail() {
  echo "bazel-rc.test.sh: $*" >&2
  exit 1
}

tmpdir=$(sed -n 's/^startup --host_jvm_args=-Djava\.io\.tmpdir=//p' "$rc")
[ -n "$tmpdir" ] || fail "$rc holds no startup line naming java.io.tmpdir"
flag="-Djava.io.tmpdir=$tmpdir"
marker="-Dlegion.bazel-rc-test.marker=told-in-java-tool-options"

startup=(--nosystem_rc --nohome_rc "--bazelrc=$rc" "--output_user_root=$work/root" --host_jvm_args=-Xmx256m)
shut_down() {
  (cd "$work/workspace" && "$bazel" "${startup[@]}" shutdown > /dev/null 2>&1) || true
}
trap shut_down EXIT
pid=$(cd "$work/workspace" && JAVA_TOOL_OPTIONS="$marker" "$bazel" "${startup[@]}" info server_pid 2> "$work/info.err") ||
  fail "the server did not start: $(cat "$work/info.err")"
[[ $pid =~ ^[0-9]+$ ]] || fail "the server's pid is \"$pid\""
tr '\0' '\n' < "/proc/$pid/cmdline" | sed '/^com\.google\.devtools\.build\.lib\.bazel\.Bazel$/q' > "$work/jvm-args"
tr '\0' '\n' < "/proc/$pid/environ" > "$work/environ"

grep -qxF -- "$flag" "$work/jvm-args" ||
  fail "a server started with $rc runs its JVM without $flag:"$'\n'"$(cat "$work/jvm-args")"
if grep -qF -- "$marker" "$work/jvm-args" "$work/environ"; then
  fail "the server holds $marker, told only in JAVA_TOOL_OPTIONS, so its JVM reads that variable and the rc's line is not what moves its temporary files"
fi

shut_down
timeout 10 tail --pid="$pid" -f /dev/null ||
  fail "the server $pid still runs 10 s after its shutdown, so the shutdown named another server"

echo "bazel-rc.test.sh: the rc's $flag reaches the server's JVM, and JAVA_TOOL_OPTIONS does not reach the server"
