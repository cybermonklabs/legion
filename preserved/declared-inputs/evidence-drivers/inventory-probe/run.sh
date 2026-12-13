#!/usr/bin/env bash
# Throwaway probe of bazel/test-inventory.sh against a real Bazel fixture. Not part of the repository.
#
# Usage: bash run.sh [REPOSITORY_ROOT]   (default: the infra-8855 workspace)
#
# The fixture is a git repository under a fresh mktemp -d with:
# - local Starlark test rules whose classes are go_test and sh_test (rules.bzl), shaped as the
#   repository's targets are: a go_test, a manual go_test that an sh_test wrapper holds in data
#   with a tool, Bun files in an sh_test's data, a harness in data, a harness in the data of a
#   manual sh_test, a Python test in srcs, an ignored testdata Go file and a file EXCLUDED names
#   (scripts/nats-census/*);
# - @tool, an external repository (use_repo_rule, tool.bzl) that the sh_tests' data names; its fetch
#   touches $work/fetched-tool and then fails (or, in the last case, succeeds).
#
# Cases:
# 1 old script (main's labels() traversal): fails, and the marker shows it fetched @tool.
# 2 new script: passes for the tracked tests, marker absent.
# 3 new script after a Bun file leaves its target and a Go file moves from go_test srcs to an
#   sh_test's data: fails naming both, the Bun file with its sibling's holder; marker absent.
# 4 new script with a package that does not load: fails with the query error; marker absent.
# 5 old script with @tool fetchable: passes with the same count line as case 2 (the same verdict).
#
# Needs: bazel on PATH (bazelisk; the fixture pins the repository's .bazelversion), and the
# registry Bazel resolves its own bazel_tools dependencies from (bcr.bazel.build, or what ~/.bazelrc
# names). Runs one Bazel server (-Xmx1536m) in its own output root, shut down and deleted at exit.
# Run it alone: no other compile, test or build in the pod at the same time.
unset GIT_DIR GIT_WORK_TREE GIT_INDEX_FILE GIT_OBJECT_DIRECTORY GIT_COMMON_DIR

here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
repo=${1:-/legion/workspaces/cybermonklabs/legion/infra-8855}
bazel=${BAZEL:-bazel}
limit=${PROBE_TIMEOUT:-300}

work=$(mktemp -d)
fixture=$work/fixture
marker=$work/fetched-tool
cleanup() {
  [ -d "$fixture" ] && (cd "$fixture" && "$bazel" shutdown >/dev/null 2>&1)
  chmod -R u+w "$work" 2>/dev/null
  rm -rf -- "$work"
}
trap cleanup EXIT

failures=0
check() { # check NAME CONDITION...: PASS or FAIL NAME by the exit of CONDITION
  local name=$1
  shift
  if "$@"; then echo "PASS: $name"; else echo "FAIL: $name"; failures=$((failures + 1)); fi
}
has() { grep -qF -- "$2" "$1"; }
absent() { [ ! -e "$marker" ]; }
present() { [ -e "$marker" ]; }

mkdir -p "$fixture/bazel" "$fixture/pkg/testdata" "$fixture/scripts/nats-census"
cp "$repo/.bazelversion" "$fixture/.bazelversion"
cp "$repo/bazel/test-inventory.sh" "$fixture/bazel/test-inventory.sh"
cp "$here/old-test-inventory.sh" "$fixture/bazel/old-test-inventory.sh"
chmod +x "$fixture/bazel/"*.sh

cat > "$fixture/.bazelrc" <<EOF
startup --output_user_root=$work/root
startup --host_jvm_args=-Xmx1536m
common --lockfile_mode=off
EOF

module() { # module FAIL: MODULE.bazel, whose @tool fails its fetch when FAIL is True
  cat > "$fixture/MODULE.bazel" <<EOF
module(name = "inventory_probe")

tool_repo = use_repo_rule("//:tool.bzl", "tool_repo")

tool_repo(
    name = "tool",
    fail = $1,
    marker = "$marker",
)
EOF
}
module True

: > "$fixture/BUILD.bazel"

cat > "$fixture/tool.bzl" <<'EOF'
def _tool_repo_impl(rctx):
    touched = rctx.execute(["touch", rctx.attr.marker])
    if touched.return_code != 0:
        fail("inventory probe: touch %s: %s" % (rctx.attr.marker, touched.stderr))
    if rctx.attr.fail:
        fail("inventory probe: Bazel fetched @tool, which holds no file git tracks")
    rctx.file("bin", "", executable = True)
    rctx.file("BUILD.bazel", 'exports_files(["bin"])\n')

tool_repo = repository_rule(
    implementation = _tool_repo_impl,
    attrs = {"fail": attr.bool(), "marker": attr.string()},
)
EOF

cat > "$fixture/rules.bzl" <<'EOF'
def _never_built(ctx):
    fail("inventory probe: the probe only queries")

_ATTRS = {
    "data": attr.label_list(allow_files = True),
    "srcs": attr.label_list(allow_files = True),
}

go_test = rule(implementation = _never_built, test = True, attrs = _ATTRS)

sh_test = rule(implementation = _never_built, test = True, attrs = _ATTRS)
EOF

cat > "$fixture/pkg/BUILD.bazel" <<'EOF'
load("//:rules.bzl", "go_test", "sh_test")

go_test(
    name = "pkg_test",
    srcs = ["a_test.go"],
)

go_test(
    name = "wrapped_test_inner",
    srcs = ["b_test.go"],
    tags = ["ci-inner", "manual"],
)

sh_test(
    name = "wrapped_test",
    srcs = ["runner.sh"],
    data = [":wrapped_test_inner", "@tool//:bin"],
)

sh_test(
    name = "bun_test",
    srcs = ["runner.sh"],
    data = ["one.test.ts", "two.test.ts", "@tool//:bin"],
)

sh_test(
    name = "check_test",
    srcs = ["runner.sh"],
    data = ["check.test.sh", "@tool//:bin"],
)

sh_test(
    name = "x_test",
    srcs = ["test_x.py"],
)

sh_test(
    name = "manual_test",
    srcs = ["runner.sh"],
    data = ["manual.test.sh"],
    tags = ["manual"],
)
EOF
cp "$fixture/pkg/BUILD.bazel" "$work/BUILD.pristine"

for file in pkg/a_test.go pkg/b_test.go pkg/testdata/d_test.go scripts/nats-census/census_test.go; do
  printf 'package p\n' > "$fixture/$file"
done
for file in pkg/one.test.ts pkg/two.test.ts pkg/check.test.sh pkg/manual.test.sh pkg/test_x.py pkg/runner.sh; do
  : > "$fixture/$file"
done
git -C "$fixture" init -q
git -C "$fixture" add -A

run() { # run NAME SCRIPT: runs the fixture's bazel/SCRIPT, its status in $work/NAME.status
  local name=$1 script=$2 start=$SECONDS
  (cd "$fixture" && timeout "$limit" "bazel/$script" > "$work/$name.out" 2> "$work/$name.err")
  echo $? > "$work/$name.status"
  echo "--- $name: bazel/$script exit $(cat "$work/$name.status") in $((SECONDS - start)) s"
  echo "stdout:"; cat "$work/$name.out"
  echo "stderr (last 15 lines):"; tail -n 15 "$work/$name.err"
}
status_is() { [ "$(cat "$work/$1.status")" = "$2" ]; }
status_not() { ! status_is "$1" 0 && ! status_is "$1" 124; }

pass_line='every test file git tracks is in a Bazel test target (7 files; 1 excluded with a reason)'

rm -f -- "$marker"
run old old-test-inventory.sh
check "1 old labels() traversal fails (not a timeout)" status_not old
check "1 old labels() traversal fetched @tool" present
rm -f -- "$marker"

run new test-inventory.sh
check "2 new inventory passes" status_is new 0
check "2 new inventory counts every tracked test and the exclusion" has "$work/new.out" "$pass_line"
check "2 new inventory left @tool unfetched" absent

sed -i -e 's/"one.test.ts", "two.test.ts", /"one.test.ts", /' \
  -e 's/srcs = \["a_test.go"\],/srcs = [],/' \
  -e 's/data = \["check.test.sh", /data = ["check.test.sh", "a_test.go", /' "$fixture/pkg/BUILD.bazel"
run removed test-inventory.sh
check "3 new inventory fails when tests leave their targets" status_is removed 1
check "3 names the Go file an sh_test's data holds" has "$work/removed.out" \
  '::error file=pkg/a_test.go::pkg/a_test.go is in the srcs of no go_test target: run bazel run //:gazelle from the repository root, which writes it into //pkg:pkg_test, or name it in EXCLUDED of bazel/test-inventory.sh with the reason'
check "3 names the Bun file and its sibling's holder" has "$work/removed.out" \
  '::error file=pkg/two.test.ts::pkg/two.test.ts is in no Bazel test target: add it to //pkg:bun_test, the test targets that hold pkg/one.test.ts, or name it in EXCLUDED of bazel/test-inventory.sh with the reason'
check "3 counts both" has "$work/removed.out" \
  '::error::2 of 7 test files are in no Bazel test target (Go 1, Bun 1, shell 0, Python 0); 1 more are excluded with a reason'
check "3 left @tool unfetched" absent
cp "$work/BUILD.pristine" "$fixture/pkg/BUILD.bazel"

echo 'fail("inventory probe: a package that does not load")' >> "$fixture/pkg/BUILD.bazel"
run broken test-inventory.sh
check "4 new inventory fails when the query fails" status_is broken 1
check "4 says the query failed" has "$work/broken.err" \
  "::error::bazel query 'tests(//...)' failed, so this check cannot say which test files a target holds:"
check "4 shows Bazel's error" has "$work/broken.err" 'inventory probe: a package that does not load'
check "4 left @tool unfetched" absent
cp "$work/BUILD.pristine" "$fixture/pkg/BUILD.bazel"

module False
run old-fetchable old-test-inventory.sh
check "5 old labels() traversal passes once @tool fetches" status_is old-fetchable 0
check "5 old traversal gives the new inventory's count line" has "$work/old-fetchable.out" "$pass_line"
check "5 old traversal fetched @tool" present

echo "probe: $failures failed check(s)"
[ "$failures" -eq 0 ]
