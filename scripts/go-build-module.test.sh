#!/usr/bin/env bash
# go-build-module.test.sh - Drives scripts/go-build-module.sh against a module proxy of this test's
# own, a file:// directory and nothing else, so no case reaches the network. It holds a module made
# up here, example.com/tool, whole at v1.0.0, and lists a newer v1.1.0 whose go.mod it does not
# hold: as a release on the proxy that the checksum database does not have yet stops the load of
# its go.mod. The checksum database holds no made-up module, so GONOSUMDB names this one alone.
#
# `go install example.com/tool@v1.0.0` loads the newest listed version's go.mod first, to report a
# deprecation, and fails. The script builds v1.0.0 into the path it is given, in a directory it
# makes, and the binary says it is v1.0.0. A Go module cache this test makes holds no .info with the
# zero time afterwards, also after an install that fails because the module argument names a path
# that is no module.
#
# Run from the repository root: bash scripts/go-build-module.test.sh
set -euo pipefail

project_root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
readonly project_root
readonly script="${project_root}/scripts/go-build-module.sh"
temporary_dir="$(mktemp -d "${TMPDIR:-/tmp}/go-build-module-test.XXXXXX")"
readonly temporary_dir
trap 'chmod -R u+w -- "$temporary_dir" 2>/dev/null; rm -rf -- "$temporary_dir"' EXIT

readonly proxy="${temporary_dir}/proxy"
readonly listed="${proxy}/example.com/tool/@v"
readonly source="${temporary_dir}/src/example.com/tool@v1.0.0"
mkdir -p "$listed" "$source"
printf 'module example.com/tool\n\ngo 1.21\n' >"${source}/go.mod"
printf 'package main\n\nimport "fmt"\n\nfunc main() { fmt.Println("tool v1.0.0") }\n' >"${source}/main.go"
cp "${source}/go.mod" "${listed}/v1.0.0.mod"
printf '{"Version":"v1.0.0","Time":"2026-01-01T00:00:00Z"}\n' >"${listed}/v1.0.0.info"
printf '{"Version":"v1.1.0","Time":"2026-02-01T00:00:00Z"}\n' >"${listed}/v1.1.0.info"
printf 'v1.0.0\nv1.1.0\n' >"${listed}/list"
(cd "${temporary_dir}/src" && python3 -c '
import os, sys, zipfile
with zipfile.ZipFile(sys.argv[1], "w") as module:
    for root, _, files in os.walk("example.com/tool@v1.0.0"):
        for name in files:
            module.write(os.path.join(root, name))
' "${listed}/v1.0.0.zip")

# Each case runs with the proxy above alone, a module cache of its own, and the toolchain on PATH.
export GOPROXY="file://${proxy}" GONOSUMDB=example.com/tool GOFLAGS=-modcacherw GOTOOLCHAIN=local GOWORK=off
failed=0
fail() {
	printf 'FAIL: %s\n' "$*" >&2
	failed=1
}

# The install the script replaces fails on the newest listed version's go.mod.
if GOMODCACHE="${temporary_dir}/cache-install" GOBIN="${temporary_dir}/bin" \
	go install example.com/tool@v1.0.0 >"${temporary_dir}/install.log" 2>&1; then
	fail "go install example.com/tool@v1.0.0 built with v1.1.0's go.mod missing: the proxy does not stand for an unloadable release"
elif ! grep -q 'loading deprecation for example.com/tool' "${temporary_dir}/install.log"; then
	fail "go install failed for another reason than the deprecation load: $(cat "${temporary_dir}/install.log")"
fi

# The script builds the version it is given, with that proxy, into a directory it makes.
readonly cache="${temporary_dir}/cache-script" tool="${temporary_dir}/new/bin/tool"
if ! GOMODCACHE="$cache" sh "$script" example.com/tool v1.0.0 example.com/tool "$tool" \
	>"${temporary_dir}/script.log" 2>&1; then
	fail "go-build-module.sh failed: $(cat "${temporary_dir}/script.log")"
elif [ "$("$tool")" != "tool v1.0.0" ]; then
	fail "the built tool says $("$tool"), want tool v1.0.0"
fi
readonly info="${cache}/cache/download/example.com/tool/@v/v1.0.0.info"
if [ -e "$info" ] && grep -q '"Time":"0001-01-01T00:00:00Z"' "$info"; then
	fail "the module cache keeps the script's own .info, with the zero time: $(cat "$info")"
fi

# A module argument that names no module, here a path under example.com/tool, fails the install,
# and the .info the script listed for that path is not left in the module cache, where a later go
# command would take that path for a module.
readonly wrong="${temporary_dir}/cache-wrong"
if GOMODCACHE="$wrong" sh "$script" example.com/tool/sub v1.0.0 example.com/tool/sub "${temporary_dir}/sub" \
	>"${temporary_dir}/wrong.log" 2>&1; then
	fail "go-build-module.sh built example.com/tool/sub, which no module provides"
fi
readonly wrong_info="${wrong}/cache/download/example.com/tool/sub/@v/v1.0.0.info"
if [ -e "$wrong_info" ] && grep -q '"Time":"0001-01-01T00:00:00Z"' "$wrong_info"; then
	fail "a failed install left the script's own .info for example.com/tool/sub in the module cache: $(cat "$wrong_info")"
fi
if [ "$failed" -ne 0 ]; then
	exit 1
fi
echo "PASS: go-build-module.test.sh"
