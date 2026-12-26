#!/usr/bin/env bash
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

declare -A subtests=(
  [TestEveryVersionThePreviousReleaseWroteReadsBackTheSame]="restore
restore_control:_the_restored_database_with_its_version_forms'_rows_emptied_reads_each_version_the_pass_made_a_delta_otherwise,_naming_it
control:_a_manifest_entry_changed_by_one_byte_fails_the_comparison,_naming_its_version_and_route
control:_a_member_the_manifest's_answer_holds,_removed_from_this_build's_answer,_fails_the_comparison,_naming_its_version_and_route
control:_one_byte_of_a_member's_value,_changed_in_this_build's_answer,_fails_the_comparison,_naming_its_version_and_route
control:_this_build's_answer_with_no_ETag,_where_the_manifest's_answer_carries_one,_fails_the_comparison,_naming_its_version_and_route
control:_a_header_this_build's_answer_adds,_which_the_manifest's_answer_lacks,_fails_the_comparison,_naming_its_version_and_route
control:_this_build's_gzipped_answer_with_no_Content-Encoding_fails_the_comparison,_naming_the_header,_its_version_and_route
control:_one_byte_of_a_stored_delta_changed_fails_the_comparison,_naming_its_version_and_route"
  [TestEachBuildReadsEveryVersionTheOtherWrites]=""
  [TestTheReadingBuildReadsEveryDeltaRowThisBuildWrites]="control:_with_its_own_text_function,_the_reading_build's_read_of_a_run's_member_fails,_naming_malformed_delta_metadata"
  [TestTheReadingBuildReadsEveryDeltaRowOfUploadsAlone]=""
  [TestTheReadingBuildReadsEveryDeltaRowOfInterleavedSaves]=""
  [TestARollbackBuildReadsEveryDeltaRowThisBuildWrote]=""
  [TestARollbackBuildReadsEveryDeltaRowOfUploadsAlone]=""
  [TestARollbackBuildReadsEveryDeltaRowOfInterleavedSaves]=""
)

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
  for name in "${names[@]}"; do
    [[ ${subtests[$name]+listed} ]] ||
      fail "$name is not a test this script holds the list of subtests of: add it, with each control subtest go test -v names, to subtests"
  done
  ;;
esac
dsn=${LEGION_TEST_PG_DSN:?the test server is LEGION_TEST_PG_DSN, which legion-remote-test sets}
build_cache=${DISPATCH_BUILD_CACHE-}
allowed=(HOME USER LOGNAME LANG LC_ALL PATH TMPDIR GOPATH GOCACHE GOMODCACHE GOPROXY GOTOOLCHAIN
  XDG_CACHE_HOME BUN_INSTALL_CACHE_DIR BUN_RUNTIME_TRANSPILER_CACHE_PATH)

clean() {
  local name kept=(GOENV=off GIT_CONFIG_NOSYSTEM=1 GIT_CONFIG_GLOBAL=/dev/null GIT_ATTR_NOSYSTEM=1
    GIT_CONFIG_COUNT=1 GIT_CONFIG_KEY_0=core.attributesFile GIT_CONFIG_VALUE_0=/dev/null)
  for name in "${allowed[@]}"; do
    [[ -z "${!name+set}" ]] || kept+=("$name=${!name}")
  done
  env -i "${kept[@]}" "$@"
}

root=$(clean git -C "$(dirname "${BASH_SOURCE[0]}")" rev-parse --show-toplevel)

command -v bun > /dev/null || fail "no bun on PATH: the tests run each build's dispatch command with it"

major() {
  local printed
  printed=$("$1" --version 2> /dev/null) || return 0
  if [[ "$printed" =~ \(PostgreSQL\)\ ([0-9]+) ]]; then
    printf '%s\n' "${BASH_REMATCH[1]}"
  fi
}

tried=()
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
  (cd "$root" && clean bazel build @postgresql//:psql) >&2 || fail "bazel build @postgresql//:psql failed"
  execution_root=$(cd "$root" && clean bazel info execution_root)
  psql_file=$(cd "$root" && clean bazel cquery --output=files @postgresql//:psql)
  bin=$(dirname "$execution_root/$psql_file")
  [[ -x "$bin/pg_dump" && -x "$bin/pg_restore" ]] || fail "the tree of @postgresql//:psql holds no pg_dump and pg_restore in $bin"
  PATH="$bin:$PATH"
  export PATH
  pair_fits "the tree of @postgresql//:psql ($bin)" ||
    fail "no pg_dump and pg_restore of the test server's major version or later: $(printf '%s; ' "${tried[@]}")"
fi
[[ -z "$tools_only" ]] || exit 0

(cd "$root" && clean bun install --frozen-lockfile)

work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT
build=$work/dispatch-previous
prepare_env=(TWO_BUILDS_PREVIOUS="$commit")
[[ -z "$build_cache" ]] || prepare_env+=(DISPATCH_BUILD_CACHE="$build_cache")
clean "${prepare_env[@]}" "$root/packages/envoy/scripts/dispatch-build-prepare.sh" prepare previous "$build"

log=$(mktemp "${TMPDIR:-/tmp}/version-pass-beside.XXXXXX")
note "go test's whole output goes to $log"
status=0
(cd "$root/packages/envoy" &&
  clean DISPATCH_TEST_DATABASE_URL="$dsn" DISPATCH_PREVIOUS_BUILD="$build" \
    go test -tags twobuild -v -count=1 -timeout 1800s -run "$pattern" ./cmd/dispatch) 2>&1 |
  tee "$log" || status=$?

failed=()
((status == 0)) || failed+=("go test exited $status")
for name in "${names[@]}"; do
  grep -q -- "^--- PASS: $name " "$log" || failed+=("no --- PASS line of $name")
  while IFS= read -r subtest; do
    [[ -z "$subtest" ]] || grep -q -F -- "    --- PASS: $name/$subtest (" "$log" || failed+=("no --- PASS line of $name/$subtest")
  done <<<"${subtests[$name]}"
  while IFS= read -r ran; do
    grep -q -x -F -- "${ran#"$name/"}" <<<"${subtests[$name]}" || failed+=("$ran ran, and is not on this script's list of $name's subtests")
  done < <(grep -o -E "^=== RUN +$name/(restore_)?control[^ ]*" "$log" | sed -E 's/^=== RUN +//' | sort -u)
done
if grep -q -- '--- SKIP' "$log"; then
  failed+=("a --- SKIP line: $(grep -m 1 -- '--- SKIP' "$log")")
fi
((${#failed[@]} == 0)) || fail "$(printf '%s; ' "${failed[@]}")the whole output is in $log"
note "each of ${names[*]} passed beside the build of $commit; the whole output is in $log"
