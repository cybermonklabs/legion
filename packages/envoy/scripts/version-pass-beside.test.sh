#!/usr/bin/env bash
set -euo pipefail
shopt -s inherit_errexit

while read -r name; do
  unset "$name"
done < <(compgen -e GIT_)

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)

# shellcheck source=bazel/sh/test-lib.sh
source "$script_dir/../../../bazel/sh/test-lib.sh"

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

repo=$work/repo
mkdir -p "$repo/packages/envoy/scripts" "$work/bin"
cp "$script_dir/version-pass-beside.sh" "$repo/packages/envoy/scripts/"
chmod +x "$repo/packages/envoy/scripts/version-pass-beside.sh"
cat >"$repo/packages/envoy/scripts/dispatch-build-prepare.sh" <<'STUB'
#!/usr/bin/env bash
printf 'prepare GOFLAGS=%s DISPATCH_FOO=%s DISPATCH_BUILD_CACHE=%s\n' \
  "${GOFLAGS-unset}" "${DISPATCH_FOO-unset}" "${DISPATCH_BUILD_CACHE-unset}" >>"$CALLS"
mkdir -p "$3"
STUB
chmod +x "$repo/packages/envoy/scripts/dispatch-build-prepare.sh"
GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1 git init -q "$repo"

cat >"$work/bin/go" <<'STUB'
#!/usr/bin/env bash
case $1 in
env)
  if [[ $2 == GOFLAGS && $PWD == */packages/envoy ]]; then
    printf '%s\n' "${STUB_ENVOY_ENV_GOFLAGS-}"
  elif [[ $2 == GOENV ]]; then
    printf '%s/go.env\n' "$PWD"
  fi
  ;;
test)
  printf 'go-test GOFLAGS=%s DISPATCH_FOO=%s DISPATCH_BUILD_CACHE=%s\n' \
    "${GOFLAGS-unset}" "${DISPATCH_FOO-unset}" "${DISPATCH_BUILD_CACHE-unset}" >>"$CALLS"
  cat "$STUB_GO_OUTPUT"
  ;;
esac
STUB
printf '#!/usr/bin/env bash\necho 180001\n' >"$work/bin/psql"
printf '#!/usr/bin/env bash\necho "pg_dump (PostgreSQL) 18.1"\n' >"$work/bin/pg_dump"
printf '#!/usr/bin/env bash\necho "pg_restore (PostgreSQL) 18.1"\n' >"$work/bin/pg_restore"
printf '#!/usr/bin/env bash\nexit 0\n' >"$work/bin/bun"
chmod +x "$work/bin/"*

rollback=TestARollbackBuildReadsEveryDeltaRowThisBuildWrote
rollback_passed="=== RUN   $rollback
=== PAUSE $rollback
=== CONT  $rollback
--- PASS: $rollback (41.20s)
PASS
ok  	github.com/sjawhar/envoy/cmd/dispatch	52.310s"

reading=TestTheReadingBuildReadsEveryDeltaRowThisBuildWrites
control="$reading/control:_with_its_own_text_function,_the_reading_build's_read_of_a_run's_member_fails,_naming_malformed_delta_metadata"

# run <test> <go test output> [VAR=value...]: runs the script with pattern ^<test>$ in a caller's
# environment that also holds each VAR=value, and sets out, status and calls.
run() {
  local test=$1 output=$2
  shift 2
  printf '%s\n' "$output" >"$work/go-output"
  : >"$work/calls"
  status=0
  out=$(cd "$work" && env PATH="$work/bin:$PATH" LEGION_TEST_PG_DSN=postgres://stub CALLS="$work/calls" \
    STUB_GO_OUTPUT="$work/go-output" TMPDIR="$work" "$@" \
    "$repo/packages/envoy/scripts/version-pass-beside.sh" previous-commit "^$test\$" 2>&1) || status=$?
  calls=$(cat "$work/calls")
}

echo "the caller's GOFLAGS and DISPATCH_ variables reach neither build nor go test"
run "$rollback" "$rollback_passed" GOFLAGS=-toolexec=/bin/false DISPATCH_FOO=x DISPATCH_BUILD_CACHE="$work/cache" TEST_BAR=y
check "it passes" "$(is "$status" 0)"
check "the previous build gets no GOFLAGS and no other DISPATCH_ variable, and keeps DISPATCH_BUILD_CACHE" \
  "$(contains "$calls" "prepare GOFLAGS=unset DISPATCH_FOO=unset DISPATCH_BUILD_CACHE=$work/cache")"
check "go test gets none of them" "$(contains "$calls" "go-test GOFLAGS=unset DISPATCH_FOO=unset DISPATCH_BUILD_CACHE=unset")"

echo "a GOFLAGS that go reads in packages/envoy stops it before any build"
run "$rollback" "$rollback_passed" STUB_ENVOY_ENV_GOFLAGS=-skip=restore
check "it fails" "$(is "$status" 1)"
check "it names the setting" "$(contains "$out" "sets GOFLAGS=-skip=restore")"
check "it builds nothing" "$(is "$calls" "")"

echo "a test the script holds no list of subtests of is refused before any build"
run TestX "=== RUN   TestX
--- PASS: TestX (1.00s)
PASS
ok  	github.com/sjawhar/envoy/cmd/dispatch	1.020s"
check "it fails" "$(is "$status" 1)"
check "it names the test" "$(contains "$out" "TestX is not a test this script holds the list of subtests of")"
check "it builds nothing" "$(is "$calls" "")"

echo "a control on the list that did not run fails, though its test passed"
run "$reading" "=== RUN   $reading
=== PAUSE $reading
=== CONT  $reading
--- PASS: $reading (37.61s)
PASS
ok  	github.com/sjawhar/envoy/cmd/dispatch	48.904s"
check "it fails" "$(is "$status" 1)"
check "it names the control" "$(contains "$out" "no --- PASS line of $control")"

echo "with each control on the list passed, it passes"
run "$reading" "=== RUN   $reading
=== PAUSE $reading
=== CONT  $reading
=== RUN   $control
=== NAME  $reading
    twobuild_versions_test.go:1869: the test took 38.020s
--- PASS: $reading (38.02s)
    --- PASS: $control (0.41s)
PASS
ok  	github.com/sjawhar/envoy/cmd/dispatch	49.877s"
check "it passes" "$(is "$status" 0)"

echo "a control that ran and is not on the list fails"
run "$reading" "=== RUN   $reading
=== PAUSE $reading
=== CONT  $reading
=== RUN   $control
=== RUN   $reading/control:_a_new_control
=== NAME  $reading
--- PASS: $reading (38.02s)
    --- PASS: $control (0.41s)
    --- PASS: $reading/control:_a_new_control (0.02s)
PASS
ok  	github.com/sjawhar/envoy/cmd/dispatch	49.877s"
check "it fails" "$(is "$status" 1)"
check "it names the control" "$(contains "$out" "$reading/control:_a_new_control ran, and is not on this script's list")"

summary "version-pass-beside.sh keeps the caller's environment out of both builds and checks every control on its list"
