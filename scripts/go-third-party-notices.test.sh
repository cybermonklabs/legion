#!/usr/bin/env bash
# Exercises the real locked go-licenses module and Go's checksum verification, not a stand-in Go
# or a replay of successful output. Only --download acquires modules; every --build uses its file
# proxy with a cold module cache. Run in CI after setup-go, from any directory.
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/../.github/scripts/test-lib.sh"

work=$(mktemp -d)
trap 'chmod -R u+w "$work"; rm -rf -- "$work"' EXIT
export TMPDIR="$work" GOCACHE="$work/build-cache" GOENV=off GOWORK=off GOTOOLCHAIN=local
export GOFLAGS='' GOPROXY=off GOSUMDB=off GOPRIVATE='' GONOPROXY=none GONOSUMDB=none GOVCS='*:off'
unset GOOS GOARCH CGO_ENABLED GOROOT GOEXPERIMENT

fixture="$work/fixture"
mkdir -p "$fixture/go-licenses" "$work/app"
cp "$script_dir/go-third-party-notices.sh" "$fixture/"
helper="$fixture/go-third-party-notices.sh"
cache="$work/cache"

run_helper() {
  status=0
  output=$(XDG_CACHE_HOME="$cache" sh "$helper" "$@" 2>&1) || status=$?
  if [ -n "$output" ]; then printf '%s\n' "$output"; fi
}

assert_locked() {
  check 'go.mod is unchanged' "$(cmp -s "$fixture/go-licenses/go.mod" "${1:-$script_dir/go-licenses/go.mod}" && echo true || echo false)"
  check 'go.sum is unchanged' "$(cmp -s "$fixture/go-licenses/go.sum" "$script_dir/go-licenses/go.sum" && echo true || echo false)"
}

echo 'case: a missing module is refused before any tool is installed'
run_helper --install
check 'exits 1' "$(is "$status" 1)"
check 'names the missing go.mod' "$(contains "$output" 'missing tool module file .*/go-licenses/go.mod')"
check 'creates no tool cache' "$([ ! -e "$cache" ] && echo true || echo false)"

cp "$script_dir/go-licenses/go.mod" "$fixture/go-licenses/"
run_helper --download
check 'a missing go.sum exits 1' "$(is "$status" 1)"
check 'names the missing go.sum' "$(contains "$output" 'missing tool module file .*/go-licenses/go.sum')"
cp "$script_dir/go-licenses/go.sum" "$fixture/go-licenses/"

# This program has no third-party imports on plan9. On the Linux CI host it imports an absent
# module, so success in notices mode also proves the host tool build did not change the package
# loader's target platform. All license text comes from the real Go toolchain and go-licenses.
printf 'module example.com/notices-test\n\n' > "$work/app/go.mod"
awk '$1 == "go" { print; exit }' "$script_dir/go-licenses/go.mod" >> "$work/app/go.mod"
cat > "$work/app/main.go" <<'GO'
package main

func main() {}
GO
cat > "$work/app/host_only_linux.go" <<'GO'
package main

import _ "example.invalid/host-only"
GO

run_notices() {
  status=0
  output=$(cd "$work/app" && XDG_CACHE_HOME="$cache" GOOS=plan9 GOARCH=386 CGO_ENABLED=0 \
    sh "$helper" "$work/NOTICES" . 2>&1) || status=$?
  if [ -n "$output" ]; then printf '%s\n' "$output"; fi
}

# The worker image's go-licenses stage points the download at proxy-replay with GO_LICENSES_PROXY.
# Set to off, it must reach no proxy: the download fails, naming GOPROXY=off. The case after this
# one downloads with GOPROXY=off in the environment, which the download must not read.
echo 'case: --download reads the module proxy GO_LICENSES_PROXY names'
status=0
output=$(XDG_CACHE_HOME="$work/proxy-cache" GO_LICENSES_PROXY=off sh "$helper" --download 2>&1) || status=$?
if [ -n "$output" ]; then printf '%s\n' "$output"; fi
check 'exits non-zero' "$([ "$status" -ne 0 ] && echo true || echo false)"
check 'names GOPROXY=off' "$(contains "$output" 'GOPROXY=off')"
assert_locked

echo 'case: --download acquires the complete locked graph without building a tool'
run_helper --download
check 'exits 0' "$(is "$status" 0)"
if [ "$status" -ne 0 ]; then summary 'go-third-party-notices.sh acquisition'; fi
tool_dirs=("$cache"/legion/go-licenses-*)
check 'creates one graph-specific tool directory' "$(is "${#tool_dirs[@]}" 1)"
tool_dir=${tool_dirs[0]}
check 'has a downloaded module proxy' "$([ -d "$tool_dir/mod/cache/download" ] && echo true || echo false)"
check 'has no executable yet' "$([ ! -e "$tool_dir/go-licenses" ] && echo true || echo false)"
assert_locked

# These ambient values would bypass a proxy or request another toolchain if --build inherited
# them. No source server or checksum database is available to a successful offline build.
cat > "$work/goenv" <<'ENV'
GOPROXY=direct
GONOPROXY=*
GOSUMDB=off
GOFLAGS=-not-a-go-flag
GOTOOLCHAIN=go0.0.1+auto
ENV

echo 'case: --build verifies the file proxy and builds for the host despite a target environment'
GOENV="$work/goenv" GOFLAGS=-not-a-go-flag GOPROXY=direct GOPRIVATE='*' GONOPROXY='*' \
  GONOSUMDB='*' GOTOOLCHAIN=go0.0.1+auto GOOS=plan9 GOARCH=386 CGO_ENABLED=1 \
  run_helper --build
check 'exits 0' "$(is "$status" 0)"
if [ "$status" -ne 0 ]; then summary 'go-third-party-notices.sh offline build'; fi
info=$(go version -m "$tool_dir/go-licenses")
host_os=$(go env GOHOSTOS)
host_arch=$(go env GOHOSTARCH)
check 'records the actual host GOOS' "$(contains "$info" "GOOS=$host_os$")"
check 'records the actual host GOARCH' "$(contains "$info" "GOARCH=$host_arch$")"
check 'builds without cgo' "$(contains "$info" 'CGO_ENABLED=0$')"
check 'builds the real pinned tool' "$(contains "$info" 'github.com/google/go-licenses/v2.*v2.0.1')"
assert_locked

pristine_cache=$cache
pristine_tool_dir=$tool_dir
copy_download() {
  cache="$work/$1"
  tool_dir="$cache/legion/${pristine_tool_dir##*/}"
  mkdir -p "$tool_dir/mod/cache"
  cp -R "$pristine_tool_dir/mod/cache/download" "$tool_dir/mod/cache/"
  cp "$pristine_tool_dir/go-licenses" "$tool_dir/"
  chmod -R u+w "$tool_dir/mod"
}

echo 'case: changed zip contents fail an offline rebuild against the unchanged go.sum'
copy_download corrupt-zip
# Rewrite a real archived source file, keeping the zip valid. Appending bytes to the zip itself
# would not change Go's directory-content checksum and would test nothing.
python3 - "$tool_dir/mod/cache/download/github.com/google/go-licenses/v2/@v/v2.0.1.zip" <<'PY'
from pathlib import Path
import sys
import zipfile

path = Path(sys.argv[1])
with zipfile.ZipFile(path) as archive:
    files = [(entry, archive.read(entry)) for entry in archive.infolist()]
changed = False
with zipfile.ZipFile(path, "w") as archive:
    for entry, content in files:
        if not changed and entry.filename.endswith(".go"):
            content += b"\n// Changed after the verified download.\n"
            changed = True
        archive.writestr(entry, content)
if not changed:
    raise SystemExit("downloaded go-licenses zip has no Go source to change")
PY
run_helper --build
check 'exits nonzero even with an existing executable' "$([ "$status" -ne 0 ] && echo true || echo false)"
check 'reports a checksum mismatch' "$(contains "$output" 'checksum mismatch')"
assert_locked

echo 'case: runner notices reuse their matching executable and retain the target GOOS/GOARCH'
# The corrupted download above cannot build, so successful notices must use the existing real
# executable. The Linux-only missing import must remain excluded from this plan9 package load.
run_notices
check 'exits 0 with an unusable download cache' "$(is "$status" 0)"
check 'writes the Go runtime license' "$(contains "$(cat "$work/NOTICES" 2>/dev/null || true)" 'Go standard library and runtime go')"
assert_locked

echo 'case: changed go.mod bytes fail an offline rebuild against the unchanged go.sum'
copy_download corrupt-mod
printf '\n// Changed after the verified download.\n' >> "$tool_dir/mod/cache/download/github.com/google/go-licenses/v2/@v/v2.0.1.mod"
run_helper --build
check 'exits nonzero' "$([ "$status" -ne 0 ] && echo true || echo false)"
check 'reports a checksum mismatch' "$(contains "$output" 'checksum mismatch')"
assert_locked

echo 'case: --install acquires a missing zip and builds the executable'
copy_download install
rm -f -- "$tool_dir/mod/cache/download/github.com/google/go-licenses/v2/@v/v2.0.1.zip" "$tool_dir/go-licenses"
run_helper --install
check 'exits 0' "$(is "$status" 0)"
check 'restores the downloaded zip' "$([ -f "$tool_dir/mod/cache/download/github.com/google/go-licenses/v2/@v/v2.0.1.zip" ] && echo true || echo false)"
check 'writes the executable' "$([ -x "$tool_dir/go-licenses" ] && echo true || echo false)"
assert_locked

echo 'case: another go.mod cannot reuse the already built executable with unchanged go.sum'
cache=$pristine_cache
# Excluding the real pinned version changes module selection, not its existing checksum rows.
# Notices must reject this graph instead of using the executable built before the exclusion.
printf '\nexclude github.com/google/go-licenses/v2 v2.0.1\n' >> "$fixture/go-licenses/go.mod"
cp "$fixture/go-licenses/go.mod" "$work/excluded.mod"
rm -f -- "$work/NOTICES"
run_notices
check 'exits nonzero instead of using the old executable' "$([ "$status" -ne 0 ] && echo true || echo false)"
check 'writes no notices' "$([ ! -e "$work/NOTICES" ] && echo true || echo false)"
assert_locked "$work/excluded.mod"
check 'leaves the original graph executable available' "$([ -x "$pristine_tool_dir/go-licenses" ] && echo true || echo false)"
cp "$script_dir/go-licenses/go.mod" "$fixture/go-licenses/"

echo 'case: another go.sum cannot reuse the already built executable'
cache=$pristine_cache
# Remove genuine checksum rows, rather than invent a checksum. Download must reject this
# incomplete lock instead of notices silently accepting the executable under the old graph key.
awk '$1 != "github.com/google/go-licenses/v2"' "$script_dir/go-licenses/go.sum" > "$fixture/go-licenses/go.sum"
cp "$fixture/go-licenses/go.sum" "$work/incomplete.sum"
rm -f -- "$work/NOTICES"
run_notices
check 'exits nonzero instead of using the old executable' "$([ "$status" -ne 0 ] && echo true || echo false)"
check 'writes no notices' "$([ ! -e "$work/NOTICES" ] && echo true || echo false)"
check 'leaves the incomplete lock unchanged' "$(cmp -s "$fixture/go-licenses/go.sum" "$work/incomplete.sum" && echo true || echo false)"
check 'leaves the original graph executable available' "$([ -x "$pristine_tool_dir/go-licenses" ] && echo true || echo false)"
cp "$script_dir/go-licenses/go.sum" "$fixture/go-licenses/"

summary 'go-third-party-notices.sh locked acquisition, offline verification, host builds and runner reuse'
