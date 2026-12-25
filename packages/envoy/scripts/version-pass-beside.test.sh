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

passed="=== RUN   TestX
--- PASS: TestX (1.00s)
PASS"

# run <go test output> [VAR=value...]: runs the script with pattern ^TestX$ in a caller's environment
# that also holds each VAR=value, and sets out, status and calls.
run() {
  local output=$1
  shift
  printf '%s\n' "$output" >"$work/go-output"
  : >"$work/calls"
  status=0
  out=$(cd "$work" && env PATH="$work/bin:$PATH" LEGION_TEST_PG_DSN=postgres://stub CALLS="$work/calls" \
    STUB_GO_OUTPUT="$work/go-output" TMPDIR="$work" "$@" \
    "$repo/packages/envoy/scripts/version-pass-beside.sh" previous-commit '^TestX$' 2>&1) || status=$?
  calls=$(cat "$work/calls")
}

echo "the caller's GOFLAGS and DISPATCH_ variables reach neither build nor go test"
run "$passed" GOFLAGS=-toolexec=/bin/false DISPATCH_FOO=x DISPATCH_BUILD_CACHE="$work/cache" TEST_BAR=y
check "it passes" "$(is "$status" 0)"
check "the previous build gets no GOFLAGS and no other DISPATCH_ variable, and keeps DISPATCH_BUILD_CACHE" \
  "$(contains "$calls" "prepare GOFLAGS=unset DISPATCH_FOO=unset DISPATCH_BUILD_CACHE=$work/cache")"
check "go test gets none of them" "$(contains "$calls" "go-test GOFLAGS=unset DISPATCH_FOO=unset DISPATCH_BUILD_CACHE=unset")"

echo "a GOFLAGS that go reads in packages/envoy stops it before any build"
run "$passed" STUB_ENVOY_ENV_GOFLAGS=-skip=restore
check "it fails" "$(is "$status" 1)"
check "it names the setting" "$(contains "$out" "sets GOFLAGS=-skip=restore")"
check "it builds nothing" "$(is "$calls" "")"

echo "a control subtest that ran needs its own PASS line"
run "=== RUN   TestX
=== RUN   TestX/control:_a_changed_byte_fails
--- PASS: TestX (1.00s)
PASS"
check "it fails" "$(is "$status" 1)"
check "it names the control" "$(contains "$out" "no --- PASS line of TestX/control:_a_changed_byte_fails")"

run "=== RUN   TestX
=== RUN   TestX/control:_a_changed_byte_fails
    --- PASS: TestX/control:_a_changed_byte_fails (0.10s)
--- PASS: TestX (1.00s)
PASS"
check "with that line it passes" "$(is "$status" 0)"

summary "version-pass-beside.sh keeps the caller's environment out of both builds and checks every control"
