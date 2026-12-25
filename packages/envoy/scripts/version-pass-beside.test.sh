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
script=$repo/packages/envoy/scripts/version-pass-beside.sh
mkdir -p "$repo/packages/envoy/scripts" "$work/bin" "$work/home"
cp "$script_dir/version-pass-beside.sh" "$script"
chmod +x "$script"
GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1 git init -q "$repo"

cat >"$work/seen" <<STUB
effective() {
  local file=\${GOENV:-\${XDG_CONFIG_HOME:-\$HOME/.config}/go/env}
  if [[ -n \${!1-} ]]; then
    printf '%s' "\${!1}"
  elif [[ \$file != off && -f \$file ]]; then
    sed -n "s/^\$1=//p" "\$file"
  fi
}
seen() {
  printf '%s GOFLAGS=%s GOEXPERIMENT=%s GOWORK=%s DISPATCH_FOO=%s ENVOY_TEST_FOO=%s TEST_BAR=%s DISPATCH_BUILD_CACHE=%s\n' \
    "\$1" "\$(effective GOFLAGS)" "\$(effective GOEXPERIMENT)" "\$(effective GOWORK)" \
    "\${DISPATCH_FOO-unset}" "\${ENVOY_TEST_FOO-unset}" "\${TEST_BAR-unset}" "\${DISPATCH_BUILD_CACHE-unset}" >>"$work/calls"
}
STUB
cat >"$repo/packages/envoy/scripts/dispatch-build-prepare.sh" <<STUB
#!/usr/bin/env bash
source "$work/seen"
seen prepare
printf 'prepare-git autocrlf=%s eol=%s\n' "\$(git -C "$repo" config --get core.autocrlf || echo none)" \
  "\$(git -C "$repo" check-attr eol -- a.go | sed 's/.*: //')" >>"$work/calls"
mkdir -p "\$3"
STUB
cat >"$work/bin/go" <<STUB
#!/usr/bin/env bash
source "$work/seen"
case \$1 in
env)
  case \$2 in
  GOFLAGS) effective GOFLAGS; echo ;;
  GOENV) printf '%s\n' "\${GOENV:-\${XDG_CONFIG_HOME:-\$HOME/.config}/go/env}" ;;
  esac
  ;;
test)
  seen go-test
  cat "$work/go-output"
  ;;
esac
STUB
printf '#!/usr/bin/env bash\necho 180001\n' >"$work/bin/psql"
printf '#!/usr/bin/env bash\necho "pg_dump (PostgreSQL) 18.1"\n' >"$work/bin/pg_dump"
printf '#!/usr/bin/env bash\necho "pg_restore (PostgreSQL) 18.1"\n' >"$work/bin/pg_restore"
printf '#!/usr/bin/env bash\nexit 0\n' >"$work/bin/bun"
chmod +x "$repo/packages/envoy/scripts/dispatch-build-prepare.sh" "$work/bin/"*

reading=TestTheReadingBuildReadsEveryDeltaRowThisBuildWrites
control="$reading/control:_with_its_own_text_function,_the_reading_build's_read_of_a_run's_member_fails,_naming_malformed_delta_metadata"
reading_passed="=== RUN   $reading
=== PAUSE $reading
=== CONT  $reading
=== RUN   $control
=== NAME  $reading
    twobuild_versions_test.go:1869: the test took 38.020s
--- PASS: $reading (38.02s)
    --- PASS: $control (0.41s)
PASS
ok  	github.com/sjawhar/envoy/cmd/dispatch	49.877s"

# run <test> <go test output> [VAR=value...]: runs the script with pattern ^<test>$ in an environment
# of PATH, HOME, TMPDIR and the test server's DSN, and each VAR=value, and sets out, status and calls.
run() {
  local test=$1 output=$2
  shift 2
  printf '%s\n' "$output" >"$work/go-output"
  : >"$work/calls"
  status=0
  out=$(cd "$work" && env -i PATH="$work/bin:$PATH" HOME="$work/home" TMPDIR="$work" \
    LEGION_TEST_PG_DSN=postgres://stub "$@" "$script" previous-commit "^$test\$" 2>&1) || status=$?
  calls=$(cat "$work/calls")
}

echo "the caller's Go, DISPATCH_, ENVOY_TEST_ and TEST_ variables reach neither build nor go test"
printf 'GOFLAGS=-run=^$\n' >"$work/caller.env"
run "$reading" "$reading_passed" GOFLAGS=-toolexec=/bin/false GOWORK="$work/caller.work" GOEXPERIMENT=boringcrypto \
  GOENV="$work/caller.env" DISPATCH_FOO=x ENVOY_TEST_FOO=y TEST_BAR=z DISPATCH_BUILD_CACHE="$work/cache"
check "it passes" "$(is "$status" 0)"
check "the previous build takes none of them, but DISPATCH_BUILD_CACHE" \
  "$(contains "$calls" "^prepare GOFLAGS= GOEXPERIMENT= GOWORK= DISPATCH_FOO=unset ENVOY_TEST_FOO=unset TEST_BAR=unset DISPATCH_BUILD_CACHE=$work/cache$")"
check "go test takes none of them" \
  "$(contains "$calls" "^go-test GOFLAGS= GOEXPERIMENT= GOWORK= DISPATCH_FOO=unset ENVOY_TEST_FOO=unset TEST_BAR=unset DISPATCH_BUILD_CACHE=unset$")"

echo "the caller's git configuration and attributes reach no git the previous build runs"
mkdir -p "$work/home/.config/git"
printf '[core]\n\tautocrlf = true\n' >"$work/home/.gitconfig"
printf '* text eol=crlf\n' >"$work/home/.config/git/attributes"
run "$reading" "$reading_passed"
rm -r "$work/home/.gitconfig" "$work/home/.config"
check "it passes" "$(is "$status" 0)"
check "the previous build's git takes neither core.autocrlf nor the eol attribute" \
  "$(contains "$calls" "^prepare-git autocrlf=none eol=unspecified$")"

echo "a Go environment file under HOME reaches neither build nor go test"
mkdir -p "$work/home/.config/go"
printf 'GOFLAGS=-toolexec=/bin/false\nGOEXPERIMENT=boringcrypto\n' >"$work/home/.config/go/env"
run "$reading" "$reading_passed"
rm -r "$work/home/.config"
check "it passes" "$(is "$status" 0)"
check "the previous build takes neither GOFLAGS nor GOEXPERIMENT from it" "$(contains "$calls" "^prepare GOFLAGS= GOEXPERIMENT= ")"
check "go test takes neither" "$(contains "$calls" "^go-test GOFLAGS= GOEXPERIMENT= ")"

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

echo "the list holds each control twobuild_versions_test.go names, and no other"
listed=$(
  declare -A subtests=()
  eval "$(sed -n '/^declare -A subtests=(/,/^)/p' "$script")"
  printf '%s\n' "${subtests[@]}" | grep -E '^(restore_)?control:' | sort || true
)
named=$(grep -o -E '"(restore )?control: [^"]*"' "$script_dir/../cmd/dispatch/twobuild_versions_test.go" | tr -d '"' | tr ' ' '_' | sort)
check "the source names controls" "$( [[ -n "$named" ]] && echo true || echo false)"
check "the list's controls are the source's, as go test names them" "$(is "$listed" "$named")"

summary "version-pass-beside.sh starts each build and go test with only the variables it allows, and checks every control on its list"
