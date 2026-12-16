#!/bin/sh
# Writes <out>: the license notices of every third-party Go module the named packages compile in,
# and of the Go standard library and runtime every Go program links. Run it from the directory the
# packages are built from, with the GOOS, GOARCH and CGO_ENABLED the build uses, since they decide
# which files, and so which modules, a program compiles in:
#
#   scripts/go-third-party-notices.sh <out> <package>...
#   scripts/go-third-party-notices.sh --download  # acquire the locked tool graph
#   scripts/go-third-party-notices.sh --build     # build the host tool from that download, offline
#   scripts/go-third-party-notices.sh --install   # download and build, for an early image layer
#
# The modules are read with go-licenses (locked in go-licenses/go.mod and go.sum), which takes as a module's
# license file the nearest one whose license it can identify. It fails, writing nothing, when a
# module has none, or when go-licenses classes its license as forbidden or of an unknown type. The
# repository's own modules (every module `go list -m` names from here) are left out: they are this
# repository's code. The script adds separate notices for the ste-lint rules and the NATS Helm
# chart when the named packages include them.
#
# The download reads proxy.golang.org, or the module proxy GO_LICENSES_PROXY names when it is set:
# the worker image's go-licenses stage sets it to proxy-replay's loopback address, which serves only
# the answers recorded in go-licenses/proxy.lock.json. Only this variable moves the download; an
# ambient GOPROXY does not.
#
# POSIX sh, so it runs in the golang:*-alpine build stages as well as on a runner.
set -eu

GO_LICENSES_VERSION=v2.0.1

if [ "${1-}" != --install ] && [ "${1-}" != --download ] &&
   [ "${1-}" != --build ] && [ "$#" -lt 2 ]; then
  echo "usage: scripts/go-third-party-notices.sh <out> <package>... | --download | --build | --install" >&2
  exit 2
fi

tool_module="$(cd "$(dirname "$0")" && pwd)/go-licenses"
for file in go.mod go.sum; do
  if [ ! -f "$tool_module/$file" ]; then
    echo "go-third-party-notices: missing tool module file $tool_module/$file" >&2
    exit 1
  fi
done

# The toolchain's own go, never a wrapper on PATH: a version manager's shim can rewrite GOBIN. It
# runs with its own GOROOT: a GOROOT the environment exports (a version manager's, for an older Go
# that switched to this toolchain because go.mod asks for a newer one) would have it compile with
# that older release's tools, which refuse ("compile: version ... does not match go tool version").
goroot="$(GOENV=off GOWORK=off GOTOOLCHAIN=local GOFLAGS='' go env GOROOT)"
export GOROOT="$goroot"
go_cmd="$goroot/bin/go"
# The toolchain's version and its host, from one `go env`: the script runs once per release archive
# (18 times in lint's notices step), and each go process it starts is time on every one of them.
# The assignment, not the read, runs go, so `set -e` stops the script when it fails; a `go env` that
# printed fewer than three lines is refused with a message naming the three values it reads.
go_env="$(GOENV=off GOWORK=off GOTOOLCHAIN=local GOFLAGS='' "$go_cmd" env GOVERSION GOHOSTOS GOHOSTARCH)"
{ read -r go_version; read -r go_hostos; read -r go_hostarch; } <<EOF || {
$go_env
EOF
  echo "go-third-party-notices: go env printed fewer than three lines (GOVERSION, GOHOSTOS, GOHOSTARCH)" >&2
  exit 1
}

# The restored executable belongs to this exact tool graph, toolchain and host, never the
# packages' target platform. Keep the runner's reuse across release targets, while an explicit
# --build always verifies the download again and rebuilds.
# go.mod can change module selection without changing any go.sum rows.
sum_hash="$(sha256sum <"$tool_module/go.sum")"
sum_hash="${sum_hash%% *}"
sum_key="$(printf '%.12s' "$sum_hash")"
mod_hash="$(sha256sum <"$tool_module/go.mod")"
mod_hash="${mod_hash%% *}"
mod_key="$(printf '%.12s' "$mod_hash")"
tool_dir="${XDG_CACHE_HOME:-$HOME/.cache}/legion/go-licenses-$GO_LICENSES_VERSION-$go_version-$go_hostos-$go_hostarch-$sum_key-$mod_key"
mkdir -p "$tool_dir"
tool_dir="$(cd "$tool_dir" && pwd)"
tool="$tool_dir/go-licenses"

scratch="$(mktemp -d)"
trap 'chmod -R u+w "$scratch"; rm -rf "$scratch"' EXIT

# Even go mod download can add missing checksums despite -mod=readonly. Work on a copy, and
# refuse any graph change, so no tool operation writes the checkout's module files.
prepare_tool_module() {
  mkdir -p "$scratch/module"
  cp "$tool_module/go.mod" "$tool_module/go.sum" "$scratch/module/"
}

tool_go() (
  cd "$scratch/module"
  # Neither go env -w, workspace settings, private-module rules nor a proxy fallback may
  # bypass the selected proxy or switch toolchains. These settings end with this subshell:
  # notices below still load packages for the caller's GOOS, GOARCH and CGO_ENABLED.
  export GOENV=off GOWORK=off GOFLAGS=-mod=readonly GOTOOLCHAIN=local
  export GOOS="$go_hostos" GOARCH="$go_hostarch" CGO_ENABLED=0 GOBIN=''
  export GOPRIVATE='' GONOPROXY=none GONOSUMDB=none GOINSECURE='' GOVCS='*:off' GOAUTH=off
  export GOTMPDIR="$scratch"
  unset GOEXPERIMENT GOAMD64 GOARM GOARM64 GO386 GOMIPS GOMIPS64 GOPPC64 GORISCV64 GOWASM
  "$go_cmd" "$@"
)

check_tool_module() {
  if ! cmp -s "$tool_module/go.mod" "$scratch/module/go.mod" ||
     ! cmp -s "$tool_module/go.sum" "$scratch/module/go.sum"; then
    echo "go-third-party-notices: tool module is not locked; run GOWORK=off go mod tidy in $tool_module" >&2
    exit 1
  fi
}

download_tool() {
  GOMODCACHE="$tool_dir/mod" GOPROXY="${GO_LICENSES_PROXY:-https://proxy.golang.org}" GOSUMDB=sum.golang.org \
    tool_go mod download
  check_tool_module
}

build_tool() {
  # A cold cache forces Go to hash the proxy's actual .mod and .zip bytes against go.sum.
  # Reusing the download cache's extracted directories or .ziphash would miss corruption.
  GOMODCACHE="$scratch/mod" GOPROXY="file://$tool_dir/mod/cache/download" GOSUMDB=off \
    tool_go build -o "$scratch/go-licenses" github.com/google/go-licenses/v2
  check_tool_module
  mv "$scratch/go-licenses" "$tool"
}

case "$1" in
  --download) prepare_tool_module; download_tool; exit 0 ;;
  --build) prepare_tool_module; build_tool; exit 0 ;;
  --install) prepare_tool_module; download_tool; build_tool; exit 0 ;;
esac
if [ ! -x "$tool" ]; then
  prepare_tool_module
  download_tool
  build_tool
fi
out=$1
shift
# Package paths hold no whitespace, so the list splits back into them.
packages="$*"

# One --ignore per module path; module paths hold no whitespace, so the split is the list.
# shellcheck disable=SC2046
set -- "$@" $("$go_cmd" list -m -f '--ignore={{.Path}}')

# Exits 1, naming the library, for one with no identifiable license file or a forbidden or unknown
# license type, and also when the packages cannot be loaded at all (a module download failing).
if ! "$tool" check "$@" 2>"$scratch/check.log"; then
  cat "$scratch/check.log" >&2
  echo "go-third-party-notices: go-licenses check failed (above): a module's license is missing, unknown or not allowed, or its packages could not be loaded" >&2
  exit 1
fi

tab="$(printf '\t')"
printf '{{range .}}{{.Name}}\t{{.Version}}\t{{.LicenseName}}\t{{.LicensePath}}\n{{end}}' \
  >"$scratch/report.tmpl"
if ! "$tool" report "$@" --template "$scratch/report.tmpl" >"$scratch/report.tsv" \
  2>"$scratch/report.log"; then
  cat "$scratch/report.log" >&2
  exit 1
fi

# deps.tsv columns: import path, directory, then (for replaced modules) module path and
# replacement path[@version]. A replace changes the source the build uses, so the notice names it.
# shellcheck disable=SC2086
"$go_cmd" list -deps -f '{{.ImportPath}}{{"\t"}}{{.Dir}}{{with .Module}}{{with .Replace}}{{"\t"}}{{$.Module.Path}}{{"\t"}}{{.Path}}{{with .Version}}@{{.}}{{end}}{{end}}{{end}}' $packages >"$scratch/deps.tsv"
awk -F "$tab" '$3 != "" { print $3 FS $4 }' "$scratch/deps.tsv" |
  LC_ALL=C sort -u >"$scratch/replacements.tsv"

awk -F "$tab" -v OFS="$tab" '
  FILENAME == ARGV[1] { replacement[$1] = $2; next }
  !($1 in path) { order[++n] = $1; version[$1] = $2; path[$1] = $4; licenses[$1] = $3; next }
  { licenses[$1] = licenses[$1] ", " $3 }
  END {
    for (i = 1; i <= n; i++) {
      name = order[i]; best = ""
      for (module in replacement) {
        if ((name == module || index(name, module "/") == 1) && length(module) > length(best)) best = module
      }
      print name, version[name], licenses[name], path[name], (best == "" ? "" : replacement[best] " (replaces " best ")")
    }
  }
' "$scratch/replacements.tsv" "$scratch/report.tsv" | LC_ALL=C sort >"$scratch/modules.tsv"

rule="$(printf '%080d' 0 | tr 0 =)"
# A module's license file, then each NOTICE file beside it, which Apache-2.0 requires passing on,
# each without its leading and trailing blank lines. A replaced module names its source's path.
section() {
  printf '\n%s\n\n%s\nLicense: %s\n' "$rule" "$1" "$2"
  if [ -n "${4-}" ]; then printf 'Source: %s\n' "$4"; fi
  for file in "$3" "$(dirname "$3")/NOTICE" "$(dirname "$3")/NOTICE.txt" "$(dirname "$3")/NOTICE.md"; do
    [ -f "$file" ] || continue
    printf '\n--- %s ---\n\n' "$(basename "$file")"
    awk 'NF == 0 { if (started) blank++; next } { for (; blank > 0; blank--) print ""; print; started = 1 }' "$file"
  done
}

# go-licenses reports modules, not third-party code or data embedded in our own packages.
embedded_license_dir() {
  dir="$(awk -F "$tab" -v pkg="$1" '$1 == pkg { print $2; exit }' "$scratch/deps.tsv")"
  if [ -n "$dir" ] && [ ! -s "$dir/LICENSE" ]; then
    echo "go-third-party-notices: missing license for $2 ($dir/LICENSE)" >&2
    return 1
  fi
  printf '%s\n' "$dir"
}
ste_dir="$(embedded_license_dir github.com/sjawhar/envoy/internal/dispatch/specform/ste 'the ste-lint rules')"
chart_dir="$(embedded_license_dir github.com/sjawhar/envoy/infra/internal/natschart 'the bundled NATS Helm chart')"

{
  echo "Third-party software compiled into the Go programs these notices ship with, with each module's license."
  echo "This file also lists third-party code or data in the repository that the programs include."
  echo "Each module's source is published at the version shown under its module path, or, where a"
  echo "Source line names a replacement, under that path instead."
  section "Go standard library and runtime $go_version" "BSD-3-Clause" "$goroot/LICENSE"
  if [ -n "$ste_dir" ]; then
    section "ste-lint hard rules, ported into internal/dispatch/specform/ste" "MIT" "$ste_dir/LICENSE" \
      "github.com/danyuchn/asd-ste100-skill@32511c6992ecb5f1971e46a2943f2e6adceedafe"
  fi
  if [ -n "$chart_dir" ]; then
    # Update this source when replacing the archive embedded by infra/internal/natschart/chart.go.
    section "NATS Helm chart" "Apache-2.0" "$chart_dir/LICENSE" \
      "github.com/nats-io/k8s@f8d578086c4c44d011a5ff5a5285749e8f05f301"
  fi
  while IFS="$tab" read -r name version licenses path replaced; do
    section "$name@$version" "$licenses" "$path" "$replaced"
  done <"$scratch/modules.tsv"
} >"$scratch/notices"

mv "$scratch/notices" "$out"
