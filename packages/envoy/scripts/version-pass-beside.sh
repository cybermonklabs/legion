#!/usr/bin/env bash
# Run version pass tests of cmd/dispatch/twobuild_versions_test.go (tag twobuild) with a build of
# <commit> as the previous build: TestEveryVersionThePreviousReleaseWroteReadsBackTheSame beside a
# build of the merge base, or TestARollbackBuildReadsEveryDeltaRowThisBuildWrote with a release
# that reads no delta row as the rollback build.
#
#   packages/envoy/scripts/version-pass-beside.sh <commit> <test pattern>
#   packages/envoy/scripts/version-pass-beside.sh --tools
#
# <test pattern> is go test's -run: ^<Test>$ or ^(<Test>|<Test>...)$. Run it with agent-infra's
# legion-remote-test (legion/remote-test): --script packages/envoy/scripts/version-pass-beside.sh
# <commit> '<test pattern>', with --mem 16Gi and --work-disk 64Gi: it builds <commit>'s server,
# web app and CLI beside this checkout's, and the read-back test runs three servers at once. It
# reads the test server from LEGION_TEST_PG_DSN, which the route sets.
#
# Before any build it checks that bun is on PATH, since the tests run each build's dispatch
# command with it, and that a pg_dump and a pg_restore of the test server's major version or later
# run, as storetest.RequireDumpTools decides (each one's --version beside the server's
# server_version_num): PATH's, else those of the PostgreSQL tree the Bazel targets take, which it
# builds (@postgresql//:psql) and whose bin/ it puts first on PATH. Where neither gives a pair it
# fails there, naming what each gave. --tools makes those checks alone and stops.
#
# It then runs bun install --frozen-lockfile at the checkout's root, since this checkout's CLI
# bundle imports the workspace's packages, and builds <commit> with dispatch-build-prepare.sh,
# which fetches the history and tags the checkout lacks and takes an entry of DISPATCH_BUILD_CACHE
# where one holds the commit. Last it runs
#   go test -tags twobuild -v -count=1 -timeout 1800s -run '<test pattern>' ./cmd/dispatch
# from packages/envoy, with DISPATCH_PREVIOUS_BUILD naming that build and with
# DISPATCH_TWOBUILD_READ_BACK_RESTORE, DISPATCH_VERSION_PASS_FLOOR_BUILD, DISPATCH_CURRENT_COMMIT,
# DISPATCH_CURRENT_CLI, ENVOY_TEST_BINARIES, ENVOY_TEST_GO_OVERLAY, TEST_SRCDIR, TEST_WORKSPACE,
# TEST_TARGET, LEGION_TEST_CHECKOUT and GOFLAGS unset, so the caller's environment neither skips a
# subtest nor puts another build, binary or source in place of this checkout's and <commit>'s. It
# keeps go test's whole output in a file it names, and fails unless go test passed, each test the
# pattern names printed its --- PASS line, the read-back test's restore subtest and its control
# printed theirs where the pattern names that test, and no --- SKIP line appears.
set -euo pipefail

usage() {
  printf 'usage: %s <commit> <test pattern> | --tools\n  <test pattern>: ^<Test>$ or ^(<Test>|<Test>...)$\n' "$0" >&2
  exit 2
}

fail() {
  printf 'version-pass-beside: %s\n' "$*" >&2
  exit 1
}

note() {
  printf 'version-pass-beside: %s\n' "$*" >&2
}

tools_only=
case "${1:-}" in
--tools)
  (($# == 1)) || usage
  tools_only=1
  ;;
*)
  (($# == 2)) || usage
  commit=$1
  pattern=$2
  [[ -n "$commit" ]] || usage
  [[ "$pattern" =~ ^\^(\(([A-Za-z0-9_]+\|)*[A-Za-z0-9_]+\)|[A-Za-z0-9_]+)\$$ ]] || usage
  tests=${pattern#^}
  tests=${tests%\$}
  tests=${tests#\(}
  tests=${tests%\)}
  IFS='|' read -r -a names <<<"$tests"
  ;;
esac
dsn=${LEGION_TEST_PG_DSN:?the test server is LEGION_TEST_PG_DSN, which legion-remote-test sets}
root=$(git -C "$(dirname "${BASH_SOURCE[0]}")" rev-parse --show-toplevel)

command -v bun > /dev/null || fail "no bun on PATH: the tests run each build's dispatch command with it"

# major <tool>: the major version <tool> --version prints, or nothing where it does not run.
major() {
  local printed
  printed=$("$1" --version 2> /dev/null) || return 0
  if [[ "$printed" =~ \(PostgreSQL\)\ ([0-9]+) ]]; then
    printf '%s\n' "${BASH_REMATCH[1]}"
  fi
}

tried=()
# pair_fits <where>: true where PATH's psql reads the test server's version and PATH's pg_dump and
# pg_restore print that major or a later one; otherwise it adds what <where> gave to tried.
pair_fits() {
  local where=$1 number server dump restore
  if ! number=$(psql "$dsn" -XAtqc 'show server_version_num') || [[ ! "$number" =~ ^[0-9]+$ ]]; then
    tried+=("$where gives no psql that reads the test server's version")
    return 1
  fi
  server=$((number / 10000))
  dump=$(major pg_dump)
  restore=$(major pg_restore)
  if [[ -n "$dump" && -n "$restore" ]] && ((dump >= server && restore >= server)); then
    note "the restore runs $(command -v pg_dump) and $(command -v pg_restore) of PostgreSQL $dump and $restore, from $where, for a server of $server"
    return 0
  fi
  tried+=("$where gives pg_dump ${dump:-none that runs} and pg_restore ${restore:-none that runs}, for a server of $server")
  return 1
}

if ! pair_fits PATH; then
  command -v bazel > /dev/null ||
    fail "no pg_dump and pg_restore of the test server's major version or later, and no bazel to build the PostgreSQL tree: ${tried[*]}"
  note "PATH gives no pair (${tried[*]}); building @postgresql//:psql, the PostgreSQL tree the Bazel targets take"
  (cd "$root" && bazel build @postgresql//:psql) >&2 || fail "bazel build @postgresql//:psql failed"
  # The tree is in the external repository, not in bazel-bin, so its file is found from the
  # execution root.
  execution_root=$(cd "$root" && bazel info execution_root)
  psql_file=$(cd "$root" && bazel cquery --output=files @postgresql//:psql)
  bin=$(dirname "$execution_root/$psql_file")
  [[ -x "$bin/pg_dump" && -x "$bin/pg_restore" ]] || fail "the tree of @postgresql//:psql holds no pg_dump and pg_restore in $bin"
  PATH="$bin:$PATH"
  export PATH
  pair_fits "the tree of @postgresql//:psql ($bin)" ||
    fail "no pg_dump and pg_restore of the test server's major version or later: $(printf '%s; ' "${tried[@]}")"
fi
[[ -z "$tools_only" ]] || exit 0

(cd "$root" && bun install --frozen-lockfile)

work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT
build=$work/dispatch-previous
TWO_BUILDS_PREVIOUS=$commit "$root/packages/envoy/scripts/dispatch-build-prepare.sh" prepare previous "$build"

log=$(mktemp "${TMPDIR:-/tmp}/version-pass-beside.XXXXXX")
note "go test's whole output goes to $log"
export DISPATCH_TEST_DATABASE_URL=$dsn
status=0
(cd "$root/packages/envoy" &&
  unset DISPATCH_TWOBUILD_READ_BACK_RESTORE DISPATCH_VERSION_PASS_FLOOR_BUILD DISPATCH_CURRENT_COMMIT \
    DISPATCH_CURRENT_CLI ENVOY_TEST_BINARIES ENVOY_TEST_GO_OVERLAY TEST_SRCDIR TEST_WORKSPACE TEST_TARGET \
    LEGION_TEST_CHECKOUT GOFLAGS &&
  DISPATCH_PREVIOUS_BUILD=$build go test -tags twobuild -v -count=1 -timeout 1800s -run "$pattern" ./cmd/dispatch) 2>&1 |
  tee "$log" || status=$?

failed=()
((status == 0)) || failed+=("go test exited $status")
for name in "${names[@]}"; do
  grep -q -- "^--- PASS: $name " "$log" || failed+=("no --- PASS line of $name")
  if [[ $name == TestEveryVersionThePreviousReleaseWroteReadsBackTheSame ]]; then
    grep -q -- "^    --- PASS: $name/restore " "$log" || failed+=("no --- PASS line of $name/restore")
    grep -q -- "^    --- PASS: $name/restore_control:" "$log" || failed+=("no --- PASS line of $name/restore_control")
  fi
done
if grep -q -- '--- SKIP' "$log"; then
  failed+=("a --- SKIP line: $(grep -m 1 -- '--- SKIP' "$log")")
fi
((${#failed[@]} == 0)) || fail "$(printf '%s; ' "${failed[@]}")the whole output is in $log"
note "each of ${names[*]} passed beside the build of $commit; the whole output is in $log"
